package mcp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

const (
	// toolRunMany is the tool name a pool call records on its task.
	toolRunMany = "cg_run_many"

	// maxPoolRuns caps the pool's total run count (commands × repeat), the real
	// resource knob: run directories, child work, and listing scan cost.
	maxPoolRuns = 500

	// maxPoolParallelism caps concurrency; each worker slot is a child plus a
	// per-run supervisor.
	maxPoolParallelism = 32

	// maxPoolCommands caps distinct argvs. The gate groups the unapproved argvs by suggested rule
	// into forms of at most maxFormCommands each and shows them in one batch. A pool of
	// commands that all suggest different rules still produces one form each, so a product-only
	// bound would let one malformed call put hundreds of forms in front of the user before any
	// side effect.
	maxPoolCommands = 100

	// poolExcerptBudget caps the total excerpt bytes across a pool's summary,
	// making the worst case a constant instead of a function of pool size.
	poolExcerptBudget = 16384
)

// runManyInput is the argument shape for `cg_run_many`.
type runManyInput struct {
	Commands        [][]string        `json:"commands" jsonschema:"list of argvs to execute; index 0 of each is the program"`
	Repeat          int               `json:"repeat,omitempty" jsonschema:"how many times each command runs (default 1)"`
	Parallelism     int               `json:"parallelism,omitempty" jsonschema:"worker count (default 1, max 32); with 1 runs execute in listed order with repeats consecutive"`
	OnError         string            `json:"on_error,omitempty" jsonschema:"what a failure does to the rest of the pool: \"continue\" (default) runs everything, \"stop\" schedules nothing new, \"kill\" additionally cancels in-flight runs"`
	Cwd             string            `json:"cwd,omitempty" jsonschema:"working directory shared by every run; inherits the server's cwd when empty"`
	Env             map[string]string `json:"env,omitempty" jsonschema:"environment overrides shared by every run; merged onto the server's env"`
	Wait            *bool             `json:"wait,omitempty" jsonschema:"block until the pool finishes or wait_timeout_ms elapses (default true)"`
	WaitTimeoutMs   int               `json:"wait_timeout_ms,omitempty" jsonschema:"how long to wait before returning timed_out=true with a partial summary (default 60000)"`
	WaitTimeoutAuto bool              `json:"wait_timeout_auto,omitempty" jsonschema:"derive the wait timeout from earlier pools of this shape, else from each command's pooled history: max(1.5 x the expected wall time, 60000) ms; an explicit wait_timeout_ms wins; falls back to 60000 with no history"`
	ExcerptBytes    *int              `json:"excerpt_bytes,omitempty" jsonschema:"per-stream tail excerpt cap in bytes for failed runs (default 4096, max 16384); 0 disables excerpts"`
}

// runManyOutput is the result shape for `cg_run_many`: the pool ID plus the
// embedded summary. Started rides alone on wait:false; TimedOut marks a
// partial summary for a pool that is still running.
type runManyOutput struct {
	ID              string `json:"id"`
	Started         bool   `json:"started,omitempty"`
	TimedOut        bool   `json:"timed_out,omitempty"`
	StartError      string `json:"start_error,omitempty"`
	RememberWarning string `json:"remember_warning,omitempty"`

	// WaitTimeoutMsUsed is the wait timeout the call applied. It is absent when the call did
	// not wait.
	WaitTimeoutMsUsed int `json:"wait_timeout_ms_used,omitempty"`

	timedOutFields
	poolSummary
}

// poolSummary is the aggregate pool result shared by `cg_run_many` and
// `cg_wait` on a pool ID: a counts header, the commands array echoed once, and
// one flat record per run in manifest order. Counts omitted from the JSON are
// zero.
type poolSummary struct {
	Total     int             `json:"total,omitempty"`
	Succeeded int             `json:"succeeded,omitempty"`
	Failed    int             `json:"failed,omitempty"`
	Skipped   int             `json:"skipped,omitempty"`
	Running   int             `json:"running,omitempty"`
	Pending   int             `json:"pending,omitempty"`
	OnError   string          `json:"on_error,omitempty"`
	Commands  [][]string      `json:"commands,omitempty"`
	Runs      []poolRunResult `json:"runs,omitempty"`
}

