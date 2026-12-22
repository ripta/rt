package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var errFellThrough = errors.New("fell through to the tool handler")

func fellThrough(context.Context, string, mcpsdk.Request) (mcpsdk.Result, error) {
	return nil, errFellThrough
}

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

// probeCall builds a call to the probe tool. withTasks lists the tasks extension in the request's
// client capabilities, as a 2026-07-28 client does per request.
func probeCall(t *testing.T, in taskProbeInput, withTasks bool) *mcpsdk.CallToolRequest {
	t.Helper()

	args, err := json.Marshal(in)
	if err != nil {
		t.Fatalf("marshaling arguments: %v", err)
	}

	params := &mcpsdk.CallToolParamsRaw{Name: taskProbeTool, Arguments: args}
	if withTasks {
		caps := map[string]any{"extensions": map[string]any{tasksExtension: map[string]any{}}}
		params.Meta = mcpsdk.Meta{mcpsdk.MetaKeyClientCapabilities: caps}
	}

	return &mcpsdk.CallToolRequest{Params: params}
}

// startProbeTask creates a task through the middleware and returns its id.
func startProbeTask(t *testing.T, p *taskProbe, in taskProbeInput) string {
	t.Helper()

	res, err := p.middleware(fellThrough)(context.Background(), "tools/call", probeCall(t, in, true))
	if err != nil {
		t.Fatalf("tools/call: %v", err)
	}

	created := assertWire(t, "CreateTaskResult", res)
	if created["resultType"] != "task" {
		t.Fatalf("resultType = %v, want task", created["resultType"])
	}

	return created["taskId"].(string)
}

func getProbeTask(t *testing.T, p *taskProbe, id string) map[string]any {
	t.Helper()

	w, err := p.get(context.Background(), nil, &taskIDParams{TaskID: id})
	if err != nil {
		t.Fatalf("tasks/get: %v", err)
	}

	return assertWire(t, "GetTaskResult", w)
}

func answerProbeTask(t *testing.T, p *taskProbe, id, action string) {
	t.Helper()

	raw, err := json.Marshal(mcpsdk.ElicitResult{Action: action, Content: map[string]any{"note": "hi"}})
	if err != nil {
		t.Fatalf("marshaling answer: %v", err)
	}

	ack, err := p.update(context.Background(), nil, &taskUpdateParams{TaskID: id, InputResponses: map[string]json.RawMessage{taskProbeKey(1): raw}})
	if err != nil {
		t.Fatalf("tasks/update: %v", err)
	}

	assertWire(t, "UpdateTaskResult", ack)
}

// taskProbeTest is one task lifecycle: the case, how far the clock moves before the client answers,
// and the status and log line that must follow.
type taskProbeTest struct {
	Name       string
	Case       string
	Answer     string
	AnswerAt   time.Duration
	PollAt     time.Duration
	WantStatus string
	WantText   string
	WantEvent  string
}

var taskProbeTests = []taskProbeTest{
	{
		Name: "an unanswered task still asks before its deadline", Case: taskCaseFail,
		PollAt: 19 * time.Second, WantStatus: taskInputRequired, WantText: "cg task probe",
	},
	{
		Name: "an unanswered task fails at its deadline", Case: taskCaseFail,
		PollAt: 20 * time.Second, WantStatus: taskFailed, WantText: "no answer to the form within 20s; nothing ran",
		WantEvent: "deadline",
	},
	{
		Name: "an unanswered task can be cancelled by the server instead", Case: taskCaseCancel,
		PollAt: 20 * time.Second, WantStatus: taskCancelled, WantText: "cancelled the task after 20s",
	},
	{
		Name: "an answer before the deadline completes the task", Case: taskCaseFail,
		Answer: "accept", AnswerAt: 5 * time.Second, PollAt: 30 * time.Second, WantStatus: taskCompleted,
		WantText: `answered \"accept\"`,
	},
	{
		Name: "an answer after the deadline is logged and ignored", Case: taskCaseFail,
		Answer: "decline", AnswerAt: 25 * time.Second, PollAt: 30 * time.Second, WantStatus: taskFailed,
		WantText: "no answer to the form", WantEvent: "late answer for [approval-1] ignored",
	},
	{
		Name: "the answer case never expires", Case: taskCaseAnswer,
		PollAt: 10 * time.Minute, WantStatus: taskInputRequired, WantText: "cg task probe",
	},
	{
		Name: "the complete case works without a form", Case: taskCaseComplete,
		PollAt: 20 * time.Second, WantStatus: taskCompleted, WantText: "completed after 20s with no form",
	},
}

