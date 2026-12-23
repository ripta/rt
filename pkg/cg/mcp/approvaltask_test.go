package mcp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

// taskTestZone is the zone every approval task test formats times in, so no test reads the machine's.
var taskTestZone = time.FixedZone("PST", -8*3600)

// taskEnv is a gate, a task layer on a fake clock, and a start function that counts and can block. The
// start function stands in for the supervisor, so no test spawns a process.
type taskEnv struct {
	t      *testing.T
	root   string
	g      *gate
	layer  *taskLayer
	clock  *fakeClock
	ta     *taskApprovals
	starts atomic.Int32

	// block, when set, holds the start function until it is closed. entered gets one value per start.
	block   chan struct{}
	entered chan approvalCall

	// real, when set, replaces the counting start function.
	real approvalStart

	mu       sync.Mutex
	outcome  gateOutcome
	finished map[string]chan struct{}
}

func newTaskEnv(t *testing.T, project string) *taskEnv {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())

	root := t.TempDir()
	layer, clock := newTestLayer()

	e := &taskEnv{
		t:        t,
		root:     root,
		g:        newTestGateAt(t, root, project, false),
		layer:    layer,
		clock:    clock,
		ta:       newTaskApprovals(layer, taskTestZone),
		entered:  make(chan approvalCall, 8),
		finished: map[string]chan struct{}{},
	}

	layer.setObserver(func(o taskObservation) {
		if o.Method == "finish" {
			close(e.finishedCh(o.TaskID))
		}
	})

	return e
}

// finishedCh is closed when the layer reports that the task's run ended it.
func (e *taskEnv) finishedCh(id string) chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.finished[id] == nil {
		e.finished[id] = make(chan struct{})
	}

	return e.finished[id]
}

func (e *taskEnv) start(call approvalCall, out gateOutcome, stamp taskStamp) approvalStarted {
	e.mu.Lock()
	e.outcome = out
	e.mu.Unlock()

	if e.real != nil {
		e.starts.Add(1)

		return e.real(call, out, stamp)
	}

	e.starts.Add(1)
	e.entered <- call

	if e.block != nil {
		<-e.block
	}

	if stamp.Started != nil {
		stamp.Started("RUN001")
	}

	return approvalStarted{Result: toolResultOf(runOutput{ID: "RUN001", Started: true}, nil)}
}

// offer runs a first call through the gate with the layer's offer slot in its context, and returns
// the id of the task it created.
func (e *taskEnv) offer(call approvalCall) string {
	e.t.Helper()

	id, err := e.tryOffer(call)
	if err != nil || id == "" {
		e.t.Fatalf("offer = %q, %v; want a task", id, err)
	}

	return id
}

func (e *taskEnv) tryOffer(call approvalCall) (string, error) {
	slot := &taskOffer{}
	ctx := context.WithValue(context.Background(), taskOfferKey{}, slot)

	outcome, err := e.g.checkOffering(call, e.ta.roundOffer(ctx, e.g, call, e.start))
	if err != nil {
		return "", err
	}

	if !outcome.Offered {
		return "", nil
	}

	return slot.wire.TaskID, nil
}

func (e *taskEnv) get(id string) *taskWire {
	e.t.Helper()

	w, err := e.layer.get(context.Background(), nil, &taskIDParams{TaskID: id})
	if err != nil {
		e.t.Fatalf("tasks/get %s: %v", id, err)
	}

	return w
}

// answer sends one answer per key.
func (e *taskEnv) answer(id string, answers map[string]*mcpsdk.ElicitResult) error {
	e.t.Helper()

	responses := make(map[string]json.RawMessage, len(answers))
	for key, res := range answers {
		raw, err := json.Marshal(res)
		if err != nil {
			e.t.Fatalf("marshaling answer: %v", err)
		}

		responses[key] = raw
	}

	_, err := e.layer.update(context.Background(), nil, &taskUpdateParams{TaskID: id, InputResponses: responses})

	return err
}

func (e *taskEnv) mustAnswer(id, key string, res *mcpsdk.ElicitResult) {
	e.t.Helper()

	if err := e.answer(id, map[string]*mcpsdk.ElicitResult{key: res}); err != nil {
		e.t.Fatalf("tasks/update %s: %v", id, err)
	}
}

// settled blocks until the run ends the task, which the layer reports as a finish event. A task that
// never ends fails the test after a deadline, without a busy loop.
func (e *taskEnv) settled(id string) *taskWire {
	e.t.Helper()

	select {
	case <-e.finishedCh(id):
	case <-time.After(10 * time.Second):
		e.t.Fatalf("task %s still working after 10s", id)
	}

	return e.get(id)
}

// advance moves the fake clock.
func (e *taskEnv) advance(d time.Duration) { e.clock.Advance(d) }

