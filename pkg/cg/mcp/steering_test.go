package mcp

import (
	"strings"
	"testing"
)

type steeringTest struct {
	Name string
	Text func(*testing.T) string
	Want []string
}

var steeringTests = []steeringTest{
	{
		Name: "instructions",
		Text: func(*testing.T) string { return serverInstructions("") },
		Want: []string{"Use cg_run or cg_run_many for builds", "Use your shell tool for", "no shell"},
	},
	{
		Name: "cg_run",
		Text: func(t *testing.T) string { return toolDescription(t, "cg_run") },
		Want: []string{"Use cg_run for builds", "Use your shell tool for", "no shell"},
	},
	{
		Name: "cg_run_many",
		Text: func(t *testing.T) string { return toolDescription(t, "cg_run_many") },
		Want: []string{"Use this instead of a shell loop, ;, or &&", `set on_error to "stop"`},
	},
}

// TestTextSaysWhenToChooseRunTools covers the instructions and the descriptions separately because a
// client that defers tool loading shows an agent only the instructions until it loads the tool. It
// cannot prove that an agent follows the advice.
func TestTextSaysWhenToChooseRunTools(t *testing.T) {
	for _, test := range steeringTests {
		t.Run(test.Name, func(t *testing.T) {
			got := test.Text(t)

			for _, want := range test.Want {
				if !strings.Contains(got, want) {
					t.Errorf("text lacks %q: %q", want, got)
				}
			}
		})
	}
}

func toolDescription(t *testing.T, name string) string {
	t.Helper()

	for _, tool := range listedTools(t) {
		if tool.Name == name {
			return tool.Description
		}
	}

	t.Fatalf("%s is not listed", name)

	return ""
}
