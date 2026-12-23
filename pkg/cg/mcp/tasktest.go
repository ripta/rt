package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskProbeTool is the diagnostic that answers its own calls with a task. It exists to observe how
// a client follows a task that waits on a person, and what it does with an open form when the task
// ends without an answer. It runs nothing.
const taskProbeTool = "cg_task_test"

const (
	taskCaseAnswer   = "answer"
	taskCaseFail     = "fail"
	taskCaseCancel   = "cancel"
	taskCaseComplete = "complete"
	taskCaseLog      = "log"
	taskCaseWorking  = "working"
	taskCaseAddKey   = "addkey"
	taskCaseSync     = "sync"
)

// taskProbeKey names the input request for form i, counting from 1. Keys are unique over a task's
// lifetime, and a probe task asks its forms once.
func taskProbeKey(i int) string {
	return fmt.Sprintf("approval-%d", i)
}

// taskProbeMaxRequests bounds the forms one probe task asks. It sits above Claude Code's cap of 16
// input keys per task, so the probe can show what a task past the cap does.
const taskProbeMaxRequests = 20

const taskProbeDefaultMessage = "cg task probe: answer this form, or leave it open to see what happens when the task ends."

// taskProbePollMs is the poll interval the probe asks for. It is short so a deadline shows up within
// a couple of seconds of passing.
const taskProbePollMs = 2000

const (
	taskProbeDefaultAfter = 20
	taskProbeMaxAfter     = 600
)

// taskProbeMaxEvents bounds the event log, so a long-lived server does not grow it without limit.
const taskProbeMaxEvents = 500

type taskProbeInput struct {
	Case         string `json:"case,omitempty" jsonschema:"answer: wait for the form's answer; fail: fail the task if the form is unanswered after after_seconds; cancel: cancel the task instead; complete: no form, complete after after_seconds; working: no form, stay working until the client cancels; addkey: after the forms are answered, ask one more form under a fresh key; sync: no task, return the forms as input requests; log: return the probe's event log (default fail)"`
	AfterSeconds int    `json:"after_seconds,omitempty" jsonschema:"seconds until fail, cancel or complete ends the task (1-600, default 20)"`
	Message      string `json:"message,omitempty" jsonschema:"prompt the form shows; a default is used when empty"`
	Requests     int    `json:"requests,omitempty" jsonschema:"forms the call asks at once, each under its own input key (1-20, default 1); a task completes when every form is answered"`
	TTLMs        *int64 `json:"ttl_ms,omitempty" jsonschema:"ttlMs the task carries, in milliseconds; omitted sends null"`
}

// taskProbeSpec is a probe call's arguments with the defaults applied.
type taskProbeSpec struct {
	Case     string
	After    time.Duration
	Requests int
	Message  string
	TTLMs    *int64
}

// taskProbeOutput is what the probe's tool returns when it does not answer with a task: either the
// event log, or why no task was created and what the request carried.
type taskProbeOutput struct {
	TaskCreated     bool        `json:"task_created"`
	ProtocolVersion string      `json:"protocol_version,omitempty"`
	Extensions      []string    `json:"extensions,omitempty"`
	Note            string      `json:"note,omitempty"`
	Events          []taskEvent `json:"events,omitempty"`
	Error           string      `json:"error,omitempty"`
}

// taskEvent is one line of the probe's log: a request the client sent, or a status change the
// probe made.
type taskEvent struct {
	At     time.Time `json:"at"`
	Method string    `json:"method"`
	TaskID string    `json:"task_id,omitempty"`
	Status string    `json:"status,omitempty"`
	Detail string    `json:"detail,omitempty"`

	// Caps is the request's per-request client capabilities, exactly as the client sent them. Meta is
	// the whole _meta object, so a field outside the capabilities that tells surfaces apart shows too.
	//
	// Both are maps because go-sdk derives the tool's output schema from them. It reads json.RawMessage
	// as an array, which rejects the object a log carries.
	Caps map[string]any `json:"caps,omitempty"`
	Meta map[string]any `json:"meta,omitempty"`
}

