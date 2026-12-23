package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskSchemaDef validates instances against one definition of the tasks extension's schema, so the
// probe's wire output is checked against the extension rather than against the probe's own types.
func taskSchemaDef(t *testing.T, def string) *jsonschema.Resolved {
	t.Helper()

	data, err := os.ReadFile("testdata/tasks-2026-07-28.schema.json")
	if err != nil {
		t.Fatalf("reading schema: %v", err)
	}

	var root map[string]any
	if err := json.Unmarshal(data, &root); err != nil {
		t.Fatalf("decoding schema: %v", err)
	}
	root["$ref"] = "#/$defs/" + def

	data, err = json.Marshal(root)
	if err != nil {
		t.Fatalf("encoding schema: %v", err)
	}

	var s jsonschema.Schema
	if err := json.Unmarshal(data, &s); err != nil {
		t.Fatalf("loading schema: %v", err)
	}

	rs, err := s.Resolve(nil)
	if err != nil {
		t.Fatalf("resolving %s: %v", def, err)
	}

	return rs
}

// assertWire checks that v marshals to an instance of the schema definition def.
func assertWire(t *testing.T, def string, v any) map[string]any {
	t.Helper()

	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshaling %s: %v", def, err)
	}

	var instance map[string]any
	if err := json.Unmarshal(data, &instance); err != nil {
		t.Fatalf("decoding %s: %v", def, err)
	}

	if err := taskSchemaDef(t, def).Validate(instance); err != nil {
		t.Fatalf("%s does not match the extension schema: %v\n%s", def, err, data)
	}

	return instance
}

var taskTestStart = time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)

// fakeTaskKind is a kind that records the hooks the store calls. Its defaults complete the task once
// every key is answered, and expire it as a refusal where nothing ran.
type fakeTaskKind struct {
	mu sync.Mutex

	answeredViews []taskView
	expiredAt     []time.Time
	expiredViews  []taskView
	cancels       int

	// onAnswered overrides the default step.
	onAnswered func(v taskView) taskStep

	// runResult makes an expiry a completed run result, not a refusal where nothing ran.
	runResult bool

	// keepOnCancel makes a cancel a no-op, as a kind does once its run started.
	keepOnCancel bool
}

func copyView(v taskView) taskView {
	c := taskView{ID: v.ID, Forms: map[string]*mcpsdk.ElicitParams{}, Answers: map[string]*mcpsdk.ElicitResult{}}
	for k, f := range v.Forms {
		c.Forms[k] = f
	}
	for k, a := range v.Answers {
		c.Answers[k] = a
	}
	c.Outstanding = append(c.Outstanding, v.Outstanding...)

	return c
}

func (k *fakeTaskKind) Answered(v taskView) taskStep {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.answeredViews = append(k.answeredViews, copyView(v))

	if k.onAnswered != nil {
		return k.onAnswered(v)
	}

	if len(v.Outstanding) > 0 {
		return taskStep{Next: stepWait}
	}

	return taskStep{Next: stepDone, Out: fakeCompleted("answered")}
}

func (k *fakeTaskKind) Expire(at time.Time, v taskView) taskOutcome {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.expiredAt = append(k.expiredAt, at)
	k.expiredViews = append(k.expiredViews, copyView(v))

	if k.runResult {
		return fakeCompleted("ran")
	}

	return taskOutcome{Status: taskFailed, Message: "no answer; nothing ran", NothingRan: true}
}

func (k *fakeTaskKind) Cancel(taskView) (taskOutcome, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()

	k.cancels++

	if k.keepOnCancel {
		return taskOutcome{}, false
	}

	return taskOutcome{Status: taskCancelled, Message: "cancelled", NothingRan: true}, true
}

func (k *fakeTaskKind) StatusMessage(status string, v taskView) string {
	return fmt.Sprintf("%s with %d outstanding", status, len(v.Outstanding))
}

func (k *fakeTaskKind) answeredCalls() int {
	k.mu.Lock()
	defer k.mu.Unlock()

	return len(k.answeredViews)
}

func fakeCompleted(text string) taskOutcome {
	return taskOutcome{Status: taskCompleted, Result: &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text}}}}
}

func fakeForms(n int) map[string]*mcpsdk.ElicitParams {
	forms := make(map[string]*mcpsdk.ElicitParams, n)
	for i := 1; i <= n; i++ {
		forms[taskProbeKey(i)] = taskProbeForm("fake", i, n)
	}

	return forms
}

func waitingSpec(k taskKind, forms int) taskSpec {
	return taskSpec{Kind: k, Status: taskInputRequired, Forms: fakeForms(forms), PollMs: 1000}
}

func workingSpec(k taskKind) taskSpec {
	return taskSpec{Kind: k, Status: taskWorking, PollMs: 1000}
}