func resultTextOf(w *taskWire) string {
	if w.Result == nil {
		return ""
	}

	return resultText(w.Result)
}

// TestApprovalTaskOffersTheFirstRound covers the offer. A call that needs approval becomes one
// input_required task whose forms lead with the expiry notice, and the gate stores no pending entry.
// It would catch a gate that stored the round as well, which leaves a retry that a task already
// answered.
func TestApprovalTaskOffersTheFirstRound(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")

	id := e.offer(testCall(echoHi))
	w := e.get(id)

	if w.Status != taskInputRequired {
		t.Fatalf("status = %q, want input_required", w.Status)
	}

	form := w.InputRequests["approval-1"].Params
	if form == nil {
		t.Fatalf("inputRequests = %v, want approval-1", w.InputRequests)
	}

	lines := strings.Split(form.Message, "\n")
	if len(lines) != 3 {
		t.Fatalf("message has %d lines, want the question, the command, and the notice:\n%s", len(lines), form.Message)
	}

	if !strings.HasPrefix(lines[0], "Allow this command in ") {
		t.Errorf("header line = %q, want the question first", lines[0])
	}

	if want := "Claude kept working. Expires 5m after last answer, not before 04:05 PST."; lines[2] != want {
		t.Errorf("third line = %q, want %q", lines[2], want)
	}

	if form.Mode != "form" {
		t.Errorf("mode = %q, want form", form.Mode)
	}

	if e.starts.Load() != 0 {
		t.Errorf("the command started before an answer")
	}
}

// TestApprovalTaskNoticeFitsTheHeader pins the notice at 73 visible characters for any zone name Go
// prints. Claude Code cuts a form's header line at 80 columns after 73 characters. A longer notice
// would hide the clock time the user needs.
func TestApprovalTaskNoticeFitsTheHeader(t *testing.T) {
	zones := []*time.Location{
		time.UTC,
		time.FixedZone("PST", -8*3600),
		time.FixedZone("ACDT", 10*3600+1800),
		time.FixedZone("+0545", 5*3600+45*60),
		time.FixedZone("-0330", -(3*3600 + 30*60)),
	}

	for _, zone := range zones {
		got := taskNotice(taskTestStart.In(zone))
		if n := len([]rune(got)); n > taskNoticeLimit {
			t.Errorf("notice %q is %d characters, want at most %d", got, n, taskNoticeLimit)
		}
	}
}

// TestApprovalTaskAcceptStartsTheRun covers an accept. The command starts once, with the task's id,
// and the task ends with the start function's result. It would catch a task that never moves to
// working, or one that starts the command twice for two updates.
func TestApprovalTaskAcceptStartsTheRun(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi))

	e.block = make(chan struct{})
	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberNo}))

	<-e.entered

	if w := e.get(id); w.Status != taskWorking || !strings.Contains(w.StatusMessage, "starting") && !strings.Contains(w.StatusMessage, "running") {
		t.Errorf("task = %q %q, want working and naming the run", w.Status, w.StatusMessage)
	}

	close(e.block)

	w := e.settled(id)
	if w.Status != taskCompleted || !strings.Contains(resultTextOf(w), "RUN001") {
		t.Fatalf("task = %q %q, want completed with the run", w.Status, resultTextOf(w))
	}

	if n := e.starts.Load(); n != 1 {
		t.Errorf("starts = %d, want 1", n)
	}
}

// TestApprovalTaskDeclineAndDismiss covers a decline and a dismissal. Both end the task with the
// refusal the synchronous call returns, with its trailer, and nothing starts. A dismissal reads as its
// own sentence, as the synchronous flow words it.
func TestApprovalTaskDeclineAndDismiss(t *testing.T) {
	tests := []struct {
		Name   string
		Answer *mcpsdk.ElicitResult
		Want   string
		Reason string
	}{
		{Name: "decline", Answer: decline(), Want: "declined at the approval prompt", Reason: `"reason":"declined"`},
		{Name: "dismiss", Answer: cancel(), Want: "dismissed without an answer", Reason: `"reason":"declined"`},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			e := newTaskEnv(t, "version: 1\n")
			id := e.offer(testCall(echoHi))

			e.mustAnswer(id, "approval-1", test.Answer)

			w := e.get(id)
			text := resultTextOf(w)

			if w.Status != taskCompleted || w.Result == nil || !w.Result.IsError {
				t.Fatalf("task = %q, result %+v; want a completed refusal", w.Status, w.Result)
			}

			for _, want := range []string{test.Want, test.Reason} {
				if !strings.Contains(text, want) {
					t.Errorf("result lacks %q:\n%s", want, text)
				}
			}

			if e.starts.Load() != 0 {
				t.Errorf("the command started after a %s", test.Name)
			}
		})
	}
}

