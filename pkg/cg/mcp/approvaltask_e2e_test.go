package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

// teeTransport wraps the client's transport and reports the id of every task a response carries.
// go-sdk's CallToolResult drops taskId, so the raw response is the only place a test can read it.
type teeTransport struct {
	mcpsdk.Transport

	ids chan string
}

func (t *teeTransport) Connect(ctx context.Context) (mcpsdk.Connection, error) {
	conn, err := t.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}

	return &teeConn{Connection: conn, ids: t.ids}, nil
}

type teeConn struct {
	mcpsdk.Connection

	ids chan string
}

func (c *teeConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)

	if resp, ok := msg.(*jsonrpc.Response); ok && resp.Error == nil {
		var r struct {
			ResultType string `json:"resultType"`
			TaskID     string `json:"taskId"`
		}

		if json.Unmarshal(resp.Result, &r) == nil && r.ResultType == "task" && r.TaskID != "" {
			select {
			case c.ids <- r.TaskID:
			default:
			}
		}
	}

	return msg, err
}

// taskClient is a client that lists the tasks extension and follows a task by hand.
type taskClient struct {
	t   *testing.T
	cs  *mcpsdk.ClientSession
	ids chan string
}

func connectTaskClient(t *testing.T, g *gate, now func() time.Time) *taskClient {
	t.Helper()

	return connectTaskClientWith(t, g, now, nil)
}

// connectTaskClientWith is connectTaskClient with the supervisor identity the server checks before
// every spawn.
func connectTaskClientWith(t *testing.T, g *gate, now func() time.Time, supervisor *model.ExecIdentity) *taskClient {
	t.Helper()

	ctx := context.Background()
	server := mustServer(t)(newServer("test", time.Now(), "SESS", g, supervisor, withClock(now, taskTestZone)))

	serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	// A task result carries inputRequests of its own. The SDK's round-trip handling would try to
	// fulfil them as a retry's, where a task client follows the task instead.
	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client", Version: "0"}, &mcpsdk.ClientOptions{MultiRoundTrip: &mcpsdk.MultiRoundTripOptions{Disabled: true}})
	for _, m := range []string{"tasks/get", "tasks/cancel"} {
		if err := mcpsdk.AddSendingCustomMethod[*taskIDParams, *taskWire](client, m); err != nil {
			t.Fatalf("registering %s: %v", m, err)
		}
	}
	if err := mcpsdk.AddSendingCustomMethod[*taskUpdateParams, *taskAck](client, "tasks/update"); err != nil {
		t.Fatalf("registering tasks/update: %v", err)
	}

	ids := make(chan string, 4)

	cs, err := client.Connect(ctx, &teeTransport{Transport: clientTransport, ids: ids}, &mcpsdk.ClientSessionOptions{ProtocolVersion: protocolMultiRoundTrip})
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	return &taskClient{t: t, cs: cs, ids: ids}
}

// call makes a tools/call that lists the extension and returns the task id the server answered with.
func (c *taskClient) call(tool string, args map[string]any) string {
	c.t.Helper()

	caps := map[string]any{"elicitation": map[string]any{}, "extensions": map[string]any{tasksExtension: map[string]any{}}}

	if _, err := c.cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Meta: mcpsdk.Meta{mcpsdk.MetaKeyClientCapabilities: caps}, Name: tool, Arguments: args}); err != nil {
		c.t.Fatalf("CallTool: %v", err)
	}

	select {
	case id := <-c.ids:
		return id
	default:
		c.t.Fatalf("the call did not answer with a task")

		return ""
	}
}

func (c *taskClient) get(id string) *taskWire {
	c.t.Helper()

	w, err := mcpsdk.CallCustomMethod[*taskIDParams, *taskWire](context.Background(), c.cs, "tasks/get", &taskIDParams{TaskID: id})
	if err != nil {
		c.t.Fatalf("tasks/get: %v", err)
	}

	return w
}

func (c *taskClient) update(id string, answers map[string]*mcpsdk.ElicitResult) {
	c.t.Helper()

	responses := make(map[string]json.RawMessage, len(answers))
	for key, res := range answers {
		raw, err := json.Marshal(res)
		if err != nil {
			c.t.Fatalf("marshaling: %v", err)
		}

		responses[key] = raw
	}

	if _, err := mcpsdk.CallCustomMethod[*taskUpdateParams, *taskAck](context.Background(), c.cs, "tasks/update", &taskUpdateParams{TaskID: id, InputResponses: responses}); err != nil {
		c.t.Fatalf("tasks/update: %v", err)
	}
}

