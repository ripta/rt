package mcp

import (
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

// poolCall is testCall for a cg_run_many call.
func poolCall(argvs ...[]string) approvalCall {
	call := testCall(argvs...)
	call.Tool = toolRunMany

	return call
}

// groupedPool is four commands that need three forms. Two spellings of one program suggest the same
// rule, so they share a form. The gate groups only commands whose suggested rules are equal.
func groupedPool(t *testing.T) [][]string {
	t.Helper()

	path, err := exec.LookPath("echo")
	if err != nil || path == "echo" {
		t.Skipf("echo has no path to spell it by: %v", err)
	}

	return [][]string{{"echo", "a"}, {path, "a"}, {"printf", "c"}, {"true", "e"}}
}

// threePool is three commands that each suggest their own rule, so each gets its own form.
func threePool() [][]string {
	return [][]string{{"echo", "a"}, {"printf", "c"}, {"true", "e"}}
}

// distinctPool is four commands that each suggest their own rule, so each gets its own form.
func distinctPool() [][]string {
	return [][]string{{"echo", "a"}, {"printf", "b"}, {"true", "c"}, {"cat", "d"}}
}

// badEdit is a remember answer whose rule does not cover the command, so the gate asks again.
func badEdit(program string) *mcpsdk.ElicitResult {
	return accept(map[string]any{"remember": rememberProject, "rule": "[" + program + ", zzz]", "allow_extra_args": true})
}

func keysOf(w *taskWire) []string {
	return slices.Sorted(maps.Keys(w.InputRequests))
}

func messageOf(t *testing.T, w *taskWire, key string) string {
	t.Helper()

	req, ok := w.InputRequests[key]
	if !ok || req.Params == nil {
		t.Fatalf("task has no form %q: %v", key, keysOf(w))
	}

	return req.Params.Message
}

// TestRunManyTaskCarriesEveryGroupedForm covers the first round of a pool. Four commands that need
// three forms, one of them shared by two commands, become one task with three keys. Each form leads
// with the expiry notice and carries the position text the synchronous flow shows. The test would
// catch a pool that opened a task per form, or one that dropped the position, which tells the user
// which form of how many they are answering.
func TestRunManyTaskCarriesEveryGroupedForm(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")

	id := e.offer(poolCall(groupedPool(t)...))
	w := e.get(id)

	if got, want := keysOf(w), []string{"approval-1", "approval-2", "approval-3"}; !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}

	if first := messageOf(t, w, "approval-1"); !strings.Contains(first, "allow 2 commands") {
		t.Errorf("the first form does not group the two spellings:\n%s", first)
	}

	for i, key := range keysOf(w) {
		message := messageOf(t, w, key)

		for _, want := range []string{"Claude kept working. Expires 5m after last answer", fmt.Sprintf("Approval %d of 3", i+1)} {
			if !strings.Contains(message, want) {
				t.Errorf("%s message lacks %q:\n%s", key, want, message)
			}
		}
	}

	e.layer.store.mu.Lock()
	held := len(e.layer.store.tasks)
	e.layer.store.mu.Unlock()

	if held != 1 {
		t.Errorf("the store holds %d tasks, want one for the pool", held)
	}

	if want := "Waiting for the user to approve. No command in the pool has run yet."; w.StatusMessage != want {
		t.Errorf("status message = %q, want %q", w.StatusMessage, want)
	}
}

