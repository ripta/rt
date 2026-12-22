package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

const (
	// approvalTaskWindow is how long an approval waits after the user's last answer.
	approvalTaskWindow = 5 * time.Minute

	// maxTaskKeys is the most input keys Claude Code shows for one task over the task's whole life. A
	// key past it is never shown, even after the others are answered.
	maxTaskKeys = 16

	// approvalTaskPollMs is the poll interval a task asks for. Claude Code polls a deferred form on its
	// own schedule, and this is the hint.
	approvalTaskPollMs = 2000
)

// taskStamp is what a run started by a task needs from the task: its id for the run record, the
// clock that dates the wait, and a way to report the run id back, so the task's status can name it.
type taskStamp struct {
	TaskID  string
	Now     func() time.Time
	Started func(runID string)
}

// approvalStarted is how an approved command ended inside a task.
type approvalStarted struct {
	Result *mcpsdk.CallToolResult

	// NothingRan is set when the command never started. The cap drops such tasks before ones that
	// carry a run result.
	NothingRan bool
}

// approvalStart starts the approved commands and waits as the call asked, then returns the result the
// synchronous call would have returned. It runs on the task's own goroutine, with no lock held, so a
// slow spawn never stalls another task's update.
//
// call carries the resolutions made when the answer arrived, so the command runs the executable the
// gate judged.
type approvalStart func(call approvalCall, out gateOutcome, stamp taskStamp) approvalStarted

// taskApprovals offers approval tasks. A nil value offers none, so a server built with no layer keeps
// the synchronous flow.
type taskApprovals struct {
	layer  *taskLayer
	loc    *time.Location
	lookup *taskRunLookup
}

// newTaskApprovals builds the offers for a layer, and makes the layer answer a poll for an unknown id
// from the run records.
func newTaskApprovals(layer *taskLayer, loc *time.Location) *taskApprovals {
	lookup := newTaskRunLookup(layer.now)
	layer.unknown = lookup.answer

	return &taskApprovals{layer: layer, loc: loc, lookup: lookup}
}

// roundOffer is the gate's hook for a first round. It takes the round into a task when the request
// can follow one and the round fits Claude Code's key cap. Otherwise it returns false, and the gate
// stores the round and answers synchronously.
//
// The gate calls it holding no lock. offer can run another task's Expire, which writes remembers under
// the gate's file lock, so a caller that held a lock Expire takes would deadlock. That is why this is
// reached from a hook the gate calls last, not from inside the gate.
func (t *taskApprovals) roundOffer(ctx context.Context, g *gate, call approvalCall, start approvalStart) roundOffer {
	if t == nil || t.layer == nil {
		return nil
	}

	return func(round approvalRound) bool {
		if len(round.Forms) > maxTaskKeys {
			return false
		}

		now := t.layer.now()
		entry := round.Entry

		k := &approvalTask{
			gate:   g,
			call:   call,
			entry:  &entry,
			keys:   make(map[string]string, len(round.Forms)),
			issued: len(round.Forms),
			round:  1,
			start:  start,
			now:    t.layer.now,
			loc:    t.loc,
			lookup: t.lookup,
		}

		for id := range round.Forms {
			k.keys[id] = id
		}

		spec := taskSpec{
			Kind:      k,
			Status:    taskInputRequired,
			Forms:     withTaskNotice(round.Forms, taskNotice(now.Add(approvalTaskWindow).In(t.loc))),
			After:     approvalTaskWindow,
			Extending: true,
			PollMs:    approvalTaskPollMs,
		}

		w, err := t.layer.offer(ctx, spec)

		return err == nil && w != nil
	}
}

// Phases of an approved command, in the order a task moves through them. A task claims the start
// with one compare-and-swap, and a cancel claims it the same way, so a command is either never
// started or started.
const (
	phaseWaiting int32 = iota
	phaseReady
	phaseStarted
	phaseCancelled
)

