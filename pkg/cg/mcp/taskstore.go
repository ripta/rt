package mcp

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// maxTasks caps the tasks the store holds, finished ones included. It is twice maxPending, so the
// task path never holds fewer waiting approvals than the synchronous path. It also holds an hour of
// fetched results at one approval a minute, which is more than a person answers, so a fetched task
// inside its retention hour is rarely dropped for the cap. A held result carries at most two
// excerpts of 16 KiB each, so the cap keeps the records near 2 MiB.
//
// A held pool result is larger, since it lists every command. A test builds the worst case, 500
// commands of 1 KiB with both excerpts at 16 KiB. It measures about 330 KB, so 64 held results stay
// near 21 MB.
//
// The probe's tasks count toward the cap too. create accepts a working task for the probe only,
// since every approval task starts waiting on a form.
const maxTasks = 64

// taskRetention is how long a task stays after a client fetched its terminal status. A task nobody
// fetched stays until the cap needs its slot.
const taskRetention = time.Hour

// taskIDBytes is the random part of a task id. The id plays the pending entry's nonce, which carries
// 16 bytes, and is no secret from the model. With its prefix it stays well under Claude Code's limit
// of 128 characters.
const taskIDBytes = 16

const taskIDPrefix = "cg-task-"

// errTaskStoreFull means every slot holds a task that is waiting or working. The caller answers
// the call synchronously.
var errTaskStoreFull = errors.New("the task store is full of waiting or working tasks")

const (
	taskWorking       = "working"
	taskInputRequired = "input_required"
	taskCompleted     = "completed"
	taskFailed        = "failed"
	taskCancelled     = "cancelled"
)

func taskTerminal(status string) bool {
	return status == taskCompleted || status == taskFailed || status == taskCancelled
}

// taskView is a read-only snapshot a kind receives under the task's lock. A kind must not keep it
// or change its maps.
type taskView struct {
	ID string

	// Forms holds every form the task ever issued, keyed by input key. Answers holds the accepted
	// answers. Outstanding lists the keys with no answer, in the order they were issued.
	Forms       map[string]*mcpsdk.ElicitParams
	Answers     map[string]*mcpsdk.ElicitResult
	Outstanding []string
}

// taskKind is what a kind of task supplies to the store.
//
// Every hook runs under the task's lock and must not call back into the store. A hook that runs a
// command must not wait on it, so that tasks/update answers at once. The run reports its outcome
// through the finish function that stepWork's Work receives.
//
// Expire can also run with the store's lock held, when the cap settles an overdue task. Lock order is
// store, then task, then whatever lock a kind keeps for itself. A kind must never call offer or the
// store while it holds a lock that Expire or Cancel also takes, because offer takes the store's
// lock, and Expire runs under it and would wait on the kind's lock.
type taskKind interface {
	// Answered runs after an update recorded at least one new answer. It may run while keys are
	// still outstanding, so a kind can end the task at once on a decline.
	Answered(v taskView) taskStep

	// Expire runs once, when the deadline at has passed. It also runs before an overdue task is
	// dropped for the cap, so a kind can write what the user already accepted.
	Expire(at time.Time, v taskView) taskOutcome

	// Cancel answers a client's tasks/cancel on a task that has not ended. When ok is false the
	// cancel is acknowledged and the task goes on.
	Cancel(v taskView) (out taskOutcome, ok bool)

	// StatusMessage is the message a task shows while it is input_required or working.
	StatusMessage(status string, v taskView) string
}

type taskNext int

const (
	// stepWait keeps the task in input_required on the keys still outstanding.
	stepWait taskNext = iota

	// stepAsk keeps it in input_required and issues the fresh keys in taskStep.Ask.
	stepAsk

	// stepWork moves it to working and clears its deadline. The step's Work receives the finish
	// function.
	stepWork

	// stepDone ends it with taskStep.Out.
	stepDone
)

