package session

import (
	"bytes"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const sampleReadme = "intro\n" + hookBeginMarker + "\n\nthe entry\n\n" + hookEndMarker + "\ntail"

type hookSectionTest struct {
	Name    string
	Doc     string
	Want    string
	WantErr string
}

var hookSectionTests = []hookSectionTest{
	{Name: "marked", Doc: sampleReadme, Want: "the entry"},
	{Name: "no begin", Doc: "body\n" + hookEndMarker, WantErr: "missing " + hookBeginMarker},
	{Name: "no end", Doc: hookBeginMarker + "\nbody", WantErr: "missing " + hookEndMarker},
	{Name: "end before begin", Doc: hookEndMarker + "\n" + hookBeginMarker + "\nbody", WantErr: "missing " + hookEndMarker},
	{Name: "empty", Doc: hookBeginMarker + "\n \n" + hookEndMarker, WantErr: "empty"},
}

func TestHookSection(t *testing.T) {
	for _, test := range hookSectionTests {
		t.Run(test.Name, func(t *testing.T) {
			got, err := HookSection(test.Doc)
			if test.WantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.WantErr) {
					t.Fatalf("err = %v, want containing %q", err, test.WantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != test.Want {
				t.Errorf("got %q, want %q", got, test.Want)
			}
		})
	}
}

func TestHookCommandPrintsTheSection(t *testing.T) {
	var out bytes.Buffer
	cmd := newCommand(sampleReadme, newStartFixture(t).Deps)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"hook"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if got, want := out.String(), "the entry\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}

func TestHookCommandReportsAMissingSection(t *testing.T) {
	cmd := newCommand("no markers here", newStartFixture(t).Deps)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"hook"})

	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "unavailable in this build") {
		t.Fatalf("err = %v, want the unavailable-entry error", err)
	}
}

// Claude Code adds a SessionStart hook's stdout to the conversation, so a successful start prints
// nothing.
func TestStartCommandPrintsNothing(t *testing.T) {
	var out bytes.Buffer
	cmd := newCommand(sampleReadme, newStartFixture(t).Deps)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetIn(strings.NewReader(hookJSON("startup", "sess-b")))
	cmd.SetArgs([]string{"start"})

	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if out.Len() != 0 {
		t.Errorf("output = %q, want none", out.String())
	}
}

const entryReadme = hookBeginMarker + "\nrun it\n{ \"command\": \"cg session start\" }\n" + hookEndMarker

type hookEntryTest struct {
	Name       string
	Section    string
	Invocation string
	Want       string
	WantErr    string
}

var hookEntryTests = []hookEntryTest{
	{Name: "empty invocation", Section: `{ "command": "cg session start" }`, Invocation: "", Want: `{ "command": "cg session start" }`},
	{Name: "standalone cg", Section: `{ "command": "cg session start" }`, Invocation: "cg", Want: `{ "command": "cg session start" }`},
	{
		Name:       "mounted",
		Section:    "use cg from PATH\n{ \"command\": \"cg session start\" }\ndone",
		Invocation: "rt cg",
		Want:       "use cg from PATH\n{ \"command\": \"rt cg session start\" }\ndone",
	},
	{Name: "no anchor", Section: "nothing here", Invocation: "rt cg", WantErr: "0 copies"},
	{Name: "two anchors", Section: `"cg session start" "cg session start"`, Invocation: "rt cg", WantErr: "2 copies"},
	{Name: "no anchor but standalone", Section: "nothing here", Invocation: "cg", Want: "nothing here"},
}

func TestHookEntry(t *testing.T) {
	for _, test := range hookEntryTests {
		t.Run(test.Name, func(t *testing.T) {
			got, err := HookEntry(test.Section, test.Invocation)
			if test.WantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.WantErr) {
					t.Fatalf("err = %v, want containing %q", err, test.WantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != test.Want {
				t.Errorf("got %q, want %q", got, test.Want)
			}
		})
	}
}

// The invocation is the command path of the cg that holds `session`, not of `hook` or `session`
// itself. A mount under `rt` must print `rt cg session start`.
func TestHookCommandUsesItsInvocation(t *testing.T) {
	cg := &cobra.Command{Use: "cg"}
	cg.AddCommand(newCommand(entryReadme, newStartFixture(t).Deps))

	root := &cobra.Command{Use: "rt", SilenceErrors: true, SilenceUsage: true}
	root.AddCommand(cg)

	var out bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&out)
	root.SetArgs([]string{"cg", "session", "hook"})

	if err := root.Execute(); err != nil {
		t.Fatalf("rt cg session hook: %v", err)
	}

	want := "run it\n{ \"command\": \"rt cg session start\" }\n"
	if got := out.String(); got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}
