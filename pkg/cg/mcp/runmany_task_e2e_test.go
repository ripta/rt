package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

// connectSyncSupervised is connectGate with the supervisor identity the server checks before every
// spawn, for the synchronous side of a parity row that forces a start failure.
func connectSyncSupervised(t *testing.T, g *gate, handler func(context.Context, *mcpsdk.ElicitRequest) (*mcpsdk.ElicitResult, error), supervisor *model.ExecIdentity) *mcpsdk.ClientSession {
	t.Helper()

	ctx := context.Background()
	server := mustServer(t)(newServer("test", time.Now(), "SESS", g, supervisor))

	serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client", Version: "0"}, &mcpsdk.ClientOptions{ElicitationHandler: handler})
	cs, err := client.Connect(ctx, clientTransport, &mcpsdk.ClientSessionOptions{ProtocolVersion: protocolMultiRoundTrip})
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	return cs
}

// freshAnswers gives each form its own copy of the answer. The SDK client answers a call's forms on
// concurrent goroutines and writes schema defaults into each answer's content, so forms that share
// one answer would write the same map at once.
func freshAnswers(handle func(context.Context, *mcpsdk.ElicitRequest) (*mcpsdk.ElicitResult, error)) func(context.Context, *mcpsdk.ElicitRequest) (*mcpsdk.ElicitResult, error) {
	return func(ctx context.Context, req *mcpsdk.ElicitRequest) (*mcpsdk.ElicitResult, error) {
		res, err := handle(ctx, req)
		if res == nil {
			return res, err
		}

		c := *res
		c.Content = maps.Clone(res.Content)

		return &c, err
	}
}

// poolNormalized reduces a pool result to what parity compares. Pool and run ids, durations, history,
// and the in-flight counts differ between two real pools, so they are dropped. A member that is
// pending in one result and running in the other is the same pool caught a moment apart. An error
// result keeps its text.
func poolNormalized(t *testing.T, res *mcpsdk.CallToolResult) string {
	t.Helper()

	if res.IsError {
		return "error: " + resultText(res)
	}

	strip := func(v any) string {
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshaling: %v", err)
		}

		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			t.Fatalf("decoding: %v", err)
		}

		for _, k := range []string{"id", "elapsed_ms", "history", "running", "pending"} {
			delete(m, k)
		}

		runs, _ := m["runs"].([]any)
		for _, r := range runs {
			run, _ := r.(map[string]any)

			delete(run, "run_id")

			if run["status"] == "pending" {
				run["status"] = "running"
			}
		}

		out, _ := json.Marshal(m)

		return string(out)
	}

	var fromText any
	if err := json.Unmarshal([]byte(resultText(res)), &fromText); err != nil {
		t.Fatalf("text content is not JSON: %v\n%s", err, resultText(res))
	}

	structured, text := strip(res.StructuredContent), strip(fromText)
	if structured != text {
		t.Errorf("structured content and text differ:\n%s\n%s", structured, text)
	}

	return structured
}

// waitForPool blocks until the pool a result names has ended, so a call that did not wait, or a wait
// that timed out, leaves no member writing into a directory the test is about to remove. A result
// with a start error names no pool that ran.
func waitForPool(t *testing.T, res *mcpsdk.CallToolResult) {
	t.Helper()

	if res == nil || res.IsError {
		return
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return
	}

	var out struct {
		ID         string `json:"id"`
		StartError string `json:"start_error"`
	}

	if json.Unmarshal(raw, &out) != nil || out.ID == "" || out.StartError != "" {
		return
	}

	if _, _, err := handleWait(context.Background(), nil, nil, waitInput{ID: out.ID, TimeoutMs: 15000}); err != nil {
		t.Errorf("waiting for pool %s: %v", out.ID, err)
	}
}

type poolParityTest struct {
	Name     string
	Commands [][]string
	Args     map[string]any
	Answer   *mcpsdk.ElicitResult

	// Supervisor swaps the server's recorded executable on both sides, so the pool fails to start.
	Supervisor bool

	// Want is a substring both sides must carry.
	Want     string
	WantFile string
}