type taskStep struct {
	Next taskNext
	Ask  map[string]*mcpsdk.ElicitParams
	Out  taskOutcome

	// Work, with stepWork, is started on a goroutine of its own once the task is working. It receives
	// the function that ends the task, and is the one place a kind gets it. Work runs outside the
	// task's lock, so it may call finish at once or after a run ends, and no hook can deadlock by
	// using it.
	//
	// finish ends the task with an outcome and reports whether this call ended it. It refuses a task
	// that is not working, so it cannot skip a form that is still waiting. A task that already ended
	// keeps its status and result.
	Work func(finish func(out taskOutcome) bool)
}

// taskOutcome is how a task ends.
type taskOutcome struct {
	Status  string
	Result  *mcpsdk.CallToolResult
	Err     *taskError
	Message string

	// NothingRan marks an outcome in which no command ran. The cap drops these before an outcome
	// that carries a run result, since a retry after one is safe.
	NothingRan bool
}

// taskSpec is what a kind hands the store to create a task.
type taskSpec struct {
	Kind taskKind

	// Status is input_required or working.
	Status string

	// Forms are the first round's input requests.
	Forms map[string]*mcpsdk.ElicitParams

	// After is the deadline, counted from creation. Zero means none. When Extending is set, every
	// tasks/update received for any task moves a live deadline to After past that update.
	After     time.Duration
	Extending bool

	// TTLMs is sent as ttlMs. Nil sends null, which the extension defines as unlimited retention. A
	// client must never read ttlMs as a lifetime for a task that is working or not yet fetched.
	TTLMs *int64

	PollMs int
}

// taskRecord is one task. Its lock guards every field. The store's lock is taken before a task's,
// never the other way round.
type taskRecord struct {
	mu    sync.Mutex
	store *taskStore

	id   string
	kind taskKind

	status    string
	createdAt time.Time
	updatedAt time.Time
	ttlMs     *int64
	pollMs    int

	// deadline is zero when the task has none. window is nonzero for an extending deadline.
	deadline time.Time
	window   time.Duration

	forms   map[string]*mcpsdk.ElicitParams
	order   []string
	answers map[string]*mcpsdk.ElicitResult

	outcome    *taskOutcome
	finishedAt time.Time
	fetchedAt  time.Time
}

// taskStore holds every task, whatever its kind. now is injected so tests drive deadlines and
// retention. Deadlines are lazy: a deadline that passed is applied the next time something reads
// the task, so the store needs no timers.
type taskStore struct {
	mu    sync.Mutex
	now   func() time.Time
	tasks map[string]*taskRecord

	// observe, when set, receives the store's own events. It must not call back into the store.
	observe taskObserver
}

func newTaskStore(now func() time.Time) *taskStore {
	return &taskStore{now: now, tasks: map[string]*taskRecord{}}
}

func newTaskID() (string, error) {
	var b [taskIDBytes]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}

	return taskIDPrefix + hex.EncodeToString(b[:]), nil
}