// TestApprovalTaskDeclineEndsBeforeTheOthersAnswer covers a decline while other forms are
// outstanding. The task ends at once, names the commands nobody answered, and keeps the accepted
// remember. It would catch a task that waits out the deadline after a decline, leaving the agent
// blocked with no way to proceed.
func TestApprovalTaskDeclineEndsBeforeTheOthersAnswer(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi, []string{"printf", "x"}, []string{"printf", "y"}))

	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}))

	if w := e.get(id); w.Status != taskInputRequired {
		t.Fatalf("status after one accept = %q, want input_required", w.Status)
	}

	e.mustAnswer(id, "approval-2", decline())

	w := e.get(id)
	text := resultTextOf(w)

	if w.Status != taskCompleted || !strings.Contains(text, "declined") {
		t.Fatalf("task = %q:\n%s", w.Status, text)
	}

	if !strings.Contains(text, "not answered") || !strings.Contains(text, "printf y") {
		t.Errorf("result does not name the unanswered command:\n%s", text)
	}

	file, _ := readProjectIfPresent(e.root)
	if !strings.Contains(file, "prefix: [echo]") {
		t.Errorf("the accepted remember was not kept:\n%s", file)
	}
}

// TestApprovalTaskStaleWhenTheExecutableMoves covers a program that resolves elsewhere by the time
// of the answer. The file is swapped on disk, and the stored call is left alone. The gate must refuse
// as stale. It would catch a task that kept the resolutions from the first call.
func TestApprovalTaskStaleWhenTheExecutableMoves(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")

	links := newLinkedPrograms(t)
	argv := []string{links.program("echo@one"), "hi"}

	call := testCall(argv)
	id := e.offer(call)

	if err := os.Remove(argv[0]); err != nil {
		t.Fatalf("removing the link: %v", err)
	}

	other, err := exec.LookPath("printf")
	if err != nil {
		t.Fatalf("looking up printf: %v", err)
	}

	if err := os.Symlink(other, argv[0]); err != nil {
		t.Fatalf("relinking: %v", err)
	}

	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberNo}))

	w := e.get(id)
	text := resultTextOf(w)

	if w.Status != taskCompleted || !strings.Contains(text, `"reason":"stale"`) {
		t.Fatalf("task = %q, want a stale refusal:\n%s", w.Status, text)
	}

	if e.starts.Load() != 0 {
		t.Errorf("the command started after its executable moved")
	}
}

// TestApprovalTaskExpiryWritesTheAcceptedRemembers covers the deadline. One of two forms was
// answered with a project remember, and the other never was. At the deadline the task ends as
// unanswered, which is its own code, names the commands, and the answered rule is on disk. It would
// catch an expiry that discards what the user already accepted.
func TestApprovalTaskExpiryWritesTheAcceptedRemembers(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi, []string{"printf", "x"}))

	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}))
	e.advance(approvalTaskWindow + time.Second)

	w := e.get(id)
	text := resultTextOf(w)

	if w.Status != taskCompleted || w.Result == nil || !w.Result.IsError {
		t.Fatalf("task = %q:\n%s", w.Status, text)
	}

	for _, want := range []string{
		`"reason":"unanswered"`,
		"not every approval prompt was answered by 04:05 PST",
		"Answered:\n  echo hi",
		"Not answered:\n  printf x",
		"Ask the user before calling the tool again.",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("result lacks %q:\n%s", want, text)
		}
	}

	file, _ := readProjectIfPresent(e.root)
	if !strings.Contains(file, "prefix: [echo]") {
		t.Errorf("the accepted remember was lost at expiry:\n%s", file)
	}

	if e.starts.Load() != 0 {
		t.Errorf("a command started at expiry")
	}
}

// TestApprovalTaskDeadlineFollowsAnyAnswer covers the extending window. Each answer, to any task,
// moves the deadline to five minutes past it. A task that expired at its creation time plus five
// minutes would end a form the user is still working through.
func TestApprovalTaskDeadlineFollowsAnyAnswer(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi, []string{"printf", "x"}))

	e.advance(4 * time.Minute)
	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberNo}))

	e.advance(4 * time.Minute)

	if w := e.get(id); w.Status != taskInputRequired {
		t.Fatalf("status at +8m = %q, want input_required: the answer at +4m extends the deadline", w.Status)
	}

	e.advance(time.Minute + time.Second)

	if w := e.get(id); w.Status != taskCompleted || !strings.Contains(resultTextOf(w), `"reason":"unanswered"`) {
		t.Fatalf("status at +9m = %q, want an unanswered refusal", w.Status)
	}
}