// approvalTask is the task kind for a call that needs approval. It holds the pending entry itself, with
// the same checks a retry gets, and the task id plays the nonce's part.
//
// Every hook runs under the task's lock. Every field except phase and runID is touched only by hooks,
// so it needs no lock of its own, and the run goroutine reads none of them. The run goroutine shares
// two fields. It claims the start through phase, which is atomic, and it reports its run through
// runID, which mu guards.
type approvalTask struct {
	gate  *gate
	call  approvalCall
	start approvalStart
	now   func() time.Time
	loc   *time.Location

	// lookup learns the run this task starts, so a poll for the task after the cap dropped it answers
	// from the run record without a scan.
	lookup *taskRunLookup

	// entry is the round the user was shown. It is dropped once the task leaves input_required.
	entry *pendingEntry

	// keys maps each input key of the current round to the id of the form it carries. Round 1 uses the
	// form ids. Round n uses a prefix that sorts after every key issued before.
	keys map[string]string

	issued  int
	round   int
	working bool
	phase   atomic.Int32

	// mu guards runID, which the run goroutine sets while a poll reads it. It is a leaf lock.
	mu    sync.Mutex
	runID string
}

func (k *approvalTask) setRunID(id string) {
	k.mu.Lock()
	k.runID = id
	k.mu.Unlock()
}

// callFor is the call as it stands when an answer or a deadline arrives. The commands resolve again,
// so a changed executable refuses as stale, and the answers of the current round are keyed by the
// form ids the gate reads.
func (k *approvalTask) callFor(v taskView) approvalCall {
	call := k.call
	call.Resolutions = resolveArgvs(call.Argvs, call.Cwd)
	call.State = ""
	call.Responses = make(mcpsdk.InputResponseMap, len(k.keys))

	for key, id := range k.keys {
		if res, ok := v.Answers[key]; ok {
			call.Responses[id] = res
		}
	}

	remaining := maxTaskKeys - k.issued
	call.MultiRound = remaining > 0
	call.KeyLimit = max(remaining, 0)

	return call
}

// resolveArgvs resolves each command as the handler did when it built the call.
func resolveArgvs(argvs [][]string, cwd string) []*model.Resolution {
	out := make([]*model.Resolution, len(argvs))
	for i, argv := range argvs {
		out[i], _ = model.ResolveCommand(argv, cwd)
	}

	return out
}

// refusalOutcome ends the task with a refusal as the synchronous call would return it: a tool error
// whose text ends with the trailer.
func refusalOutcome(call approvalCall, err error) taskOutcome {
	return taskOutcome{Status: taskCompleted, Result: toolResultOf(nil, asRefusal(call, err)), NothingRan: true}
}

func (k *approvalTask) Answered(v taskView) taskStep {
	if k.entry == nil {
		return taskStep{Next: stepWait}
	}

	call := k.callFor(v)

	if len(v.Outstanding) > 0 {
		if !k.declined(v) {
			return taskStep{Next: stepWait}
		}

		err := k.gate.refuseOnDecline(call, k.entry)
		if err == nil {
			return taskStep{Next: stepWait}
		}

		k.entry = nil

		return taskStep{Next: stepDone, Out: refusalOutcome(call, err)}
	}

	outcome, err := k.gate.resolveRound(call, k.entry)
	if err != nil {
		k.entry = nil

		return taskStep{Next: stepDone, Out: refusalOutcome(call, err)}
	}

	if outcome.Again != nil {
		return k.askAgain(*outcome.Again, v.ID)
	}

	k.entry = nil
	k.working = true
	k.phase.Store(phaseReady)

	taskID := v.ID
	stamp := taskStamp{TaskID: taskID, Now: k.now, Started: func(runID string) {
		k.setRunID(runID)
		k.lookup.register(taskID, runID)
	}}

	return taskStep{Next: stepWork, Work: func(finish func(taskOutcome) bool) {
		if !k.phase.CompareAndSwap(phaseReady, phaseStarted) {
			return
		}

		res := k.start(call, outcome, stamp)
		finish(taskOutcome{Status: taskCompleted, Result: res.Result, NothingRan: res.NothingRan})
	}}
}

// declined reports whether an answered approval or sandbox form was declined or dismissed. The
// divergence form is not one: declining it only skips the project remembers.
func (k *approvalTask) declined(v taskView) bool {
	for key, id := range k.keys {
		res, ok := v.Answers[key]
		if ok && id != divergenceID && res.Action != actionAccept {
			return true
		}
	}

	return false
}

// askAgain keeps the task waiting on the next round. Its forms get fresh keys that sort after every
// key the task issued before, divergence included, and carry the form ids they stand for.
func (k *approvalTask) askAgain(round approvalRound, taskID string) taskStep {
	k.round++
	k.entry = &round.Entry
	k.keys = make(map[string]string, len(round.Forms))

	notice := taskNotice(k.now().Add(approvalTaskWindow).In(k.loc))
	forms := make(map[string]*mcpsdk.ElicitParams, len(round.Forms))

	for id, form := range withTaskNotice(round.Forms, notice) {
		key := freshKey(k.round, id)
		forms[key] = form
		k.keys[key] = id
	}

	k.issued += len(forms)

	return taskStep{Next: stepAsk, Ask: forms}
}