// TestRunManyTaskDivergenceAndSecondRound covers the divergence form and a failed remember inside a
// pool task. The project file changed after load, so the first round carries the divergence form as
// its last key. One of two remembers fails, and the task asks that form again under a fresh key, with
// the position it had and the answer to the divergence form carried over. The test would catch a task
// that lost the divergence answer between rounds, which skips every project remember.
func TestRunManyTaskDivergenceAndSecondRound(t *testing.T) {
	e := newTaskEnv(t, baseRules)
	writeProject(t, e.root, editRules)

	id := e.offer(poolCall(echoHi, []string{"printf", "x"}))

	if got, want := keysOf(e.get(id)), []string{"approval-1", "approval-2", divergenceID}; !slices.Equal(got, want) {
		t.Fatalf("first round keys = %v, want %v", got, want)
	}

	err := e.answer(id, map[string]*mcpsdk.ElicitResult{
		"approval-1": accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}),
		"approval-2": badEdit("printf"),
		divergenceID: accept(map[string]any{"choice": divergeReloadMerge}),
	})
	if err != nil {
		t.Fatalf("tasks/update: %v", err)
	}

	w := e.get(id)
	if w.Status != taskInputRequired || !slices.Equal(keysOf(w), []string{"r02-approval-2"}) {
		t.Fatalf("task = %q with keys %v, want a second round asking r02-approval-2:\n%s", w.Status, keysOf(w), resultTextOf(w))
	}

	message := messageOf(t, w, "r02-approval-2")
	for _, want := range []string{"Approval 2 of 2", "needs another look", "Claude kept working"} {
		if !strings.Contains(message, want) {
			t.Errorf("second round form lacks %q:\n%s", want, message)
		}
	}

	e.mustAnswer(id, "r02-approval-2", accept(map[string]any{"remember": rememberProject, "rule": "[printf, x]"}))

	if w := e.settled(id); w.Status != taskCompleted || strings.Contains(resultTextOf(w), "refused") {
		t.Fatalf("task = %q %q, want a started pool", w.Status, resultTextOf(w))
	}

	file, _ := readProjectIfPresent(e.root)
	for _, want := range []string{"prefix: [echo]", "exact: [printf, x]", "prefix: [npm, ci]"} {
		if !strings.Contains(file, want) {
			t.Errorf("project file lacks %q:\n%s", want, file)
		}
	}
}

// TestRunManyTaskSecondRoundKeepsFirstRoundOrder covers the order of re-asked forms over two failed
// rounds. Forms 2 and 4 of four fail, then fail again. Every key of a later round sorts after every
// key issued before it, and each form keeps its first-round position. Claude Code picks the keys it
// shows by string order, so a fresh key that sorted among the old ones would be taken for an answered
// one. The test would catch a fresh key scheme that reused a first-round id.
func TestRunManyTaskSecondRoundKeepsFirstRoundOrder(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(poolCall(distinctPool()...))

	var earlier []string
	earlier = append(earlier, keysOf(e.get(id))...)

	if len(earlier) != 4 {
		t.Fatalf("first round keys = %v, want four forms", earlier)
	}

	answers := map[string]*mcpsdk.ElicitResult{
		"approval-1": accept(map[string]any{"remember": rememberNo}),
		"approval-2": badEdit("printf"),
		"approval-3": accept(map[string]any{"remember": rememberNo}),
		"approval-4": badEdit("cat"),
	}

	if err := e.answer(id, answers); err != nil {
		t.Fatalf("tasks/update: %v", err)
	}

	rounds := []struct {
		Round int
		Keys  []string
	}{
		{Round: 2, Keys: []string{"r02-approval-2", "r02-approval-4"}},
		{Round: 3, Keys: []string{"r03-approval-2", "r03-approval-4"}},
	}

	for _, r := range rounds {
		round, want := r.Round, r.Keys
		w := e.get(id)
		if w.Status != taskInputRequired || !slices.Equal(keysOf(w), want) {
			t.Fatalf("round %d = %q with keys %v, want %v", round, w.Status, keysOf(w), want)
		}

		for i, key := range want {
			position := []string{"Approval 2 of 4", "Approval 4 of 4"}[i]
			if message := messageOf(t, w, key); !strings.Contains(message, position) {
				t.Errorf("%s message lacks %q:\n%s", key, position, message)
			}

			for _, before := range earlier {
				if key <= before {
					t.Errorf("round %d key %q sorts at or before the earlier key %q", round, key, before)
				}
			}
		}

		earlier = append(earlier, want...)

		if round == 2 {
			err := e.answer(id, map[string]*mcpsdk.ElicitResult{want[0]: badEdit("printf"), want[1]: badEdit("cat")})
			if err != nil {
				t.Fatalf("round 2 tasks/update: %v", err)
			}
		}
	}

	e.mustAnswer(id, "r03-approval-2", accept(map[string]any{"remember": rememberNo}))
	e.mustAnswer(id, "r03-approval-4", accept(map[string]any{"remember": rememberNo}))

	if w := e.settled(id); w.Status != taskCompleted || strings.Contains(resultTextOf(w), "refused") {
		t.Fatalf("task = %q %q, want a started pool", w.Status, resultTextOf(w))
	}
}

