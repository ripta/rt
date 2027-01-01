// Package mcp implements `cg mcp`, a stdio MCP server that exposes cg's
// capture-run model as native MCP tools. The server is a thin wrapper over the
// same on-disk capture model the shell subcommands use, so a run started via
// `cg --capture -- cmd` is resolvable by the MCP tools and vice versa.
package mcp

import (
	"fmt"
	"os"
	"os/signal"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
	"github.com/ripta/rt/pkg/cg/session"
	"github.com/ripta/rt/pkg/version"
)

// serverOptions holds the flags for `cg mcp`.
type serverOptions struct {
	blindlyAllow  bool
	projectConfig []string
}

// NewCommand returns the `cg mcp` cobra subcommand.
func NewCommand() *cobra.Command {
	opts := &serverOptions{}
	c := &cobra.Command{
		Use:   "mcp",
		Short: "Start an MCP stdio server exposing cg's capture-run tools",
		Long: `Start an MCP stdio server exposing cg's capture-run tools.

The server records runs under $TMPDIR/cg, the same directory the other cg
subcommands use. Runs from either side are visible to both when TMPDIR matches.
When it does not, such as from a sandboxed shell, the cg_info tool reports the
server's capture_root; set TMPDIR to its parent to read the server's runs.`,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServer(cmd, opts)
		},
	}
	c.Flags().BoolVar(&opts.blindlyAllow, "blindly-allow", false,
		"disable the cg_run approval gate for this server process (forces allow-all)")
	c.Flags().StringSliceVar(&opts.projectConfig, "project-config", nil,
		"project-specific approval rules files, tried in order (first existing wins; default "+strings.Join(approve.DefaultProjectFiles(), ", ")+"). A relative value joins the project root. An absolute value, or one starting with ~, names that exact file")
	return c
}

func runServer(cmd *cobra.Command, opts *serverOptions) error {
	v := version.GetString()
	if v == "" {
		v = "unknown"
	}

	store, err := approve.Load(approve.LoadOptions{ProjectFiles: opts.projectConfig})
	if err != nil {
		return fmt.Errorf("loading approval rules: %w", err)
	}
	g := &gate{store: store, blindlyAllow: opts.blindlyAllow, invocation: model.CommandInvocation(cmd)}

	layer, stopSession := startSessionLayer(sessionDeps{Notify: signal.Notify, Stop: signal.Stop, Read: systemMarkerReader()})
	defer stopSession()

	g.session = layer

	sessionID, err := model.GenerateSessionID()
	if err != nil {
		return fmt.Errorf("generating session id: %w", err)
	}

	supervisor, err := model.CaptureExecIdentity(model.CommandPrefix(cmd))
	if err != nil {
		return fmt.Errorf("recording the cg executable: %w", err)
	}

	s, err := newServer(v, time.Now(), sessionID, g, supervisor, withTaskProbeLog(os.Getenv(taskProbeLogEnv)))
	if err != nil {
		return err
	}

	return s.Run(cmd.Context(), &mcpsdk.StdioTransport{})
}

// serverInstructions is the instructions text for a server run as invocation.
func serverInstructions(invocation string) string {
	return baseServerInstructions + "\n\n" + rulesInstructions(invocation)
}

// rulesInstructions points an agent that must edit cg's approval rules at the reference.
func rulesInstructions(invocation string) string {
	return "To add or change cg approval rules, run `" + model.RulesHelpCommand(invocation) + "` in a shell for the rules reference. Rule edits apply only after the server restarts. Call cg_check to see what cg_run decides now and what a restarted server would decide, for the saved files or for candidate rules text."
}

