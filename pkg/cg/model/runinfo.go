// Package model implements cg's capture-run domain: the on-disk model for
// runs and pools (meta, start, debug, and pool manifest records), execution
// (RunSupervised, PoolSupervised, and the supervise-run/supervise-pool
// commands that back them), resolution and locking, notes, grep, prune, and
// the `cg run` annotator. It has no dependency on package cg, approve, or
// mcp, so any of them can depend on it without an import cycle; package cg
// composes model's commands into the full `cg` tree alongside mcp and
// approvecmd.
package model

import (
	"os"
	"time"
)

// RunInfo holds the start-time facts common to every capture run. StartInfo,
// Meta, and StartDebug embed it so the three on-disk records stay in parity.
// Pool names the pool this run is a member of; empty for standalone runs.
// SessionID names the cg mcp server process that spawned this run; empty for
// runs not spawned by a server, including the standalone cg run CLI.
type RunInfo struct {
	ID      string   `json:"id"`
	Command []string `json:"command"`

	// Sandbox names the sandbox the run was launched under. Command is then the typed command, not
	// the sandbox-exec argv.
	Sandbox string `json:"sandbox,omitempty"`

	// SandboxSkipped is why the sandbox's profile was not applied, when cg ran inside an outer
	// sandbox. It is empty for a run that applied its profile.
	SandboxSkipped string `json:"sandbox_skipped,omitempty"`

	Cwd       string    `json:"cwd,omitempty"`
	Pool      string    `json:"pool,omitempty"`
	SessionID string    `json:"session_id,omitempty"`
	StartedAt time.Time `json:"started_at"`

	TaskInfo
}

// TaskInfo is what a run started inside an MCP task records, so a restarted server can answer a
// poll for the task from the run alone. Every field is empty for a run that no task started.
//
// WaitUntil is the instant the starting call's wait ends. WaitTimeoutMs is the wait that call
// applied, and zero means the call did not wait. ExcerptBytes and ExcerptFrom are the excerpt
// arguments the call carried, so the rebuilt result reads the same windows.
//
// ExcerptBytes is a pointer because a pool treats an explicit zero as "no excerpts" and an absent
// value as the default. Nil means the record carries no value, which every record written before the
// field existed does. TaskTool names the tool whose call started the task, so a lookup can tell a
// pool's record from a single run's when the pool never reached a manifest.
type TaskInfo struct {
	TaskID        string     `json:"task_id,omitempty"`
	TaskTool      string     `json:"task_tool,omitempty"`
	WaitUntil     *time.Time `json:"wait_until,omitempty"`
	WaitTimeoutMs int        `json:"wait_timeout_ms,omitempty"`
	ExcerptBytes  *int       `json:"excerpt_bytes,omitempty"`
	ExcerptFrom   string     `json:"excerpt_from,omitempty"`
}

// effectiveCwd records the run's working directory. An empty cwd means the
// child inherits the caller's directory, so resolve it to an absolute path.
func effectiveCwd(cwd string) string {
	if cwd != "" {
		return cwd
	}
	if wd, err := os.Getwd(); err == nil {
		return wd
	}
	return ""
}