// taskProbe is the probe tool's state: its event log, and the shared task layer its tasks live in.
type taskProbe struct {
	layer *taskLayer

	// mu guards events, and is a leaf lock: nothing is called while it is held.
	mu     sync.Mutex
	events []taskEvent

	// logPath, when set, receives every event as a JSON line. The in-memory log dies with the server,
	// so a run that restarts the server reads the file instead.
	logPath string
}

// newTaskProbe builds a probe on layer and makes the layer's observations its log.
func newTaskProbe(layer *taskLayer) *taskProbe {
	p := &taskProbe{layer: layer}
	layer.setObserver(p.observe)

	return p
}

func (p *taskProbe) observe(o taskObservation) {
	p.record(taskEvent{At: o.At, Method: o.Method, TaskID: o.TaskID, Status: o.Status, Detail: o.Detail})
}

func registerTaskTest(s *mcpsdk.Server, p *taskProbe) {
	addTool(s, &mcpsdk.Tool{
		Name:        taskProbeTool,
		Description: "Diagnostic: answer this call with an MCP task (tasks extension) whose form waits on the user, to observe how the client follows the task and what it does with the form when the task ends unanswered. Cases: answer, fail, cancel, complete, working, addkey, sync (input requests with no task), and log, which returns every request and status change the probe saw. It runs nothing.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in taskProbeInput) (*mcpsdk.CallToolResult, taskProbeOutput, error) {
		res, out := p.handle(ctx, req, in)

		return res, out, nil
	})
}

// taskProbeArgs applies the defaults and rejects a case, delay, or form count outside the probe's
// range.
func taskProbeArgs(in taskProbeInput) (taskProbeSpec, error) {
	kase := in.Case
	if kase == "" {
		kase = taskCaseFail
	}
	if !slices.Contains([]string{taskCaseAnswer, taskCaseFail, taskCaseCancel, taskCaseComplete, taskCaseLog, taskCaseWorking, taskCaseAddKey, taskCaseSync}, kase) {
		return taskProbeSpec{}, fmt.Errorf("unknown case %q (want answer, fail, cancel, complete, working, addkey, sync, or log)", kase)
	}

	after := in.AfterSeconds
	if after == 0 {
		after = taskProbeDefaultAfter
	}
	if after < 1 || after > taskProbeMaxAfter {
		return taskProbeSpec{}, fmt.Errorf("after_seconds must be between 1 and %d, got %d", taskProbeMaxAfter, after)
	}

	requests := in.Requests
	if requests == 0 {
		requests = 1
	}
	if requests < 1 || requests > taskProbeMaxRequests {
		return taskProbeSpec{}, fmt.Errorf("requests must be between 1 and %d, got %d", taskProbeMaxRequests, requests)
	}

	message := in.Message
	if message == "" {
		message = taskProbeDefaultMessage
	}

	return taskProbeSpec{Case: kase, After: time.Duration(after) * time.Second, Requests: requests, Message: message, TTLMs: in.TTLMs}, nil
}

// callMeta holds what a call's _meta says about the client, as the client sent it, so the log shows
// fields go-sdk's typed capabilities drop.
type callMeta struct {
	Caps map[string]any
	Meta map[string]any
}

func clientMeta(req *mcpsdk.CallToolRequest) callMeta {
	var m callMeta

	meta := req.Params.GetMeta()
	if caps, ok := meta[mcpsdk.MetaKeyClientCapabilities].(map[string]any); ok {
		m.Caps = caps
	}
	if len(meta) > 0 {
		m.Meta = map[string]any(meta)
	}

	return m
}

func (m callMeta) event(e taskEvent) taskEvent {
	e.Caps, e.Meta = m.Caps, m.Meta

	return e
}