// TestRunManyTaskDeclineRefusesThePool covers a decline in a pool. A decline while other forms wait
// ends the task at once as declined, names the commands nobody answered, and keeps the remember the
// user accepted. The test would catch a pool that waited out the deadline after a decline, or one
// that ended as stale, which invites the retry an absent user cannot approve.
func TestRunManyTaskDeclineRefusesThePool(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(poolCall(threePool()...))

	e.mustAnswer(id, "approval-1", accept(map[string]any{"remember": rememberProject, "rule": "[echo, a]"}))
	e.mustAnswer(id, "approval-2", decline())

	w := e.get(id)
	text := resultTextOf(w)

	if w.Status != taskCompleted || w.Result == nil || !w.Result.IsError {
		t.Fatalf("task = %q:\n%s", w.Status, text)
	}

	for _, want := range []string{"cg_run_many refused", `"reason":"declined"`, "declined at the approval prompt", "printf c", "not answered", "true e"} {
		if !strings.Contains(text, want) {
			t.Errorf("result lacks %q:\n%s", want, text)
		}
	}

	if strings.Contains(text, `"reason":"stale"`) {
		t.Errorf("a decline beside an outstanding form refused as stale:\n%s", text)
	}

	file, _ := readProjectIfPresent(e.root)
	if !strings.Contains(file, "exact: [echo, a]") {
		t.Errorf("the accepted remember was lost:\n%s", file)
	}

	if e.starts.Load() != 0 {
		t.Errorf("a command started after a decline")
	}
}

// TestRunManyTaskDismissalBesideOutstandingForms covers a dismissal in a pool. It keeps its own
// wording and the declined code, and names the commands left unanswered.
func TestRunManyTaskDismissalBesideOutstandingForms(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	id := e.offer(poolCall(threePool()...))

	e.mustAnswer(id, "approval-3", cancel())

	w := e.get(id)
	text := resultTextOf(w)

	if w.Status != taskCompleted || !strings.Contains(text, `"reason":"declined"`) {
		t.Fatalf("task = %q:\n%s", w.Status, text)
	}

	for _, want := range []string{"dismissed without an answer", "true e", "echo a", "printf c"} {
		if !strings.Contains(text, want) {
			t.Errorf("result lacks %q:\n%s", want, text)
		}
	}
}

// TestRunManyTaskFallsBackPastTheKeyCap covers the first round's size. Claude Code shows at most 16
// keys over a task's life, so a pool whose first round needs more gets the synchronous flow, and one
// that needs exactly 16 gets a task. Rule forms and the divergence form both count. The test would
// catch a count that left out the divergence form, which strands the last form where Claude Code
// never shows it.
func TestRunManyTaskFallsBackPastTheKeyCap(t *testing.T) {
	tests := []struct {
		Name       string
		Names      int
		Diverge    bool
		WantTask   bool
		WantKeyLen int
	}{
		{Name: "seventeen rule forms", Names: 17},
		{Name: "sixteen rule forms and the divergence form", Names: 16, Diverge: true},
		{Name: "fifteen rule forms and the divergence form", Names: 15, Diverge: true, WantTask: true, WantKeyLen: 16},
		{Name: "sixteen rule forms", Names: 16, WantTask: true, WantKeyLen: 16},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			e := newTaskEnv(t, baseRules)
			if test.Diverge {
				writeProject(t, e.root, editRules)
			}

			names := make([]string, test.Names)
			for i := range names {
				names[i] = fmt.Sprintf("c%02d", i)
			}

			id, err := e.tryOffer(poolCall(echoCommands(names...)...))
			if err != nil {
				t.Fatalf("offer: %v", err)
			}

			if (id != "") != test.WantTask {
				t.Fatalf("task = %q, want a task: %v", id, test.WantTask)
			}

			if test.WantTask {
				if got := len(e.get(id).InputRequests); got != test.WantKeyLen {
					t.Errorf("keys = %d, want %d", got, test.WantKeyLen)
				}
			}
		})
	}
}

