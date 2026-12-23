package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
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
// The extension defines a null ttlMs as unlimited: "Time-to-live duration from creation in integer
// milliseconds, null for unlimited." cg sends null unless a diagnostic asks for a value, so ttlMs
// never reads as a lifetime for a task that is working or not yet fetched. Claude Code from
// v2.1.304 accepts null, and its docs say it does not drop a task because its ttlMs has passed.
//
// See https://github.com/modelcontextprotocol/ext-tasks/blob/main/specification/2026-07-28/tasks.md
const tasksExtension = "io.modelcontextprotocol/tasks"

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

// taskObservation is one thing the layer did, for a diagnostic log. It carries keys and actions, never
// a form's content.
type taskObservation struct {
	At     time.Time
	Method string
	TaskID string
	Status string
	Detail string
}

type taskObserver func(taskObservation)

// taskLayer owns the task store and the wire methods that serve it. go-sdk keeps one handler per
// custom method and the last registration wins, so every kind of task shares one layer.
type taskLayer struct {
	store *taskStore

	// unknown, when set, answers tasks/get for an id the store does not hold.
	unknown func(id string) (*taskWire, bool)

	observe taskObserver
}

func newTaskLayer(now func() time.Time) *taskLayer {
	return &taskLayer{store: newTaskStore(now)}
}

// now is the layer's clock, which every task and every deadline reads.
func (l *taskLayer) now() time.Time { return l.store.now() }

// setObserver sets the observer of the layer and of its store.
func (l *taskLayer) setObserver(o taskObserver) {
	l.observe = o
	l.store.observe = o
}

func (l *taskLayer) emit(o taskObservation) {
	if l.observe != nil {
		l.observe(o)
	}
}

// register adds the three task methods and the middleware that lets a tool answer with a task.
func (l *taskLayer) register(s *mcpsdk.Server) error {
	s.AddReceivingMiddleware(l.middleware)

	if err := mcpsdk.AddReceivingCustomMethod(s, "tasks/get", l.get); err != nil {
		return err
	}
	if err := mcpsdk.AddReceivingCustomMethod(s, "tasks/update", l.update); err != nil {
		return err
	}

	return mcpsdk.AddReceivingCustomMethod(s, "tasks/cancel", l.cancel)
}

// taskOfferKey keys the slot the middleware puts in a call's context. A tool handler fills it through
// offer, and the middleware answers the call with the task.
type taskOfferKey struct{}

type taskOffer struct {
	mu   sync.Mutex
	wire *taskWire
}

// middleware lets a tools/call answer with a task. It does so only for a request that lists the tasks
// extension, since answering any other client with a task would fail its call. The tool handler
// decides whether to answer with a task, because only it knows whether the call needs one.
func (l *taskLayer) middleware(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		call, ok := req.(*mcpsdk.CallToolRequest)
		if method != "tools/call" || !ok || !clientFollowsTasks(call) {
			return next(ctx, method, req)
		}

		slot := &taskOffer{}
		res, err := next(context.WithValue(ctx, taskOfferKey{}, slot), method, req)

		slot.mu.Lock()
		defer slot.mu.Unlock()

		if slot.wire != nil {
			return slot.wire, nil
		}

		return res, err
	}
}

// offer creates a task for the call in ctx.
//
// It returns nil with no error when the call cannot get one because the request does not list the
// extension, and errTaskStoreFull when no slot is free. In both cases the handler answers the call
// synchronously.
//
// After a task is returned, the handler must return at once. The middleware discards what the handler
// returns, and a task its handler then failed to hand back would wait for nobody.
func (l *taskLayer) offer(ctx context.Context, spec taskSpec) (*taskWire, error) {
	slot, ok := ctx.Value(taskOfferKey{}).(*taskOffer)
	if !ok {
		return nil, nil
	}

	rec, err := l.store.create(spec)
	if err != nil {
		return nil, err
	}

	rec.mu.Lock()
	w := rec.wire()
	rec.mu.Unlock()

	w.ResultType = "task"

	slot.mu.Lock()
	slot.wire = w
	slot.mu.Unlock()

	return w, nil
}

func unknownTask(id string) error {
	return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "unknown task " + id}
}

