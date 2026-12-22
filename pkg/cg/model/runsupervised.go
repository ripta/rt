package model

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"time"
)

// CaptureRun is an in-flight or completed capture. The on-disk layout matches
// the shell --capture path: $TMPDIR/cg/<ID>/{stdout,stderr,meta.json}. Done
// closes when the child exits and meta.json has been written. Pid is the
// child's pid, which is also its process-group ID, as reported over the
// supervisor's status pipe rather than read back from disk.
type CaptureRun struct {
	ID   string
	Dir  string
	Pid  int
	Done <-chan struct{}
}

// StartFailure is returned by RunSupervised when the child process cannot be
// started. The run directory is preserved on disk with a debug.json for
// post-mortem inspection via cg_meta and the other cg tools.
type StartFailure struct {
	RunID string
	Dir   string
	Err   error
}

func (e *StartFailure) Error() string { return e.Err.Error() }
func (e *StartFailure) Unwrap() error { return e.Err }

// SuperviseOptions carries the optional knobs for RunSupervised. Resolved is
// the executable identity computed for the command; when nil, RunSupervised
// resolves it itself. Cwd is passed through; empty inherits the caller's
// working directory. Env entries are appended to the supervisor's inherited
// environ, so MCP-supplied keys override the parent's; they ride the spec
// pipe and never appear in argv or on disk. Pool names the pool this run is a
// member of, threaded into the run's on-disk records; empty for standalone
// runs. SessionID names the cg mcp server that spawned the run, threaded the
// same way; empty for runs not spawned by a server.
type SuperviseOptions struct {
	Resolved *Resolution

	// Supervisor is the executable identity the server recorded at start. RunSupervised verifies it
	// before the spawn and execs its target. When nil, RunSupervised records the running executable
	// itself, which detects nothing.
	Supervisor *ExecIdentity

	// InnerExec pins offsets of args to the paths the child receives there. See SuperviseSpec.
	InnerExec map[int]string

	// Sandbox marks args as the encoded launch SandboxLaunch built. Resolved then names sandbox-exec.
	// A skipped sandbox leaves args as typed and only records why the profile was not applied.
	Sandbox *SandboxSpec

	Cwd       string
	Env       map[string]string
	Pool      string
	SessionID string

	// TaskInfo is set when an MCP task starts the run. It is written into every record of the run.
	TaskInfo

	// Parallelism is used only for the history record. It is 0 for a standalone run.
	Parallelism int
}

// RunSupervised starts args[0] with args[1:] under capture, parented by a
// detached `cg supervise-run` process whose lifetime matches the run's.
// stdout and stderr are written to $TMPDIR/cg/<ID>/{stdout,stderr}.
//
// The supervisor execs opts.Resolved.SpawnPath, the resolved path, while keeping
// args[0] as the child's argv[0], so a fresh PATH lookup at exec time cannot select a
// different file than the one the approval gate matched. Just before the spawn it
// checks that the resolved path still evaluates to the canonical path the gate saw.
//
// The supervisor runs in its own session courtesy Setsid, so the caller's exit
// cannot signal it. Done is driven by EOF on the supervisor's status pipe,
// which arrives only after meta.json is written, preserving the Done contract.
func RunSupervised(args []string, opts SuperviseOptions) (*CaptureRun, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("command is empty")
	}

	resolved := opts.Resolved
	if resolved == nil {
		resolved, _ = ResolveCommand(args, opts.Cwd)
	}

	cap, err := NewCapture()
	if err != nil {
		return nil, err
	}
	if err := cap.Close(); err != nil {
		return nil, fmt.Errorf("closing capture files: %w", err)
	}

	cwd := effectiveCwd(opts.Cwd)

	// A failure to launch the supervisor is reported like a child start
	// failure: the server writes debug.json and the run dir is preserved for
	// post-mortem inspection.
	failStart := func(err error) (*CaptureRun, error) {
		command, sandbox, skipped := args, "", ""
		if opts.Sandbox != nil {
			command, sandbox, skipped = opts.Sandbox.Command, opts.Sandbox.Name, opts.Sandbox.Skipped
		}

		info := RunInfo{ID: cap.ID, Command: command, Sandbox: sandbox, SandboxSkipped: skipped, Cwd: cwd, Pool: opts.Pool, SessionID: opts.SessionID, StartedAt: time.Now().UTC(), TaskInfo: opts.TaskInfo}
		_ = WriteStartDebug(cap.Dir, buildStartDebug(info, opts.Env, resolved, err))
		return nil, &StartFailure{RunID: cap.ID, Dir: cap.Dir, Err: err}
	}

	supervisor := opts.Supervisor
	if supervisor == nil {
		supervisor, err = CaptureExecIdentity(nil)
		if err != nil {
			return failStart(err)
		}
	}
	if err := supervisor.Verify(); err != nil {
		return failStart(err)
	}

	sup := supervisor.command("supervise-run", cap.Dir)
	sup.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	stdin, err := sup.StdinPipe()
	if err != nil {
		return failStart(fmt.Errorf("creating spec pipe: %w", err))
	}
	stdout, err := sup.StdoutPipe()
	if err != nil {
		return failStart(fmt.Errorf("creating status pipe: %w", err))
	}

	if err := sup.Start(); err != nil {
		return failStart(fmt.Errorf("starting supervisor: %w", err))
	}

	spec := SuperviseSpec{Argv: args, InnerExec: opts.InnerExec, Sandbox: opts.Sandbox, Cwd: cwd, Env: opts.Env, Pool: opts.Pool, SessionID: opts.SessionID, TaskInfo: opts.TaskInfo, Parallelism: opts.Parallelism}
	if resolved != nil {
		spec.Resolved = resolved.Resolved
		spec.Canonical = resolved.Canonical
	}

	ack, err := sendSpec(stdin, stdout, &spec)
	if err != nil {
		_ = sup.Wait()
		return failStart(err)
	}

	if !ack.Started {
		// The supervisor wrote debug.json for a child start failure and exits
		// on its own; reap it without blocking the caller.
		go func() {
			_, _ = io.Copy(io.Discard, stdout)
			_ = sup.Wait()
		}()
		return nil, &StartFailure{RunID: cap.ID, Dir: cap.Dir, Err: errors.New(ack.StartError)}
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, stdout)
		_ = sup.Wait()
	}()

	return &CaptureRun{ID: cap.ID, Dir: cap.Dir, Pid: ack.Pid, Done: done}, nil
}