// TestApprovalTaskLateAnswerIsIgnored covers an answer that arrives after the deadline. The task has
// already ended as unanswered. The answer neither revives it nor starts the command.
func TestApprovalTaskLateAnswerIsIgnored(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi))

	e.advance(approvalTaskWindow + time.Second)

	_ = e.answer(id, map[string]*mcpsdk.ElicitResult{"approval-1": accept(map[string]any{"remember": rememberNo})})

	w := e.get(id)
	if w.Status != taskCompleted || !strings.Contains(resultTextOf(w), `"reason":"unanswered"`) {
		t.Fatalf("task = %q:\n%s", w.Status, resultTextOf(w))
	}

	if e.starts.Load() != 0 {
		t.Errorf("a late answer started the command")
	}
}

// TestApprovalTaskStaleAtExpirySkipsTheRemembers covers an expiry whose round no longer matches the
// rules. The rules file changed after the form was shown. The task still ends unanswered, never
// stale, since a stale code invites a retry the absent user cannot approve. The remember is skipped
// with a warning and the file keeps the new rules.
func TestApprovalTaskStaleAtExpirySkipsTheRemembers(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi, []string{"printf", "x"}))

	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}))

	writeProject(t, e.root, "version: 1\nallow:\n  - prefix: [make]\n")
	e.advance(approvalTaskWindow + time.Second)

	w := e.get(id)
	text := resultTextOf(w)

	if !strings.Contains(text, `"reason":"unanswered"`) || strings.Contains(text, `"reason":"stale"`) {
		t.Fatalf("result = %s, want unanswered and never stale", text)
	}

	if !strings.Contains(text, "skipping remember") {
		t.Errorf("result lacks the skipped-remember warning:\n%s", text)
	}

	file, _ := readProjectIfPresent(e.root)
	if strings.Contains(file, "prefix: [echo]") {
		t.Errorf("a stale round wrote its remember:\n%s", file)
	}
}

// TestApprovalTaskCancelBeforeAnswer covers tasks/cancel on a waiting task. The task is cancelled,
// the accepted remember is written, and nothing runs.
func TestApprovalTaskCancelBeforeAnswer(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi, []string{"printf", "x"}))

	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}))

	if _, err := e.layer.cancel(context.Background(), nil, &taskIDParams{TaskID: id}); err != nil {
		t.Fatalf("tasks/cancel: %v", err)
	}

	if w := e.get(id); w.Status != taskCancelled {
		t.Fatalf("status = %q, want cancelled", w.Status)
	}

	file, _ := readProjectIfPresent(e.root)
	if !strings.Contains(file, "prefix: [echo]") {
		t.Errorf("the accepted remember was lost at cancel:\n%s", file)
	}

	if e.starts.Load() != 0 {
		t.Errorf("a command started after a cancel")
	}
}

// TestApprovalTaskCancelAndStartHaveOneWinner covers the race between tasks/cancel and the run's
// start, in both orders, with a counting start function and no goroutine timing. The kind's own
// hooks run in each order. A cancel that claims the start must keep the command from running, and a
// start that claims it must make the cancel a no-op. It would catch a double outcome: a command that
// ran for a task reported cancelled.
func TestApprovalTaskCancelAndStartHaveOneWinner(t *testing.T) {
	tests := []struct {
		Name        string
		CancelFirst bool
		WantStarts  int32
		WantCancel  bool
	}{
		{Name: "cancel first", CancelFirst: true, WantStarts: 0, WantCancel: true},
		{Name: "start first", CancelFirst: false, WantStarts: 1, WantCancel: false},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			e := newTaskEnv(t, "version: 1\n")
			call := testCall(echoHi)

			var kind *approvalTask
			slot := &taskOffer{}
			ctx := context.WithValue(context.Background(), taskOfferKey{}, slot)

			if _, err := e.g.checkOffering(call, e.ta.roundOffer(ctx, e.g, call, e.start)); err != nil {
				t.Fatalf("checkOffering: %v", err)
			}

			rec := e.layer.store.lookup(slot.wire.TaskID)
			kind = rec.kind.(*approvalTask)

			view := taskView{ID: rec.id, Answers: map[string]*mcpsdk.ElicitResult{"approval-1": accept(map[string]any{"remember": rememberNo})}}
			step := kind.Answered(view)

			if step.Next != stepWork || step.Work == nil {
				t.Fatalf("step = %+v, want work", step)
			}

			var finished atomic.Int32
			finish := func(taskOutcome) bool { finished.Add(1); return true }

			var cancelled bool

			if test.CancelFirst {
				_, cancelled = kind.Cancel(view)
				step.Work(finish)
			} else {
				step.Work(finish)
				_, cancelled = kind.Cancel(view)
			}

			if cancelled != test.WantCancel {
				t.Errorf("cancel acknowledged as ended = %v, want %v", cancelled, test.WantCancel)
			}

			if got := e.starts.Load(); got != test.WantStarts {
				t.Errorf("starts = %d, want %d", got, test.WantStarts)
			}

			if want := test.WantStarts; finished.Load() != want {
				t.Errorf("finish calls = %d, want %d", finished.Load(), want)
			}
		})
	}
}