// baseServerInstructions steers clients away from polling long runs. Claude Code moves an MCP call that
// outlives its auto-background threshold into a background task and notifies the model when it
// completes, so one blocking call costs a single turn where a cg_wait loop costs one per timeout.
//
// A blocking call stays alive past the client's idle timeout because cg mcp sends progress
// notifications while it waits.
const baseServerInstructions = `Use cg_run or cg_run_many for builds, tests, and other slow or noisy commands. They save the full output, so don't pipe to tail or redirect to a file. They start no shell, so | and > would be passed as literal arguments. Use your shell tool for quick lookups, pipelines, and loops over quick commands.

For a long-running command, call cg_run or cg_run_many synchronously and set wait_timeout_ms above the expected duration. The default is 60000, which is shorter than most builds and test suites.

Do not guess the expected duration. Call cg_stats with the command to see how long earlier runs took, or set wait_timeout_auto so cg sizes the wait from that history. An explicit wait_timeout_ms wins over wait_timeout_auto. The response reports the value used as wait_timeout_ms_used.

A response that timed out carries elapsed_ms and, when earlier runs exist, history. Use them to size the next cg_wait timeout.

If the client moves the call to the background, keep working or end the turn. Do not poll a backgrounded call with cg_wait. The client delivers the result when the run finishes.

A call that needs approval may return as a task before the user answers. Its command has not run yet. Do not call the tool again for that command while the task waits, since that stacks a second approval. The task completes with the command's result once it has run. It completes with a refusal, and nothing ran, when the user declines or the approval expires. When a task result reports a timed-out wait, the run goes on. Resume it with cg_wait on the run id in that result.

Use wait=false only to run other work alongside the command.

If a cg call fails because the connection closed, the server was probably restarted, often by the user to load new approval rules. Runs and pools that had started keep going, and their output is still recorded. Do not run the command again yet. Once cg is back, find the run with cg_list by command and start time, then wait for it with cg_wait. The list covers other sessions too, and a pool row shows no command, so confirm with cg_meta. If there is no matching run, the command probably never started, such as when it was still waiting for approval, and you can call again.

The cg CLI reads the same run records as these tools. To inspect many runs without pulling their output into context, write a shell script that calls cg meta, cg grep, cg wait, or cg search -o json, all of which print JSON, and have it print only a summary. Runs live under the capture_root that cg_info reports. A sandboxed shell often resolves a different TMPDIR than this server, so set TMPDIR to the parent of capture_root for those commands. Start runs with cg_run or cg_run_many; a sandboxed shell usually cannot write under this server's capture root.`

// runOrigin is what the server stamps on every run it starts. Supervisor is the cg executable
// recorded at server start. Only tests leave it nil; see model.SuperviseOptions.
type runOrigin struct {
	SessionID  string
	Supervisor *model.ExecIdentity
}

// taskProbeLogEnv names the file the task probe appends its events to. The probe's in-memory log
// dies with the server, so a run that restarts the server sets it to read the log afterwards.
const taskProbeLogEnv = "CG_TASK_TEST_LOG"

// serverOption adjusts a server newServer builds. Tests that need none pass none.
type serverOption func(*serverConfig)

type serverConfig struct {
	taskProbeLog string

	// now and loc are the clock and the zone every task reads. No task code calls time.Now or
	// time.Local, so a test fixes both.
	now func() time.Time
	loc *time.Location
}

// withClock sets the clock and the zone the task layer and the approval forms use.
func withClock(now func() time.Time, loc *time.Location) serverOption {
	return func(c *serverConfig) { c.now, c.loc = now, loc }
}

func withTaskProbeLog(path string) serverOption {
	return func(c *serverConfig) { c.taskProbeLog = path }
}

