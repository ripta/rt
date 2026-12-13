package mcp

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
	"github.com/ripta/rt/pkg/version"
)

// infoEnvAllowlist bounds which environment variables cg_info may report. It is
// a curated, non-sensitive diagnostic set; variables outside it are never read,
// so secrets cannot leak through this tool by mistake.
var infoEnvAllowlist = []string{
	"HOME",
	"LANG",
	"PATH",
	"PWD",
	"SHELL",
	"TERM",
	"TMPDIR",
	"USER",
}

// infoInput is the argument shape for `cg_info`. The tool takes no arguments.
type infoInput struct{}

// infoBuild holds the version and build diagnostics for the running server.
type infoBuild struct {
	Version   string `json:"version"`
	Commit    string `json:"commit,omitempty"`
	Dirty     bool   `json:"dirty"`
	GoVersion string `json:"go_version,omitempty"`
}

// infoOutput is the result shape for `cg_info`. Env contains only the
// allowlisted variables that are actually set in the server's environment.
//
// Cwd is the server's working directory. The server never changes directory
// over its lifetime, so this is fixed at process start; it is the directory a
// cg_run inherits when its own cwd argument is empty.
//
// SessionID names this server process. It is minted at start and stamped on
// every run and pool the server spawns, so a listing can be scoped to one
// server's runs.
//
// CaptureRoot is where this server records runs. A sandboxed shell may resolve
// a different TMPDIR, so the CLI needs this to find the server's runs.
type infoOutput struct {
	StartedAt   time.Time         `json:"started_at"`
	UptimeMs    int64             `json:"uptime_ms"`
	Cwd         string            `json:"cwd"`
	SessionID   string            `json:"session_id"`
	CaptureRoot string            `json:"capture_root"`
	Build       infoBuild         `json:"build"`
	Env         map[string]string `json:"env"`

	// RuleWarnings lists the warnings for the approval rules the server holds,
	// including rules a remember added since load.
	RuleWarnings []string `json:"rule_warnings,omitempty"`

	// RuleFiles lists each rules file the server was started with: the global file, then every
	// project candidate in the order the server tries them. State is loaded, absent, or shadowed.
	// It is the state at load, so it never says a file changed since.
	RuleFiles []approve.RuleFile `json:"rule_files,omitempty"`

	// SessionLayer describes the rules held for the current Claude Code session. They live in
	// memory only and end on /clear, on a restart, and on a client reconnect.
	SessionLayer infoSessionLayer `json:"session_layer"`
}

// The states of the session layer.
const (
	sessionStateAvailable   = "available"
	sessionStateUnavailable = "unavailable"
)

// infoSessionLayer is the session layer as cg_info reports it. State is available or unavailable.
// An unavailable layer says why in Reason and names HookCommand, the command that prints the hook
// entry that makes it available. Rules lists the session rules by kind and tokens, in a fixed order.
type infoSessionLayer struct {
	Layer       string            `json:"layer"`
	State       string            `json:"state"`
	Reason      string            `json:"reason,omitempty"`
	HookCommand string            `json:"hook_command,omitempty"`
	Rules       []infoSessionRule `json:"rules,omitempty"`
}

// infoSessionRule is one session rule.
type infoSessionRule struct {
	Kind   string   `json:"kind"`
	Tokens []string `json:"tokens"`
}

// sessionInfo reports the session layer from one read of the marker. It is nil-safe.
func (g *gate) sessionInfo() infoSessionLayer {
	out := infoSessionLayer{Layer: approve.SessionLayerLabel}

	view := g.sessionView()
	if view.Session == "" {
		out.State = sessionStateUnavailable
		out.Reason = view.Reason
		out.HookCommand = g.hookCommand()

		return out
	}

	out.State = sessionStateAvailable

	for _, r := range view.Rules {
		out.Rules = append(out.Rules, infoSessionRule{Kind: r.Kind.String(), Tokens: slices.Clone(r.Tokens)})
	}

	slices.SortFunc(out.Rules, func(a, b infoSessionRule) int {
		return cmp.Or(strings.Compare(a.Kind, b.Kind), slices.Compare(a.Tokens, b.Tokens))
	})

	return out
}

// hookCommand is the command that prints the hook entry, as this server's cg is invoked.
func (g *gate) hookCommand() string {
	if inv := g.invocationName(); inv != "" {
		return inv + " session hook"
	}

	return "cg session hook"
}

func registerInfo(s *mcpsdk.Server, v string, startedAt time.Time, sessionID string, g *gate) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "cg_info",
		Description: "Return diagnostics about the running cg MCP server: its start time and uptime, version and build info, its working directory (fixed at start; the directory a cg_run inherits when its cwd is empty), its session_id (minted at start and stamped on every run and pool this server spawns, so cg_list/cg_meta can scope to it), its capture_root (where runs are recorded; the cg CLI reads runs from here when TMPDIR is set to its parent), the set values of a curated allowlist of environment variables, rule_warnings (warnings about the loaded approval rules, such as a wrapper rule that ends on a bare flag or that a prefix allow makes pointless), session_layer (the rules remembered for the current Claude Code session, with their kind and tokens, or state unavailable with the reason and the command that prints the hook entry that enables it), and rule_files (each rules file with its path, its layer label of global or project, and its state: loaded, absent, or shadowed. Only the first project file that exists loads, so an edit to a shadowed file never applies).",
	}, func(_ context.Context, _ *mcpsdk.CallToolRequest, _ infoInput) (*mcpsdk.CallToolResult, infoOutput, error) {
		out, err := collectInfo(v, startedAt, sessionID, time.Now(), g.ruleWarnings(), g.ruleFiles())
		out.SessionLayer = g.sessionInfo()

		return nil, out, err
	})
}

// collectInfo assembles the cg_info response. The clock is threaded in as now
// so tests can assert a deterministic uptime.
func collectInfo(v string, startedAt time.Time, sessionID string, now time.Time, ruleWarnings []string, ruleFiles []approve.RuleFile) (infoOutput, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return infoOutput{}, fmt.Errorf("resolving working directory: %w", err)
	}
	return infoOutput{
		StartedAt:   startedAt,
		UptimeMs:    now.Sub(startedAt).Milliseconds(),
		Cwd:         cwd,
		SessionID:   sessionID,
		CaptureRoot: model.CaptureRoot(),
		Build:       buildInfo(v),
		Env:         allowedEnv(),

		RuleWarnings: ruleWarnings,
		RuleFiles:    ruleFiles,
	}, nil
}

// buildInfo reports the advertised version string alongside the vcs revision,
// dirty flag, and Go toolchain version pulled from the embedded build info.
// The version string mirrors what the server advertises to the MCP client; the
// remaining fields are best-effort and stay empty when build info is absent.
func buildInfo(v string) infoBuild {
	b := infoBuild{Version: v}
	vi, err := version.Get()
	if err != nil {
		return b
	}
	b.GoVersion = vi.BuildInfo.GoVersion
	for _, s := range vi.BuildInfo.Settings {
		switch s.Key {
		case "vcs.revision":
			b.Commit = s.Value
		case "vcs.modified":
			b.Dirty = s.Value == "true"
		}
	}
	return b
}

// allowedEnv returns the allowlisted environment variables that are set,
// preserving their values verbatim. Unset variables are omitted.
func allowedEnv() map[string]string {
	env := make(map[string]string)
	for _, k := range infoEnvAllowlist {
		if val, ok := os.LookupEnv(k); ok {
			env[k] = val
		}
	}
	return env
}
