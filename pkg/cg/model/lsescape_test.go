package model

import (
	"strings"
	"testing"
)

// A command that holds an ESC byte must not reach the terminal raw through `cg ls` or `cg stats`.
// This pins the fix for the COMMAND column, which escaped only four bytes.
func TestLsCommandColumnEscapesControlBytes(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedRunDir(t, "AAAAAA", &Meta{RunInfo: RunInfo{ID: "AAAAAA", Command: []string{"printf", "\x1b[31mred\x07\x9b"}}})

	stdout, stderr, err := runCgSplit("ls")
	if err != nil {
		t.Fatalf("ls: %v (stderr=%q)", err, stderr)
	}
	for _, b := range []string{"\x1b", "\x07", "\u009b"} {
		if strings.Contains(stdout, b) {
			t.Errorf("ls output holds raw %q: %q", b, stdout)
		}
	}
	if !strings.Contains(stdout, `\x1b[31mred`) {
		t.Errorf("ls output = %q, want the ESC shown as \\x1b", stdout)
	}
}
