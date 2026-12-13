package cg

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/spf13/cobra"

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

	if n := strings.Count(out, "```json\n"); n != 1 {
		t.Errorf("the entry holds %d json blocks, want exactly one", n)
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

	if cmd := entry.Hooks[0].Command; strings.Contains(cmd, "/") || strings.HasPrefix(cmd, "~") {
		t.Errorf("command %q names a path, which an upgrade can remove", cmd)
	}
}

// Under `rt cg` the printed entry runs `rt cg session start`, since a bare `cg` may not be on PATH.
// Only that one string differs from the README section.
func TestSessionHookEntryUnderMulticallMount(t *testing.T) {
	root := &cobra.Command{Use: "rt", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(NewCommand())

	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"cg", "session", "hook"})

	if err := root.Execute(); err != nil {
		t.Fatalf("rt cg session hook: %v; output %q", err, out.String())
	}

	section, err := session.HookSection(rt.README)
	if err != nil {
		t.Fatalf("README hook section: %v", err)
	}

	want, err := session.HookEntry(section, "rt cg")
	if err != nil {
		t.Fatalf("HookEntry: %v", err)
	}
	if got := out.String(); got != want+"\n" {
		t.Errorf("printed entry differs from the README section with one replacement:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(out.String(), `"command": "rt cg session start"`) {
		t.Errorf("the entry does not run `rt cg session start`:\n%s", out.String())
	}
	if strings.Contains(out.String(), `"cg session start"`) {
		t.Errorf("the entry still holds the standalone command:\n%s", out.String())
	}
}

var observedTableRE = regexp.MustCompile(`Claude Code \d+\.\d+\.\d+, observed on \d{4}-\d{2}-\d{2}`)

type readmeSessionDocTest struct {
	Name   string
	Where  string
	Phrase string
}

var readmeSessionDocTests = []readmeSessionDocTest{
	{Name: "session choice in help rules", Where: "rules", Phrase: "Remembering for the Claude Code session"},
	{Name: "reconnect drops rules", Where: "rules", Phrase: "reconnect the server with `/mcp`"},
	{Name: "rules name the install command", Where: "rules", Phrase: "`cg session hook`"},
	{Name: "recheck", Where: "readme", Phrase: "Recheck the table after upgrading Claude Code"},
	{Name: "downgrade", Where: "readme", Phrase: "Remove the hook before you install a cg without `cg session`"},
	{Name: "marker protection", Where: "readme", Phrase: "Protect the marker directory from gated commands"},
	{Name: "install with the MCP config's binary", Where: "readme", Phrase: "run `cg session hook` with the binary your MCP config names"},
}

// The README is the user's only documentation of the session choice. This pins one phrase per topic
// over whitespace-normalized text, so deleting or renaming a topic fails. It does not check what the
// surrounding prose says.
func TestReadmeSessionDocs(t *testing.T) {
	readme := strings.Join(strings.Fields(rt.README), " ")

	const begin, end = "<!-- cg-rules:begin -->", "<!-- cg-rules:end -->"

	_, rest, ok := strings.Cut(readme, begin)
	if !ok {
		t.Fatalf("README has no %s", begin)
	}
	rules, _, ok := strings.Cut(rest, end)
	if !ok {
		t.Fatalf("README has no %s", end)
	}

	if !observedTableRE.MatchString(readme) {
		t.Errorf("README does not name the Claude Code version and date the table was observed under")
	}

	for _, test := range readmeSessionDocTests {
		t.Run(test.Name, func(t *testing.T) {
			text := readme
			if test.Where == "rules" {
				text = rules
			}

			if !strings.Contains(text, test.Phrase) {
				t.Errorf("README %s lacks %q", test.Where, test.Phrase)
			}
		})
	}
}

func TestSessionStartIsRegistered(t *testing.T) {
	cmd, _, err := NewCommand().Find([]string{"session", "start"})
	if err != nil || cmd.Name() != "start" {
		t.Fatalf("Find = %v, %v", cmd, err)
	}
}
