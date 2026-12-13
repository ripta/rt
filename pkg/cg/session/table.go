// Package session ties a Claude Code session to the `cg mcp` servers that run under it.
//
// Claude Code's SessionStart hook runs `cg session start`. The command writes a marker for the
// Claude Code process and, on a `/clear`, signals every cg server beneath that process. A server
// finds the marker by walking its own ancestors. The marker only ever narrows what a server
// trusts, and a missing or unreadable marker means no session.
package session

import (
	"time"

	"github.com/ripta/rt/pkg/cg/model"
)

// Table reads the process table. Tests replace it, so nothing here depends on real pids.
type Table interface {
	Lookup(pid int) (model.Process, error)
	List() ([]model.Process, error)
}

// SystemTable reads the live process table of the host.
type SystemTable struct{}

func (SystemTable) Lookup(pid int) (model.Process, error) { return model.LookupProcess(pid) }

func (SystemTable) List() ([]model.Process, error) { return model.ListProcesses() }

// startSkew is how far two readings of one process's start time may differ. Linux derives a start
// time from the boot time, which the clock can nudge by a second. A new process reusing a pid
// starts far outside this window, since pids do not wrap within seconds.
const startSkew = 2 * time.Second

func sameStart(a, b time.Time) bool {
	d := a.Sub(b)
	if d < 0 {
		d = -d
	}
	return d < startSkew
}