// TestApprovalTaskCancelAfterTheRunStartsIsAcknowledged covers tasks/cancel on a task whose command
// is running. The cancel is acknowledged and the run goes on to its result.
func TestApprovalTaskCancelAfterTheRunStartsIsAcknowledged(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi))

	e.block = make(chan struct{})
	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberNo}))

	<-e.entered

	if _, err := e.layer.cancel(context.Background(), nil, &taskIDParams{TaskID: id}); err != nil {
		t.Fatalf("tasks/cancel: %v", err)
	}

	if w := e.get(id); w.Status != taskWorking {
		t.Fatalf("status after cancel = %q, want working", w.Status)
	}

	close(e.block)

	if w := e.settled(id); w.Status != taskCompleted {
		t.Fatalf("status = %q, want completed with the run's result", w.Status)
	}
}

// TestApprovalTaskUpdateDoesNotWaitOnTheRun covers the update that starts the run. It returns while
// the command is still going, so a slow spawn never holds the client's tasks/update. The start
// function here blocks until the test releases it.
func TestApprovalTaskUpdateDoesNotWaitOnTheRun(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi))

	e.block = make(chan struct{})

	done := make(chan error, 1)
	go func() {
		done <- e.answer(id, map[string]*mcpsdk.ElicitResult{"approval-1": accept(map[string]any{"remember": rememberNo})})
	}()

	if err := <-done; err != nil {
		t.Fatalf("tasks/update: %v", err)
	}

	<-e.entered
	close(e.block)
	e.settled(id)
}

// TestApprovalTaskFallsBackToTheSynchronousFlow covers each case that keeps the input-requests flow:
// no tasks extension in the request, more first-round forms than Claude Code's key cap, a full store,
// and a retry that carries request state. Each returns a pending result and creates no task.
func TestApprovalTaskFallsBackToTheSynchronousFlow(t *testing.T) {
	many := func() approvalCall {
		argvs := make([][]string, maxTaskKeys+1)
		for i := range argvs {
			argvs[i] = []string{"echo", string(rune('a' + i))}
		}

		return testCall(argvs...)
	}

	tests := []struct {
		Name  string
		Setup func(e *taskEnv)
		Call  func() approvalCall
		Ctx   bool
	}{
		{Name: "no extension", Call: func() approvalCall { return testCall(echoHi) }},
		{Name: "more forms than the key cap", Call: many, Ctx: true},
		{
			Name: "full store",
			Call: func() approvalCall { return testCall(echoHi) },
			Ctx:  true,
			Setup: func(e *taskEnv) {
				for range maxTasks {
					mustCreate(e.t, e.layer, workingSpec(&fakeTaskKind{}))
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			e := newTaskEnv(t, "version: 1\n")
			if test.Setup != nil {
				test.Setup(e)
			}

			call := test.Call()
			ctx := context.Background()
			slot := &taskOffer{}

			if test.Ctx {
				ctx = context.WithValue(ctx, taskOfferKey{}, slot)
			}

			outcome, err := e.g.checkOffering(call, e.ta.roundOffer(ctx, e.g, call, e.start))
			if err != nil {
				t.Fatalf("checkOffering: %v", err)
			}

			if outcome.Offered || slot.wire != nil || outcome.Pending == nil {
				t.Fatalf("outcome = %+v, want a pending result and no task", outcome)
			}
		})
	}
}

// TestApprovalTaskRetryNeverOffersATask covers the real reason a retry never becomes a task: the gate
// calls the offer hook only for a first call, so a call that carries request state never reaches it.
// The handler has no guard of its own. It would catch a gate change that offered a round on the retry
// path, which would leave a task and a stored entry for one call.
func TestApprovalTaskRetryNeverOffersATask(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	call := testCall(echoHi)

	first, err := e.g.checkOffering(call, nil)
	if err != nil || first.Pending == nil {
		t.Fatalf("first call = %+v, %v", first, err)
	}

	offered := 0
	hook := func(approvalRound) bool {
		offered++

		return true
	}

	retry := retryCall(call, first.Pending, mcpsdk.InputResponseMap{"approval-1": accept(map[string]any{"remember": rememberNo})})
	if _, err := e.g.checkOffering(retry, hook); err != nil {
		t.Fatalf("retry: %v", err)
	}

	if offered != 0 {
		t.Errorf("the offer hook ran %d times on a retry, want 0", offered)
	}

	// A second round asked on a retry is stored for the next retry, never offered.
	again := testCall(echoHi, []string{"printf", "x"})
	again.MultiRound = true

	pending, err := e.g.checkOffering(again, nil)
	if err != nil || pending.Pending == nil {
		t.Fatalf("grouped first call = %+v, %v", pending, err)
	}

	second, err := e.g.checkOffering(retryCall(again, pending.Pending, mcpsdk.InputResponseMap{
		"approval-1": accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}),
		"approval-2": accept(map[string]any{"remember": rememberProject, "rule": "[printf, y]", "allow_extra_args": true}),
	}), hook)
	if err != nil || second.Pending == nil || second.Offered {
		t.Fatalf("second round = %+v, %v; want a stored pending round", second, err)
	}

	if offered != 0 {
		t.Errorf("the offer hook ran %d times for a later round, want 0", offered)
	}
}

