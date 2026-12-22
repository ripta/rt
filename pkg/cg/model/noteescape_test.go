package model

import (
	"strings"
	"testing"
	"time"
)

// A tag is stored data, so `cg note ls` must not write its escape bytes to the terminal. The message
// body is deliberately not covered: it is free-form text.
func TestNoteLsEscapesTagControlBytes(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedNote(t, Note{
		ID:        "AAAAAA",
		CreatedAt: time.Now(),
		Keys:      map[string]string{"k\x1b]0;x\x07": "v\x1b[31m"},
		Message:   "hello",
	})

	stdout, stderr, err := runCgSplit("note", "ls")
	if err != nil {
		t.Fatalf("note ls: %v (stderr=%q)", err, stderr)
	}
	if strings.ContainsAny(stdout, "\x1b\x07") {
		t.Errorf("note ls output holds a raw control byte: %q", stdout)
	}
	if !strings.Contains(stdout, `v\x1b[31m`) {
		t.Errorf("note ls output = %q, want the tag's ESC shown as \\x1b", stdout)
	}
}