// follow answers every form of the first round the same way, then waits for the task to end.
func (c *taskClient) follow(id string, answer *mcpsdk.ElicitResult) *taskWire {
	c.t.Helper()

	w := c.get(id)
	if w.Status != taskInputRequired {
		c.t.Fatalf("first poll = %q, want input_required", w.Status)
	}

	answers := make(map[string]*mcpsdk.ElicitResult, len(w.InputRequests))
	for key := range w.InputRequests {
		answers[key] = answer
	}

	c.update(id, answers)

	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()

	timeout := time.After(15 * time.Second)

	for {
		select {
		case <-ticker.C:
			w = c.get(id)
			if w.Status != taskWorking && w.Status != taskInputRequired {
				return w
			}
		case <-timeout:
			c.t.Fatalf("task %s did not end", id)

			return nil
		}
	}
}

var volatileKeys = []string{"id", "duration_ms", "elapsed_ms", "history"}

// normalized reduces a result to what parity compares. Run ids, durations, and history differ
// between two real runs, so they are dropped. An error result keeps its text.
func normalized(t *testing.T, res *mcpsdk.CallToolResult) string {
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

		for _, k := range volatileKeys {
			delete(m, k)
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

type parityTest struct {
	Name    string
	Project string
	Command []string
	Args    map[string]any
	Answer  *mcpsdk.ElicitResult

	// Want is a substring both sides must carry.
	Want string

	WantFile string
}

var parityTests = []parityTest{
	{
		Name:    "accept",
		Command: []string{"echo", "hi"},
		Answer:  accept(map[string]any{"remember": rememberNo}),
		Want:    `"exit_code":0`,
	},
	{
		Name:    "decline",
		Command: []string{"echo", "hi"},
		Answer:  decline(),
		Want:    "declined at the approval prompt",
	},
	{
		Name:    "dismiss",
		Command: []string{"echo", "hi"},
		Answer:  cancel(),
		Want:    "dismissed without an answer",
	},
	{
		Name:     "remember",
		Command:  []string{"echo", "hi"},
		Answer:   accept(map[string]any{"remember": rememberProject, "rule": "[echo]"}),
		Want:     `"exit_code":0`,
		WantFile: "prefix: [echo]",
	},
	{
		Name:    "start error",
		Command: []string{"this-binary-does-not-exist-zzzz"},
		Answer:  accept(map[string]any{"remember": rememberNo}),
		Want:    "start_error",
	},
	{
		Name:    "wait false",
		Command: []string{"echo", "hi"},
		Args:    map[string]any{"wait": false},
		Answer:  accept(map[string]any{"remember": rememberNo}),
		Want:    `"started":true`,
	},
	{
		Name:    "timed out wait",
		Command: []string{"sleep", "2"},
		Args:    map[string]any{"wait_timeout_ms": 50},
		Answer:  accept(map[string]any{"remember": rememberNo}),
		Want:    `"timed_out":true`,
	},
}

// TestApprovalTaskResultParity covers the result a task delivers. For each case the same call runs
// twice against fresh gates: once through the synchronous input-requests flow with a real CallTool,
// and once as a task that a following client answers. The two results must match once run ids and
// durations are set aside. The sync side is a real call through the registered tool, so the table
// cannot agree with itself by construction. It would catch a task that returned a different shape
// for a decline, a start error, a call that did not wait, or a wait that timed out.
func TestApprovalTaskResultParity(t *testing.T) {
	for _, test := range parityTests {
		t.Run(test.Name, func(t *testing.T) {
			args := map[string]any{"command": test.Command}
			for k, v := range test.Args {
				args[k] = v
			}

			t.Setenv("TMPDIR", t.TempDir())

			syncRoot := t.TempDir()
			syncGate := newTestGateAt(t, syncRoot, "version: 1\n", false)
			script := &formScript{Approval: test.Answer}
			cs := connectGate(t, syncGate, protocolMultiRoundTrip, script.handle)

			syncRes, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "cg_run", Arguments: args})
			if err != nil {
				t.Fatalf("sync CallTool: %v", err)
			}

			waitForRun(t, syncRes)

			t.Setenv("TMPDIR", t.TempDir())

			taskRoot := t.TempDir()
			taskGate := newTestGateAt(t, taskRoot, "version: 1\n", false)
			clock := &fakeClock{now: taskTestStart}
			tc := connectTaskClient(t, taskGate, clock.Now)

			id := tc.call("cg_run", args)
			w := tc.follow(id, test.Answer)

			if w.Result == nil {
				t.Fatalf("task ended %q with no result: %+v", w.Status, w.Error)
			}

			waitForRun(t, w.Result)

			got, want := normalized(t, w.Result), normalized(t, syncRes)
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

// waitForRun blocks until the run a result names has ended, so a call that did not wait, or a wait
// that timed out, leaves no child writing into a directory the test is about to remove.
func waitForRun(t *testing.T, res *mcpsdk.CallToolResult) {
	t.Helper()

	if res == nil || res.IsError {
		return
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		return
	}

	var out struct {
		ID string `json:"id"`
	}

	if json.Unmarshal(raw, &out) != nil || out.ID == "" {
		return
	}

	if _, _, err := handleWait(context.Background(), nil, nil, waitInput{ID: out.ID, TimeoutMs: 15000}); err != nil {
		t.Errorf("waiting for run %s: %v", out.ID, err)
	}
}

var runIDPattern = regexp.MustCompile(`"id":"[A-Z0-9]+"`)

// TestApprovalTaskResultKeepsTheSDKsKeyOrder covers the bytes of a result, not its meaning. The SDK's
// tool wrapper writes structured content with sorted keys. A task's result must write the same
// bytes, or a client that diffs or hashes results sees two shapes for one call. The call here did not
// wait, so nothing in the result varies but the run id.
func TestApprovalTaskResultKeepsTheSDKsKeyOrder(t *testing.T) {
	args := map[string]any{"command": []string{"echo", "hi"}, "wait": false}
	answer := accept(map[string]any{"remember": rememberNo})

	t.Setenv("TMPDIR", t.TempDir())

	cs := connectGate(t, newTestGate(t, "version: 1\n", false), protocolMultiRoundTrip, (&formScript{Approval: answer}).handle)

	syncRes, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: "cg_run", Arguments: args})
	if err != nil {
		t.Fatalf("sync CallTool: %v", err)
	}

	waitForRun(t, syncRes)

	clock := &fakeClock{now: taskTestStart}
	tc := connectTaskClient(t, newTestGate(t, "version: 1\n", false), clock.Now)

	w := tc.follow(tc.call("cg_run", args), answer)
	if w.Result == nil {
		t.Fatalf("no result: %+v", w)
	}

	waitForRun(t, w.Result)

	raw := func(res *mcpsdk.CallToolResult) []string {
		structured, _ := json.Marshal(res.StructuredContent)

		return []string{runIDPattern.ReplaceAllString(string(structured), `"id":"X"`), runIDPattern.ReplaceAllString(resultText(res), `"id":"X"`)}
	}

	if got, want := raw(w.Result), raw(syncRes); !reflect.DeepEqual(got, want) {
		t.Errorf("bytes differ:\n task: %q\n sync: %q", got, want)
	}
}

// TestApprovalTaskWithoutTheExtensionBehavesAsBefore covers a client that does not list the
// extension. It gets the input-requests flow and the result it always got, with no task.
func TestApprovalTaskWithoutTheExtensionBehavesAsBefore(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	script := &formScript{Approval: accept(map[string]any{"remember": rememberNo})}
	cs := connectGate(t, newTestGate(t, "version: 1\n", false), protocolMultiRoundTrip, script.handle)

	out, refusal, err := callGated(t, cs, "cg_run", map[string]any{"command": []string{"echo", "hi"}})
	if err != nil || refusal != "" {
		t.Fatalf("cg_run: err=%v refusal=%q", err, refusal)
	}

	if out["exit_code"] != float64(0) || script.forms() != 1 {
		t.Errorf("out = %v, forms = %d; want the run and one prompt", out, script.forms())
	}
}

// TestApprovalTaskRunRecordNamesTheTask covers what a restart needs.
//
// The run an approved task starts records the task id, the instant its wait ends, and the wait it
// applied, in the same run record the synchronous call writes. The wait ends five seconds after the
// run starts, not after the call began, so a user who answered three minutes late still gets the full
// wait.
//
// A fresh lookup then rebuilds the finished result from the record alone. The test would catch a task
// that lost the link between a task and its run.
func TestApprovalTaskRunRecordNamesTheTask(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	clock := &fakeClock{now: taskTestStart}
	tc := connectTaskClient(t, newTestGate(t, "version: 1\n", false), clock.Now)

	id := tc.call("cg_run", map[string]any{"command": []string{"echo", "hi"}, "wait_timeout_ms": 5000})

	clock.Advance(3 * time.Minute)

	w := tc.follow(id, accept(map[string]any{"remember": rememberNo}))

	if w.Status != taskCompleted {
		t.Fatalf("task = %q: %+v", w.Status, w.Error)
	}

	restarted := newTaskRunLookup(clock.Now)

	again, ok := restarted.answer(id)
	if !ok || again.Status != taskCompleted {
		t.Fatalf("restarted lookup = %+v, %v; want the finished result", again, ok)
	}

	if got, want := normalizedResult(t, again.Result), normalizedResult(t, w.Result); got != want {
		t.Errorf("restarted result differs:\n restarted: %s\n live: %s", got, want)
	}

	entries, err := os.ReadDir(filepath.Join(os.TempDir(), "cg"))
	if err != nil || len(entries) == 0 {
		t.Fatalf("no run directory: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(os.TempDir(), "cg", entries[0].Name(), "meta.json"))
	if err != nil {
		t.Fatalf("reading meta.json: %v", err)
	}

	for _, want := range []string{`"task_id": "` + id + `"`, `"wait_until": "2026-12-21T12:03:05Z"`, `"wait_timeout_ms": 5000`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("meta.json lacks %s:\n%s", want, raw)
		}
	}
}

func normalizedResult(t *testing.T, res *mcpsdk.CallToolResult) string {
	t.Helper()

	return fmt.Sprint(normalized(t, res))
}