// poolRunResult is one scheduled run in the summary. Command indexes the
// commands array. Pending and skipped runs carry no run ID. Failed runs carry
// tail excerpts of both streams until the pool-wide budget is spent; past it
// they carry excerpt_omitted instead.
type poolRunResult struct {
	Command        int    `json:"command"`
	RunID          string `json:"run_id,omitempty"`
	Status         string `json:"status"`
	ExitCode       *int   `json:"exit_code,omitempty"`
	Signal         *int   `json:"signal,omitempty"`
	StartError     string `json:"start_error,omitempty"`
	StdoutExcerpt  string `json:"stdout_excerpt,omitempty"`
	StderrExcerpt  string `json:"stderr_excerpt,omitempty"`
	ExcerptOmitted bool   `json:"excerpt_omitted,omitempty"`
}

func registerRunMany(s *mcpsdk.Server, reg *runRegistry, g *gate, origin runOrigin, tasks *taskApprovals) {
	addTool(s, &mcpsdk.Tool{
		Name: "cg_run_many",
		Description: "Run a flat pool of commands: each command runs repeat times, at most parallelism at once, with on_error deciding what a failure does to the rest. " +
			"Use this instead of a shell loop, ;, or && when you run several slow or noisy commands, or repeat one. For &&, set on_error to \"stop\" and keep parallelism at 1. " +
			"Returns the pool ID and a summary with per-run IDs; failed runs carry tail excerpts. Every run is an ordinary capture run for cg_meta/cg_stdout/cg_grep drill-down, and cg_wait on the pool ID aggregates. Not a workflow engine: no dependencies between runs, no conditionals, no per-run fallback. Set wait_timeout_auto to size the wait from earlier pools. The response reports wait_timeout_ms_used. A timed_out response also carries elapsed_ms and, when earlier runs exist, history.",
		InputSchema: requiredInputSchema[runManyInput](),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in runManyInput) (*mcpsdk.CallToolResult, runManyOutput, error) {
		return runManyWithTasks(ctx, reg, g, req, origin, tasks, in)
	})
}

// handleRunMany gates and runs a pool. Every distinct command passes the gate before the first
// spawn, and the unapproved ones share one input-required round. req is nil for callers that skip
// the protocol, which cannot prompt.
func handleRunMany(ctx context.Context, reg *runRegistry, g *gate, req *mcpsdk.CallToolRequest, origin runOrigin, in runManyInput) (*mcpsdk.CallToolResult, runManyOutput, error) {
	return runManyWithTasks(ctx, reg, g, req, origin, nil, in)
}

// runManyWithTasks is handleRunMany for a server that can answer a pool that needs approval with a
// task. The conditions are the ones runWithTasks documents, and so is the rule that no lock is held
// when the task is offered.
func runManyWithTasks(ctx context.Context, reg *runRegistry, g *gate, req *mcpsdk.CallToolRequest, origin runOrigin, tasks *taskApprovals, in runManyInput) (*mcpsdk.CallToolResult, runManyOutput, error) {
	repeat, parallelism, err := validateRunMany(in)
	if err != nil {
		return nil, runManyOutput{}, err
	}

	// Every distinct argv passes the gate before the first spawn; a denial
	// fails the whole call with nothing started. Identical argvs are checked
	// once, so repeat does not multiply prompts.
	seen := make(map[string]struct{}, len(in.Commands))
	var distinct [][]string
	var resolved []*model.Resolution
	for _, argv := range in.Commands {
		key := model.ArgvKey(argv)
		if _, ok := seen[key]; ok {
			continue
		}

		r, _ := model.ResolveCommand(argv, in.Cwd)
		seen[key] = struct{}{}
		distinct = append(distinct, argv)
		resolved = append(resolved, r)
	}

	call, err := newApprovalCall(req, "cg_run_many", in, distinct, resolved, in.Cwd, in.Env)
	if err != nil {
		return nil, runManyOutput{}, err
	}

	outcome, err := g.checkOffering(call, tasks.roundOffer(ctx, g, call, runManyStart(reg, origin, in, repeat, parallelism)))
	if err != nil {
		return nil, runManyOutput{}, err
	}
	if outcome.Offered {
		return nil, runManyOutput{}, nil
	}
	if outcome.Pending != nil {
		return outcome.Pending, runManyOutput{}, nil
	}

	out, err := runManyApproved(ctx, reg, newPoolReporterFor(req), origin, in, repeat, parallelism, call, outcome, nil)

	return nil, out, err
}