var poolParityTests = []poolParityTest{
	{
		Name:     "accept",
		Commands: [][]string{{"echo", "a"}, {"echo", "b"}, {"printf", "c"}},
		Answer:   accept(map[string]any{"remember": rememberNo}),
		Want:     `"succeeded":3`,
	},
	{
		Name:     "decline",
		Commands: [][]string{{"echo", "a"}, {"echo", "b"}},
		Answer:   decline(),
		Want:     "declined at the approval prompt",
	},
	{
		Name:     "dismiss",
		Commands: [][]string{{"echo", "a"}, {"echo", "b"}},
		Answer:   cancel(),
		Want:     "dismissed without an answer",
	},
	{
		Name:     "remember",
		Commands: [][]string{{"echo", "a"}, {"echo", "b"}},
		Answer:   accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}),
		Want:     `"succeeded":2`,
		WantFile: "prefix: [echo]",
	},
	{
		Name:     "a member that fails to start",
		Commands: [][]string{{"this-binary-does-not-exist-zzzz"}},
		Answer:   accept(map[string]any{"remember": rememberNo}),
		Want:     "start_error",
	},
	{
		Name:       "a pool that fails to start",
		Commands:   [][]string{{"echo", "a"}, {"echo", "b"}},
		Answer:     accept(map[string]any{"remember": rememberNo}),
		Supervisor: true,
		Want:       "restart cg",
	},
	{
		Name:     "wait false",
		Commands: [][]string{{"echo", "a"}, {"echo", "b"}},
		Args:     map[string]any{"wait": false},
		Answer:   accept(map[string]any{"remember": rememberNo}),
		Want:     `"started":true`,
	},
	{
		Name:     "timed out wait",
		Commands: [][]string{{"sleep", "2"}},
		Args:     map[string]any{"wait_timeout_ms": 50},
		Answer:   accept(map[string]any{"remember": rememberNo}),
		Want:     `"timed_out":true`,
	},
	{
		Name:     "wait_timeout_auto",
		Commands: [][]string{{"echo", "a"}, {"echo", "b"}},
		Args:     map[string]any{"wait_timeout_auto": true},
		Answer:   accept(map[string]any{"remember": rememberNo}),
		Want:     `"wait_timeout_ms_used":60000`,
	},
	{
		Name:     "a failed run carries its excerpt",
		Commands: [][]string{{"cat", "/nonexistent-zzz"}},
		Answer:   accept(map[string]any{"remember": rememberNo}),
		Want:     "No such file",
	},
	{
		Name:     "excerpts disabled",
		Commands: [][]string{{"cat", "/nonexistent-zzz"}},
		Args:     map[string]any{"excerpt_bytes": 0},
		Answer:   accept(map[string]any{"remember": rememberNo}),
		Want:     `"failed":1`,
	},
}

// TestRunManyTaskResultParity covers the result a pool task delivers. For each row the same call runs
// twice against fresh gates: once through the synchronous input-requests flow with a real CallTool,
// and once as a task that a following client answers. The two results must match once ids, durations,
// and history are set aside. The synchronous side is a real call through the registered tool, so the
// table cannot agree with itself by construction. It would catch a pool task that returned a
// different shape for a decline, a start error, a call that did not wait, a wait that timed out, or
// an excerpt cap of zero.
func TestRunManyTaskResultParity(t *testing.T) {
	for _, test := range poolParityTests {
		t.Run(test.Name, func(t *testing.T) {
			args := map[string]any{"commands": test.Commands}
			for k, v := range test.Args {
				args[k] = v
			}

			var supervisor *model.ExecIdentity
			if test.Supervisor {
				supervisor = changedSupervisor(t)
			}

			t.Setenv("TMPDIR", t.TempDir())

			syncRoot := t.TempDir()
			script := &formScript{Approval: test.Answer}
			cs := connectSyncSupervised(t, newTestGateAt(t, syncRoot, "version: 1\n", false), freshAnswers(script.handle), supervisor)

			syncRes, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "cg_run_many", Arguments: args})
			if err != nil {
				t.Fatalf("sync CallTool: %v", err)
			}

			waitForPool(t, syncRes)

			t.Setenv("TMPDIR", t.TempDir())

			taskRoot := t.TempDir()
			clock := &fakeClock{now: taskTestStart}
			tc := connectTaskClientWith(t, newTestGateAt(t, taskRoot, "version: 1\n", false), clock.Now, supervisor)

			id := tc.call("cg_run_many", args)
			w := tc.follow(id, test.Answer)

			if w.Result == nil {
				t.Fatalf("task ended %q with no result: %+v", w.Status, w.Error)
			}

			waitForPool(t, w.Result)

			got, want := poolNormalized(t, w.Result), poolNormalized(t, syncRes)
			if got != want {
				t.Errorf("task result differs from the sync call's:\n task: %s\n sync: %s", got, want)
			}

			if !strings.Contains(got, test.Want) {
				t.Errorf("result lacks %q:\n%s", test.Want, got)
			}

			if test.WantFile != "" {
				for _, root := range []string{syncRoot, taskRoot} {
					if file, _ := readProjectIfPresent(root); !strings.Contains(file, test.WantFile) {
						t.Errorf("%s lacks %q:\n%s", root, test.WantFile, file)
					}
				}
			}
		})
	}
}