// TestApprovalTaskFreshKeysSortAfterEveryEarlierKey covers the key scheme for later rounds with the
// production key function. Claude Code orders keys, and a fresh key that sorted before an answered one
// would be taken for it. The ids are every kind a round issues: approval forms numbered as the gate
// numbers them for up to 16 forms, which includes the nested sandbox forms that share that numbering,
// and the divergence form. Each round's keys must sort after every key of every earlier round.
func TestApprovalTaskFreshKeysSortAfterEveryEarlierKey(t *testing.T) {
	ids := []string{divergenceID}

	for n := 1; n <= maxTaskKeys; n++ {
		for i := 0; i < n; i++ {
			ids = append(ids, approvalID(i, n))
		}
	}

	var earlier []string
	earlier = append(earlier, ids...)

	for round := 2; round <= maxTaskKeys+1; round++ {
		var issued []string

		for _, id := range ids {
			key := freshKey(round, id)

			for _, before := range earlier {
				if key <= before {
					t.Fatalf("round %d key %q sorts at or before earlier key %q", round, key, before)
				}
			}

			issued = append(issued, key)
		}

		earlier = append(earlier, issued...)
	}
}

// TestApprovalTaskSecondRoundUsesFreshKeys covers a failed remember edit. The task asks again with
// keys that sort after the first round's, translates the second answers through that round's map
// only, and starts the command after the second round. It would catch a task that read a stale key.
func TestApprovalTaskSecondRoundUsesFreshKeys(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi, []string{"printf", "x"}))

	err := e.answer(id, map[string]*mcpsdk.ElicitResult{
		"approval-1": accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}),
		"approval-2": accept(map[string]any{"remember": rememberProject, "rule": "[printf, y]", "allow_extra_args": true}),
	})
	if err != nil {
		t.Fatalf("tasks/update: %v", err)
	}

	w := e.get(id)
	if w.Status != taskInputRequired {
		t.Fatalf("status = %q, want a second round:\n%s", w.Status, resultTextOf(w))
	}

	if len(w.InputRequests) != 1 {
		t.Fatalf("second round keys = %v, want one", w.InputRequests)
	}

	var key string
	for k := range w.InputRequests {
		key = k
	}

	if key != "r02-approval-2" {
		t.Fatalf("second round key = %q, want r02-approval-2", key)
	}

	if err := e.answer(id, map[string]*mcpsdk.ElicitResult{"approval-2": accept(map[string]any{"remember": rememberNo})}); err == nil && e.get(id).Status == taskCompleted {
		t.Fatalf("a round 1 key answered round 2")
	}

	e.mustAnswer(id, key, accept(map[string]any{"remember": rememberProject, "rule": "[printf, x]"}))

	if w := e.settled(id); w.Status != taskCompleted || strings.Contains(resultTextOf(w), "refused") {
		t.Fatalf("task = %q %q, want a started run", w.Status, resultTextOf(w))
	}
}

// TestApprovalTaskOfferHoldsNoLockAnExpiryNeeds covers lock order. A task whose deadline passed holds
// an accepted remember. Another call's offer settles it, which writes the rules file under the
// gate's lock. The offer must hold no gate, session, or rules lock then, or the two deadlock. The
// test runs the second offer on its own goroutine and fails if it does not return.
func TestApprovalTaskOfferHoldsNoLockAnExpiryNeeds(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")

	for range maxTasks - 1 {
		mustCreate(t, e.layer, workingSpec(&fakeTaskKind{}))
	}

	first := e.offer(testCall(echoHi, []string{"printf", "x"}))
	e.mustAnswer(first, "approval-1", accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}))

	e.advance(approvalTaskWindow + time.Second)

	var wg sync.WaitGroup
	wg.Add(1)

	result := make(chan string, 1)

	go func() {
		defer wg.Done()

		id, err := e.tryOffer(testCall([]string{"make", "test"}))
		if err != nil {
			result <- err.Error()

			return
		}

		result <- id
	}()

	select {
	case got := <-result:
		if got == "" {
			t.Fatalf("the second offer fell back to the synchronous flow")
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the offer did not return: it holds a lock the expiry needs")
	}

	wg.Wait()

	file, _ := readProjectIfPresent(e.root)
	if !strings.Contains(file, "prefix: [echo]") {
		t.Errorf("the overdue task's remember was not written:\n%s", file)
	}
}

