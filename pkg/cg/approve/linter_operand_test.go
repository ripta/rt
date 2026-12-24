package approve

import (
	"slices"
	"strings"
	"testing"
)

type operandTest struct {
	name  string
	rule  string
	argv  string
	env   []string
	links map[string]string
	// operand is a token a shape takes, which cg must not look up as a program.
	operand string
	// strictWhy marks a refusal for the caller variable, and names the program that asked for it.
	strictWhy string
}

var operandTests = []operandTest{
	{name: "a directory", rule: "wrapper direnv exec ./docker", argv: "direnv exec ./docker make", operand: "./docker"},
	{
		name: "a directory that is a link", rule: "wrapper direnv exec ./box", argv: "direnv exec ./box make",
		links: map[string]string{"./box": "/usr/bin/docker"}, operand: "./box",
	},
	{name: "a directory under an absolute path", rule: "wrapper direnv exec /srv/docker", argv: "direnv exec /srv/docker make", operand: "/srv/docker"},
	{
		name: "a directory with a caller variable", rule: "wrapper direnv exec /srv/docker", argv: "direnv exec /srv/docker make",
		env: []string{"DOCKER_HOST"}, operand: "/srv/docker", strictWhy: "direnv is a guarded program",
	},
	{name: "a new root", rule: "wrapper chroot /srv/docker", argv: "chroot /srv/docker make", operand: "/srv/docker"},
	{name: "a tool spec", rule: "wrapper mise exec kubectl --", argv: "mise exec kubectl -- make", operand: "kubectl"},
}

// TestEvaluateShapeOperandsAreNotPrograms catches a directory, a root, or a tool spec that shares a
// remote program's name costing the inner command its sandbox.
func TestEvaluateShapeOperandsAreNotPrograms(t *testing.T) {
	t.Parallel()

	for _, test := range operandTests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			rs := buildWrapperRuleset(wrapperTest{allow: []Rule{ruleFrom(test.rule), ruleFrom("sandboxed make")}}, false)

			var calls []string
			env := map[string]string{}
			for _, v := range test.env {
				env[v] = "x"
			}
			got := rs.Evaluate(identitySubject(strings.Fields(test.argv)), env, stubResolver(test.links, &calls))

			switch {
			case test.strictWhy != "":
				if got.Decision != DecisionRefuse || got.StrictWhy != test.strictWhy {
					t.Errorf("decision = %v because %q, want a refusal because %q", got.Decision, got.StrictWhy, test.strictWhy)
				}
				if got.SandboxLoss != nil || !slices.Equal(got.BadEnvs, test.env) {
					t.Errorf("loss = %+v, envs %v, want an env refusal for %v", got.SandboxLoss, got.BadEnvs, test.env)
				}
			case got.Decision != DecisionRun || got.Sandbox() != "go":
				t.Errorf("decision = %v under sandbox %q, loss %+v, want a run under go", got.Decision, got.Sandbox(), got.SandboxLoss)
			}
			for _, call := range calls {
				if strings.HasPrefix(call, test.operand+" ") {
					t.Errorf("cg looked %q up as a program", test.operand)
				}
			}
		})
	}
}

// TestLintRejectionShowsTheEntrysOwnSpelling catches an alias rejected with another spelling's
// shape, which a user would follow into a rule that never matches.
func TestLintRejectionShowsTheEntrysOwnSpelling(t *testing.T) {
	t.Parallel()

	for i := range wrapperEntries {
		entry := &wrapperEntries[i]
		if entry.shape == nil {
			continue
		}

		t.Run(entry.name(), func(t *testing.T) {
			t.Parallel()

			why := lintWrapper(entry.words, ruleNames(entry.words))
			if want := "[" + strings.Join(entry.words, ", ") + ", "; !strings.Contains(why, want) {
				t.Errorf("rejection %q lacks a shape that starts %q", why, want)
			}
		})
	}
}