// TestRunManyTaskBudgetCountsEveryKey covers the lifetime budget. The first round issues 14 rule
// forms and the divergence form, 15 of the 16 keys. Two remembers fail, and only one key is left. The
// task asks the first failed form again, skips the second with a warning, and still runs the pool.
// The test would catch a budget that counted the first round only, which asks both forms and pushes
// the second past the key Claude Code never shows.
func TestRunManyTaskBudgetCountsEveryKey(t *testing.T) {
	e := newTaskEnv(t, baseRules)
	writeProject(t, e.root, editRules)

	names := make([]string, 14)
	for i := range names {
		names[i] = fmt.Sprintf("c%02d", i)
	}

	id := e.offer(poolCall(echoCommands(names...)...))

	first := keysOf(e.get(id))
	if len(first) != 15 {
		t.Fatalf("first round keys = %d, want 14 forms and the divergence form", len(first))
	}

	answers := map[string]*mcpsdk.ElicitResult{divergenceID: accept(map[string]any{"choice": divergeReloadMerge})}

	for _, key := range first[:len(first)-1] {
		answers[key] = accept(map[string]any{"remember": rememberNo})
	}

	answers["approval-01"] = badEdit("echo")
	answers["approval-02"] = badEdit("echo")

	if err := e.answer(id, answers); err != nil {
		t.Fatalf("tasks/update: %v", err)
	}

	w := e.get(id)
	if w.Status != taskInputRequired || !slices.Equal(keysOf(w), []string{"r02-approval-01"}) {
		t.Fatalf("task = %q with keys %v, want one re-asked form:\n%s", w.Status, keysOf(w), resultTextOf(w))
	}

	e.mustAnswer(id, "r02-approval-01", accept(map[string]any{"remember": rememberNo}))
	<-e.entered

	if w := e.settled(id); w.Status != taskCompleted || strings.Contains(resultTextOf(w), "refused") {
		t.Fatalf("task = %q %q, want a started pool", w.Status, resultTextOf(w))
	}

	e.mu.Lock()
	warning := e.outcome.Warning
	e.mu.Unlock()

	if !strings.Contains(warning, "skipping remember") {
		t.Errorf("warning = %q, want the skipped remember named", warning)
	}

	if e.starts.Load() != 1 {
		t.Errorf("starts = %d, want the pool to run once", e.starts.Load())
	}
}