// TestApprovalTaskSessionRememberAfterClearIsSkipped covers a task answered after /clear. The form
// offered a session remember, the session ended before the answer, and the task must not save the
// rule into the new session. The command still runs, and its outcome carries the warning. It would
// catch a task that read the session at answer time instead of at the time the form was shown.
func TestApprovalTaskSessionRememberAfterClearIsSkipped(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")

	m := newFakeMarker("A")
	e.g.session = newSessionLayer(m.read)

	id := e.offer(testCall(echoHi))

	if form := e.get(id).InputRequests["approval-1"].Params; !strings.Contains(formParamsJSON(t, form), `"const":"session"`) {
		t.Fatalf("the form does not offer the session choice")
	}

	m.set("B")

	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberForSession, "rule": "[echo, hi]"}))
	e.settled(id)

	e.mu.Lock()
	warning := e.outcome.Warning
	e.mu.Unlock()

	if !strings.Contains(warning, errSessionGone.Error()) || !strings.Contains(warning, "[echo, hi]") {
		t.Errorf("warning = %q, want it to name the rule and say the session ended", warning)
	}

	if rules := sessionRulesOf(e.g); len(rules) != 0 {
		t.Errorf("session rules = %v, want none", rules)
	}

	if e.starts.Load() != 1 {
		t.Errorf("starts = %d, want the approved command to run once", e.starts.Load())
	}
}

func formParamsJSON(t *testing.T, form *mcpsdk.ElicitParams) string {
	t.Helper()

	raw, err := json.Marshal(form)
	if err != nil {
		t.Fatalf("encoding the form: %v", err)
	}

	return string(raw)
}

// TestApprovalTaskDismissalEndsBeforeTheOthersAnswer covers a dismissal while other forms are
// outstanding. The task ends at once as declined, keeps the dismissal's own wording, and names the
// commands left unanswered. It would catch a dismissal that waits for the deadline.
func TestApprovalTaskDismissalEndsBeforeTheOthersAnswer(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(testCall(echoHi, []string{"printf", "x"}, []string{"printf", "y"}))

	e.mustAnswer(id, "approval-2", cancel())

	w := e.get(id)
	text := resultTextOf(w)

	if w.Status != taskCompleted || !strings.Contains(text, `"reason":"declined"`) {
		t.Fatalf("task = %q:\n%s", w.Status, text)
	}

	for _, want := range []string{"dismissed without an answer", "not answered", "echo hi", "printf y"} {
		if !strings.Contains(text, want) {
			t.Errorf("result lacks %q:\n%s", want, text)
		}
	}

	if e.starts.Load() != 0 {
		t.Errorf("a command started after a dismissal")
	}
}

// TestApprovalTaskDeclinedDivergenceDoesNotEndTheTask covers the divergence form. Declining it only
// skips the project remembers, as in the synchronous flow. The command the user approved still runs,
// and the file keeps the change made on disk.
func TestApprovalTaskDeclinedDivergenceDoesNotEndTheTask(t *testing.T) {
	e := newTaskEnv(t, baseRules)
	writeProject(t, e.root, editRules)

	id := e.offer(testCall(echoHi))

	w := e.get(id)
	if _, ok := w.InputRequests[divergenceID]; !ok {
		t.Fatalf("inputRequests = %v, want a divergence form", w.InputRequests)
	}

	err := e.answer(id, map[string]*mcpsdk.ElicitResult{
		"approval-1": accept(map[string]any{"remember": rememberProject, "rule": "[echo, hi]"}),
		divergenceID: decline(),
	})
	if err != nil {
		t.Fatalf("tasks/update: %v", err)
	}

	if w := e.settled(id); w.Status != taskCompleted || strings.Contains(resultTextOf(w), "refused") {
		t.Fatalf("task = %q %q, want a started run", w.Status, resultTextOf(w))
	}

	if e.starts.Load() != 1 {
		t.Errorf("starts = %d, want 1", e.starts.Load())
	}

	file, _ := readProjectIfPresent(e.root)
	if strings.Contains(file, "exact: [echo, hi]") || !strings.Contains(file, "prefix: [npm, ci]") {
		t.Errorf("a declined divergence changed the file:\n%s", file)
	}
}