// TestRunManyTaskWithoutTheExtensionBehavesAsBefore covers a client that does not list the extension.
// It gets the input-requests flow and the result it always got, with no task.
func TestRunManyTaskWithoutTheExtensionBehavesAsBefore(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	script := &formScript{Approval: accept(map[string]any{"remember": rememberNo})}
	cs := connectGate(t, newTestGate(t, "version: 1\n", false), protocolMultiRoundTrip, freshAnswers(script.handle))

	out, refusal, err := callGated(t, cs, "cg_run_many", map[string]any{"commands": [][]string{{"echo", "a"}, {"printf", "b"}}})
	if err != nil || refusal != "" {
		t.Fatalf("cg_run_many: err=%v refusal=%q", err, refusal)
	}

	if out["succeeded"] != float64(2) || script.forms() != 2 {
		t.Errorf("out = %v, forms = %d; want the pool and two prompts", out, script.forms())
	}
}

// answerAll answers every outstanding form of a task the same way, in one update.
func answerAll(e *taskEnv, id string, res *mcpsdk.ElicitResult) {
	e.t.Helper()

	answers := map[string]*mcpsdk.ElicitResult{}
	for _, key := range keysOf(e.get(id)) {
		answers[key] = res
	}

	if err := e.answer(id, answers); err != nil {
		e.t.Fatalf("tasks/update %s: %v", id, err)
	}
}

// poolRecord reads the manifest of the pool a result names.
func poolRecord(t *testing.T, res *mcpsdk.CallToolResult) (string, *model.PoolManifest) {
	t.Helper()

	var out struct {
		ID string `json:"id"`
	}

	if err := json.Unmarshal([]byte(resultText(res)), &out); err != nil || out.ID == "" {
		t.Fatalf("no pool id in %s: %v", resultText(res), err)
	}

	m, err := model.ReadPoolManifest(filepath.Join(model.CaptureRoot(), out.ID))
	if err != nil {
		t.Fatalf("reading the pool manifest: %v", err)
	}

	return out.ID, m
}

