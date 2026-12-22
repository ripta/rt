package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

const (
	defaultWaitTimeoutMs = 60000
	defaultExcerptBytes  = 4096
	maxExcerptBytes      = 16384

	excerptFromAuto = "auto"
	excerptFromHead = "head"
	excerptFromTail = "tail"
)

// runInput is the argument shape for `cg_run`.
type runInput struct {
	Command         []string          `json:"command" jsonschema:"argv to execute; index 0 is the program"`
	Cwd             string            `json:"cwd,omitempty" jsonschema:"working directory; inherits the server's cwd when empty"`
	Env             map[string]string `json:"env,omitempty" jsonschema:"environment overrides; merged onto the server's env"`
	Wait            *bool             `json:"wait,omitempty" jsonschema:"block until the child exits or wait_timeout_ms elapses (default true)"`
	WaitTimeoutMs   int               `json:"wait_timeout_ms,omitempty" jsonschema:"how long to wait before returning timed_out=true (default 60000)"`
	WaitTimeoutAuto bool              `json:"wait_timeout_auto,omitempty" jsonschema:"derive the wait timeout from earlier runs of this exact command in this cwd: max(1.5 x the longest, 60000) ms; an explicit wait_timeout_ms wins; falls back to 60000 with no history"`
	ExcerptBytes    int               `json:"excerpt_bytes,omitempty" jsonschema:"per-stream excerpt cap in bytes (default 4096, max 16384)"`
	ExcerptFrom     string            `json:"excerpt_from,omitempty" jsonschema:"excerpt window: \"auto\" (default) picks head on success and tail on non-zero exit / signal / timeout; \"head\" or \"tail\" forces the window"`
}

// runOutput is the result shape for `cg_run`.
type runOutput struct {
	ID            string `json:"id"`
	Started       bool   `json:"started,omitempty"`
	TimedOut      bool   `json:"timed_out,omitempty"`
	ExitCode      *int   `json:"exit_code,omitempty"`
	Signal        *int   `json:"signal,omitempty"`
	DurationMs    *int64 `json:"duration_ms,omitempty"`
	StdoutLines   *int64 `json:"stdout_lines,omitempty"`
	StderrLines   *int64 `json:"stderr_lines,omitempty"`
	StdoutExcerpt string `json:"stdout_excerpt"`
	StderrExcerpt string `json:"stderr_excerpt"`
	ExcerptFrom   string `json:"excerpt_from,omitempty"`
	Truncated     bool   `json:"truncated"`
	StartError    string `json:"start_error,omitempty"`
	// WaitTimeoutMsUsed is the wait timeout the call applied. It is absent when the call did
	// not wait.
	WaitTimeoutMsUsed int `json:"wait_timeout_ms_used,omitempty"`
	timedOutFields
	// RememberWarning reports a remembered rule that failed to persist; the
	// command still ran. It rides here rather than the server's stderr, which an
	// MCP host would bleed onto the screen.
	RememberWarning string `json:"remember_warning,omitempty"`
}

func registerRun(s *mcpsdk.Server, reg *runRegistry, g *gate, origin runOrigin, tasks *taskApprovals) {
	addTool(s, &mcpsdk.Tool{
		Name: "cg_run",
		Description: "Run a command with capture. Use cg_run for builds, tests, and other slow or noisy commands. " +
			"It saves the full output, so don't pipe to tail or redirect to a file. It starts no shell, so | and > would be passed as literal arguments. Use your shell tool for quick lookups, pipelines, and loops over quick commands. " +
			"Returns metadata, exit code, and short head-excerpts of stdout and stderr. The run is recorded on disk under $TMPDIR/cg/<id>/ and can be inspected with the other cg tools. Set wait_timeout_auto to size the wait from earlier runs of the same command. The response reports wait_timeout_ms_used. A timed_out response also carries elapsed_ms and, when earlier runs exist, history.",
		InputSchema: requiredInputSchema[runInput](),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in runInput) (*mcpsdk.CallToolResult, runOutput, error) {
		return runWithTasks(ctx, reg, g, req, origin, tasks, in)
	})
}

// handleRun gates and runs one command. A command that needs approval ends the call with input
// requests and runs nothing. req is nil for callers that skip the protocol, which cannot prompt.
func handleRun(ctx context.Context, reg *runRegistry, g *gate, req *mcpsdk.CallToolRequest, origin runOrigin, in runInput) (*mcpsdk.CallToolResult, runOutput, error) {
	return runWithTasks(ctx, reg, g, req, origin, nil, in)
}