// freshKey is the input key a form gets in a later round. Round 1 uses the form ids, which start with
// "approval-" or "divergence". Every later key starts with "r" and a two-digit round, so it sorts after
// all of them and after every key of an earlier round. At most 16 keys are issued in a task's life, so
// the round never needs a third digit.
func freshKey(round int, id string) string {
	return fmt.Sprintf("r%02d-%s", round, id)
}

func (k *approvalTask) Expire(at time.Time, v taskView) taskOutcome {
	if k.entry == nil {
		return refusalOutcome(k.call, refuse(reasonUnanswered, k.call, unansweredError(k.call.Tool, at.In(k.loc), nil, nil, len(k.call.Argvs) > 1, k.round > 1, "")))
	}

	call := k.callFor(v)
	settled := k.gate.settleUnanswered(call, k.entry)
	k.entry = nil

	err := unansweredError(call.Tool, at.In(k.loc), settled.Answered, settled.Unanswered, len(call.Argvs) > 1, k.round > 1, settled.Warning)

	return taskOutcome{Status: taskCompleted, Result: toolResultOf(nil, refuse(reasonUnanswered, call, err, settled.UnansweredIdx...)), NothingRan: true}
}

// Cancel ends a task whose command has not started, after the accepted remembers are written. Once the
// command has started, the cancel is acknowledged and the run goes on.
//
// The claim on the start is the same compare-and-swap the run goroutine makes, so a cancel and a start
// that race have one winner.
func (k *approvalTask) Cancel(v taskView) (taskOutcome, bool) {
	if k.working {
		if !k.phase.CompareAndSwap(phaseReady, phaseCancelled) {
			return taskOutcome{}, false
		}

		return taskOutcome{Status: taskCancelled, Message: "Cancelled before the command started. Nothing ran.", NothingRan: true}, true
	}

	if k.entry == nil {
		return taskOutcome{Status: taskCancelled, Message: "Cancelled. Nothing ran.", NothingRan: true}, true
	}

	call := k.callFor(v)
	settled := k.gate.settleUnanswered(call, k.entry)
	k.entry = nil

	msg := "Cancelled before the command ran. Nothing ran."
	if settled.Warning != "" {
		msg += " " + settled.Warning
	}

	return taskOutcome{Status: taskCancelled, Message: msg, NothingRan: true}, true
}

func (k *approvalTask) StatusMessage(status string, _ taskView) string {
	what := "command"
	if k.call.Tool == toolRunMany {
		what = "pool"
	}

	if status == taskWorking {
		k.mu.Lock()
		defer k.mu.Unlock()

		if k.runID != "" {
			return "Approved. The " + what + " is running as " + k.runID + "."
		}

		return "Approved. The " + what + " is starting."
	}

	if what == "pool" {
		return "Waiting for the user to approve. No command in the pool has run yet."
	}

	return "Waiting for the user to approve. The command has not run yet."
}

// toolResultOf builds the result the SDK's tool wrapper builds for a handler's return, so a task's
// result matches the synchronous call's. An error becomes a tool error. Output becomes structured
// content, with the same JSON as a text block. The JSON passes through a map first, as the SDK's
// output validation does, so the keys come out in the same order.
func toolResultOf(out any, err error) *mcpsdk.CallToolResult {
	res := &mcpsdk.CallToolResult{}
	if err != nil {
		res.SetError(err)

		return res
	}

	raw, err := json.Marshal(out)
	if err == nil {
		var decoded any

		if err = json.Unmarshal(raw, &decoded); err == nil {
			raw, err = json.Marshal(decoded)
		}
	}

	if err != nil {
		res.SetError(fmt.Errorf("marshaling output: %w", err))

		return res
	}

	res.StructuredContent = json.RawMessage(raw)
	res.Content = []mcpsdk.Content{&mcpsdk.TextContent{Text: string(raw)}}

	return res
}

// uniqueSorted returns the indexes in order, each once.
func uniqueSorted(idx []int) []int {
	out := slices.Clone(idx)
	slices.Sort(out)

	return slices.Compact(out)
}