// TestRunManyTaskManifestNamesTheTask covers what a restart needs from a pool. The manifest of an
// approved pool records the task id, the tool, the instant its wait ends, the wait it applied, and an
// explicit excerpt cap of zero. The wait ends five seconds after the pool starts, not after the call
// began. No member run carries any of it. A fresh lookup then rebuilds the finished result from the
// record alone, with no excerpts, since the cap was zero. The test would catch an int field that read
// the zero cap as the default, and a pool that stamped its members.
func TestRunManyTaskManifestNamesTheTask(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	clock := &fakeClock{now: taskTestStart}
	tc := connectTaskClient(t, newTestGate(t, "version: 1\n", false), clock.Now)

	id := tc.call("cg_run_many", map[string]any{
		"commands":        [][]string{{"cat", "/nonexistent-zzz"}, {"echo", "a"}},
		"wait_timeout_ms": 5000,
		"excerpt_bytes":   0,
	})

	clock.Advance(3 * time.Minute)

	w := tc.follow(id, accept(map[string]any{"remember": rememberNo}))
	if w.Status != taskCompleted || w.Result == nil {
		t.Fatalf("task = %q: %+v", w.Status, w.Error)
	}

	_, m := poolRecord(t, w.Result)

	if m.TaskID != id || m.TaskTool != toolRunMany || m.WaitTimeoutMs != 5000 || m.WaitUntil == nil || m.ExcerptBytes == nil || *m.ExcerptBytes != 0 {
		t.Fatalf("manifest task fields = %+v, want task %s, wait 5000, and an explicit zero cap", m.TaskInfo, id)
	}

	if want := taskTestStart.Add(3*time.Minute + 5*time.Second); !m.WaitUntil.Equal(want) {
		t.Errorf("wait_until = %v, want %v: the wait starts with the pool", m.WaitUntil, want)
	}

	for i, rec := range m.Runs {
		meta, err := model.ReadMeta(filepath.Join(model.CaptureRoot(), rec.RunID))
		if err != nil {
			t.Fatalf("member %d meta: %v", i, err)
		}

		if meta.TaskID != "" || meta.TaskTool != "" || meta.ExcerptBytes != nil {
			t.Errorf("member %d carries task fields: %+v", i, meta.TaskInfo)
		}
	}

	restarted := newTaskRunLookup(clock.Now)

	again, ok := restarted.answer(id)
	if !ok || again.Status != taskCompleted {
		t.Fatalf("restarted lookup = %+v, %v; want the finished result", again, ok)
	}

	if got, want := poolNormalized(t, again.Result), poolNormalized(t, w.Result); got != want {
		t.Errorf("restarted result differs:\n restarted: %s\n live: %s", got, want)
	}

	if strings.Contains(resultText(again.Result), "No such file") {
		t.Errorf("the restarted result carries an excerpt the live one lacked:\n%s", resultText(again.Result))
	}
}

// TestRunManyTaskAutoWaitIsSizedAsTheSyncCallSizesIt covers wait_timeout_auto in a pool task. With a
// pool record of 200 seconds the wait is 300 seconds, which the result and the manifest both carry. It
// would catch a pool task that skipped the history lookup and used the 60 second default.
func TestRunManyTaskAutoWaitIsSizedAsTheSyncCallSizesIt(t *testing.T) {
	h := newStatsTestHistory(t)
	dir := canonicalTempDir(t)

	appendPoolTestRecord(t, h, dir, poolTestCommands, 1, 2, 200000)

	clock := &fakeClock{now: taskTestStart}
	in := runManyInput{Commands: poolTestCommands, Cwd: dir, Parallelism: 2, WaitTimeoutAuto: true}

	started := runManyStart(nil, runOrigin{}, in, 1, 2)(poolCall(poolTestCommands...), gateOutcome{}, taskStamp{TaskID: "t1", Now: clock.Now})

	waitForPool(t, started.Result)

	text := resultText(started.Result)
	if !strings.Contains(text, `"wait_timeout_ms_used":300000`) {
		t.Fatalf("result = %s, want a 300000 ms wait", text)
	}

	run, err := model.ReadTaskRun(runIDOf(t, text))
	if err != nil || run.Info() == nil || run.Info().WaitTimeoutMs != 300000 {
		t.Fatalf("pool record = %+v, %v; want a 300000 ms wait", run, err)
	}
}

// TestRunManyTaskRestartLookupIsWired covers the lookup's wiring for a pool, as the run test covers
// it for a command. A pool task the store dropped answers tasks/get from its manifest with no scan,
// and a fresh server over the same capture root finds it by a scan. Removing the registration at the
// pool's start fails the first, and the pool branch of the lookup fails the second.
func TestRunManyTaskRestartLookupIsWired(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")

	in := runManyInput{Commands: echoCommands("a", "b"), WaitTimeoutMs: 5000}
	e.real = runManyStart(newRunRegistry(), runOrigin{}, in, 1, 1)

	id := e.offer(poolCall(in.Commands...))
	answerAll(e, id, accept(map[string]any{"remember": rememberNo}))

	live := e.settled(id)
	if live.Status != taskCompleted || !strings.Contains(resultTextOf(live), `"succeeded":2`) {
		t.Fatalf("task = %q %q", live.Status, resultTextOf(live))
	}

	e.layer.store.mu.Lock()
	delete(e.layer.store.tasks, id)
	e.layer.store.mu.Unlock()

	e.ta.lookup.scan = func() (map[string]string, error) {
		t.Errorf("a pool task this server started needed a scan")

		return nil, nil
	}

	dropped := e.get(id)
	if dropped.Status != taskCompleted || poolNormalized(t, dropped.Result) != poolNormalized(t, live.Result) {
		t.Errorf("dropped task answered %q %q, want the live result", dropped.Status, resultTextOf(dropped))
	}

	restarted, _ := newTestLayer()
	newTaskApprovals(restarted, taskTestZone)

	w, err := restarted.get(context.Background(), nil, &taskIDParams{TaskID: id})
	if err != nil {
		t.Fatalf("fresh server tasks/get: %v", err)
	}

	if w.Status != taskCompleted || poolNormalized(t, w.Result) != poolNormalized(t, live.Result) {
		t.Errorf("fresh server answered %q %q, want the live result", w.Status, resultTextOf(w))
	}
}