// sendSpec writes the spawn spec to the supervisor's stdin, closes it, and
// decodes the single ack line from the status pipe. An EOF or decode error
// means the supervisor died before acking. spec is a *SuperviseSpec for run
// supervisors and a *PoolSpec for pool supervisors; both speak the same
// spec-then-ack protocol.
func sendSpec(stdin io.WriteCloser, stdout io.Reader, spec any) (SuperviseAck, error) {
	var ack SuperviseAck

	data, err := json.Marshal(spec)
	if err != nil {
		return ack, fmt.Errorf("encoding spawn spec: %w", err)
	}
	if _, err := stdin.Write(data); err != nil {
		return ack, fmt.Errorf("writing spawn spec: %w", err)
	}
	if err := stdin.Close(); err != nil {
		return ack, fmt.Errorf("closing spawn spec pipe: %w", err)
	}

	if err := json.NewDecoder(stdout).Decode(&ack); err != nil {
		return ack, fmt.Errorf("reading supervisor ack: %w", err)
	}
	return ack, nil
}

// buildStartDebug assembles the diagnostic payload written to debug.json when
// child.Start fails. info carries the shared start-time facts. resolved carries
// the absolute resolved path and the symlink-canonical path when they could be
// determined, so a post-mortem shows both the original command and the file cg
// tried to exec.
func buildStartDebug(info RunInfo, env map[string]string, resolved *Resolution, startErr error) *StartDebug {
	d := &StartDebug{
		RunInfo:    info,
		StartError: startErr.Error(),
	}
	if resolved != nil {
		d.ResolvedPath = resolved.Resolved
		d.CanonicalPath = resolved.Canonical
	}
	if v, ok := env["PATH"]; ok {
		d.Path = v
	} else {
		d.Path = os.Getenv("PATH")
	}
	return d
}

// mergeEnv returns base with overrides applied: matching keys are replaced in
// place; new keys are appended.
func mergeEnv(base []string, overrides map[string]string) []string {
	if len(overrides) == 0 {
		return base
	}

	out := make([]string, 0, len(base)+len(overrides))
	seen := make(map[string]struct{}, len(overrides))

	for _, kv := range base {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if v, ok := overrides[key]; ok {
			out = append(out, key+"="+v)
			seen[key] = struct{}{}
			continue
		}
		out = append(out, kv)
	}

	for k, v := range overrides {
		if _, ok := seen[k]; ok {
			continue
		}
		out = append(out, k+"="+v)
	}
	return out
}
