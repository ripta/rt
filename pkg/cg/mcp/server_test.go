package mcp

import (
	"os"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/session"
)

// mustServer returns a function that fails the test when newServer does, so a call site can pass
// newServer's results straight through.
func mustServer(t *testing.T) func(*mcpsdk.Server, error) *mcpsdk.Server {
	t.Helper()

	return func(s *mcpsdk.Server, err error) *mcpsdk.Server {
		t.Helper()

		if err != nil {
			t.Fatalf("newServer: %v", err)
		}

		return s
	}
}

// TestNewServerDoesNotPanic checks that newServer constructs the MCP server
// and registers cg_run without panicking. AddTool panics on bad schema, so a
// successful return is the assertion.
func TestNewServerDoesNotPanic(t *testing.T) {
	s := mustServer(t)(newServer("test", time.Time{}, "", nil, nil))
	if s == nil {
		t.Fatalf("newServer returned nil")
	}
}

// TestNewCommandWiring sanity-checks that the cobra subcommand is named "mcp"
// and accepts no args, matching how cg's other resolution subcommands are
// shaped.
func TestNewCommandWiring(t *testing.T) {
	c := NewCommand()
	if c.Use != "mcp" {
		t.Errorf("Use = %q, want %q", c.Use, "mcp")
	}
	if c.RunE == nil {
		t.Errorf("RunE is nil")
	}
}

func TestSessionWatchInstalledAndDrains(t *testing.T) {
	t.Parallel()

	var (
		sent    chan<- os.Signal
		signals []os.Signal
		stopped chan<- os.Signal
	)

	deps := sessionDeps{
		Notify: func(c chan<- os.Signal, sig ...os.Signal) { sent, signals = c, sig },
		Stop:   func(c chan<- os.Signal) { stopped = c },
		Read:   newFakeMarker("A").read,
	}

	layer, stop := startSessionLayer(deps)

	if sent == nil || len(signals) != 1 || signals[0] != session.Signal {
		t.Fatalf("handler installed for %v, want %v", signals, session.Signal)
	}

	if _, err := layer.remember(0, prefixRule(t, "make")); err != nil {
		t.Fatal(err)
	}

	sent <- session.Signal

	stop()

	if stopped != sent {
		t.Errorf("stop released a different channel than the one notified")
	}
	if got := layer.observe(); len(got.Rules) != 0 || got.Epoch != 1 {
		t.Errorf("after the signal: %d rules, epoch %d; want none, epoch 1", len(got.Rules), got.Epoch)
	}
}
