package approve

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// oracleFixtures are the failed rule cases the property is checked on. They are the match-time tables
// and some hand picked shapes, not every way a wrapper rule can fail.
func oracleFixtures() []matchTimeTest {
	out := slices.Clone(matchTimeTests)

	for _, f := range faultedTests {
		out = append(out,
			matchTimeTest{name: f.name, rules: f.rules, argv: f.argv, links: f.links},
			matchTimeTest{name: f.name + " beside a broad allow", rules: append(slices.Clone(f.rules), f.broad), argv: f.argv, links: f.links},
			matchTimeTest{name: f.name + " beside an exact allow", rules: append(slices.Clone(f.rules), "exact "+f.argv), argv: f.argv, links: f.links},
		)
	}

	out = append(out, matchTimeTest{
		name:  "an env refusal above a faulted rule",
		rules: []string{"wrapper direnv exec /foo", "wrapper ./mywatch", "sandboxed ls"},
		argv:  "direnv exec /foo ./mywatch ls",
		env:   []string{"FOO"},
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
	})

	return append(out, matchTimeTest{
		name:  "a version 2 rule on a link",
		rules: []string{"v2wrapper mydirenv exec /foo", "make"},
		argv:  "mydirenv exec /foo make",
		links: map[string]string{"mydirenv": "/usr/bin/direnv"},
	})
}

// oracleCaseCount is how many pairs of a fixture and one of its failed rules the property runs on.
// oracleSandboxCount is how many of them reach a sandbox in the passing form, which is where the
// sandbox half of the property says anything.
const (
	oracleCaseCount    = 40
	oracleSandboxCount = 27
)

// runsBare reports whether a verdict runs the command with no sandbox.
func runsBare(v Verdict) bool {
	return v.Decision == DecisionRun && v.Sandbox() == ""
}

// failedRules returns the indexes of the wrapper rules that fail their check at a layer the typed
// command reaches through matching wrapper rules. A rule that only fails at some other offset is
// never consulted, so it would satisfy any property.
func failedRules(test matchTimeTest) []int {
	rs := test.ruleset(ModeEnforce, false)
	e := rs.newEvaluation(test.subject(), nil, test.resolve)

	argc := len(strings.Fields(test.argv))
	reached := map[int]bool{0: true}

	var out []int
	for offset := range argc {
		if !reached[offset] {
			continue
		}

		for _, p := range e.layerAt(offset).peels {
			reached[offset+p.n] = true

			for i := range rs.Allow {
				if p.faulted && p.rule == &rs.Allow[i] && !slices.Contains(out, i) {
					out = append(out, i)
				}
			}
		}
	}

	slices.Sort(out)

	return out
}

// judgePassing is the verdict had the wrapper rule at index i of the fixture passed its match-time
// check, with every other rule as it is.
func judgePassing(test matchTimeTest, i int, mode Mode, reverse bool, env map[string]string) Verdict {
	rs := test.ruleset(mode, reverse)
	if reverse {
		i = len(rs.Allow) - 1 - i
	}
	if mode == ModeAllowAll {
		env = nil
	}
	e := rs.newEvaluation(test.subject(), env, test.resolve)

	for offset := range strings.Fields(test.argv) {
		peels := e.layerAt(offset).peels
		for j := range peels {
			if peels[j].rule == &rs.Allow[i] {
				peels[j].faulted = false
			}
		}
	}

	if mode == ModeAllowAll {
		return e.runAllowAll()
	}

	return e.run()
}

// reachedSandbox names the sandbox a verdict runs under, or refuses to run outside of.
func reachedSandbox(v Verdict) string {
	if v.SandboxLoss != nil {
		return v.SandboxLoss.Sandbox
	}

	return v.Sandbox()
}

// outcome is what two verdicts have to share to be the same answer.
func outcome(v Verdict) string {
	var rule string
	if v.Rule != nil {
		rule = describeRule(v.Rule)
	}

	return fmt.Sprintf("decision=%v sandbox=%q lost=%v envs=%v rule=%q", v.Decision, v.Sandbox(), v.SandboxLoss != nil, v.BadEnvs, rule)
}