func newTestLayer() (*taskLayer, *fakeClock) {
	clock := &fakeClock{now: taskTestStart}

	return newTaskLayer(clock.Now), clock
}

func mustCreate(t *testing.T, l *taskLayer, spec taskSpec) *taskRecord {
	t.Helper()

	rec, err := l.store.create(spec)
	if err != nil {
		t.Fatalf("create: %v", err)
	}

	return rec
}

func mustGet(t *testing.T, l *taskLayer, id string) map[string]any {
	t.Helper()

	w, err := l.get(context.Background(), nil, &taskIDParams{TaskID: id})
	if err != nil {
		t.Fatalf("tasks/get %s: %v", id, err)
	}

	return assertWire(t, "GetTaskResult", w)
}

func updateKeys(t *testing.T, l *taskLayer, id string, keys ...string) {
	t.Helper()

	if err := sendUpdate(l, id, keys...); err != nil {
		t.Fatalf("tasks/update %s: %v", id, err)
	}
}

// sendUpdate answers the keys with accept and validates the acknowledgement. It returns an error
// instead of failing the test, so a goroutine can report it to the test's own goroutine.
func sendUpdate(l *taskLayer, id string, keys ...string) error {
	raw, err := json.Marshal(mcpsdk.ElicitResult{Action: "accept", Content: map[string]any{"note": "hi"}})
	if err != nil {
		return fmt.Errorf("marshaling answer: %w", err)
	}

	responses := map[string]json.RawMessage{}
	for _, key := range keys {
		responses[key] = raw
	}

	ack, err := l.update(context.Background(), nil, &taskUpdateParams{TaskID: id, InputResponses: responses})
	if err != nil {
		return err
	}

	if ack.ResultType != "complete" {
		return fmt.Errorf("ack resultType = %q, want complete", ack.ResultType)
	}

	return nil
}

func mustCancel(t *testing.T, l *taskLayer, id string) {
	t.Helper()

	ack, err := l.cancel(context.Background(), nil, &taskIDParams{TaskID: id})
	if err != nil {
		t.Fatalf("tasks/cancel %s: %v", id, err)
	}

	assertWire(t, "CancelTaskResult", ack)
}

func wantInvalidParams(t *testing.T, err error) {
	t.Helper()

	var wire *jsonrpc.Error
	if !errors.As(err, &wire) || wire.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("err = %v, want code %d", err, jsonrpc.CodeInvalidParams)
	}
}

// taskStatusTest drives a task into one status.
type taskStatusTest struct {
	Name   string
	Status string
	Drive  func(t *testing.T, l *taskLayer, clock *fakeClock) string
}

var taskStatusTests = []taskStatusTest{
	{Name: "input_required", Status: taskInputRequired, Drive: func(t *testing.T, l *taskLayer, _ *fakeClock) string {
		return mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 2)).id
	}},
	{Name: "working", Status: taskWorking, Drive: func(t *testing.T, l *taskLayer, _ *fakeClock) string {
		return mustCreate(t, l, workingSpec(&fakeTaskKind{})).id
	}},
	{Name: "completed", Status: taskCompleted, Drive: func(t *testing.T, l *taskLayer, _ *fakeClock) string {
		rec := mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 1))
		updateKeys(t, l, rec.id, taskProbeKey(1))

		return rec.id
	}},
	{Name: "failed", Status: taskFailed, Drive: func(t *testing.T, l *taskLayer, clock *fakeClock) string {
		spec := waitingSpec(&fakeTaskKind{}, 1)
		spec.After = time.Minute
		rec := mustCreate(t, l, spec)
		clock.Advance(time.Minute)

		return rec.id
	}},
	{Name: "cancelled", Status: taskCancelled, Drive: func(t *testing.T, l *taskLayer, _ *fakeClock) string {
		rec := mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 1))
		mustCancel(t, l, rec.id)

		return rec.id
	}},
}

// TestTaskWireMatchesTheSchemaForEveryStatus walks a task through all five statuses and validates what
// tasks/get returns, and the acknowledgements of tasks/update and tasks/cancel, against the
// extension's schema. It would catch a status that omits a field the schema requires, such as a
// completed task with no result.
func TestTaskWireMatchesTheSchemaForEveryStatus(t *testing.T) {
	for _, test := range taskStatusTests {
		t.Run(test.Name, func(t *testing.T) {
			l, clock := newTestLayer()
			id := test.Drive(t, l, clock)

			got := mustGet(t, l, id)
			if got["status"] != test.Status {
				t.Fatalf("status = %v, want %s\n%v", got["status"], test.Status, got)
			}

			if got["ttlMs"] != nil {
				t.Errorf("ttlMs = %v, want null", got["ttlMs"])
			}

			updateKeys(t, l, id, taskProbeKey(9))
			mustCancel(t, l, id)
		})
	}
}