// TestTaskProbeLifecycle proves each case's status sequence on the wire, validated against the
// extension's schema. It would catch a probe that reports the wrong status at its deadline, or that
// lets a late answer revive a task that already ended. It cannot prove how a real client renders
// any of it.
func TestTaskProbeLifecycle(t *testing.T) {
	for _, test := range taskProbeTests {
		t.Run(test.Name, func(t *testing.T) {
			clock := &fakeClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
			p := newTaskProbe(clock.Now)

			id := startProbeTask(t, p, taskProbeInput{Case: test.Case})

			if test.Answer != "" {
				clock.Advance(test.AnswerAt)
				answerProbeTask(t, p, id, test.Answer)
			}

			clock.Advance(test.PollAt - test.AnswerAt)
			task := getProbeTask(t, p, id)

			if task["status"] != test.WantStatus {
				t.Fatalf("status = %v, want %s\n%v", task["status"], test.WantStatus, task)
			}

			data, err := json.Marshal(task)
			if err != nil {
				t.Fatalf("marshaling task: %v", err)
			}
			if !strings.Contains(string(data), test.WantText) {
				t.Errorf("task = %s, want it to contain %q", data, test.WantText)
			}

			if test.WantEvent != "" && !logMentions(p, test.WantEvent) {
				t.Errorf("log = %+v, want an event mentioning %q", p.events, test.WantEvent)
			}
		})
	}
}

func logMentions(p *taskProbe, text string) bool {
	for _, e := range p.events {
		if strings.Contains(e.Method+" "+e.Detail, text) {
			return true
		}
	}

	return false
}

// TestTaskProbeNeedsTheExtension proves the probe creates a task only for a request that lists the
// tasks extension. Answering a client that cannot follow a task would fail its call outright.
func TestTaskProbeNeedsTheExtension(t *testing.T) {
	p := newTaskProbe(time.Now)

	_, err := p.middleware(fellThrough)(context.Background(), "tools/call", probeCall(t, taskProbeInput{}, false))
	if !errors.Is(err, errFellThrough) {
		t.Fatalf("err = %v, want the call left to the tool handler", err)
	}

	_, err = p.middleware(fellThrough)(context.Background(), "tools/call", probeCall(t, taskProbeInput{Case: taskCaseLog}, true))
	if !errors.Is(err, errFellThrough) {
		t.Fatalf("log case: err = %v, want the call left to the tool handler", err)
	}
}

// TestTaskProbeCancel proves a client's tasks/cancel ends a waiting task, and that cancelling a task
// that already ended leaves its status alone.
func TestTaskProbeCancel(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	p := newTaskProbe(clock.Now)

	waiting := startProbeTask(t, p, taskProbeInput{Case: taskCaseAnswer})
	ack, err := p.cancel(context.Background(), nil, &taskIDParams{TaskID: waiting})
	if err != nil {
		t.Fatalf("tasks/cancel: %v", err)
	}
	assertWire(t, "CancelTaskResult", ack)

	if got := getProbeTask(t, p, waiting)["status"]; got != taskCancelled {
		t.Errorf("waiting task status = %v, want cancelled", got)
	}

	failed := startProbeTask(t, p, taskProbeInput{Case: taskCaseFail, AfterSeconds: 1})
	clock.Advance(time.Second)
	if _, err := p.cancel(context.Background(), nil, &taskIDParams{TaskID: failed}); err != nil {
		t.Fatalf("tasks/cancel: %v", err)
	}

	if got := getProbeTask(t, p, failed)["status"]; got != taskFailed {
		t.Errorf("ended task status = %v, want failed", got)
	}
}

