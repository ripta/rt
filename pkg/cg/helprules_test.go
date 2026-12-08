package cg

import (
	"strings"
	"testing"

	"github.com/ripta/rt"
)

type rulesSectionTest struct {
	Name    string
	Doc     string
	Want    string
	WantErr string
}

var rulesSectionTests = []rulesSectionTest{
	{Name: "marked", Doc: "a\n" + rulesBeginMarker + "\n\nbody\n\n" + rulesEndMarker + "\nz", Want: "body"},
	{Name: "no begin", Doc: "body\n" + rulesEndMarker, WantErr: "missing " + rulesBeginMarker},
	{Name: "no end", Doc: rulesBeginMarker + "\nbody", WantErr: "missing " + rulesEndMarker},
	{Name: "end before begin", Doc: rulesEndMarker + "\n" + rulesBeginMarker + "\nbody", WantErr: "missing " + rulesEndMarker},
	{Name: "empty", Doc: rulesBeginMarker + "\n \n" + rulesEndMarker, WantErr: "empty"},
}

func TestRulesSection(t *testing.T) {
	for _, test := range rulesSectionTests {
		t.Run(test.Name, func(t *testing.T) {
			got, err := rulesSection(test.Doc)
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

// The embedded README must carry both markers around a real section. This fails when an edit
// to the README drops a marker, which would otherwise ship an empty help topic.
func TestEmbeddedREADMEHasRulesSection(t *testing.T) {
	section, err := rulesSection(rt.README)
	if err != nil {
		t.Fatalf("README rules section: %v", err)
	}
	if !strings.Contains(section, "approval matcher") {
		t.Errorf("rules section lacks its opening paragraph: %.80q", section)
	}
	if strings.Contains(section, rulesBeginMarker) || strings.Contains(section, rulesEndMarker) {
		t.Error("rules section includes a marker")
	}

	cmd := newRulesHelpCommand()
	if cmd.Long != section {
		t.Error("rules help topic does not carry the marked section")
	}
	if cmd.Runnable() || cmd.HasSubCommands() {
		t.Error("rules must stay a pure help topic")
	}
}
