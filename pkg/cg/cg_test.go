package cg

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// runCgCommand executes the cg cobra command with the given args and returns
// the captured output and error.
func runCgCommand(args ...string) (string, error) {
	var buf bytes.Buffer
	cmd := NewCommand()
	cmd.SetOut(&buf)
	cmd.SetErr(&buf)
	cmd.SetArgs(args)
	err := cmd.Execute()
	return buf.String(), err
}

func TestUnknownSubcommandErrors(t *testing.T) {
	_, err := runCgCommand("prnue")
	if err == nil {
		t.Fatal("expected unknown command error")
	}
	if !strings.Contains(err.Error(), "unknown command") {
		t.Errorf("error = %q, want to contain %q", err.Error(), "unknown command")
	}
}

func TestBareCgDashDashErrors(t *testing.T) {
	_, err := runCgCommand("--", "echo", "hi")
	if err == nil {
		t.Fatal("expected error; bare cg no longer execs")
	}

	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected *ExitError, got %T: %v", err, err)
	}
	if exitErr.Code != 2 {
		t.Errorf("exit code = %d, want 2", exitErr.Code)
	}
}

// A multicall binary mounts cg under its own root, and cobra adds its help command only to that
// root. `rt cg help run` must print the topic instead of failing as an unknown command.
func TestHelpUnderMulticallMount(t *testing.T) {
	root := &cobra.Command{Use: "rt", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(NewCommand())

	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"cg", "help", "run"})

	if err := root.Execute(); err != nil {
		t.Fatalf("rt cg help run: %v; output %q", err, out.String())
	}
	if !strings.Contains(out.String(), "Usage:") {
		t.Errorf("output lacks run's usage: %.200q", out.String())
	}

	out.Reset()
	root.SetArgs([]string{"cg", "help", "nonesuch"})
	if err := root.Execute(); err == nil {
		t.Error("rt cg help nonesuch succeeded, want an error")
	}
}

func TestRuleCommandRegistered(t *testing.T) {
	out, err := runCgCommand("rule", "--help")
	if err != nil {
		t.Fatalf("cg rule --help: %v", err)
	}

	for _, want := range []string{"ls", "add", "rm"} {
		if !strings.Contains(out, want) {
			t.Errorf("cg rule --help = %q, want subcommand %q", out, want)
		}
	}
}