// TestTaskProbeUnknownTask proves an unknown id gets the invalid-params error Claude Code reads as
// an unknown task, over a real connection, and that the server advertises the extension.
func TestTaskProbeUnknownTask(t *testing.T) {
	ctx := context.Background()
	server := mustServer(t)(newServer("test", time.Now(), "SESS", &gate{blindlyAllow: true}, nil))

	serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client", Version: "0"}, nil)
	if err := mcpsdk.AddSendingCustomMethod[*taskIDParams, *taskWire](client, "tasks/get"); err != nil {
		t.Fatalf("registering tasks/get: %v", err)
	}

	cs, err := client.Connect(ctx, clientTransport, &mcpsdk.ClientSessionOptions{ProtocolVersion: protocolMultiRoundTrip})
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	if _, ok := cs.InitializeResult().Capabilities.Extensions[tasksExtension]; !ok {
		t.Errorf("server capabilities = %+v, want the tasks extension", cs.InitializeResult().Capabilities)
	}

	_, err = mcpsdk.CallCustomMethod[*taskIDParams, *taskWire](context.Background(), cs, "tasks/get", &taskIDParams{TaskID: "nope"})

	var wire *jsonrpc.Error
	if !errors.As(err, &wire) || wire.Code != jsonrpc.CodeInvalidParams {
		t.Fatalf("err = %v, want code %d", err, jsonrpc.CodeInvalidParams)
	}
}

// TestTaskProbeWithoutTasksReportsWhy proves a probe call that gets no task says so, and names the
// extensions the request carried, so a live run shows why Claude Code did not get a task.
func TestTaskProbeWithoutTasksReportsWhy(t *testing.T) {
	cs := connectGateWith(t, &gate{blindlyAllow: true}, protocolMultiRoundTrip, nil)

	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: taskProbeTool, Arguments: map[string]any{"case": "fail"}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshaling output: %v", err)
	}

	var out taskProbeOutput
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decoding output: %v", err)
	}

	if out.TaskCreated || !strings.Contains(out.Note, "do not list the "+tasksExtension) {
		t.Errorf("output = %+v, want no task and the reason", out)
	}
}

// TestTaskProbeAnswersInParts proves a task with several forms stays waiting until every form is
// answered, lists only the forms still outstanding, and logs how many keys each update carried. The
// log is what the live run reads to learn whether a client answers forms together or one at a time.
func TestTaskProbeAnswersInParts(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	p := newTaskProbe(clock.Now)

	id := startProbeTask(t, p, taskProbeInput{Case: taskCaseAnswer, Requests: 3})

	first := getProbeTask(t, p, id)
	if got := len(first["inputRequests"].(map[string]any)); got != 3 {
		t.Fatalf("outstanding forms = %d, want 3", got)
	}

	answerKeys(t, p, id, taskProbeKey(2))

	second := getProbeTask(t, p, id)
	if second["status"] != taskInputRequired {
		t.Fatalf("status after one answer = %v, want input_required", second["status"])
	}
	outstanding := second["inputRequests"].(map[string]any)
	if _, ok := outstanding[taskProbeKey(2)]; ok || len(outstanding) != 2 {
		t.Fatalf("outstanding = %v, want forms 1 and 3", outstanding)
	}

	answerKeys(t, p, id, taskProbeKey(1), taskProbeKey(3), taskProbeKey(2))

	if got := getProbeTask(t, p, id)["status"]; got != taskCompleted {
		t.Fatalf("status = %v, want completed", got)
	}

	for _, want := range []string{"1 key(s) in this update", "3 key(s) in this update", "approval-2 ignored: not outstanding"} {
		if !logMentions(p, want) {
			t.Errorf("log = %+v, want an event mentioning %q", p.events, want)
		}
	}
}