// TestTaskCreateResultMatchesTheSchema proves the result of tools/call that carries a task validates as
// a CreateTaskResult, for a task that waits and one that works.
func TestTaskCreateResultMatchesTheSchema(t *testing.T) {
	for name, spec := range map[string]taskSpec{
		"waiting": waitingSpec(&fakeTaskKind{}, 1),
		"working": workingSpec(&fakeTaskKind{}),
	} {
		l, _ := newTestLayer()
		slot := &taskOffer{}
		ctx := context.WithValue(context.Background(), taskOfferKey{}, slot)

		w, err := l.offer(ctx, spec)
		if err != nil || w == nil {
			t.Fatalf("%s: offer = %v, %v", name, w, err)
		}

		got := assertWire(t, "CreateTaskResult", w)
		if got["resultType"] != "task" {
			t.Errorf("%s: resultType = %v, want task", name, got["resultType"])
		}
	}
}

// TestTaskUnknownID proves every task method answers an id the store never held with code -32602, which
// the extension requires and Claude Code reads as an unknown task. It would catch a method that
// answers method-not-found or an internal error.
func TestTaskUnknownID(t *testing.T) {
	l, _ := newTestLayer()

	_, err := l.get(context.Background(), nil, &taskIDParams{TaskID: "nope"})
	wantInvalidParams(t, err)

	_, err = l.update(context.Background(), nil, &taskUpdateParams{TaskID: "nope"})
	wantInvalidParams(t, err)

	_, err = l.cancel(context.Background(), nil, &taskIDParams{TaskID: "nope"})
	wantInvalidParams(t, err)
}

// TestTaskGetFallsBackToTheUnknownHook proves a get for an id the store lacks asks the hook before it
// answers -32602, so a later kind can answer from a run record.
func TestTaskGetFallsBackToTheUnknownHook(t *testing.T) {
	l, _ := newTestLayer()
	l.unknown = func(id string) (*taskWire, bool) {
		if id != "from-record" {
			return nil, false
		}

		return &taskWire{TaskID: id, Status: taskWorking, CreatedAt: taskTestStart.Format(time.RFC3339Nano), LastUpdatedAt: taskTestStart.Format(time.RFC3339Nano)}, true
	}

	w, err := l.get(context.Background(), nil, &taskIDParams{TaskID: "from-record"})
	if err != nil {
		t.Fatalf("tasks/get: %v", err)
	}

	assertWire(t, "GetTaskResult", w)

	_, err = l.get(context.Background(), nil, &taskIDParams{TaskID: "other"})
	wantInvalidParams(t, err)
}

// TestTaskKindsShareOneLayer proves two kinds of task live in one store behind one set of handlers, and
// that each id reaches its own task. go-sdk keeps one handler per method, so a second registration
// would leave one kind's tasks unknown.
func TestTaskKindsShareOneLayer(t *testing.T) {
	l, _ := newTestLayer()
	fake := mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 1))
	probe := mustCreate(t, l, taskProbeSpec{Case: taskCaseAnswer, Requests: 1, Message: "m"}.taskSpec())

	if fake.id == probe.id {
		t.Fatalf("both tasks got id %s", fake.id)
	}

	updateKeys(t, l, probe.id, taskProbeKey(1))

	if got := mustGet(t, l, fake.id); got["status"] != taskInputRequired {
		t.Errorf("fake task status = %v, want input_required: an update to the other task reached it", got["status"])
	}

	got := mustGet(t, l, probe.id)
	data, _ := json.Marshal(got)
	if got["status"] != taskCompleted || !strings.Contains(string(data), "cg task probe") {
		t.Errorf("probe task = %s, want the probe's own completed result", data)
	}

}

// TestTaskTTLNeverEndsATask proves ttlMs is null by default and that a ttlMs value, even a tiny one, never
// ends a task that is waiting or working, or one that no client fetched. The extension reads null as
// unlimited, and Claude Code does not drop a task because its ttlMs has passed.
func TestTaskTTLNeverEndsATask(t *testing.T) {
	l, clock := newTestLayer()

	tiny := int64(1)
	spec := waitingSpec(&fakeTaskKind{}, 1)
	spec.TTLMs = &tiny

	waiting := mustCreate(t, l, spec)
	working := mustCreate(t, l, workingSpec(&fakeTaskKind{}))
	done := mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 1))
	updateKeys(t, l, done.id, taskProbeKey(1))

	clock.Advance(3 * time.Hour)

	for id, want := range map[string]string{waiting.id: taskInputRequired, working.id: taskWorking, done.id: taskCompleted} {
		got := mustGet(t, l, id)
		if got["status"] != want {
			t.Errorf("task %s status = %v, want %s after 3 hours", id, got["status"], want)
		}
	}

	if got := mustGet(t, l, working.id); got["ttlMs"] != nil {
		t.Errorf("default ttlMs = %v, want null", got["ttlMs"])
	}
	if got := mustGet(t, l, waiting.id); got["ttlMs"] != float64(1) {
		t.Errorf("explicit ttlMs = %v, want 1", got["ttlMs"])
	}
}