// TestRunManyTaskLaterRoundExpiry covers an expiry in a later round, for a pool and for a single
// command, since the text lives in the shared kind. The first round was answered and the re-ask was
// not. The refusal says so, and the remembers the first round accepted are on disk. The test would
// catch the plain expiry text, which tells a user who answered every form that some prompt was
// missed.
func TestRunManyTaskLaterRoundExpiry(t *testing.T) {
	tests := []struct {
		Name     string
		Call     approvalCall
		Failing  string
		Want     []string
		WantFile bool
	}{
		{
			Name:    "a pool",
			Call:    poolCall(echoHi, []string{"printf", "x"}),
			Failing: "printf",
			Want: []string{
				"cg_run_many refused: the first round of approval prompts was answered, but the prompts asked again after a remember failed were not answered by 04:05 PST, so no command ran",
				"Answered:\n  echo hi",
				"Not answered:\n  printf x",
				`"reason":"unanswered"`,
			},
			WantFile: true,
		},
		{
			Name:    "a single command",
			Call:    testCall(echoHi),
			Failing: "echo",
			Want: []string{
				"cg_run refused: the approval prompt was answered, but the prompt asked again after its remember failed was not answered by 04:05 PST, so the command did not run",
				`"reason":"unanswered"`,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			e := newTaskEnv(t, "version: 1\n")
			id := e.offer(test.Call)

			answers := map[string]*mcpsdk.ElicitResult{}

			if len(test.Call.Argvs) == 2 {
				answers["approval-1"] = accept(map[string]any{"remember": rememberProject, "rule": "[echo]"})
				answers["approval-2"] = badEdit(test.Failing)
			} else {
				answers["approval-1"] = badEdit(test.Failing)
			}

			if err := e.answer(id, answers); err != nil {
				t.Fatalf("tasks/update: %v", err)
			}

			if w := e.get(id); w.Status != taskInputRequired || !strings.HasPrefix(keysOf(w)[0], "r02-") {
				t.Fatalf("task = %q with keys %v, want a second round", w.Status, keysOf(w))
			}

			e.advance(approvalTaskWindow + time.Second)

			w := e.get(id)
			text := resultTextOf(w)

			if w.Status != taskCompleted || w.Result == nil || !w.Result.IsError {
				t.Fatalf("task = %q:\n%s", w.Status, text)
			}

			for _, want := range test.Want {
				if !strings.Contains(text, want) {
					t.Errorf("result lacks %q:\n%s", want, text)
				}
			}

			file, _ := readProjectIfPresent(e.root)
			if got := strings.Contains(file, "prefix: [echo]"); got != test.WantFile {
				t.Errorf("project file has the first round's remember = %v, want %v:\n%s", got, test.WantFile, file)
			}

			if e.starts.Load() != 0 {
				t.Errorf("a command started at expiry")
			}
		})
	}
}

// TestRunManyTaskExpiryWithoutDivergence covers an expiry with the divergence form unanswered. Both
// rule forms were accepted with project remembers, and the project file changed on disk. Without an
// answer to the divergence form the file is left alone, and the refusal carries the warning. The test
// would catch an expiry that wrote the remembers over a file the user never agreed to overwrite.
func TestRunManyTaskExpiryWithoutDivergence(t *testing.T) {
	e := newTaskEnv(t, baseRules)
	writeProject(t, e.root, editRules)

	id := e.offer(poolCall(echoHi, []string{"printf", "x"}))

	err := e.answer(id, map[string]*mcpsdk.ElicitResult{
		"approval-1": accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}),
		"approval-2": accept(map[string]any{"remember": rememberProject, "rule": "[printf]"}),
	})
	if err != nil {
		t.Fatalf("tasks/update: %v", err)
	}

	if w := e.get(id); w.Status != taskInputRequired || !slices.Equal(keysOf(w), []string{divergenceID}) {
		t.Fatalf("task = %q with keys %v, want only the divergence form outstanding", w.Status, keysOf(w))
	}

	e.advance(approvalTaskWindow + time.Second)

	w := e.get(id)
	text := resultTextOf(w)

	if w.Status != taskCompleted || !strings.Contains(text, `"reason":"unanswered"`) {
		t.Fatalf("task = %q:\n%s", w.Status, text)
	}

	if !strings.Contains(text, "skipping remember: the client did not answer the divergence prompt") {
		t.Errorf("result lacks the skipped-remember warning:\n%s", text)
	}

	file, _ := readProjectIfPresent(e.root)
	if strings.Contains(file, "prefix: [echo]") || strings.Contains(file, "prefix: [printf]") {
		t.Errorf("an unanswered divergence form let the remembers through:\n%s", file)
	}

	if e.starts.Load() != 0 {
		t.Errorf("a command started at expiry")
	}
}

// nestedTaskEnv is a task environment whose gate found cg inside an outer sandbox. The probe is
// faked, so no test needs a working sandbox-exec. The nested command asks before it runs without
// its sandbox, and printf commands with distinct arguments each get a rule form of their own.
func nestedTaskEnv(t *testing.T) (*taskEnv, [][]string) {
	t.Helper()

	e := newTaskEnv(t, "version: 1\n")
	n := newNestedFixture(t, model.SandboxNested, "ask", false)

	e.g = n.Gate
	e.root = n.Root

	return e, [][]string{n.command()}
}

func printfCommands(names ...string) [][]string {
	commands := make([][]string, len(names))
	for i, name := range names {
		commands[i] = []string{"printf", name}
	}

	return commands
}