// answerKeys accepts the named forms in one update.
func answerKeys(t *testing.T, p *taskProbe, id string, keys ...string) {
	t.Helper()

	raw, err := json.Marshal(mcpsdk.ElicitResult{Action: "accept", Content: map[string]any{"note": "hi"}})
	if err != nil {
		t.Fatalf("marshaling answer: %v", err)
	}

	responses := map[string]json.RawMessage{}
	for _, key := range keys {
		responses[key] = raw
	}

	if _, err := p.update(context.Background(), nil, &taskUpdateParams{TaskID: id, InputResponses: responses}); err != nil {
		t.Fatalf("tasks/update: %v", err)
	}
}

// TestTaskProbeTTL proves the task carries the ttl_ms the call asked for, and null otherwise. A live
// run uses it to see which ttlMs values an older Claude Code build reads.
func TestTaskProbeTTL(t *testing.T) {
	p := newTaskProbe(time.Now)

	ttl := int64(60000)
	withTTL := startProbeTask(t, p, taskProbeInput{Case: taskCaseAnswer, TTLMs: &ttl})
	if got := getProbeTask(t, p, withTTL)["ttlMs"]; got != float64(ttl) {
		t.Errorf("ttlMs = %v, want %d", got, ttl)
	}

	withoutTTL := startProbeTask(t, p, taskProbeInput{Case: taskCaseAnswer})
	if got, ok := getProbeTask(t, p, withoutTTL)["ttlMs"]; !ok || got != nil {
		t.Errorf("ttlMs = %v (present %v), want null", got, ok)
	}
}

// TestTaskProbeWorkingStaysUntilCancelled proves the working case never ends on its own, so a live
// run sees a tasks/cancel only when the client sends one.
func TestTaskProbeWorkingStaysUntilCancelled(t *testing.T) {
	clock := &fakeClock{now: time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)}
	p := newTaskProbe(clock.Now)

	id := startProbeTask(t, p, taskProbeInput{Case: taskCaseWorking})

	clock.Advance(time.Hour)
	if got := getProbeTask(t, p, id)["status"]; got != taskWorking {
		t.Fatalf("status after an hour = %v, want working", got)
	}

	ack, err := p.cancel(context.Background(), nil, &taskIDParams{TaskID: id})
	if err != nil {
		t.Fatalf("tasks/cancel: %v", err)
	}
	assertWire(t, "CancelTaskResult", ack)

	if got := getProbeTask(t, p, id)["status"]; got != taskCancelled {
		t.Errorf("status after cancel = %v, want cancelled", got)
	}

	if !logMentions(p, "tasks/cancel") {
		t.Errorf("log = %+v, want the cancel", p.events)
	}
}

// TestTaskProbeAddsAKeyAfterAnUpdate proves the addkey case keeps the task waiting after its first
// forms are answered, and lists one fresh key. A live run reads it to learn whether Claude Code shows
// a key that first appears after a tasks/update.
func TestTaskProbeAddsAKeyAfterAnUpdate(t *testing.T) {
	p := newTaskProbe(time.Now)

	id := startProbeTask(t, p, taskProbeInput{Case: taskCaseAddKey})
	answerKeys(t, p, id, taskProbeKey(1))

	task := getProbeTask(t, p, id)
	if task["status"] != taskInputRequired {
		t.Fatalf("status = %v, want input_required", task["status"])
	}

	outstanding := task["inputRequests"].(map[string]any)
	if _, ok := outstanding[taskProbeKey(2)]; !ok || len(outstanding) != 1 {
		t.Fatalf("outstanding = %v, want only %s", outstanding, taskProbeKey(2))
	}

	answerKeys(t, p, id, taskProbeKey(2))

	if got := getProbeTask(t, p, id)["status"]; got != taskCompleted {
		t.Errorf("status = %v, want completed after the fresh key is answered", got)
	}
}