// TestTaskAnswersOneKeyPerUpdate proves a client that answers one key per tasks/update gets a task that
// waits on the rest, lists only them, and finishes on the last. It would catch a store that runs the
// gate on the first update, which refuses a call with several forms.
func TestTaskAnswersOneKeyPerUpdate(t *testing.T) {
	l, _ := newTestLayer()
	kind := &fakeTaskKind{}
	rec := mustCreate(t, l, waitingSpec(kind, 3))

	for i, key := range []string{taskProbeKey(2), taskProbeKey(1)} {
		updateKeys(t, l, rec.id, key)

		got := mustGet(t, l, rec.id)
		if got["status"] != taskInputRequired {
			t.Fatalf("after %d answers status = %v, want input_required", i+1, got["status"])
		}
		if n := len(got["inputRequests"].(map[string]any)); n != 3-(i+1) {
			t.Fatalf("after %d answers %d requests outstanding, want %d", i+1, n, 3-(i+1))
		}
	}

	updateKeys(t, l, rec.id, taskProbeKey(3))

	if got := mustGet(t, l, rec.id); got["status"] != taskCompleted {
		t.Fatalf("status = %v, want completed", got["status"])
	}

	if kind.answeredCalls() != 3 {
		t.Fatalf("Answered ran %d times, want once per update", kind.answeredCalls())
	}

	last := kind.answeredViews[2]
	if len(last.Answers) != 3 || len(last.Outstanding) != 0 {
		t.Errorf("last view = %+v, want all three answers", last)
	}
}

// ignoredUpdateTest is an update that must change nothing.
type ignoredUpdateTest struct {
	Name   string
	Setup  func(t *testing.T, l *taskLayer, rec *taskRecord)
	Keys   []string
	Status string
}

var ignoredUpdateTests = []ignoredUpdateTest{
	{Name: "an unknown key", Keys: []string{"approval-99"}, Status: taskInputRequired},
	{Name: "a repeated answer", Keys: []string{taskProbeKey(1)}, Status: taskInputRequired,
		Setup: func(t *testing.T, l *taskLayer, rec *taskRecord) { updateKeys(t, l, rec.id, taskProbeKey(1)) }},
	{Name: "an answer after the task ended", Keys: []string{taskProbeKey(2)}, Status: taskCancelled,
		Setup: func(t *testing.T, l *taskLayer, rec *taskRecord) { mustCancel(t, l, rec.id) }},
}

// TestTaskIgnoresUpdatesThatChangeNothing proves a late answer, an unknown key, and a repeated answer
// leave the task's status, answers, and lastUpdatedAt as they were, and never run the kind. It would
// catch an update that lets a repeated answer rewrite a decision, or a late one revive a task.
func TestTaskIgnoresUpdatesThatChangeNothing(t *testing.T) {
	for _, test := range ignoredUpdateTests {
		t.Run(test.Name, func(t *testing.T) {
			l, clock := newTestLayer()
			kind := &fakeTaskKind{}
			rec := mustCreate(t, l, waitingSpec(kind, 2))

			if test.Setup != nil {
				test.Setup(t, l, rec)
			}

			before := mustGet(t, l, rec.id)
			calls := kind.answeredCalls()

			clock.Advance(time.Second)
			updateKeys(t, l, rec.id, test.Keys...)

			after := mustGet(t, l, rec.id)
			if after["status"] != test.Status || after["lastUpdatedAt"] != before["lastUpdatedAt"] {
				t.Errorf("task = %v, want it unchanged from %v", after, before)
			}

			if got := kind.answeredCalls(); got != calls {
				t.Errorf("Answered ran %d times, want %d", got, calls)
			}
		})
	}
}

// TestTaskOnlyTheFirstFinalUpdateMoves proves that when updates race to end the wait, the kind ends the
// task once, and that a later update and a late finishWorking change neither its status nor its result. Whatever
// the interleaving, exactly one update sees no outstanding key.
func TestTaskOnlyTheFirstFinalUpdateMoves(t *testing.T) {
	const forms = 8

	l, _ := newTestLayer()
	kind := &fakeTaskKind{}
	rec := mustCreate(t, l, waitingSpec(kind, forms))

	errs := make(chan error, forms)

	var wg sync.WaitGroup
	for i := 1; i <= forms; i++ {
		wg.Add(1)

		go func() {
			defer wg.Done()
			errs <- sendUpdate(l, rec.id, taskProbeKey(i))
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Fatalf("tasks/update: %v", err)
		}
	}

	dones := 0
	for _, v := range kind.answeredViews {
		if len(v.Outstanding) == 0 {
			dones++
		}
	}
	if dones != 1 {
		t.Fatalf("%d updates saw no outstanding key, want exactly 1", dones)
	}

	before := mustGet(t, l, rec.id)

	updateKeys(t, l, rec.id, taskProbeKey(1))

	if rec.finishWorking(fakeCompleted("late")) {
		t.Error("late finishWorking ended a task that had ended")
	}

	after := mustGet(t, l, rec.id)

	b, _ := json.Marshal(before)
	a, _ := json.Marshal(after)
	if string(a) != string(b) || after["status"] != taskCompleted {
		t.Errorf("task changed after it ended:\nbefore %s\nafter  %s", b, a)
	}
}