// create adds a task, making room first. It returns errTaskStoreFull when every slot is waiting
// or working.
func (s *taskStore) create(spec taskSpec) (*taskRecord, error) {
	if spec.Kind == nil {
		return nil, errors.New("creating task: no kind")
	}
	if spec.Status != taskInputRequired && spec.Status != taskWorking {
		return nil, fmt.Errorf("creating task: status %q is not input_required or working", spec.Status)
	}
	if spec.Status == taskInputRequired && len(spec.Forms) == 0 {
		return nil, errors.New("creating task: an input_required task needs a form")
	}

	id, err := newTaskID()
	if err != nil {
		return nil, fmt.Errorf("creating task id: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	if err := s.makeRoom(now); err != nil {
		return nil, err
	}

	rec := &taskRecord{
		store:     s,
		id:        id,
		kind:      spec.Kind,
		status:    spec.Status,
		createdAt: now,
		updatedAt: now,
		ttlMs:     spec.TTLMs,
		pollMs:    spec.PollMs,
		forms:     maps.Clone(spec.Forms),
		order:     slices.Sorted(maps.Keys(spec.Forms)),
		answers:   map[string]*mcpsdk.ElicitResult{},
	}
	if rec.forms == nil {
		rec.forms = map[string]*mcpsdk.ElicitParams{}
	}
	if spec.After > 0 {
		rec.deadline = now.Add(spec.After)
		if spec.Extending {
			rec.window = spec.After
		}
	}

	s.tasks[id] = rec

	return rec, nil
}

// makeRoom drops tasks until one slot is free. The caller holds s.mu.
//
// A task whose hour after its fetch has passed is always dropped.
//
// At the cap, every overdue task is settled first, which applies its expiry. The user's accepted
// remembers are then written before the record goes.
//
// Then fetched tasks go first, oldest fetch first. After them go unfetched finished tasks where
// nothing ran, then those that carry a run result, oldest finish first. A waiting or working task is
// never a candidate.
func (s *taskStore) makeRoom(now time.Time) error {
	for id, rec := range s.tasks {
		rec.mu.Lock()
		if !rec.fetchedAt.IsZero() && now.Sub(rec.fetchedAt) >= taskRetention {
			delete(s.tasks, id)
		}
		rec.mu.Unlock()
	}

	if len(s.tasks) < maxTasks {
		return nil
	}

	for _, rec := range s.tasks {
		rec.mu.Lock()
		rec.settle(now)
		rec.mu.Unlock()
	}

	var (
		victim      string
		victimClass int
		victimAt    time.Time
	)

	for id, rec := range s.tasks {
		rec.mu.Lock()
		class, at, ok := rec.dropOrder()
		rec.mu.Unlock()

		if !ok {
			continue
		}

		if victim == "" || class < victimClass || (class == victimClass && (at.Before(victimAt) || (at.Equal(victimAt) && id < victim))) {
			victim, victimClass, victimAt = id, class, at
		}
	}

	if victim == "" {
		return errTaskStoreFull
	}

	delete(s.tasks, victim)

	return nil
}

// dropOrder ranks a finished task for the cap: 0 for fetched, 1 for unfetched with nothing run, 2
// for unfetched with a run result. at orders tasks within a class. ok is false for a task that is
// still waiting or working. The caller holds rec.mu.
func (r *taskRecord) dropOrder() (class int, at time.Time, ok bool) {
	if !taskTerminal(r.status) {
		return 0, time.Time{}, false
	}

	switch {
	case !r.fetchedAt.IsZero():
		return 0, r.fetchedAt, true
	case r.outcome != nil && r.outcome.NothingRan:
		return 1, r.finishedAt, true
	default:
		return 2, r.finishedAt, true
	}
}

// lookup returns the task with id, or nil.
func (s *taskStore) lookup(id string) *taskRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.tasks[id]
}

// touch returns the task with id, or nil, after moving the deadline of every live extending task to
// now plus its window. It is the one place an update counts as the user being present. A task whose
// deadline has passed is never moved, so an update cannot revive it.
func (s *taskStore) touch(id string, now time.Time) *taskRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, rec := range s.tasks {
		rec.mu.Lock()
		if rec.window > 0 && !taskTerminal(rec.status) && !rec.deadline.IsZero() && rec.deadline.After(now) {
			rec.deadline = now.Add(rec.window)
		}
		rec.mu.Unlock()
	}

	return s.tasks[id]
}

// settleAll applies every deadline that has passed.
func (s *taskStore) settleAll(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, rec := range s.tasks {
		rec.mu.Lock()
		rec.settle(now)
		rec.mu.Unlock()
	}
}

func (s *taskStore) emit(o taskObservation) {
	if s.observe != nil {
		s.observe(o)
	}
}

