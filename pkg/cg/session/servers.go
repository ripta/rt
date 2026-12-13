package session

import (
	"errors"
	"fmt"
	"path/filepath"
	"syscall"

	"github.com/ripta/rt/pkg/cg/model"
)

// Signal is what the hook sends a server on a `/clear`.
//
// A Go process with no handler for it keeps running, so an older server is unharmed. Nothing in
// Claude Code's own signal traffic uses it.
//
// The number is fixed from the first release.
const Signal = syscall.SIGUSR1

// Sender delivers a signal. Tests replace it.
type Sender func(pid int, sig syscall.Signal) error

// SystemSender signals a real process.
func SystemSender(pid int, sig syscall.Signal) error { return syscall.Kill(pid, sig) }

// IsServerArgv reports whether argv is a `cg mcp` server.
//
// A cg binary is a server only as `cg mcp ...`. The multi-call binary mounts cg at its top level,
// so it is a server only as `rt cg mcp ...`. A mount under another command word cannot be told
// apart from an unrelated command that carries the same words, and a signal's default action ends
// that command, so such a mount is not matched.
func IsServerArgv(argv []string) bool {
	if len(argv) < 2 {
		return false
	}

	switch filepath.Base(argv[0]) {
	case "cg":
		return argv[1] == "mcp"

	case "rt":
		return len(argv) > 2 && argv[1] == "cg" && argv[2] == "mcp"
	}
	return false
}

// descends reports whether pid has ancestor among its parents, reading each parent through look.
// The walk is bounded, so a cycle in a corrupt table ends it.
func descends(pid, ancestor int, look func(int) (int, bool)) bool {
	for range maxAncestors {
		parent, ok := look(pid)
		if !ok || parent <= 1 {
			return false
		}
		if parent == ancestor {
			return true
		}
		pid = parent
	}
	return false
}

// FindServers lists the cg servers beneath claude, through wrappers too.
func FindServers(table Table, claude int) ([]model.Process, error) {
	all, err := table.List()
	if err != nil {
		return nil, fmt.Errorf("listing processes: %w", err)
	}

	parent := make(map[int]int, len(all))
	for _, p := range all {
		parent[p.Pid] = p.Ppid
	}

	look := func(pid int) (int, bool) {
		ppid, ok := parent[pid]
		return ppid, ok
	}

	var servers []model.Process
	for _, p := range all {
		if IsServerArgv(p.Argv) && descends(p.Pid, claude, look) {
			servers = append(servers, p)
		}
	}
	return servers, nil
}

// SignalServers sends sig to every cg server beneath claude.
//
// Each process is read again right before its signal. It must still be the process that was
// listed, still a cg server, and still beneath claude, so a pid that was reused since the listing
// is never signalled.
//
// A few microseconds remain between that read and the signal, which no portable call closes.
func SignalServers(table Table, claude int, send Sender, sig syscall.Signal) ([]int, error) {
	servers, err := FindServers(table, claude)
	if err != nil {
		return nil, err
	}

	look := func(pid int) (int, bool) {
		p, err := table.Lookup(pid)
		if err != nil {
			return 0, false
		}
		return p.Ppid, true
	}

	var sent []int
	var errs []error
	for _, s := range servers {
		now, err := table.Lookup(s.Pid)
		if err != nil {
			continue
		}
		if !now.Started.Equal(s.Started) || !IsServerArgv(now.Argv) || !descends(s.Pid, claude, look) {
			continue
		}

		if err := send(s.Pid, sig); err != nil {
			if !errors.Is(err, syscall.ESRCH) {
				errs = append(errs, fmt.Errorf("signalling pid %d: %w", s.Pid, err))
			}
			continue
		}
		sent = append(sent, s.Pid)
	}
	return sent, errors.Join(errs...)
}