// TestTaskDeadlinesFollowTheServerClock proves a fixed deadline honors an answer that arrives a
// nanosecond before it, and ignores one at the deadline even when no poll came between. It would catch a
// deadline judged on the poll's timing, or an off-by-one at the boundary.
func TestTaskDeadlinesFollowTheServerClock(t *testing.T) {
	for _, test := range []struct {
		Name       string
		At         time.Duration
		WantStatus string
		WantExpire bool
	}{
		{Name: "one nanosecond before", At: time.Minute - time.Nanosecond, WantStatus: taskCompleted},
		{Name: "at the deadline", At: time.Minute, WantStatus: taskFailed, WantExpire: true},
		{Name: "well after", At: time.Hour, WantStatus: taskFailed, WantExpire: true},
	} {
		t.Run(test.Name, func(t *testing.T) {
			l, clock := newTestLayer()
			kind := &fakeTaskKind{}
			spec := waitingSpec(kind, 1)
			spec.After = time.Minute
			rec := mustCreate(t, l, spec)

			clock.Advance(test.At)
			updateKeys(t, l, rec.id, taskProbeKey(1))

			got := mustGet(t, l, rec.id)
			if got["status"] != test.WantStatus {
				t.Fatalf("status = %v, want %s", got["status"], test.WantStatus)
			}

			if test.WantExpire {
				deadline := taskTestStart.Add(time.Minute)
				if len(kind.expiredAt) != 1 || !kind.expiredAt[0].Equal(deadline) {
					t.Errorf("Expire ran at %v, want once at %v", kind.expiredAt, deadline)
				}
				if len(kind.expiredViews[0].Answers) != 0 || kind.answeredCalls() != 0 {
					t.Errorf("the late answer reached the kind: %+v", kind.expiredViews[0])
				}
				if got["lastUpdatedAt"] != deadline.Format(time.RFC3339Nano) {
					t.Errorf("lastUpdatedAt = %v, want the deadline", got["lastUpdatedAt"])
				}
			}
		})
	}
}

// TestTaskUpdatesExtendLiveDeadlines proves an update for any task, even an unknown id, moves every
// live extending deadline to its window past the update, and never revives one that had passed. It
// would catch an extension that resurrects an expired approval, or one that ignores the user's answer
// to another task.
func TestTaskUpdatesExtendLiveDeadlines(t *testing.T) {
	l, clock := newTestLayer()

	extending := func() taskSpec {
		spec := waitingSpec(&fakeTaskKind{}, 1)
		spec.After = 5 * time.Minute
		spec.Extending = true

		return spec
	}

	overdue := mustCreate(t, l, extending())
	other := mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 3))

	clock.Advance(4 * time.Minute)
	live := mustCreate(t, l, extending())

	clock.Advance(time.Minute)
	updateKeys(t, l, other.id, taskProbeKey(1))

	if got := mustGet(t, l, overdue.id); got["status"] != taskFailed {
		t.Fatalf("overdue task status = %v, want it expired, not revived by an update at its deadline", got["status"])
	}
	if got := mustGet(t, l, live.id); got["status"] != taskInputRequired {
		t.Fatalf("live task status = %v, want it still waiting", got["status"])
	}

	clock.Advance(4 * time.Minute)
	_, err := l.update(context.Background(), nil, &taskUpdateParams{TaskID: "unknown"})
	wantInvalidParams(t, err)

	clock.Advance(5*time.Minute - time.Nanosecond)
	if got := mustGet(t, l, live.id); got["status"] != taskInputRequired {
		t.Fatalf("live task status = %v, want an update for an unknown id to extend it", got["status"])
	}

	clock.Advance(time.Nanosecond)
	updateKeys(t, l, other.id, taskProbeKey(2))

	if got := mustGet(t, l, live.id); got["status"] != taskFailed {
		t.Errorf("live task status = %v, want it expired at its extended deadline", got["status"])
	}
}