// TestEvaluateFailedRuleOracle holds a failed wrapper rule to what would have happened had it passed,
// one failed rule at a time.
//
// A command the passing rule would have sandboxed is refused or runs under that sandbox. A command
// the passing rule would not have run bare does not run bare. The verdict is otherwise a refusal or
// the passing one. It may be the verdict with the rule deleted only when the passing rule reaches no
// sandbox.
//
// A rule that its own text rejects cannot load, so it has no passing form and is left out.
func TestEvaluateFailedRuleOracle(t *testing.T) {
	t.Parallel()

	var exercised, sandboxed int
	for _, test := range oracleFixtures() {
		for _, i := range failedRules(test) {
			tokens := ruleFrom(test.rules[i]).Wrapper
			if lintWrapper(tokens, ruleNames(tokens)) != "" {
				continue
			}
			exercised++
			if reachedSandbox(judgePassing(test, i, ModeEnforce, false, test.environ())) != "" {
				sandboxed++
			}

			for _, mode := range bothModes {
				for _, reverse := range []bool{false, true} {
					name := fmt.Sprintf("%s rule=%d %s reversed=%v", test.name, i, mode, reverse)

					t.Run(name, func(t *testing.T) {
						t.Parallel()

						deleted := test
						deleted.rules = slices.Delete(slices.Clone(test.rules), i, i+1)

						env := test.environ()
						judge := func(c matchTimeTest) Verdict {
							return c.ruleset(mode, reverse).Evaluate(c.subject(), env, c.resolve)
						}

						got, without, with := judge(test), judge(deleted), judgePassing(test, i, mode, reverse, env)

						// The deny hoist follows a failed rule as it follows a passing one.
						if got.Step == StepDeny || with.Step == StepDeny {
							if got.Step != with.Step || outcome(got) != outcome(with) {
								t.Errorf("present %s, want the passing rule's deny verdict: %s", outcome(got), outcome(with))
							}
							return
						}

						sandbox := reachedSandbox(with)
						if sandbox != "" && got.Decision != DecisionRefuse &&
							(got.Decision != DecisionRun || got.Sandbox() != sandbox) {
							t.Errorf("present %s leaves sandbox %q, which the passing rule reaches: %s",
								outcome(got), sandbox, outcome(with))
						}

						if !runsBare(with) && runsBare(got) {
							t.Errorf("present %s runs bare, which the passing rule does not: %s", outcome(got), outcome(with))
						}

						if got.Decision != DecisionRefuse && outcome(got) != outcome(with) &&
							(sandbox != "" || outcome(got) != outcome(without)) {
							t.Errorf("present %s, passing %s, deleted %s", outcome(got), outcome(with), outcome(without))
						}
					})
				}
			}
		}
	}

	// A rule that stops failing, or stops being reached, would drop out of the property without a word.
	if exercised != oracleCaseCount {
		t.Errorf("failed rule cases = %d, want %d", exercised, oracleCaseCount)
	}
	if sandboxed != oracleSandboxCount {
		t.Errorf("failed rule cases that reach a sandbox = %d, want %d", sandboxed, oracleSandboxCount)
	}
}

// TestExplainListsTheRefusedPeel catches Explain listing the shorter passing peel on a layer where a
// faulted rule refuses in its place.
func TestExplainListsTheRefusedPeel(t *testing.T) {
	t.Parallel()

	test := matchTimeTest{
		rules: []string{"wrapper nice ./mywatch", "wrapper nice", "sandboxed ./mywatch", "sandboxed ls"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
	}
	rs := test.ruleset(ModeEnforce, false)

	if got := rs.Evaluate(test.subject(), nil, test.resolve); got.Decision != DecisionRefuse || got.SandboxLoss == nil {
		t.Fatalf("decision = %v under sandbox %q, want a refusal that keeps the sandbox", got.Decision, got.Sandbox())
	}

	layers := rs.Explain(test.subject(), nil, test.resolve)
	faulted := func(m Match) bool { return m.IsChain() && describeRule(m.Wrappers[0]) == "wrapper [nice, ./mywatch]" }
	if len(layers) == 0 || !slices.ContainsFunc(layers[0].Matches, faulted) {
		t.Errorf("layers = %+v, want the refused peel listed at the head", layers)
	}
}
