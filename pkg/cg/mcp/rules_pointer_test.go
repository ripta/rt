package mcp

import (
	"context"
	"strings"
	"testing"
)

type rulesPointerTest struct {
	Name        string
	Rules       string
	Command     []string
	Env         map[string]string
	WantPointer bool
}

// The pointer belongs only on refusals that ask the agent to write a rule. A deny or restrict
// refusal is the user's policy, and pointing at rule authoring there invites editing it away.
var rulesPointerTests = []rulesPointerTest{
	{Name: "fail closed", Rules: "version: 1\n", Command: []string{"echo", "hi"}, WantPointer: true},
	{
		Name:        "env refusal on unmatched command",
		Rules:       "version: 1\n",
		Command:     []string{"echo", "hi"},
		Env:         map[string]string{"LD_PRELOAD": "evil.so"},
		WantPointer: true,
	},
	{
		Name:        "env refusal on matched allow",
		Rules:       "version: 1\nallow:\n  - prefix: [echo]\n",
		Command:     []string{"echo", "hi"},
		Env:         map[string]string{"LD_PRELOAD": "evil.so"},
		WantPointer: true,
	},
	{Name: "deny", Rules: "version: 1\ndeny:\n  - prefix: [echo]\n", Command: []string{"echo", "hi"}},
	{Name: "restrict", Rules: "version: 1\nrestrict:\n  - prefix: [echo]\n", Command: []string{"echo", "hi"}},
	{Name: "built-in deny", Rules: "version: 1\n", Command: []string{"sh", "-c", "echo hi"}},
}

func TestRefusalsPointAtRulesHelp(t *testing.T) {
	for _, invocation := range []string{"", "rt cg"} {
		want := "cg help rules"
		if invocation != "" {
			want = invocation + " help rules"
		}

		for _, test := range rulesPointerTests {
			t.Run(test.Name+"/"+want, func(t *testing.T) {
				t.Setenv("TMPDIR", t.TempDir())

				g := newTestGate(t, test.Rules, false)
				g.invocation = invocation

				_, _, err := runWithTasks(context.Background(), nil, g, nil, runOrigin{}, nil, runInput{
					Command: test.Command,
					Env:     test.Env,
				})
				if err == nil {
					t.Fatal("expected a refusal")
				}

				got := strings.Contains(err.Error(), "`"+want+"`")
				if got != test.WantPointer {
					t.Errorf("pointer %q present = %v, want %v; err = %v", want, got, test.WantPointer, err)
				}
				if !test.WantPointer && strings.Contains(err.Error(), "help rules") {
					t.Errorf("refusal mentions the help topic: %v", err)
				}
			})
		}
	}
}

func TestServerInstructionsNameInvocation(t *testing.T) {
	if got := serverInstructions("rt cg"); !strings.Contains(got, "`rt cg help rules`") {
		t.Errorf("instructions lack the multicall pointer: %q", got)
	}
	if got := serverInstructions(""); !strings.Contains(got, "`cg help rules`") {
		t.Errorf("instructions lack the standalone pointer: %q", got)
	}
}

func TestServerInstructionsNameCgCheck(t *testing.T) {
	for _, invocation := range []string{"", "rt cg"} {
		got := serverInstructions(invocation)
		if !strings.Contains(got, "cg_check") || !strings.Contains(got, "what a restarted server would decide") {
			t.Errorf("instructions for %q lack the cg_check pointer: %q", invocation, got)
		}
	}
}
