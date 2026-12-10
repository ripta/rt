package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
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
)

const (
	taskWorking       = "working"
	taskInputRequired = "input_required"
	taskCompleted     = "completed"
	taskFailed        = "failed"
	taskCancelled     = "cancelled"
)

// taskProbeInputKey is the one input request key a probe task issues. Keys are unique over a task's
// lifetime, so one key is enough for a task that asks once.
const taskProbeInputKey = "approval"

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
	Case         string `json:"case,omitempty" jsonschema:"answer: wait for the form's answer; fail: fail the task if the form is unanswered after after_seconds; cancel: cancel the task instead; complete: no form, complete after after_seconds; log: return the probe's event log (default fail)"`
	AfterSeconds int    `json:"after_seconds,omitempty" jsonschema:"seconds until fail, cancel or complete ends the task (1-600, default 20)"`
	Message      string `json:"message,omitempty" jsonschema:"prompt the form shows; a default is used when empty"`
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
	Answer    *mcpsdk.ElicitResult
	Note      string
}

// taskProbe holds the probe's tasks and its event log. now is injected so tests drive the deadline.
type taskProbe struct {
	mu     sync.Mutex
	now    func() time.Time
	tasks  map[string]*probeTask
	events []taskEvent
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
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        taskProbeTool,
		Description: "Diagnostic: answer this call with an MCP task (tasks extension) whose form waits on the user, to observe how the client follows the task and what it does with the form when the task ends unanswered. Cases: answer, fail, cancel, complete, and log, which returns every request and status change the probe saw. It runs nothing.",
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in taskProbeInput) (*mcpsdk.CallToolResult, taskProbeOutput, error) {
		return nil, p.untasked(req, in), nil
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

		kase, after, err := taskProbeArgs(in)
		if err != nil || kase == taskCaseLog || !clientFollowsTasks(call) {
			return next(ctx, method, req)
		}

		return p.create(kase, after, in.Message)
	}
}

// taskProbeArgs applies the defaults and rejects a case or delay outside the probe's range.
func taskProbeArgs(in taskProbeInput) (string, time.Duration, error) {
	kase := in.Case
	if kase == "" {
		kase = taskCaseFail
	}
	if !slices.Contains([]string{taskCaseAnswer, taskCaseFail, taskCaseCancel, taskCaseComplete, taskCaseLog}, kase) {
		return "", 0, fmt.Errorf("unknown case %q (want answer, fail, cancel, complete, or log)", kase)
	}

	after := in.AfterSeconds
	if after == 0 {
		after = taskProbeDefaultAfter
	}
	if after < 1 || after > taskProbeMaxAfter {
		return "", 0, fmt.Errorf("after_seconds must be between 1 and %d, got %d", taskProbeMaxAfter, after)
	}

	return kase, time.Duration(after) * time.Second, nil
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

// untasked is the tool's own answer: the event log for the log case, or else why the call got no
// task, with what the request carried.
func (p *taskProbe) untasked(req *mcpsdk.CallToolRequest, in taskProbeInput) taskProbeOutput {
	out := taskProbeOutput{ProtocolVersion: negotiatedVersion(req)}
	if caps := req.ClientCapabilities(); caps != nil {
		for name := range caps.Extensions {
			out.Extensions = append(out.Extensions, name)
		}
		slices.Sort(out.Extensions)
	}

	kase, _, err := taskProbeArgs(in)
	if err != nil {
		out.Error = err.Error()
		return out
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if kase == taskCaseLog {
		p.settleAll()
		out.Events = slices.Clone(p.events)
		return out
	}

	out.Note = fmt.Sprintf("no task: the request's client capabilities do not list the %s extension", tasksExtension)
	p.record(taskEvent{Method: "tools/call", Detail: out.Note})

	return out
}

func (p *taskProbe) create(kase string, after time.Duration, message string) (mcpsdk.Result, error) {
	id, err := newTaskID()
	if err != nil {
		return nil, fmt.Errorf("creating task id: %w", err)
	}

	if message == "" {
		message = "cg task probe: answer this form, or leave it open to see what happens when the task ends."
	}

	now := p.now()
	t := &probeTask{ID: id, Case: kase, Message: message, After: after, CreatedAt: now, UpdatedAt: now, Status: taskInputRequired}
	if kase == taskCaseComplete {
		t.Status = taskWorking
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.tasks[id] = t
	p.record(taskEvent{Method: "tools/call", TaskID: id, Status: t.Status, Detail: fmt.Sprintf("created for case %s, deadline %s", kase, after)})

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

// update records the answer to the task's form. An answer that arrives after the task ended is
// logged and ignored, as the extension says: it is the evidence that the client left the form open.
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

	raw, ok := params.InputResponses[taskProbeInputKey]
	if !ok {
		p.record(taskEvent{Method: "tasks/update", TaskID: t.ID, Status: t.Status, Detail: "no response for the outstanding key"})
		return ack, nil
	}

	var res mcpsdk.ElicitResult
	if err := json.Unmarshal(raw, &res); err != nil {
		p.record(taskEvent{Method: "tasks/update", TaskID: t.ID, Status: t.Status, Detail: fmt.Sprintf("undecodable response: %v", err)})
		return ack, nil
	}

	if t.Status != taskInputRequired {
		p.record(taskEvent{Method: "tasks/update", TaskID: t.ID, Status: t.Status, Detail: fmt.Sprintf("late answer %q ignored: the task already ended", res.Action)})
		return ack, nil
	}

	t.Answer = &res
	t.Status = taskCompleted
	t.UpdatedAt = p.now()
	p.record(taskEvent{Method: "tasks/update", TaskID: t.ID, Status: t.Status, Detail: fmt.Sprintf("answered %q", res.Action)})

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
	if t.terminal() || t.Case == taskCaseAnswer {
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
		PollIntervalMs: taskProbePollMs,
	}

	switch t.Status {
	case taskInputRequired:
		w.StatusMessage = "waiting for the form's answer"
		w.InputRequests = map[string]taskInputRequest{
			taskProbeInputKey: {Method: "elicitation/create", Params: &mcpsdk.ElicitParams{
				Mode:    "form",
				Message: t.Message,
				RequestedSchema: obj(map[string]any{
					"note": map[string]any{"type": "string", "title": "Note", "description": "anything; the probe echoes it back"},
				}),
			}},
		}
	case taskWorking:
		w.StatusMessage = fmt.Sprintf("completing after %s", t.After)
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

func (t *probeTask) completedText() string {
	if t.Answer == nil {
		return fmt.Sprintf("cg task probe: task %s completed after %s with no form", t.ID, t.After)
	}

	content, err := json.Marshal(t.Answer.Content)
	if err != nil {
		content = []byte("{}")
	}

	return fmt.Sprintf("cg task probe: task %s answered %q with content %s", t.ID, t.Answer.Action, content)
}

func newTaskID() (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}

	return "cg-probe-" + hex.EncodeToString(b[:]), nil
}
