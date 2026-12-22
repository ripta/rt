package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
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

// tasksExtension names the MCP tasks extension. A client that can follow a task lists it under
// extensions in its per-request capabilities, and a server that may answer with one lists it in its
// own capabilities.
//
// See https://github.com/modelcontextprotocol/ext-tasks/blob/main/specification/2026-07-28/tasks.md
const tasksExtension = "io.modelcontextprotocol/tasks"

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

const (
	taskWorking       = "working"
	taskInputRequired = "input_required"
	taskCompleted     = "completed"
	taskFailed        = "failed"
	taskCancelled     = "cancelled"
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
	Caps json.RawMessage `json:"caps,omitempty"`
	Meta json.RawMessage `json:"meta,omitempty"`
}

// probeTask is one task the probe created. A deadline-driven status change is applied lazily, when
// a request next reads the task, so the probe needs no timers.
type probeTask struct {
	ID        string
	Case      string
	Message   string
	After     time.Duration
	CreatedAt time.Time
	UpdatedAt time.Time
	Status    string
	Requests  int
	TTLMs     *int64
	Answers   map[string]*mcpsdk.ElicitResult
	Note      string

	// Added is set once an addkey task has asked its extra form.
	Added bool
}

// taskProbe holds the probe's tasks and its event log. now is injected so tests drive the deadline.
type taskProbe struct {
	mu     sync.Mutex
	now    func() time.Time
	tasks  map[string]*probeTask
	events []taskEvent

	// logPath, when set, receives every event as a JSON line. The in-memory log dies with the server,
	// so a run that restarts the server reads the file instead.
	logPath string
}

func newTaskProbe(now func() time.Time) *taskProbe {
	return &taskProbe{now: now, tasks: map[string]*probeTask{}}
}

// taskWire is a task as the extension puts it on the wire. As the result of tools/call it carries
// resultType "task". As the result of tasks/get it carries resultType "complete" and the fields its
// status needs.
type taskWire struct {
	mcpsdk.ResultBase

	ResultType     string                      `json:"resultType"`
	TaskID         string                      `json:"taskId"`
	Status         string                      `json:"status"`
	StatusMessage  string                      `json:"statusMessage,omitempty"`
	CreatedAt      string                      `json:"createdAt"`
	LastUpdatedAt  string                      `json:"lastUpdatedAt"`
	TTLMs          *int64                      `json:"ttlMs"`
	PollIntervalMs int                         `json:"pollIntervalMs,omitempty"`
	InputRequests  map[string]taskInputRequest `json:"inputRequests,omitempty"`
	Result         *mcpsdk.CallToolResult      `json:"result,omitempty"`
	Error          *taskError                  `json:"error,omitempty"`
}

// taskInputRequest is one request in a task's inputRequests map.
type taskInputRequest struct {
	Method string               `json:"method"`
	Params *mcpsdk.ElicitParams `json:"params"`
}

// taskError is the JSON-RPC error object a failed task carries.
type taskError struct {
	Code    int64  `json:"code"`
	Message string `json:"message"`
}

type taskIDParams struct {
	mcpsdk.ParamsBase

	TaskID string `json:"taskId"`
}

type taskUpdateParams struct {
	mcpsdk.ParamsBase

	TaskID         string                     `json:"taskId"`
	InputResponses map[string]json.RawMessage `json:"inputResponses"`
}

// taskAck is the empty result of tasks/update and tasks/cancel.
type taskAck struct {
	mcpsdk.ResultBase

	ResultType string `json:"resultType"`
}

func registerTaskTest(s *mcpsdk.Server, p *taskProbe) error {
	addTool(s, &mcpsdk.Tool{
		Name:        taskProbeTool,
		Description: "Diagnostic: answer this call with an MCP task (tasks extension) whose form waits on the user, to observe how the client follows the task and what it does with the form when the task ends unanswered. Cases: answer, fail, cancel, complete, working, addkey, sync (input requests with no task), and log, which returns every request and status change the probe saw. It runs nothing.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in taskProbeInput) (*mcpsdk.CallToolResult, taskProbeOutput, error) {
		res, out := p.untasked(req, in)

		return res, out, nil
	})

	s.AddReceivingMiddleware(p.middleware)

	if err := mcpsdk.AddReceivingCustomMethod(s, "tasks/get", p.get); err != nil {
		return err
	}
	if err := mcpsdk.AddReceivingCustomMethod(s, "tasks/update", p.update); err != nil {
		return err
	}

	return mcpsdk.AddReceivingCustomMethod(s, "tasks/cancel", p.cancel)
}