// handle is the tool's answer. It offers the layer a task when the client can follow one. Otherwise
// it answers with the event log for the log case, the input requests for the sync case, or else why
// the call got no task, with what the request carried.
func (p *taskProbe) handle(ctx context.Context, req *mcpsdk.CallToolRequest, in taskProbeInput) (*mcpsdk.CallToolResult, taskProbeOutput) {
	out := taskProbeOutput{ProtocolVersion: negotiatedVersion(req)}
	if caps := req.ClientCapabilities(); caps != nil {
		for name := range caps.Extensions {
			out.Extensions = append(out.Extensions, name)
		}
		slices.Sort(out.Extensions)
	}

	spec, err := taskProbeArgs(in)
	if err != nil {
		out.Error = err.Error()
		return nil, out
	}

	switch spec.Case {
	case taskCaseLog:
		p.layer.store.settleAll(p.layer.store.now())

		p.mu.Lock()
		out.Events = slices.Clone(p.events)
		p.mu.Unlock()

		return nil, out

	case taskCaseSync:
		return p.synchronous(req, spec, out)
	}

	if !clientFollowsTasks(req) {
		out.Note = fmt.Sprintf("no task: the request's client capabilities do not list the %s extension", tasksExtension)
		p.record(clientMeta(req).event(taskEvent{Method: "tools/call", Detail: out.Note}))

		return nil, out
	}

	w, err := p.layer.offer(ctx, spec.taskSpec())
	switch {
	case w != nil:
		p.record(clientMeta(req).event(taskEvent{Method: "tools/call", TaskID: w.TaskID, Status: w.Status, Detail: fmt.Sprintf("created for case %s, deadline %s, %d form(s)", spec.Case, spec.After, len(w.InputRequests))}))

		return nil, taskProbeOutput{TaskCreated: true}

	case errors.Is(err, errTaskStoreFull):
		out.Note = "no task: " + err.Error()

	case err != nil:
		out.Error = err.Error()

	default:
		out.Note = "no task: the server did not offer one for this call"
	}

	p.record(clientMeta(req).event(taskEvent{Method: "tools/call", Detail: out.Note + out.Error}))

	return nil, out
}

// synchronous asks the sync case's forms as input requests, with no task. The retry that carries the
// answers reports which forms came back.
func (p *taskProbe) synchronous(req *mcpsdk.CallToolRequest, spec taskProbeSpec, out taskProbeOutput) (*mcpsdk.CallToolResult, taskProbeOutput) {
	answers := req.Params.InputResponses
	if req.Params.RequestState != taskCaseSync {
		irs := make(mcpsdk.InputRequestMap, spec.Requests)
		for i := 1; i <= spec.Requests; i++ {
			irs[taskProbeKey(i)] = taskProbeForm(spec.Message, i, spec.Requests)
		}

		p.record(clientMeta(req).event(taskEvent{Method: "tools/call", Detail: fmt.Sprintf("synchronous: asked %d form(s) as input requests", spec.Requests)}))

		return &mcpsdk.CallToolResult{InputRequests: irs, RequestState: taskCaseSync}, out
	}

	var notes []string
	for _, key := range slices.Sorted(maps.Keys(answers)) {
		if res, ok := answers[key].(*mcpsdk.ElicitResult); ok {
			notes = append(notes, fmt.Sprintf("%s %q", key, res.Action))
		} else {
			notes = append(notes, fmt.Sprintf("%s answered with %T", key, answers[key]))
		}
	}

	out.Note = fmt.Sprintf("synchronous: %d of %d form(s) answered: %s", len(answers), spec.Requests, strings.Join(notes, ", "))
	p.record(clientMeta(req).event(taskEvent{Method: "tools/call", Detail: out.Note}))

	return nil, out
}

// taskSpec is the store's spec for the probe case. The cases with no form start working. The ones
// that end by themselves carry a fixed deadline, and answer and addkey wait for a person.
func (s taskProbeSpec) taskSpec() taskSpec {
	ts := taskSpec{Kind: &taskProbeKind{spec: s}, Status: taskInputRequired, TTLMs: s.TTLMs, PollMs: taskProbePollMs}

	switch s.Case {
	case taskCaseComplete:
		ts.Status = taskWorking
		ts.After = s.After

	case taskCaseWorking:
		ts.Status = taskWorking

	default:
		ts.Forms = make(map[string]*mcpsdk.ElicitParams, s.Requests)
		for i := 1; i <= s.Requests; i++ {
			ts.Forms[taskProbeKey(i)] = taskProbeForm(s.Message, i, s.Requests)
		}

		if s.Case == taskCaseFail || s.Case == taskCaseCancel {
			ts.After = s.After
		}
	}

	return ts
}