// nestedKey finds the sandbox form among a task's keys.
func nestedKey(t *testing.T, w *taskWire) string {
	t.Helper()

	for _, key := range keysOf(w) {
		if strings.Contains(messageOf(t, w, key), `without sandbox "go"`) {
			return key
		}
	}

	t.Fatalf("no sandbox form among %v", keysOf(w))

	return ""
}

// TestRunManyTaskCarriesASandboxForm covers a sandbox form in a pool task. The form takes a key
// after the rule forms and the position text counts it. Its answer reaches its own command, and a
// decline refuses as the synchronous call does. The test would catch a task that left the sandbox
// form out of its keys or its numbering, or that mapped its answer onto a rule form's commands.
func TestRunManyTaskCarriesASandboxForm(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		e, nested := nestedTaskEnv(t)

		id := e.offer(poolCall(append(nested, printfCommands("a", "b")...)...))
		w := e.get(id)

		if got := keysOf(w); len(got) != 3 {
			t.Fatalf("keys = %v, want two rule forms and the sandbox form", got)
		}

		key := nestedKey(t, w)
		if msg := messageOf(t, w, key); !strings.Contains(msg, "Approval 3 of 3") {
			t.Errorf("sandbox form = %q, want it numbered after the rule forms", msg)
		}

		answerAll(e, id, accept(map[string]any{"remember": rememberNo}))
		<-e.entered

		if w := e.settled(id); w.Status != taskCompleted || strings.Contains(resultTextOf(w), "refused") {
			t.Fatalf("task = %q %q, want a started pool", w.Status, resultTextOf(w))
		}

		e.mu.Lock()
		approved := e.outcome.NestedApproved
		e.mu.Unlock()

		if !slices.Equal(approved, []int{0}) {
			t.Errorf("nested approvals = %v, want only the first command, the nested one", approved)
		}
	})

	t.Run("declined", func(t *testing.T) {
		e, nested := nestedTaskEnv(t)

		id := e.offer(poolCall(append(nested, printfCommands("a", "b")...)...))
		key := nestedKey(t, e.get(id))

		e.mustAnswer(id, key, decline())

		w := e.get(id)
		text := resultTextOf(w)

		for _, want := range []string{"running without the sandbox was declined at the approval prompt", `(sandbox "go")`, `"reason":"sandbox_declined"`, "printf a", "printf b"} {
			if !strings.Contains(text, want) {
				t.Errorf("result lacks %q:\n%s", want, text)
			}
		}

		if w.Status != taskCompleted {
			t.Errorf("task = %q, want it ended by the decline", w.Status)
		}

		if e.starts.Load() != 0 {
			t.Errorf("a command started after a decline")
		}
	})
}

// TestRunManyTaskSandboxFormCountsTowardTheCap covers the key cap with a sandbox form in the first
// round. Fifteen rule forms and the sandbox form fill the 16 keys and take a task. One more rule
// form pushes the round to the synchronous flow. The test would catch a count that left sandbox
// forms out, which offers a 17-key round the client would not show in full.
func TestRunManyTaskSandboxFormCountsTowardTheCap(t *testing.T) {
	tests := []struct {
		Name     string
		Rules    int
		WantTask bool
	}{
		{Name: "fifteen rule forms and the sandbox form", Rules: 15, WantTask: true},
		{Name: "sixteen rule forms and the sandbox form", Rules: 16},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			e, nested := nestedTaskEnv(t)

			names := make([]string, test.Rules)
			for i := range names {
				names[i] = fmt.Sprintf("c%02d", i)
			}

			id, err := e.tryOffer(poolCall(append(nested, printfCommands(names...)...)...))
			if err != nil {
				t.Fatalf("offer: %v", err)
			}

			if (id != "") != test.WantTask {
				t.Fatalf("task = %q, want a task: %v", id, test.WantTask)
			}

			if test.WantTask {
				if got := len(e.get(id).InputRequests); got != maxTaskKeys {
					t.Errorf("keys = %d, want %d", got, maxTaskKeys)
				}
			}
		})
	}
}