func (r *taskRecord) view() taskView {
	v := taskView{ID: r.id, Forms: r.forms, Answers: r.answers}
	for _, key := range r.order {
		if _, ok := r.answers[key]; !ok {
			v.Outstanding = append(v.Outstanding, key)
		}
	}

	return v
}

// settle applies a deadline that has passed. The caller holds r.mu.
func (r *taskRecord) settle(now time.Time) {
	if taskTerminal(r.status) || r.deadline.IsZero() || now.Before(r.deadline) {
		return
	}

	at := r.deadline
	out := r.kind.Expire(at, r.view())
	r.finish(out, at)

	r.store.emit(taskObservation{At: at, Method: "deadline", TaskID: r.id, Status: r.status, Detail: out.Message})
}

// finish ends the task if it has not ended. The first writer wins. The caller holds r.mu.
func (r *taskRecord) finish(out taskOutcome, at time.Time) bool {
	if taskTerminal(r.status) {
		return false
	}

	r.status = out.Status
	r.outcome = &out
	r.updatedAt = at
	r.finishedAt = at
	r.deadline = time.Time{}

	return true
}

// finishWorking ends a task that is working, as the goroutine that ran its command does. It reports whether
// this call ended the task. It refuses a task that is waiting, so it cannot skip a form, and a task
// that already ended keeps its status and result.
func (r *taskRecord) finishWorking(out taskOutcome) bool {
	now := r.store.now()

	r.mu.Lock()
	defer r.mu.Unlock()

	r.settle(now)

	if r.status != taskWorking {
		return false
	}

	ended := r.finish(out, now)
	if ended {
		r.store.emit(taskObservation{At: now, Method: "finish", TaskID: r.id, Status: r.status, Detail: out.Message})
	}

	return ended
}

// answer records an update's responses and applies the kind's step. It returns a note per key for
// the log, and whether any answer was new. The caller holds r.mu and has settled the task.
func (r *taskRecord) answer(responses map[string]*mcpsdk.ElicitResult, undecodable map[string]error) (notes []string, fresh bool) {
	for _, key := range slices.Sorted(maps.Keys(responses)) {
		res := responses[key]

		switch _, issued := r.forms[key]; {
		case !issued:
			notes = append(notes, key+" ignored: not outstanding")
		case r.answers[key] != nil:
			notes = append(notes, key+" ignored: not outstanding")
		case res == nil:
			notes = append(notes, fmt.Sprintf("%s undecodable: %v", key, undecodable[key]))
		default:
			r.answers[key] = res
			fresh = true
			notes = append(notes, fmt.Sprintf("%s %q", key, res.Action))
		}
	}

	return notes, fresh
}

// apply runs the step a kind chose after an answer. The caller holds r.mu.
func (r *taskRecord) apply(now time.Time, step taskStep) string {
	switch step.Next {
	case stepAsk:
		for _, key := range slices.Sorted(maps.Keys(step.Ask)) {
			if _, dup := r.forms[key]; dup {
				r.finish(taskOutcome{Status: taskFailed, Err: &taskError{Code: jsonrpc.CodeInternalError, Message: "the task asked a key twice"}, Message: "the task asked a key twice", NothingRan: true}, now)
				return "key " + key + " issued twice; failed the task"
			}
		}

		keys := slices.Sorted(maps.Keys(step.Ask))
		for _, key := range keys {
			r.forms[key] = step.Ask[key]
			r.order = append(r.order, key)
		}
		r.updatedAt = now

		return fmt.Sprintf("asking fresh key(s) %v", keys)

	case stepWork:
		r.status = taskWorking
		r.deadline = time.Time{}
		r.updatedAt = now

		if step.Work != nil {
			go step.Work(r.finishWorking)
		}

		return "working"

	case stepDone:
		r.finish(step.Out, now)

		return "ended " + step.Out.Status

	default:
		r.updatedAt = now

		return ""
	}
}