// runManyStart is the start function of an approved cg_run_many inside a task. It returns what the
// synchronous call would have returned, as a tool result.
func runManyStart(reg *runRegistry, origin runOrigin, in runManyInput, repeat, parallelism int) approvalStart {
	return func(call approvalCall, outcome gateOutcome, stamp taskStamp) approvalStarted {
		out, err := runManyApproved(context.Background(), reg, nil, origin, in, repeat, parallelism, call, outcome, &stamp)

		return approvalStarted{Result: toolResultOf(out, err), NothingRan: err != nil || out.StartError != ""}
	}
}

// newPoolReporterFor returns a factory that builds the progress reporter for a call once its pool
// directory is known.
func newPoolReporterFor(req *mcpsdk.CallToolRequest) func(dir string) progressReporter {
	return func(dir string) progressReporter { return newPoolReporter(req, dir) }
}

// runManyApproved starts an approved pool and waits as the call asked. The commands and their
// resolutions come from call, which a task builds again when the answer arrives, so the pool runs the
// executables the gate judged. A task passes its stamp, which puts the task id, the instant the wait
// ends, and the arguments that shape the result into the pool's manifest. Member runs carry none of
// it, so one task id names one record.
//
// The wait's clock starts when the pool starts. With wait=false the wait ends at that instant.
func runManyApproved(ctx context.Context, reg *runRegistry, reporter func(dir string) progressReporter, origin runOrigin, in runManyInput, repeat, parallelism int, call approvalCall, outcome gateOutcome, stamp *taskStamp) (runManyOutput, error) {
	warning := outcome.Warning
	excerpt := poolExcerptBytes(in.ExcerptBytes)

	wait := true
	if in.Wait != nil {
		wait = *in.Wait
	}

	resolutions := make(map[string]*model.Resolution, len(call.Argvs))
	pinned := make(map[string]map[int]string, len(call.Argvs))
	sandboxes := make(map[string]*approve.Sandbox, len(call.Argvs))
	skips := make(map[string]string, len(call.Argvs))
	for i, argv := range call.Argvs {
		key := model.ArgvKey(argv)
		if i < len(call.Resolutions) {
			resolutions[key] = call.Resolutions[i]
		}
		if i < len(outcome.Rewrites) {
			pinned[key] = outcome.Rewrites[i]
		}
		if sb := outcome.sandboxAt(i); sb != nil {
			sandboxes[key] = sb
			skips[key] = outcome.skipAt(i)
		}
	}

	spec := &model.PoolSpec{
		Commands:    make([]model.PoolCommand, 0, len(in.Commands)),
		Repeat:      repeat,
		Parallelism: parallelism,
		OnError:     in.OnError,
		Cwd:         in.Cwd,
		Env:         in.Env,
		SessionID:   origin.SessionID,
		Supervisor:  origin.Supervisor,
	}
	for _, argv := range in.Commands {
		key := model.ArgvKey(argv)

		// A member's proxy variables ride on its own command, never in the pool's shared Env.
		launch := newLaunch(argv, resolutions[key], pinned[key], nil, sandboxes[key], skips[key])

		pc := model.PoolCommand{Argv: launch.Argv, InnerExec: launch.InnerExec, Sandbox: launch.Sandbox, Env: launch.Env}
		if launch.Resolved != nil {
			pc.Resolved = launch.Resolved.Resolved
			pc.Canonical = launch.Resolved.Canonical
		}
		spec.Commands = append(spec.Commands, pc)
	}

	timeoutMs := in.WaitTimeoutMs
	var expected *historyInfo
	expectedLooked := false
	if wait && timeoutMs <= 0 {
		timeoutMs = defaultWaitTimeoutMs
		if in.WaitTimeoutAuto {
			expected = expectedPool(in.Cwd, in.Commands, repeat, parallelism, time.Time{})
			expectedLooked = true
			timeoutMs = autoWaitTimeoutMs(expected)
		}
	}

	// Taken before the supervisor starts, so it bounds the pool's start from below when pool.json
	// cannot be read later.
	now := time.Now
	if stamp != nil {
		now = stamp.Now
	}

	launched := now()
	if stamp != nil {
		spec.TaskInfo = taskInfoFor(stamp, toolRunMany, launched, wait, timeoutMs, excerpt, "")
	}

	pool, err := model.PoolSupervised(spec)
	if err != nil {
		var sf *model.StartFailure
		if errors.As(err, &sf) {
			return runManyOutput{ID: sf.RunID, StartError: err.Error()}, nil
		}
		return runManyOutput{}, fmt.Errorf("starting pool: %w", err)
	}
	if reg != nil {
		reg.Add(pool.ID, pool.Done, pool.Pid, true)
	}
	if stamp != nil && stamp.Started != nil {
		stamp.Started(pool.ID)
	}

	if !wait {
		return runManyOutput{ID: pool.ID, Started: true, RememberWarning: warning}, nil
	}

	var report progressReporter
	if reporter != nil {
		report = reporter(pool.Dir)
	}

	waitStart := now()
	finished, err := waitWithKeepAlive(ctx, pool.Done, nil, time.Duration(timeoutMs)*time.Millisecond, report)
	if err != nil {
		return runManyOutput{}, err
	}

	out := runManyOutput{ID: pool.ID, RememberWarning: warning, TimedOut: !finished, WaitTimeoutMsUsed: timeoutMs}
	if !finished {
		poolStart := readPoolStart(pool.Dir)
		if !expectedLooked {
			// The pool's members have already appended their own records, which must not feed
			// the estimate. Without a recorded start, the launch time is a safe upper bound.
			before := poolStart
			if before.IsZero() {
				before = launched
			}

			expected = expectedPool(in.Cwd, in.Commands, repeat, parallelism, before)
		}
		out.timedOutFields = timedOutFieldsAt(now(), poolStart, waitStart, expected)
	}

	summary, err := buildPoolSummary(pool.Dir, excerpt)
	if err != nil {
		return runManyOutput{}, err
	}
	out.poolSummary = summary

	return out, nil
}