// TestTaskProbeLogsClientCapabilities proves a task call's full per-request capabilities reach the log
// as the client sent them, fields the typed capabilities drop included. It also proves the log file
// gets each event, so a restarted server leaves the earlier server's events to read.
func TestTaskProbeLogsClientCapabilities(t *testing.T) {
	p := newTaskProbe(time.Now)
	p.logPath = filepath.Join(t.TempDir(), "probe.jsonl")

	call := probeCall(t, taskProbeInput{Case: taskCaseAnswer}, true)
	caps := call.Params.Meta[mcpsdk.MetaKeyClientCapabilities].(map[string]any)
	caps["surface"] = map[string]any{"name": "terminal"}

	if _, err := p.middleware(fellThrough)(context.Background(), "tools/call", call); err != nil {
		t.Fatalf("tools/call: %v", err)
	}

	for name, events := range map[string][]taskEvent{"memory": p.events, "file": readProbeLog(t, p.logPath)} {
		if len(events) != 1 {
			t.Fatalf("%s log has %d events, want 1", name, len(events))
		}

		var got map[string]any
		if err := json.Unmarshal(events[0].Caps, &got); err != nil {
			t.Fatalf("%s log caps %q: %v", name, events[0].Caps, err)
		}

		if _, ok := got["surface"]; !ok {
			t.Errorf("%s log caps = %v, want the surface field kept", name, got)
		}
		if _, ok := got["extensions"]; !ok {
			t.Errorf("%s log caps = %v, want the extensions kept", name, got)
		}

		if !strings.Contains(string(events[0].Meta), mcpsdk.MetaKeyClientCapabilities) {
			t.Errorf("%s log meta = %s, want the whole _meta", name, events[0].Meta)
		}
	}
}

func readProbeLog(t *testing.T, path string) []taskEvent {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading probe log: %v", err)
	}

	var events []taskEvent
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var e taskEvent
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			t.Fatalf("decoding log line %q: %v", line, err)
		}

		events = append(events, e)
	}

	return events
}

// TestTaskProbeSyncAsksPastTheCap proves the sync case returns more input requests than Claude Code's
// 16-key cap on a task, with no task, and that every answer comes back on the retry. A live run reads
// how many forms Claude Code shows for it.
func TestTaskProbeSyncAsksPastTheCap(t *testing.T) {
	const forms = 18

	var asked atomic.Int32

	cs := connectElicitProbe(t, protocolMultiRoundTrip, func(context.Context, *mcpsdk.ElicitRequest) (*mcpsdk.ElicitResult, error) {
		asked.Add(1)
		return &mcpsdk.ElicitResult{Action: "accept", Content: map[string]any{"note": "hi"}}, nil
	})

	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{Name: taskProbeTool, Arguments: map[string]any{"case": taskCaseSync, "requests": forms}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshaling output: %v", err)
	}

	var out taskProbeOutput
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decoding output: %v", err)
	}

	if got := asked.Load(); got != forms {
		t.Errorf("forms asked = %d, want %d", got, forms)
	}
	if want := fmt.Sprintf("%d of %d form(s) answered", forms, forms); !strings.Contains(out.Note, want) {
		t.Errorf("note = %q, want it to contain %q", out.Note, want)
	}
}

// TestTaskProbeRejectsMoreThanTheMaxForms proves a count past the probe's range is an error, not a
// silent clamp.
func TestTaskProbeRejectsMoreThanTheMaxForms(t *testing.T) {
	if _, err := taskProbeArgs(taskProbeInput{Case: taskCaseSync, Requests: taskProbeMaxRequests + 1}); err == nil {
		t.Fatal("err = nil, want a range error")
	}
}

// TestServerLogsItsStartToTheProbeFile proves a server built with a probe log file writes a start line,
// so a run that restarts the server can tell the new server from silence.
func TestServerLogsItsStartToTheProbeFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "probe.jsonl")

	_ = mustServer(t)(newServer("test", time.Now(), "SESS", &gate{blindlyAllow: true}, nil, withTaskProbeLog(path)))

	events := readProbeLog(t, path)
	if len(events) != 1 || events[0].Method != "server" || !strings.Contains(events[0].Detail, fmt.Sprintf("pid %d", os.Getpid())) {
		t.Errorf("events = %+v, want one server start line carrying the pid", events)
	}
}