// middleware answers a call to the probe tool with a task when the client can follow one. Every
// other call, and a probe call that gets no task, falls through to the normal handler.
func (p *taskProbe) middleware(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		call, ok := req.(*mcpsdk.CallToolRequest)
		if method != "tools/call" || !ok || call.Params == nil || call.Params.Name != taskProbeTool {
			return next(ctx, method, req)
		}

		var in taskProbeInput
		if len(call.Params.Arguments) > 0 {
			if err := json.Unmarshal(call.Params.Arguments, &in); err != nil {
				return next(ctx, method, req)
			}
		}

		spec, err := taskProbeArgs(in)
		if err != nil || spec.Case == taskCaseLog || spec.Case == taskCaseSync || !clientFollowsTasks(call) {
			return next(ctx, method, req)
		}

		return p.create(spec, clientMeta(call))
	}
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

	return taskProbeSpec{Case: kase, After: time.Duration(after) * time.Second, Requests: requests, Message: in.Message, TTLMs: in.TTLMs}, nil
}

// clientFollowsTasks reports whether the call's per-request capabilities list the tasks extension.
// The extension rides each request at protocol 2026-07-28 and later, so the session's initialize
// capabilities are not consulted.
func clientFollowsTasks(req *mcpsdk.CallToolRequest) bool {
	caps := req.ClientCapabilities()
	if caps == nil {
		return false
	}

	_, ok := caps.Extensions[tasksExtension]

	return ok
}

// callMeta holds what a call's _meta says about the client, as the client sent it, so the log shows
// fields go-sdk's typed capabilities drop.
type callMeta struct {
	Caps json.RawMessage
	Meta json.RawMessage
}

func clientMeta(req *mcpsdk.CallToolRequest) callMeta {
	var m callMeta

	meta := req.Params.GetMeta()
	if raw, ok := meta[mcpsdk.MetaKeyClientCapabilities]; ok {
		m.Caps, _ = json.Marshal(raw)
	}
	if len(meta) > 0 {
		m.Meta, _ = json.Marshal(meta)
	}

	return m
}

func (m callMeta) event(e taskEvent) taskEvent {
	e.Caps, e.Meta = m.Caps, m.Meta

	return e
}

// untasked is the tool's own answer: the event log for the log case, the input requests for the sync
// case, or else why the call got no task, with what the request carried.
func (p *taskProbe) untasked(req *mcpsdk.CallToolRequest, in taskProbeInput) (*mcpsdk.CallToolResult, taskProbeOutput) {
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

	p.mu.Lock()
	defer p.mu.Unlock()

	switch spec.Case {
	case taskCaseLog:
		p.settleAll()
		out.Events = slices.Clone(p.events)

		return nil, out

	case taskCaseSync:
		return p.synchronous(req, spec, out)
	}

	out.Note = fmt.Sprintf("no task: the request's client capabilities do not list the %s extension", tasksExtension)
	p.record(clientMeta(req).event(taskEvent{Method: "tools/call", Detail: out.Note}))

	return nil, out
}