// poolExcerptBytes is the per-stream excerpt cap a pool call asks for. An absent value is the
// default, and an explicit zero disables excerpts.
func poolExcerptBytes(asked *int) int {
	if asked == nil {
		return defaultExcerptBytes
	}

	return min(max(*asked, 0), maxExcerptBytes)
}

// validateRunMany checks the input against the tool bounds, collecting every
// violation into one error so the caller can fix them in one pass. Counts are
// never clamped, except parallelism clamping down to the pool size, which
// cannot change what work runs. It returns repeat and parallelism with their
// defaults applied.
func validateRunMany(in runManyInput) (repeat, parallelism int, err error) {
	var violations []string

	if len(in.Commands) == 0 {
		violations = append(violations, "commands must contain at least one command")
	}
	for i, argv := range in.Commands {
		if len(argv) == 0 {
			violations = append(violations, fmt.Sprintf("commands[%d] must contain at least one element", i))
		}
	}

	repeat = in.Repeat
	switch {
	case repeat < 0:
		violations = append(violations, fmt.Sprintf("repeat must be positive, got %d", repeat))
	case repeat == 0:
		repeat = 1
	}

	parallelism = in.Parallelism
	switch {
	case parallelism < 0:
		violations = append(violations, fmt.Sprintf("parallelism must be positive, got %d", parallelism))
	case parallelism == 0:
		parallelism = 1
	case parallelism > maxPoolParallelism:
		violations = append(violations, fmt.Sprintf("parallelism %d exceeds the maximum %d", parallelism, maxPoolParallelism))
	}

	total := len(in.Commands) * repeat
	if total > maxPoolRuns {
		violations = append(violations, fmt.Sprintf("total runs %d (commands × repeat) exceeds the maximum %d", total, maxPoolRuns))
	}

	distinct := make(map[string]struct{}, len(in.Commands))
	for _, argv := range in.Commands {
		distinct[model.ArgvKey(argv)] = struct{}{}
	}
	if len(distinct) > maxPoolCommands {
		violations = append(violations, fmt.Sprintf("%d distinct commands exceeds the maximum %d", len(distinct), maxPoolCommands))
	}

	switch in.OnError {
	case "", model.OnErrorContinue, model.OnErrorStop, model.OnErrorKill:
	default:
		violations = append(violations, fmt.Sprintf("unknown on_error: %q (want %q, %q, or %q)", in.OnError, model.OnErrorContinue, model.OnErrorStop, model.OnErrorKill))
	}

	if len(violations) > 0 {
		return 0, 0, fmt.Errorf("invalid cg_run_many call: %s", strings.Join(violations, "; "))
	}

	if parallelism > total {
		parallelism = total
	}
	return repeat, parallelism, nil
}