// newServer constructs a fully-registered MCP server. Pulled out so tests can
// drive it without going through stdio. startedAt is the server's start time
// and sessionID names this server process; both are reported by cg_info and
// fixed for the process's lifetime. supervisor is the cg executable recorded at start, checked
// before every spawn.
func newServer(v string, startedAt time.Time, sessionID string, g *gate, supervisor *model.ExecIdentity, opts ...serverOption) (*mcpsdk.Server, error) {
	cfg := serverConfig{now: time.Now, loc: time.Local}
	for _, opt := range opts {
		opt(&cfg)
	}

	// The tasks extension is advertised for the tools that answer with a task, through the task layer
	// registered below. Logging is listed because setting capabilities replaces the SDK's default, which is
	// logging alone.
	caps := &mcpsdk.ServerCapabilities{Logging: &mcpsdk.LoggingCapabilities{}}
	caps.AddExtension(tasksExtension, map[string]any{})

	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "cg", Version: v}, &mcpsdk.ServerOptions{
		Instructions: serverInstructions(g.invocationName()),
		Capabilities: caps,
	})
	layer := newTaskLayer(cfg.now)
	if err := layer.register(s); err != nil {
		return nil, fmt.Errorf("registering the task methods: %w", err)
	}

	reg := newRunRegistry()
	origin := runOrigin{SessionID: sessionID, Supervisor: supervisor}

	// One set of offers serves both tools, since building it points the layer's unknown-id lookup at
	// it. A second one would replace the first.
	tasks := newTaskApprovals(layer, cfg.loc)
	registerRun(s, reg, g, origin, tasks)
	registerRunMany(s, reg, g, origin, tasks)
	registerList(s)
	registerMeta(s)
	registerStats(s)
	registerWait(s, reg)
	registerCancel(s, reg, g.invocationName())
	registerPaths(s)
	registerStreams(s)
	registerGrep(s)
	registerSearch(s)
	registerPrune(s)
	registerNotes(s)
	registerElicitTest(s, g)
	registerInfo(s, v, startedAt, sessionID, g)
	registerCheck(s, g, origin)

	probe := newTaskProbe(layer)
	probe.logPath = cfg.taskProbeLog
	if probe.logPath != "" {
		probe.record(taskEvent{Method: "server", Detail: fmt.Sprintf("started, pid %d", os.Getpid())})
	}

	registerTaskTest(s, probe)

	return s, nil
}

// addTool registers a tool marked read-only. Claude Code prompts in plan mode for any tool without
// readOnlyHint, even one that settings allow. cg gates the commands it runs through its own approval
// rules, so every cg tool registers through here and declares the hint.
func addTool[In, Out any](s *mcpsdk.Server, t *mcpsdk.Tool, h mcpsdk.ToolHandlerFor[In, Out]) {
	t.Annotations = &mcpsdk.ToolAnnotations{ReadOnlyHint: true}
	mcpsdk.AddTool(s, t, h)
}

// sessionDeps is what the signal wiring needs from the process. Tests inject each field, so none of
// them sends a real signal or reads a real marker.
type sessionDeps struct {
	Notify func(chan<- os.Signal, ...os.Signal)
	Stop   func(chan<- os.Signal)
	Read   markerReader
}

// startSessionLayer builds the session layer and installs the handler that drops its rules on the
// hook's signal. It returns the layer and a function that removes the handler and waits for it.
//
// The handler is installed before the server serves a call. The channel holds one signal, so a
// /clear that arrives while the handler is busy is not lost. The handler only drops rules and bumps
// the epoch. It does no marker I/O. The next call reads the marker for the new session.
//
// A call that races the runtime's delivery of the signal to the handler can still see the old rules.
// That window is as short as the one between the hook's write and its signal.
func startSessionLayer(deps sessionDeps) (*sessionLayer, func()) {
	layer := newSessionLayer(deps.Read)

	c := make(chan os.Signal, 1)
	deps.Notify(c, session.Signal)

	done := make(chan struct{})

	go func() {
		defer close(done)

		for range c {
			layer.clear()
		}
	}()

	return layer, func() {
		deps.Stop(c)
		close(c)
		<-done
	}
}

// systemMarkerReader reads the marker for this process's Claude Code ancestor. It resolves the marker
// directory once. When that fails, the reader always fails, so the layer is unavailable and the
// server still runs.
func systemMarkerReader() markerReader {
	dir, err := session.DefaultDir()
	if err != nil {
		return func() (string, error) { return "", err }
	}

	pid := os.Getpid()

	return func() (string, error) {
		m, err := session.FindMarker(dir, pid, session.SystemTable{})
		if err != nil {
			return "", err
		}

		return m.SessionID, nil
	}
}