func (l *taskLayer) get(ctx context.Context, ss *mcpsdk.ServerSession, params *taskIDParams) (*taskWire, error) {
	now := l.store.now()

	rec := l.store.lookup(params.TaskID)
	if rec == nil {
		if l.unknown != nil {
			if w, ok := l.unknown(params.TaskID); ok {
				w.ResultType = "complete"
				return w, nil
			}
		}

		l.emit(taskObservation{At: now, Method: "tasks/get", TaskID: params.TaskID, Detail: "unknown task"})

		return nil, unknownTask(params.TaskID)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	rec.settle(now)

	if taskTerminal(rec.status) && rec.fetchedAt.IsZero() {
		rec.fetchedAt = now
	}

	l.emit(taskObservation{At: now, Method: "tasks/get", TaskID: rec.id, Status: rec.status})

	w := rec.wire()
	w.ResultType = "complete"

	return w, nil
}

// update records answers to a task's forms. An answer for a key that was never issued or is already
// answered is ignored, as is an answer to a task that has ended, so a late or repeated answer changes
// nothing. The first update that ends the wait moves the task, under its lock.
//
// Every update, even one for an unknown id or one that carries only ignored keys, counts as the user
// being present and extends the live extending deadlines.
func (l *taskLayer) update(ctx context.Context, ss *mcpsdk.ServerSession, params *taskUpdateParams) (*taskAck, error) {
	now := l.store.now()
	ack := &taskAck{ResultType: "complete"}

	rec := l.store.touch(params.TaskID, now)
	if rec == nil {
		l.emit(taskObservation{At: now, Method: "tasks/update", TaskID: params.TaskID, Detail: "unknown task"})

		return nil, unknownTask(params.TaskID)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	rec.settle(now)

	keys := slices.Sorted(maps.Keys(params.InputResponses))

	if rec.status != taskInputRequired {
		l.emit(taskObservation{At: now, Method: "tasks/update", TaskID: rec.id, Status: rec.status, Detail: fmt.Sprintf("late answer for %v ignored: the task already ended", keys)})

		return ack, nil
	}

	responses := make(map[string]*mcpsdk.ElicitResult, len(keys))
	undecodable := map[string]error{}

	for _, key := range keys {
		var res mcpsdk.ElicitResult

		err := json.Unmarshal(params.InputResponses[key], &res)
		if err == nil && res.Action == "" {
			err = errors.New("no action")
		}

		if err != nil {
			responses[key] = nil
			undecodable[key] = err

			continue
		}

		responses[key] = &res
	}

	notes, fresh := rec.answer(responses, undecodable)

	detail := fmt.Sprintf("%d key(s) in this update: %s", len(keys), strings.Join(notes, ", "))

	if fresh {
		if note := rec.apply(now, rec.kind.Answered(rec.view())); note != "" {
			detail += "; " + note
		}
	}

	detail += fmt.Sprintf("; %d of %d answered", len(rec.answers), len(rec.forms))

	l.emit(taskObservation{At: now, Method: "tasks/update", TaskID: rec.id, Status: rec.status, Detail: detail})

	return ack, nil
}

// cancel ends a task that has not ended, if its kind allows it. A cancel of a task that ended, or one
// its kind declines, is acknowledged and changes nothing.
func (l *taskLayer) cancel(ctx context.Context, ss *mcpsdk.ServerSession, params *taskIDParams) (*taskAck, error) {
	now := l.store.now()

	rec := l.store.lookup(params.TaskID)
	if rec == nil {
		l.emit(taskObservation{At: now, Method: "tasks/cancel", TaskID: params.TaskID, Detail: "unknown task"})

		return nil, unknownTask(params.TaskID)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()

	rec.settle(now)

	if !taskTerminal(rec.status) {
		if out, ok := rec.kind.Cancel(rec.view()); ok {
			rec.finish(out, now)
		}
	}

	l.emit(taskObservation{At: now, Method: "tasks/cancel", TaskID: rec.id, Status: rec.status})

	return &taskAck{ResultType: "complete"}, nil
}

// wire renders the task with the fields its status requires. The caller holds r.mu and sets
// ResultType.
func (r *taskRecord) wire() *taskWire {
	v := r.view()

	w := &taskWire{
		TaskID:         r.id,
		Status:         r.status,
		CreatedAt:      r.createdAt.UTC().Format(time.RFC3339Nano),
		LastUpdatedAt:  r.updatedAt.UTC().Format(time.RFC3339Nano),
		TTLMs:          r.ttlMs,
		PollIntervalMs: r.pollMs,
	}

	switch r.status {
	case taskInputRequired:
		w.StatusMessage = r.kind.StatusMessage(r.status, v)
		w.InputRequests = make(map[string]taskInputRequest, len(v.Outstanding))

		for _, key := range v.Outstanding {
			w.InputRequests[key] = taskInputRequest{Method: "elicitation/create", Params: r.forms[key]}
		}

	case taskWorking:
		w.StatusMessage = r.kind.StatusMessage(r.status, v)

	case taskCompleted:
		w.Result = r.outcome.Result
		if w.Result == nil {
			w.Result = &mcpsdk.CallToolResult{}
		}

	case taskFailed:
		w.StatusMessage = r.outcome.Message
		w.Error = r.outcome.Err
		if w.Error == nil {
			w.Error = &taskError{Code: jsonrpc.CodeInternalError, Message: r.outcome.Message}
		}

	case taskCancelled:
		w.StatusMessage = r.outcome.Message
	}

	return w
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
