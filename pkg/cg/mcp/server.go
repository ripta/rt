// Package mcp implements `cg mcp`, a stdio MCP server that exposes cg's
// capture-run model as native MCP tools. The server is a thin wrapper over the
// same on-disk capture model the shell subcommands use, so a run started via
// `cg --capture -- cmd` is resolvable by the MCP tools and vice versa.
package mcp

import (
	"fmt"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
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

	sessionID, err := model.GenerateSessionID()
	if err != nil {
		return fmt.Errorf("generating session id: %w", err)
	}

	supervisor, err := model.CaptureExecIdentity(model.CommandPrefix(cmd))
	if err != nil {
		return fmt.Errorf("recording the cg executable: %w", err)
	}

	s := newServer(v, time.Now(), sessionID, g, supervisor)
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
const baseServerInstructions = `For a long-running command, call cg_run or cg_run_many synchronously and set wait_timeout_ms above the expected duration. The default is 60000, which is shorter than most builds and test suites.

Do not guess the expected duration. Call cg_stats with the command to see how long earlier runs took, or set wait_timeout_auto so cg sizes the wait from that history. An explicit wait_timeout_ms wins over wait_timeout_auto. The response reports the value used as wait_timeout_ms_used.

A response that timed out carries elapsed_ms and, when earlier runs exist, history. Use them to size the next cg_wait timeout.

If the client moves the call to the background, keep working or end the turn. Do not poll with cg_wait. The client delivers the result when the run finishes.

Use wait=false only to run other work alongside the command. Use cg_wait to resume a run whose original call was lost, such as after a client restart. Runs are recorded on disk, so the ID stays valid.

The cg CLI reads the same run records as these tools. To inspect many runs without pulling their output into context, write a shell script that calls cg meta, cg grep, or cg wait, all of which print JSON, and have it print only a summary. Runs live under the capture_root that cg_info reports. A sandboxed shell often resolves a different TMPDIR than this server, so set TMPDIR to the parent of capture_root for those commands. Start runs with cg_run or cg_run_many; a sandboxed shell usually cannot write under this server's capture root.`

// runOrigin is what the server stamps on every run it starts. Supervisor is the cg executable
// recorded at server start. Only tests leave it nil; see model.SuperviseOptions.
type runOrigin struct {
	SessionID  string
	Supervisor *model.ExecIdentity
}

// newServer constructs a fully-registered MCP server. Pulled out so tests can
// drive it without going through stdio. startedAt is the server's start time
// and sessionID names this server process; both are reported by cg_info and
// fixed for the process's lifetime. supervisor is the cg executable recorded at start, checked
// before every spawn.
func newServer(v string, startedAt time.Time, sessionID string, g *gate, supervisor *model.ExecIdentity) *mcpsdk.Server {
	s := mcpsdk.NewServer(&mcpsdk.Implementation{Name: "cg", Version: v}, &mcpsdk.ServerOptions{Instructions: serverInstructions(g.invocationName())})
	reg := newRunRegistry()
	origin := runOrigin{SessionID: sessionID, Supervisor: supervisor}
	registerRun(s, reg, g, origin)
	registerRunMany(s, reg, g, origin)
	registerList(s)
	registerMeta(s)
	registerStats(s)
	registerWait(s, reg)
	registerCancel(s, reg)
	registerPaths(s)
	registerStreams(s)
	registerGrep(s)
	registerPrune(s)
	registerNotes(s)
	registerElicitTest(s, g)
	registerInfo(s, v, startedAt, sessionID, g)
	registerCheck(s, g, origin)
	return s
}