// runWithTasks is handleRun for a server that can answer a call that needs approval with a task. A
// request that does not list the tasks extension, a first round past Claude Code's key cap, and a full
// task store all keep the input-request flow. A call that carries request state is a retry of that
// flow. The gate calls the offer hook only on a first call, so a retry never becomes a task.
//
// No lock of the gate, the session layer, or the rules file is held when the task is offered. The
// offer can run another task's expiry, which takes those locks.
func runWithTasks(ctx context.Context, reg *runRegistry, g *gate, req *mcpsdk.CallToolRequest, origin runOrigin, tasks *taskApprovals, in runInput) (*mcpsdk.CallToolResult, runOutput, error) {
	if len(in.Command) == 0 {
		return nil, runOutput{}, fmt.Errorf("command must contain at least one element")
	}

	resolved, _ := model.ResolveCommand(in.Command, in.Cwd)

	call, err := newApprovalCall(req, "cg_run", in, [][]string{in.Command}, []*model.Resolution{resolved}, in.Cwd, in.Env)
	if err != nil {
		return nil, runOutput{}, err
	}

	outcome, err := g.checkOffering(call, tasks.roundOffer(ctx, g, call, runStart(reg, origin, in)))
	if err != nil {
		return nil, runOutput{}, err
	}
	if outcome.Offered {
		return nil, runOutput{}, nil
	}
	if outcome.Pending != nil {
		return outcome.Pending, runOutput{}, nil
	}

	out, err := runApproved(ctx, reg, newRunReporterFor(req), origin, in, resolved, outcome, nil)

	return nil, out, err
}

// runStart is the start function of an approved cg_run inside a task. It returns what the synchronous
// call would have returned, as a tool result.
func runStart(reg *runRegistry, origin runOrigin, in runInput) approvalStart {
	return func(call approvalCall, outcome gateOutcome, stamp taskStamp) approvalStarted {
		out, err := runApproved(context.Background(), reg, nil, origin, in, call.Resolutions[0], outcome, &stamp)

		return approvalStarted{Result: toolResultOf(out, err), NothingRan: err != nil || out.StartError != ""}
	}
}

// newRunReporterFor returns a factory that builds the progress reporter for a call once its run
// directory is known.
func newRunReporterFor(req *mcpsdk.CallToolRequest) func(dir string) progressReporter {
	return func(dir string) progressReporter { return newRunReporter(req, dir) }
}

// runApproved starts an approved command and waits as the call asked. A task passes its stamp, which
// puts the task id, the instant the wait ends, and the arguments that shape the result into the run's
// records, so a restarted server can rebuild the result from the run alone.
//
// The wait's clock starts when the run starts. With wait=false the wait ends at that instant.
func runApproved(ctx context.Context, reg *runRegistry, reporter func(dir string) progressReporter, origin runOrigin, in runInput, resolved *model.Resolution, outcome gateOutcome, stamp *taskStamp) (runOutput, error) {
	warning := outcome.Warning

	excerpt := in.ExcerptBytes
	if excerpt <= 0 {
		excerpt = defaultExcerptBytes
	}
	if excerpt > maxExcerptBytes {
		excerpt = maxExcerptBytes
	}

	switch in.ExcerptFrom {
	case "", excerptFromAuto, excerptFromHead, excerptFromTail:
	default:
		return runOutput{}, fmt.Errorf("invalid excerpt_from: %q (want %q, %q, or %q)", in.ExcerptFrom, excerptFromHead, excerptFromTail, excerptFromAuto)
	}

	wait := true
	if in.Wait != nil {
		wait = *in.Wait
	}

	timeoutMs := in.WaitTimeoutMs
	var expected *historyInfo
	expectedLooked := false
	if wait && timeoutMs <= 0 {
		timeoutMs = defaultWaitTimeoutMs
		if in.WaitTimeoutAuto {
			expected = expectedRun(in.Command, in.Cwd)
			expectedLooked = true
			timeoutMs = autoWaitTimeoutMs(expected)
		}
	}

	var inner map[int]string
	if len(outcome.Rewrites) > 0 {
		inner = outcome.Rewrites[0]
	}

	launch := newLaunch(in.Command, resolved, inner, in.Env, outcome.sandboxAt(0), outcome.skipAt(0))

	opts := model.SuperviseOptions{Resolved: launch.Resolved, InnerExec: launch.InnerExec, Sandbox: launch.Sandbox, Cwd: in.Cwd, Env: launch.Env, SessionID: origin.SessionID, Supervisor: origin.Supervisor}
	now := time.Now
	if stamp != nil {
		now = stamp.Now
		opts.TaskInfo = taskInfoFor(stamp, "cg_run", now(), wait, timeoutMs, excerpt, in.ExcerptFrom)
	}

	run, err := model.RunSupervised(launch.Argv, opts)
	if err != nil {
		var sf *model.StartFailure
		if errors.As(err, &sf) {
			return runOutput{ID: sf.RunID, StartError: err.Error()}, nil
		}
		return runOutput{}, fmt.Errorf("starting capture: %w", err)
	}
	if reg != nil {
		reg.Add(run.ID, run.Done, run.Pid, false)
	}
	if stamp != nil && stamp.Started != nil {
		stamp.Started(run.ID)
	}

	if !wait {
		out := runOutput{ID: run.ID, Started: true}
		out.RememberWarning = warning
		return out, nil
	}

	var report progressReporter
	if reporter != nil {
		report = reporter(run.Dir)
	}

	waitStart := now()
	finished, err := waitWithKeepAlive(ctx, run.Done, nil, time.Duration(timeoutMs)*time.Millisecond, report)
	if err != nil {
		return runOutput{}, err
	}

	if finished {
		out := finishedOutput(run, excerpt, in.ExcerptFrom)
		out.WaitTimeoutMsUsed = timeoutMs
		out.RememberWarning = warning
		return out, nil
	}

	if !expectedLooked {
		expected = expectedRun(in.Command, in.Cwd)
	}

	out := timedOutOutput(run, excerpt, in.ExcerptFrom)
	out.WaitTimeoutMsUsed = timeoutMs
	out.timedOutFields = timedOutFieldsAt(now(), readRunStart(run.Dir), waitStart, expected)
	out.RememberWarning = warning
	return out, nil
}

