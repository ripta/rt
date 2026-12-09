package session

import (
	"bytes"
	"strings"
	"testing"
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