// TestTaskCancel proves a client's cancel ends a waiting task, that a kind may decline it, and that a
// cancel of a task that ended leaves it alone.
func TestTaskCancel(t *testing.T) {
	l, _ := newTestLayer()

	waiting := mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 1))
	mustCancel(t, l, waiting.id)

	if got := mustGet(t, l, waiting.id); got["status"] != taskCancelled {
		t.Errorf("status = %v, want cancelled", got["status"])
	}

	declined := &fakeTaskKind{keepOnCancel: true}
	running := mustCreate(t, l, workingSpec(declined))
	mustCancel(t, l, running.id)

	if got := mustGet(t, l, running.id); got["status"] != taskWorking || declined.cancels != 1 {
		t.Errorf("status = %v after %d cancel hooks, want working after one", got["status"], declined.cancels)
	}

	ended := &fakeTaskKind{}
	done := mustCreate(t, l, waitingSpec(ended, 1))
	updateKeys(t, l, done.id, taskProbeKey(1))
	mustCancel(t, l, done.id)

	if got := mustGet(t, l, done.id); got["status"] != taskCompleted || ended.cancels != 0 {
		t.Errorf("status = %v with %d cancel hooks, want completed and none", got["status"], ended.cancels)
	}
}

// TestTaskSteps proves a kind can issue a fresh key, move the task to working until its run finishes,
// and that issuing a key twice fails the task rather than overwriting a form.
func TestTaskSteps(t *testing.T) {
	l, _ := newTestLayer()

	asking := &fakeTaskKind{}
	asked := false
	asking.onAnswered = func(v taskView) taskStep {
		if !asked {
			asked = true

			return taskStep{Next: stepAsk, Ask: map[string]*mcpsdk.ElicitParams{taskProbeKey(2): taskProbeForm("again", 1, 1)}}
		}

		return taskStep{Next: stepWork}
	}

	rec := mustCreate(t, l, waitingSpec(asking, 1))
	updateKeys(t, l, rec.id, taskProbeKey(1))

	got := mustGet(t, l, rec.id)
	if reqs := got["inputRequests"].(map[string]any); got["status"] != taskInputRequired || len(reqs) != 1 || reqs[taskProbeKey(2)] == nil {
		t.Fatalf("after the first round: %v, want only the fresh key outstanding", got)
	}

	updateKeys(t, l, rec.id, taskProbeKey(2))

	if got := mustGet(t, l, rec.id); got["status"] != taskWorking {
		t.Fatalf("status = %v, want working", got["status"])
	}

	if !rec.finishWorking(fakeCompleted("done")) {
		t.Fatal("finishWorking did not end a working task")
	}
	if rec.finishWorking(fakeCompleted("again")) {
		t.Error("a second finishWorking ended the task again")
	}
	if got := mustGet(t, l, rec.id); got["status"] != taskCompleted {
		t.Errorf("status = %v, want completed", got["status"])
	}

	twice := &fakeTaskKind{onAnswered: func(taskView) taskStep {
		return taskStep{Next: stepAsk, Ask: map[string]*mcpsdk.ElicitParams{taskProbeKey(1): taskProbeForm("dup", 1, 1)}}
	}}
	dup := mustCreate(t, l, waitingSpec(twice, 1))
	updateKeys(t, l, dup.id, taskProbeKey(1))

	if got := mustGet(t, l, dup.id); got["status"] != taskFailed {
		t.Errorf("status = %v, want failed for a key issued twice", got["status"])
	}
}

// TestTaskWorkingClearsTheDeadline proves a task that moves to working is not expired by the deadline it
// had while it waited. A run that started must not be refused as unanswered.
func TestTaskWorkingClearsTheDeadline(t *testing.T) {
	l, clock := newTestLayer()
	kind := &fakeTaskKind{onAnswered: func(taskView) taskStep { return taskStep{Next: stepWork} }}

	spec := waitingSpec(kind, 1)
	spec.After = time.Minute
	rec := mustCreate(t, l, spec)

	updateKeys(t, l, rec.id, taskProbeKey(1))
	clock.Advance(time.Hour)

	if got := mustGet(t, l, rec.id); got["status"] != taskWorking || len(kind.expiredAt) != 0 {
		t.Errorf("status = %v with %d expiries, want working with none", got["status"], len(kind.expiredAt))
	}
}

