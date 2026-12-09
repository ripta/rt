package cg

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/ripta/rt"
	"github.com/ripta/rt/pkg/cg/session"
)

type hookEntryJSON struct {
	Hooks []struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	} `json:"hooks"`
}

// The printed entry and the README section are one text, and the entry names the subcommand and the
// binary that every released build must keep serving. The command is a one-way door, since users
// paste the entry into settings that outlive a build.
func TestSessionHookEntryMatchesReadme(t *testing.T) {
	out, err := runCgCommand("session", "hook")
	if err != nil {
		t.Fatalf("cg session hook: %v", err)
	}

	section, err := session.HookSection(rt.README)
	if err != nil {
		t.Fatalf("README hook section: %v", err)
	}
	if got, want := out, section+"\n"; got != want {
		t.Errorf("printed entry differs from the README section:\n%s\nwant:\n%s", got, want)
	}

	if !strings.Contains(out, "hooks.SessionStart") {
		t.Errorf("the entry does not name its settings array:\n%s", out)
	}

	_, after, ok := strings.Cut(out, "```json\n")
	if !ok {
		t.Fatalf("no json block in:\n%s", out)
	}
	block, _, ok := strings.Cut(after, "```")
	if !ok {
		t.Fatalf("unterminated json block in:\n%s", out)
	}

	var entry hookEntryJSON
	if err := json.NewDecoder(bytes.NewReader([]byte(block))).Decode(&entry); err != nil {
		t.Fatalf("the entry is not valid JSON: %v", err)
	}
	if len(entry.Hooks) != 1 || entry.Hooks[0].Type != "command" || entry.Hooks[0].Command != "cg session start" {
		t.Errorf("entry = %+v, want one command hook running `cg session start`", entry)
	}
}

func TestSessionStartIsRegistered(t *testing.T) {
	cmd, _, err := NewCommand().Find([]string{"session", "start"})
	if err != nil || cmd.Name() != "start" {
		t.Fatalf("Find = %v, %v", cmd, err)
	}
}