// synchronous asks the sync case's forms as input requests, with no task. The retry that carries the
// answers reports which forms came back. The caller holds p.mu.
func (p *taskProbe) synchronous(req *mcpsdk.CallToolRequest, spec taskProbeSpec, out taskProbeOutput) (*mcpsdk.CallToolResult, taskProbeOutput) {
	message := spec.Message
	if message == "" {
		message = taskProbeDefaultMessage
	}

	answers := req.Params.InputResponses
	if req.Params.RequestState != taskCaseSync {
		irs := make(mcpsdk.InputRequestMap, spec.Requests)
		for i := 1; i <= spec.Requests; i++ {
			irs[taskProbeKey(i)] = taskProbeForm(message, i, spec.Requests)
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

func (p *taskProbe) create(spec taskProbeSpec, meta callMeta) (mcpsdk.Result, error) {
	id, err := newTaskID()
	if err != nil {
		return nil, fmt.Errorf("creating task id: %w", err)
	}

	message := spec.Message
	if message == "" {
		message = taskProbeDefaultMessage
	}

	now := p.now()
	t := &probeTask{ID: id, Case: spec.Case, Message: message, After: spec.After, CreatedAt: now, UpdatedAt: now, Status: taskInputRequired, Requests: spec.Requests, TTLMs: spec.TTLMs, Answers: map[string]*mcpsdk.ElicitResult{}}
	if spec.Case == taskCaseComplete || spec.Case == taskCaseWorking {
		t.Status = taskWorking
		t.Requests = 0
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.tasks[id] = t
	p.record(meta.event(taskEvent{Method: "tools/call", TaskID: id, Status: t.Status, Detail: fmt.Sprintf("created for case %s, deadline %s, %d form(s)", spec.Case, spec.After, t.Requests)}))

	w := t.wire()
	w.ResultType = "task"

	return w, nil
}

func (p *taskProbe) get(ctx context.Context, ss *mcpsdk.ServerSession, params *taskIDParams) (*taskWire, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	t, ok := p.tasks[params.TaskID]
	if !ok {
		p.record(taskEvent{Method: "tasks/get", TaskID: params.TaskID, Detail: "unknown task"})
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "unknown task " + params.TaskID}
	}

	p.settle(t)
	p.record(taskEvent{Method: "tasks/get", TaskID: t.ID, Status: t.Status})

	w := t.wire()
	w.ResultType = "complete"

	return w, nil
}

// update records the answers to the task's forms, and completes the task once every form is
// answered. Each update is logged with the keys it carried, which shows whether the client sends the
// answers together or one form at a time. An answer that arrives after the task ended is logged and
// ignored, as the extension says: it is the evidence that the client left the form open.
func (p *taskProbe) update(ctx context.Context, ss *mcpsdk.ServerSession, params *taskUpdateParams) (*taskAck, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	ack := &taskAck{ResultType: "complete"}

	t, ok := p.tasks[params.TaskID]
	if !ok {
		p.record(taskEvent{Method: "tasks/update", TaskID: params.TaskID, Detail: "unknown task"})
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "unknown task " + params.TaskID}
	}

	p.settle(t)

	keys := slices.Sorted(maps.Keys(params.InputResponses))

	if t.Status != taskInputRequired {
		p.record(taskEvent{Method: "tasks/update", TaskID: t.ID, Status: t.Status, Detail: fmt.Sprintf("late answer for %v ignored: the task already ended", keys)})
		return ack, nil
	}

	var notes []string
	for _, key := range keys {
		if !t.outstanding(key) {
			notes = append(notes, key+" ignored: not outstanding")
			continue
		}

		var res mcpsdk.ElicitResult
		if err := json.Unmarshal(params.InputResponses[key], &res); err != nil {
			notes = append(notes, fmt.Sprintf("%s undecodable: %v", key, err))
			continue
		}

		t.Answers[key] = &res
		notes = append(notes, fmt.Sprintf("%s %q", key, res.Action))
	}

	if len(t.Answers) == t.Requests {
		if t.Case == taskCaseAddKey && !t.Added {
			t.Added = true
			t.Requests++
			p.record(taskEvent{Method: "tasks/update", TaskID: t.ID, Status: t.Status, Detail: fmt.Sprintf("asking a fresh key, %s", taskProbeKey(t.Requests))})
		} else {
			t.Status = taskCompleted
			t.UpdatedAt = p.now()
		}
	}
	p.record(taskEvent{Method: "tasks/update", TaskID: t.ID, Status: t.Status, Detail: fmt.Sprintf("%d key(s) in this update: %s; %d of %d answered", len(keys), strings.Join(notes, ", "), len(t.Answers), t.Requests)})

	return ack, nil
}

func (p *taskProbe) cancel(ctx context.Context, ss *mcpsdk.ServerSession, params *taskIDParams) (*taskAck, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	t, ok := p.tasks[params.TaskID]
	if !ok {
		p.record(taskEvent{Method: "tasks/cancel", TaskID: params.TaskID, Detail: "unknown task"})
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "unknown task " + params.TaskID}
	}

	p.settle(t)
	if !t.terminal() {
		t.Status = taskCancelled
		t.Note = "cancelled at the client's request"
		t.UpdatedAt = p.now()
	}
	p.record(taskEvent{Method: "tasks/cancel", TaskID: t.ID, Status: t.Status})

	return &taskAck{ResultType: "complete"}, nil
}

// settle applies a passed deadline. The caller holds p.mu.
func (p *taskProbe) settle(t *probeTask) {
	if t.terminal() || t.Case == taskCaseAnswer || t.Case == taskCaseWorking || t.Case == taskCaseAddKey {
		return
	}

	deadline := t.CreatedAt.Add(t.After)
	if p.now().Before(deadline) {
		return
	}

	switch t.Case {
	case taskCaseFail:
		t.Status = taskFailed
		t.Note = fmt.Sprintf("no answer to the form within %s; nothing ran", t.After)
	case taskCaseCancel:
		t.Status = taskCancelled
		t.Note = fmt.Sprintf("the server cancelled the task after %s without an answer", t.After)
	case taskCaseComplete:
		t.Status = taskCompleted
	}
	t.UpdatedAt = deadline

	p.record(taskEvent{At: deadline, Method: "deadline", TaskID: t.ID, Status: t.Status, Detail: t.Note})
}

// settleAll applies every passed deadline, so the log shows them even when no client polled since.
func (p *taskProbe) settleAll() {
	for _, t := range p.tasks {
		p.settle(t)
	}
}

// record appends to the log and drops the oldest events past the cap. The caller holds p.mu.
func (p *taskProbe) record(e taskEvent) {
	if e.At.IsZero() {
		e.At = p.now()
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

// outstanding reports whether key names one of the task's forms that has no answer yet.
func (t *probeTask) outstanding(key string) bool {
	for i := 1; i <= t.Requests; i++ {
		if taskProbeKey(i) == key {
			_, answered := t.Answers[key]
			return !answered
		}
	}

	return false
}

func (t *probeTask) terminal() bool {
	return t.Status == taskCompleted || t.Status == taskFailed || t.Status == taskCancelled
}

// wire renders the task with the fields its status requires. The caller sets ResultType.
func (t *probeTask) wire() *taskWire {
	w := &taskWire{
		TaskID:         t.ID,
		Status:         t.Status,
		CreatedAt:      t.CreatedAt.UTC().Format(time.RFC3339Nano),
		LastUpdatedAt:  t.UpdatedAt.UTC().Format(time.RFC3339Nano),
		TTLMs:          t.TTLMs,
		PollIntervalMs: taskProbePollMs,
	}

	switch t.Status {
	case taskInputRequired:
		w.StatusMessage = fmt.Sprintf("waiting for %d of %d form(s)", t.Requests-len(t.Answers), t.Requests)
		w.InputRequests = map[string]taskInputRequest{}
		for i := 1; i <= t.Requests; i++ {
			key := taskProbeKey(i)
			if !t.outstanding(key) {
				continue
			}

			w.InputRequests[key] = taskInputRequest{Method: "elicitation/create", Params: taskProbeForm(t.Message, i, t.Requests)}
		}
	case taskWorking:
		w.StatusMessage = fmt.Sprintf("completing after %s", t.After)
		if t.Case == taskCaseWorking {
			w.StatusMessage = "working until the client cancels"
		}
	case taskCompleted:
		w.Result = &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: t.completedText()}}}
	case taskFailed:
		w.StatusMessage = t.Note
		w.Error = &taskError{Code: jsonrpc.CodeInternalError, Message: t.Note}
	case taskCancelled:
		w.StatusMessage = t.Note
	}

	return w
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

func (t *probeTask) completedText() string {
	if len(t.Answers) == 0 {
		return fmt.Sprintf("cg task probe: task %s completed after %s with no form", t.ID, t.After)
	}

	var parts []string
	for i := 1; i <= t.Requests; i++ {
		res, ok := t.Answers[taskProbeKey(i)]
		if !ok {
			continue
		}

		content, err := json.Marshal(res.Content)
		if err != nil {
			content = []byte("{}")
		}

		parts = append(parts, fmt.Sprintf("answered %q with content %s", res.Action, content))
	}

	return fmt.Sprintf("cg task probe: task %s %s", t.ID, strings.Join(parts, "; "))
}

func newTaskID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}

	return "cg-probe-" + hex.EncodeToString(b[:]), nil
}