// buildPoolSummary reads pool.json and builds the summary, attaching tail
// excerpts to failed runs at response time; excerpts never live in the
// manifest. excerpt is the per-stream cap, 0 to disable.
func buildPoolSummary(dir string, excerpt int) (poolSummary, error) {
	m, err := model.ReadPoolManifest(dir)
	if err != nil {
		return poolSummary{}, fmt.Errorf("reading pool.json: %w", err)
	}

	counts := m.Counts()
	s := poolSummary{
		Total:     counts.Total,
		Succeeded: counts.Succeeded,
		Failed:    counts.Failed,
		Skipped:   counts.Skipped,
		Running:   counts.Running,
		Pending:   counts.Pending,
		OnError:   m.OnError,
		Commands:  m.Commands,
		Runs:      make([]poolRunResult, 0, len(m.Runs)),
	}

	budget := poolExcerptBudget
	for _, r := range m.Runs {
		rec := poolRunResult{
			Command:    r.Command,
			RunID:      r.RunID,
			Status:     r.Status,
			ExitCode:   r.ExitCode,
			Signal:     r.Signal,
			StartError: r.StartError,
		}

		if r.Failed() && excerpt > 0 && rec.RunID != "" {
			attachPoolExcerpts(&rec, filepath.Join(model.CaptureRoot(), rec.RunID), excerpt, &budget)
		}

		s.Runs = append(s.Runs, rec)
	}
	return s, nil
}

// attachPoolExcerpts reads tail excerpts of both streams into rec, deducting
// the bytes read from the pool-wide budget. A record reached with no budget
// left, or whose stderr read the budget can no longer cover, carries
// excerpt_omitted instead.
func attachPoolExcerpts(rec *poolRunResult, dir string, excerpt int, budget *int) {
	if *budget <= 0 {
		rec.ExcerptOmitted = true
		return
	}

	stdout, _, _ := readTailExcerpt(filepath.Join(dir, "stdout"), min(excerpt, *budget))
	*budget -= len(stdout)
	rec.StdoutExcerpt = stdout

	if *budget <= 0 {
		rec.ExcerptOmitted = true
		return
	}

	stderr, _, _ := readTailExcerpt(filepath.Join(dir, "stderr"), min(excerpt, *budget))
	*budget -= len(stderr)
	rec.StderrExcerpt = stderr
}