// TestTaskOfferSeam proves a tool handler can hand a task back through the context the middleware
// puts in the call, that the middleware answers with it, and that a call with no extension or a full
// store gets the handler's own answer.
func TestTaskOfferSeam(t *testing.T) {
	handler := func(l *taskLayer, got *error) mcpsdk.MethodHandler {
		return func(ctx context.Context, _ string, _ mcpsdk.Request) (mcpsdk.Result, error) {
			w, err := l.offer(ctx, waitingSpec(&fakeTaskKind{}, 1))
			*got = err
			if w != nil {
				return &mcpsdk.CallToolResult{}, errors.New("the handler's own answer must be discarded")
			}

			return &mcpsdk.CallToolResult{}, nil
		}
	}

	l, _ := newTestLayer()

	var offerErr error

	res, err := l.middleware(handler(l, &offerErr))(context.Background(), "tools/call", probeCall(t, taskProbeInput{}, true))
	if w, ok := res.(*taskWire); err != nil || !ok || w.ResultType != "task" {
		t.Fatalf("with the extension: %v, %v, want the task", res, err)
	}

	res, err = l.middleware(handler(l, &offerErr))(context.Background(), "tools/call", probeCall(t, taskProbeInput{}, false))
	if _, ok := res.(*taskWire); err != nil || ok || offerErr != nil {
		t.Fatalf("without the extension: %v, %v, offer error %v, want the handler's own answer", res, err, offerErr)
	}

	for range maxTasks - 1 {
		mustCreate(t, l, workingSpec(&fakeTaskKind{}))
	}

	res, err = l.middleware(handler(l, &offerErr))(context.Background(), "tools/call", probeCall(t, taskProbeInput{}, true))
	if _, ok := res.(*taskWire); err != nil || ok || !errors.Is(offerErr, errTaskStoreFull) {
		t.Fatalf("with a full store: %v, %v, offer error %v, want the handler's own answer", res, err, offerErr)
	}
}

// TestTaskProbeOverARealConnection owns the probe's own lifecycle over a real connection: the server
// advertises the extension, each task method answers an unknown id with invalid params, the probe's
// call reaches go-sdk's tool handler with the layer's context and answers with a task, the id reaches
// its own task over the wire, and the probe ends that task on a client's cancel.
//
// It would catch an SDK that hands the handler a fresh context, which leaves every approval call
// synchronous. It does not own how an approval call becomes a task, which the parity test proves. It
// cannot prove how Claude Code reads the task.
func TestTaskProbeOverARealConnection(t *testing.T) {
	ctx := context.Background()
	server := mustServer(t)(newServer("test", time.Now(), "SESS", &gate{blindlyAllow: true}, nil))

	serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client", Version: "0"}, nil)
	for _, m := range []string{"tasks/get", "tasks/cancel"} {
		if err := mcpsdk.AddSendingCustomMethod[*taskIDParams, *taskWire](client, m); err != nil {
			t.Fatalf("registering %s: %v", m, err)
		}
	}
	if err := mcpsdk.AddSendingCustomMethod[*taskUpdateParams, *taskAck](client, "tasks/update"); err != nil {
		t.Fatalf("registering tasks/update: %v", err)
	}

	cs, err := client.Connect(ctx, clientTransport, &mcpsdk.ClientSessionOptions{ProtocolVersion: protocolMultiRoundTrip})
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	if _, ok := cs.InitializeResult().Capabilities.Extensions[tasksExtension]; !ok {
		t.Errorf("server capabilities = %+v, want the tasks extension", cs.InitializeResult().Capabilities)
	}

	for _, method := range []string{"tasks/get", "tasks/cancel"} {
		_, err := mcpsdk.CallCustomMethod[*taskIDParams, *taskWire](ctx, cs, method, &taskIDParams{TaskID: "nope"})
		wantInvalidParams(t, err)
	}

	_, err = mcpsdk.CallCustomMethod[*taskUpdateParams, *taskAck](ctx, cs, "tasks/update", &taskUpdateParams{TaskID: "nope"})
	wantInvalidParams(t, err)

	caps := map[string]any{"extensions": map[string]any{tasksExtension: map[string]any{}}}
	_, err = cs.CallTool(ctx, &mcpsdk.CallToolParams{
		Meta:      mcpsdk.Meta{mcpsdk.MetaKeyClientCapabilities: caps},
		Name:      taskProbeTool,
		Arguments: map[string]any{"case": taskCaseWorking},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	logged, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: taskProbeTool, Arguments: map[string]any{"case": taskCaseLog}})
	if err != nil {
		t.Fatalf("CallTool log: %v", err)
	}

	data, _ := json.Marshal(logged.StructuredContent)

	var out taskProbeOutput
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decoding log: %v", err)
	}

	var id string
	for _, e := range out.Events {
		if e.Method == "tools/call" && e.TaskID != "" {
			id = e.TaskID
		}
	}
	if id == "" {
		t.Fatalf("log = %s, want a created task: the context did not reach the tool handler", data)
	}

	w, err := mcpsdk.CallCustomMethod[*taskIDParams, *taskWire](ctx, cs, "tasks/get", &taskIDParams{TaskID: id})
	if err != nil {
		t.Fatalf("tasks/get %s: %v", id, err)
	}
	if w.Status != taskWorking {
		t.Errorf("task = %+v, want working", w)
	}

	if _, err := mcpsdk.CallCustomMethod[*taskIDParams, *taskWire](ctx, cs, "tasks/cancel", &taskIDParams{TaskID: id}); err != nil {
		t.Fatalf("tasks/cancel: %v", err)
	}

	w, err = mcpsdk.CallCustomMethod[*taskIDParams, *taskWire](ctx, cs, "tasks/get", &taskIDParams{TaskID: id})
	if err != nil || w.Status != taskCancelled {
		t.Errorf("after cancel: %+v, %v; want cancelled", w, err)
	}
}