// TestRunManyTaskStatusNamesThePool covers the status of a pool task that is working. It says a pool
// is starting, not a command, so the model reads the right noun.
func TestRunManyTaskStatusNamesThePool(t *testing.T) {
	e := newTaskEnv(t, "version: 1\n")
	e.block = make(chan struct{})

	id := e.offer(poolCall(echoCommands("a", "b")...))
	answerAll(e, id, accept(map[string]any{"remember": rememberNo}))

	<-e.entered

	if w := e.get(id); w.Status != taskWorking || !strings.Contains(w.StatusMessage, "The pool is starting") {
		t.Errorf("task = %q %q, want working with the pool starting", w.Status, w.StatusMessage)
	}

	close(e.block)
	e.settled(id)
}

// maxHeldResultBytes is the most memory a full store of the largest pool result may hold. The comment
// on maxTasks states the measured figure, and this bound keeps it from growing unnoticed.
const maxHeldResultBytes = 64 << 20

// TestHeldPoolResultSize measures the largest result a task can hold for a pool. The cap of held tasks
// is sized from it. The pool is the largest the tool allows: 500 runs of 100 distinct commands, every
// run failed, and the excerpt budget spent. The commands are a kilobyte each, since the argument
// list is the caller's and nothing else bounds it. A task holds the result twice, as structured
// content and as text.
func TestHeldPoolResultSize(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	const (
		commands = 100
		runs     = 500
	)

	arg := strings.Repeat("x", 1024)
	m := &model.PoolManifest{ID: "AAAAAA", OnError: "continue", Repeat: runs / commands, Parallelism: 1, StartedAt: taskTestStart}

	for i := range commands {
		m.Commands = append(m.Commands, []string{"echo", fmt.Sprintf("%03d", i), arg})
	}

	finished := taskTestStart.Add(time.Minute)
	m.FinishedAt = &finished

	exit := 1
	body := strings.Repeat("y", maxExcerptBytes)

	for i := range runs {
		id := fmt.Sprintf("M%05d", i)
		m.Runs = append(m.Runs, model.PoolRunRecord{Command: i % commands, RunID: id, Status: model.PoolRunFinished, ExitCode: &exit})

		dir := filepath.Join(model.CaptureRoot(), id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}

		for _, name := range []string{"stdout", "stderr"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatalf("writing %s: %v", name, err)
			}
		}
	}

	dir := filepath.Join(model.CaptureRoot(), "AAAAAA")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if err := model.WritePoolManifest(dir, m); err != nil {
		t.Fatalf("WritePoolManifest: %v", err)
	}

	summary, err := buildPoolSummary(dir, maxExcerptBytes)
	if err != nil {
		t.Fatalf("buildPoolSummary: %v", err)
	}

	res := toolResultOf(runManyOutput{ID: "AAAAAA", WaitTimeoutMsUsed: defaultWaitTimeoutMs, poolSummary: summary}, nil)

	size := len(res.StructuredContent.(json.RawMessage))
	for _, c := range res.Content {
		size += len(c.(*mcpsdk.TextContent).Text)
	}

	t.Logf("largest held pool result: %d bytes; %d held tasks: %d bytes", size, maxTasks, size*maxTasks)

	if size*maxTasks > maxHeldResultBytes {
		t.Errorf("a full store of the largest pool result holds %d bytes, want at most %d", size*maxTasks, maxHeldResultBytes)
	}
}
