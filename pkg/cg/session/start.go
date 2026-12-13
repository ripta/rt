package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"
)

// maxHookInput bounds what the hook reads from stdin. A SessionStart payload is a few hundred
// bytes, and the cap keeps a runaway writer from filling memory.
const maxHookInput = 64 << 10

// sourceClear is the SessionStart source of a `/clear`. Only it signals the servers.
const sourceClear = "clear"

// hookInput is the part of Claude Code's SessionStart payload the hook reads. Unknown keys are
// ignored, since Claude Code adds fields between releases.
type hookInput struct {
	SessionID string `json:"session_id"`
	Source    string `json:"source"`
}

func parseHookInput(r io.Reader) (hookInput, error) {
	raw, err := io.ReadAll(io.LimitReader(r, maxHookInput+1))
	if err != nil {
		return hookInput{}, fmt.Errorf("reading hook input: %w", err)
	}
	if len(raw) > maxHookInput {
		return hookInput{}, fmt.Errorf("hook input is larger than %d bytes", maxHookInput)
	}

	var in hookInput
	if err := json.NewDecoder(bytes.NewReader(raw)).Decode(&in); err != nil {
		return hookInput{}, fmt.Errorf("decoding hook input: %w", err)
	}
	return in, nil
}

// StartDeps are the ports of the hook. The zero value is not usable. Use SystemStartDeps.
type StartDeps struct {
	Table   Table
	Dir     func() (string, error)
	Now     func() time.Time
	Getppid func() int
	Send    Sender
}

// SystemStartDeps wires the hook to the live host.
func SystemStartDeps() StartDeps {
	return StartDeps{
		Table:   SystemTable{},
		Dir:     DefaultDir,
		Now:     time.Now,
		Getppid: os.Getppid,
		Send:    SystemSender,
	}
}

// Start is the SessionStart hook.
//
// The Claude Code process is the hook's own parent. A parent of pid 1 or lower means that process
// has already exited, so the hook writes nothing, signals nothing, and reports the error.
//
// The hook writes the marker for that process, then signals the servers when the source is
// `clear`. The signal goes out even when the marker write failed, because a hidden `/clear` is the
// exposure the signal exists to close. The marker's content never decides whether to signal.
func Start(stdin io.Reader, d StartDeps) error {
	in, err := parseHookInput(stdin)
	if err != nil {
		return err
	}
	if in.Source == "" {
		return errors.New("hook input has no source")
	}

	claude := d.Getppid()
	if claude <= 1 {
		return fmt.Errorf("the hook's parent is pid %d, so the Claude Code process has exited", claude)
	}

	var errs []error
	if err := writeFor(d, claude, in); err != nil {
		errs = append(errs, err)
	}

	if in.Source == sourceClear {
		if _, err := SignalServers(d.Table, claude, d.Send, Signal); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func writeFor(d StartDeps, claude int, in hookInput) error {
	if !validSessionID(in.SessionID) {
		return errors.New("hook input has no usable session_id")
	}

	proc, err := d.Table.Lookup(claude)
	if err != nil {
		return fmt.Errorf("reading the Claude Code process %d: %w", claude, err)
	}

	dir, err := d.Dir()
	if err != nil {
		return err
	}

	m := Marker{ClaudePid: claude, ClaudeStartedAt: proc.Started, SessionID: in.SessionID}
	if err := WriteMarker(dir, m); err != nil {
		return err
	}

	return PruneMarkers(dir, d.Table, d.Now())
}