// TestTaskProbeFullStoreAnswersSynchronously proves a probe call against a store whose every slot is
// waiting or working gets the synchronous answer, with the reason, and creates no task.
func TestTaskProbeFullStoreAnswersSynchronously(t *testing.T) {
	l, _ := newTestLayer()
	p := newTaskProbe(l)

	for range maxTasks {
		mustCreate(t, l, workingSpec(&fakeTaskKind{}))
	}

	call := probeCall(t, taskProbeInput{Case: taskCaseAnswer}, true)
	ctx := context.WithValue(context.Background(), taskOfferKey{}, &taskOffer{})

	_, out := p.handle(ctx, call, taskProbeInput{Case: taskCaseAnswer})
	if out.TaskCreated || !strings.Contains(out.Note, "full") {
		t.Errorf("output = %+v, want no task and the reason", out)
	}

	if n := len(l.store.tasks); n != maxTasks {
		t.Errorf("store holds %d tasks, want %d: nothing may be dropped for a full store", n, maxTasks)
	}
}

// TestTaskIgnoresAnAnswerWithNoAction proves a JSON null, or an object with no action, is not an
// answer. Decoding either into a zero result would record an answer with an empty action, which the
// gate would then read as a decision. The key must stay outstanding, and the kind must not run.
func TestTaskIgnoresAnAnswerWithNoAction(t *testing.T) {
	for name, raw := range map[string]string{"null": "null", "empty object": "{}", "empty action": `{"action":""}`} {
		t.Run(name, func(t *testing.T) {
			l, _ := newTestLayer()
			kind := &fakeTaskKind{}
			rec := mustCreate(t, l, waitingSpec(kind, 1))

			_, err := l.update(context.Background(), nil, &taskUpdateParams{TaskID: rec.id, InputResponses: map[string]json.RawMessage{taskProbeKey(1): json.RawMessage(raw)}})
			if err != nil {
				t.Fatalf("tasks/update: %v", err)
			}

			got := mustGet(t, l, rec.id)
			if got["status"] != taskInputRequired || len(got["inputRequests"].(map[string]any)) != 1 {
				t.Errorf("task = %v, want the key still outstanding", got)
			}

			if kind.answeredCalls() != 0 {
				t.Errorf("Answered ran %d times, want none", kind.answeredCalls())
			}
		})
	}
}

// TestTaskFinishWorkingRefusesATaskThatIsNotWorking proves finishWorking ends only a working task. Called on a
// waiting task it would skip the form the person has not answered.
func TestTaskFinishWorkingRefusesATaskThatIsNotWorking(t *testing.T) {
	l, _ := newTestLayer()

	waiting := mustCreate(t, l, waitingSpec(&fakeTaskKind{}, 1))
	if waiting.finishWorking(fakeCompleted("skipped the form")) {
		t.Error("finishWorking ended a task that was waiting on a form")
	}

	if got := mustGet(t, l, waiting.id); got["status"] != taskInputRequired {
		t.Errorf("status = %v, want input_required", got["status"])
	}
}

// TestTaskKindFinishesItsOwnTask proves a kind that moves its task to working from Answered gets the
// finish function with the step, and ends the task through it later. The function runs outside the task's lock,
// so using it from the hook's own goroutine cannot deadlock. It would catch a kind that has no way
// to deliver a run's result.
func TestTaskKindFinishesItsOwnTask(t *testing.T) {
	l, _ := newTestLayer()

	handles := make(chan func(taskOutcome) bool, 1)
	kind := &fakeTaskKind{onAnswered: func(taskView) taskStep {
		return taskStep{Next: stepWork, Work: func(finish func(taskOutcome) bool) { handles <- finish }}
	}}

	rec := mustCreate(t, l, waitingSpec(kind, 1))
	updateKeys(t, l, rec.id, taskProbeKey(1))

	finish := <-handles

	if got := mustGet(t, l, rec.id); got["status"] != taskWorking {
		t.Fatalf("status = %v, want working", got["status"])
	}

	if !finish(fakeCompleted("the run's result")) {
		t.Fatal("finishWorking did not end the working task")
	}

	got := mustGet(t, l, rec.id)
	data, _ := json.Marshal(got)
	if got["status"] != taskCompleted || !strings.Contains(string(data), "the run's result") {
		t.Errorf("task = %s, want completed with the run's result", data)
	}

	if finish(fakeCompleted("again")) {
		t.Error("a second finishWorking ended the task again")
	}
}