// taskProbeKind is the probe's behavior as a kind of task.
type taskProbeKind struct {
	spec taskProbeSpec

	// added is set once an addkey task has asked its extra form. It is guarded by the task's lock.
	added bool
}

func (k *taskProbeKind) Answered(v taskView) taskStep {
	if len(v.Outstanding) > 0 {
		return taskStep{Next: stepWait}
	}

	if k.spec.Case == taskCaseAddKey && !k.added {
		k.added = true
		n := len(v.Forms) + 1

		return taskStep{Next: stepAsk, Ask: map[string]*mcpsdk.ElicitParams{taskProbeKey(n): taskProbeForm(k.spec.Message, n, n)}}
	}

	return taskStep{Next: stepDone, Out: k.completed(v)}
}

func (k *taskProbeKind) Expire(at time.Time, v taskView) taskOutcome {
	switch k.spec.Case {
	case taskCaseFail:
		note := fmt.Sprintf("no answer to the form within %s; nothing ran", k.spec.After)

		return taskOutcome{Status: taskFailed, Err: &taskError{Code: jsonrpc.CodeInternalError, Message: note}, Message: note, NothingRan: true}

	case taskCaseCancel:
		return taskOutcome{Status: taskCancelled, Message: fmt.Sprintf("the server cancelled the task after %s without an answer", k.spec.After), NothingRan: true}

	default:
		return k.completed(v)
	}
}

func (k *taskProbeKind) Cancel(taskView) (taskOutcome, bool) {
	return taskOutcome{Status: taskCancelled, Message: "cancelled at the client's request", NothingRan: true}, true
}

func (k *taskProbeKind) StatusMessage(status string, v taskView) string {
	if status == taskInputRequired {
		return fmt.Sprintf("waiting for %d of %d form(s)", len(v.Outstanding), len(v.Forms))
	}

	if k.spec.Case == taskCaseWorking {
		return "working until the client cancels"
	}

	return fmt.Sprintf("completing after %s", k.spec.After)
}

func (k *taskProbeKind) completed(v taskView) taskOutcome {
	text := fmt.Sprintf("cg task probe: task %s completed after %s with no form", v.ID, k.spec.After)

	if len(v.Answers) > 0 {
		var parts []string
		for _, key := range slices.Sorted(maps.Keys(v.Answers)) {
			res := v.Answers[key]

			content, err := json.Marshal(res.Content)
			if err != nil {
				content = []byte("{}")
			}

			parts = append(parts, fmt.Sprintf("answered %q with content %s", res.Action, content))
		}

		text = fmt.Sprintf("cg task probe: task %s %s", v.ID, strings.Join(parts, "; "))
	}

	return taskOutcome{Status: taskCompleted, Result: &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}}
}

// record appends to the log and drops the oldest events past the cap.
func (p *taskProbe) record(e taskEvent) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if e.At.IsZero() {
		e.At = p.layer.store.now()
	}

	p.events = append(p.events, e)
	if len(p.events) > taskProbeMaxEvents {
		p.events = slices.Delete(p.events, 0, len(p.events)-taskProbeMaxEvents)
	}

	p.appendToFile(e)
}

// appendToFile writes e to the log file when one is set. A diagnostic loses a line rather than failing
// the request that produced it.
func (p *taskProbe) appendToFile(e taskEvent) {
	if p.logPath == "" {
		return
	}

	line, err := json.Marshal(e)
	if err != nil {
		return
	}

	f, err := os.OpenFile(p.logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()

	_, _ = f.Write(append(line, '\n'))
}

// taskProbeForm is form i of n, counting from 1.
func taskProbeForm(message string, i, n int) *mcpsdk.ElicitParams {
	if n > 1 {
		message = fmt.Sprintf("%s\n\n[form %d of %d]", message, i, n)
	}

	return &mcpsdk.ElicitParams{
		Mode:    "form",
		Message: message,
		RequestedSchema: obj(map[string]any{
			"note": map[string]any{"type": "string", "title": "Note", "description": "anything; the probe echoes it back"},
		}),
	}
}