// taskInfoFor builds what a run started by a task records. The wait ends timeoutMs after the run
// starts. With wait=false it ends at the start, and no timeout is recorded.
func taskInfoFor(stamp *taskStamp, tool string, start time.Time, wait bool, timeoutMs, excerpt int, excerptFrom string) model.TaskInfo {
	until := start
	if wait {
		until = start.Add(time.Duration(timeoutMs) * time.Millisecond)
	}

	until = until.UTC()

	info := model.TaskInfo{TaskID: stamp.TaskID, TaskTool: tool, WaitUntil: &until, ExcerptBytes: &excerpt, ExcerptFrom: excerptFrom}
	if wait {
		info.WaitTimeoutMs = timeoutMs
	}

	return info
}

// finishedOutput builds the result for a fully completed run, reading
// meta.json to fill exit/signal/duration/line-count fields.
func finishedOutput(run *model.CaptureRun, excerpt int, excerptFrom string) runOutput {
	out := runOutput{ID: run.ID}

	failed := false
	if meta, err := model.ReadMeta(run.Dir); err == nil {
		ec := meta.ExitCode
		dur := meta.DurationMs
		outLines := meta.StdoutLines
		errLines := meta.StderrLines
		out.ExitCode = &ec
		out.DurationMs = &dur
		out.StdoutLines = &outLines
		out.StderrLines = &errLines
		if meta.Signal != nil {
			sig := *meta.Signal
			out.Signal = &sig
			failed = true
		}
		if ec != 0 {
			failed = true
		}
	}

	window := resolveExcerptWindow(excerptFrom, failed)
	stdout, outMore, _ := readWindow(filepath.Join(run.Dir, "stdout"), excerpt, window)
	stderr, errMore, _ := readWindow(filepath.Join(run.Dir, "stderr"), excerpt, window)
	out.StdoutExcerpt = stdout
	out.StderrExcerpt = stderr
	out.ExcerptFrom = window
	out.Truncated = outMore || errMore
	return out
}

// timedOutOutput builds the result for a run still in flight when the wait
// timeout fires. The child is left alone; capture continues on disk. The
// caller can use cg_meta / cg_stdout to check on it later.
func timedOutOutput(run *model.CaptureRun, excerpt int, excerptFrom string) runOutput {
	window := resolveExcerptWindow(excerptFrom, true)
	stdout, outMore, _ := readWindow(filepath.Join(run.Dir, "stdout"), excerpt, window)
	stderr, errMore, _ := readWindow(filepath.Join(run.Dir, "stderr"), excerpt, window)
	return runOutput{
		ID:            run.ID,
		TimedOut:      true,
		StdoutExcerpt: stdout,
		StderrExcerpt: stderr,
		ExcerptFrom:   window,
		Truncated:     outMore || errMore,
	}
}

// resolveExcerptWindow maps the user input plus the outcome onto a concrete
// window. "auto" (the default) picks head on success and tail on failure;
// explicit "head"/"tail" pass through unchanged.
func resolveExcerptWindow(from string, failed bool) string {
	if from == "" || from == excerptFromAuto {
		if failed {
			return excerptFromTail
		}
		return excerptFromHead
	}
	return from
}

// readWindow dispatches to the head or tail reader based on window.
func readWindow(path string, limit int, window string) (string, bool, error) {
	if window == excerptFromTail {
		return readTailExcerpt(path, limit)
	}
	return readExcerpt(path, limit)
}

// readExcerpt reads up to limit bytes from the head of path. hasMore reports
// whether the file holds more data than was returned.
func readExcerpt(path string, limit int) (content string, hasMore bool, err error) {
	f, err := model.OpenRunFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer f.Close()

	buf := make([]byte, limit)
	n, err := io.ReadFull(f, buf)
	switch {
	case err == nil:
		// Read filled the buffer; check if there's anything beyond it.
		one := make([]byte, 1)
		extra, _ := f.Read(one)
		return string(buf[:n]), extra > 0, nil
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		return string(buf[:n]), false, nil
	default:
		return string(buf[:n]), false, err
	}
}

// readTailExcerpt reads up to limit bytes from the tail of path. hasMore
// reports whether the file is larger than the returned window.
func readTailExcerpt(path string, limit int) (content string, hasMore bool, err error) {
	f, err := model.OpenRunFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	size := info.Size()
	n := int64(limit)
	if n > size {
		n = size
	}
	start := size - n
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return "", false, err
	}
	buf := make([]byte, n)
	read, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return string(buf[:read]), false, err
	}
	return string(buf[:read]), start > 0, nil
}