// TestApprovalTaskTwoCommandFormKeepsItsLines pins the form layout Claude Code needs. It shows three
// message lines at 80 columns. The question and the working directory lead, then one line per
// command, and the notice comes last. On a two-command form the notice is the line that falls out of
// view. A change that put the notice first would hide the working directory and fail this test.
func TestApprovalTaskTwoCommandFormKeepsItsLines(t *testing.T) {
	const visibleLines = 3

	message := approvalMessage([][]string{echoHi, {"printf", "x"}}, "/work", 1, 1)
	notice := taskNotice(taskTestStart.In(taskTestZone).Add(approvalTaskWindow))

	forms := withTaskNotice(mcpsdk.InputRequestMap{"approval-1": &mcpsdk.ElicitParams{Message: message}}, notice)

	lines := strings.Split(forms["approval-1"].Message, "\n")
	if len(lines) != visibleLines+1 {
		t.Fatalf("message has %d lines, want %d:\n%s", len(lines), visibleLines+1, forms["approval-1"].Message)
	}

	if !strings.HasPrefix(lines[0], "Allow 2 commands in /work?") {
		t.Errorf("header line = %q, want the question", lines[0])
	}

	if lines[1] != "echo hi" || lines[2] != "printf x" {
		t.Errorf("command lines = %q, %q; want each command on its own line", lines[1], lines[2])
	}

	if lines[3] != notice+"." {
		t.Errorf("last line = %q, want the notice", lines[3])
	}
}

// TestApprovalTaskAutoWaitIsSizedAsTheSyncCallSizesIt covers wait_timeout_auto inside a task. With a
// history of long runs the wait is 1.5 times the longest, which the result and the run record both
// carry. It would catch a task path that skipped the history lookup and used the 60 second default.
func TestApprovalTaskAutoWaitIsSizedAsTheSyncCallSizesIt(t *testing.T) {
	h := newStatsTestHistory(t)
	dir := canonicalTempDir(t)

	appendStatsTestRuns(t, h, []statsTestRun{
		{ID: "AAAAA1", Argv: []string{"echo", "auto"}, Cwd: dir, Day: 0, DurationMs: 100000},
		{ID: "AAAAA2", Argv: []string{"echo", "auto"}, Cwd: dir, Day: 1, DurationMs: 200000},
	})

	clock := &fakeClock{now: taskTestStart}
	in := runInput{Command: []string{"echo", "auto"}, Cwd: dir, WaitTimeoutAuto: true}

	started := runStart(nil, runOrigin{}, in)(testCall(in.Command), gateOutcome{}, taskStamp{TaskID: "t1", Now: clock.Now})

	waitForRun(t, started.Result)

	text := resultText(started.Result)
	if !strings.Contains(text, `"wait_timeout_ms_used":300000`) {
		t.Fatalf("result = %s, want a 300000 ms wait", text)
	}

	run, err := model.ReadTaskRun(runIDOf(t, text))
	if err != nil || run.Info() == nil || run.Info().WaitTimeoutMs != 300000 {
		t.Fatalf("run record = %+v, %v; want a 300000 ms wait", run, err)
	}
}

func runIDOf(t *testing.T, text string) string {
	t.Helper()

	var out struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(text), &out); err != nil || out.ID == "" {
		t.Fatalf("no run id in %s: %v", text, err)
	}

	return out.ID
}

// TestApprovalTaskRestartLookupIsWired covers the lookup's wiring through the layer. A task the store
// no longer holds must answer tasks/get from its run record. The first case is a live server that
// dropped the task for the cap, which must not scan, since the run registered itself. The second is a
// fresh server over the same capture root, which finds the run by a scan. Removing the unknown hook,
// or the registration at the run's start, fails one of them.
func TestApprovalTaskRestartLookupIsWired(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")

	in := runInput{Command: []string{"echo", "hi"}, WaitTimeoutMs: 5000}
	e.real = runStart(newRunRegistry(), runOrigin{}, in)

	id := e.offer(testCall(echoHi))
	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberNo}))

	live := e.settled(id)
	if live.Status != taskCompleted || !strings.Contains(resultTextOf(live), `"exit_code":0`) {
		t.Fatalf("task = %q %q", live.Status, resultTextOf(live))
	}

	e.layer.store.mu.Lock()
	delete(e.layer.store.tasks, id)
	e.layer.store.mu.Unlock()

	e.ta.lookup.scan = func() (map[string]string, error) {
		t.Errorf("a task this server started needed a scan")

		return nil, nil
	}

	dropped := e.get(id)
	if dropped.Status != taskCompleted || normalizedResult(t, dropped.Result) != normalizedResult(t, live.Result) {
		t.Errorf("dropped task answered %q %q, want the live result", dropped.Status, resultTextOf(dropped))
	}

	restarted, _ := newTestLayer()
	newTaskApprovals(restarted, taskTestZone)

	w, err := restarted.get(context.Background(), nil, &taskIDParams{TaskID: id})
	if err != nil {
		t.Fatalf("fresh server tasks/get: %v", err)
	}

	if w.Status != taskCompleted || normalizedResult(t, w.Result) != normalizedResult(t, live.Result) {
		t.Errorf("fresh server answered %q %q, want the live result", w.Status, resultTextOf(w))
	}
}
