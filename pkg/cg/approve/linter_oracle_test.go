package approve

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// oracleFixtures are every case where a wrapper rule may fail its match-time check.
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

// oracleFixtureCount is how many fixtures hold a failed rule.
const oracleFixtureCount = 31

// failedRules returns the indexes of the wrapper rules that fail their check at some layer.
func failedRules(test matchTimeTest) map[int]SkipReason {
	rs := test.ruleset(ModeEnforce, false)
	e := rs.newEvaluation(test.subject(), nil, test.resolve)

	out := make(map[int]SkipReason)
	for offset := range strings.Fields(test.argv) {
		for _, sk := range e.layerAt(offset).skips {
			if sk.Reason == SkipDash {
				continue
			}
			for i := range rs.Allow {
				if &rs.Allow[i] == sk.Rule {
					out[i] = sk.Reason
				}
			}
		}
	}

	return out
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

// TestEvaluateFailedRuleOracle holds a failed wrapper rule to one property: it changes nothing,
// except to refuse a call that would otherwise leave the sandbox the rule led to.
//
// Each fixture is judged three times: as written, with its failed rules deleted, and with them
// passing. A rule passes when its file is version 3 and the links in its tokens are plain programs.
// The deny hoist follows a failed rule, so a deny verdict is outside the property.
func TestEvaluateFailedRuleOracle(t *testing.T) {
	t.Parallel()

	var exercised int
	for _, test := range oracleFixtures() {
		failed := failedRules(test)
		if len(failed) == 0 {
			continue
		}
		exercised++

		for _, mode := range bothModes {
			for _, reverse := range []bool{false, true} {
				name := fmt.Sprintf("%s %s reversed=%v", test.name, mode, reverse)

				t.Run(name, func(t *testing.T) {
					t.Parallel()

					deleted, passing := test, test
					deleted.rules = nil
					passing.rules = slices.Clone(test.rules)
					passing.links = make(map[string]string)
					for program, file := range test.links {
						passing.links[program] = file
					}
					var unloadable []int
					for i, spec := range test.rules {
						reason, ok := failed[i]
						if !ok {
							deleted.rules = append(deleted.rules, spec)
							continue
						}

						// A rule its own text rejects cannot load, so it has no passing form. It has to
						// count for nothing.
						if tokens := strings.Fields(spec)[1:]; lintWrapper(tokens, ruleNames(tokens)) != "" {
							unloadable = append(unloadable, i)
							continue
						}

						switch reason {
						case SkipVersion:
							passing.rules[i] = strings.Replace(spec, "v2wrapper", "wrapper", 1)
						default:
							for _, token := range strings.Fields(spec) {
								if _, linked := passing.links[token]; linked {
									passing.links[token] = linkedAt(token)
								}
							}
						}
					}

					for _, i := range slices.Backward(unloadable) {
						passing.rules = slices.Delete(passing.rules, i, i+1)
					}

					if still := failedRules(passing); len(still) > 0 {
						t.Fatalf("the passing form still fails: %v", still)
					}

					env := map[string]string{}
					for _, v := range test.env {
						env[v] = "x"
					}
					judge := func(c matchTimeTest) Verdict {
						return c.ruleset(mode, reverse).Evaluate(c.subject(), env, c.resolve)
					}

					got, without, with := judge(test), judge(deleted), judge(passing)
					if got.Step == StepDeny {
						if len(test.deny) == 0 {
							t.Errorf("a deny verdict from a fixture with no deny rule: %s", outcome(got))
						}
						return
					}

					sandbox := reachedSandbox(with)
					leaves := sandbox != "" && !(without.Decision == DecisionRun && without.Sandbox() == sandbox)

					switch {
					case leaves && got.Decision != DecisionRefuse:
						t.Errorf("present %s, but the passing rule reaches sandbox %q and without it %s", outcome(got), sandbox, outcome(without))
					case !leaves && outcome(got) != outcome(without):
						t.Errorf("present %s, want the verdict without the rule: %s", outcome(got), outcome(without))
					case outcome(got) != outcome(without) && got.SandboxLoss == nil:
						t.Errorf("present %s is no sandbox refusal, and without the rule %s", outcome(got), outcome(without))
					case without.Decision == DecisionRefuse && got.Decision == DecisionRun:
						t.Errorf("present %s, but without the rule %s", outcome(got), outcome(without))
					}
				})
			}
		}
	}

	// A fixture that stops failing would drop out of the property without a word.
	if exercised != oracleFixtureCount {
		t.Errorf("fixtures with a failed rule = %d, want %d", exercised, oracleFixtureCount)
	}
}

// TestExplainFollowsTheSettledPeel catches Explain reading the layers as they stood while a failed
// rule could still refuse them, after the verdict has let that rule count for nothing.
func TestExplainFollowsTheSettledPeel(t *testing.T) {
	t.Parallel()

	test := matchTimeTest{
		rules: []string{"wrapper nice ./mywatch", "wrapper nice", "sandboxed ./mywatch", "sandboxed ls"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
	}
	rs := test.ruleset(ModeEnforce, false)

	if got := rs.Evaluate(test.subject(), nil, test.resolve); got.Decision != DecisionRun || got.Sandbox() != "go" {
		t.Fatalf("decision = %v under sandbox %q, want a run under go", got.Decision, got.Sandbox())
	}

	layers := rs.Explain(test.subject(), nil, test.resolve)
	nice := func(m Match) bool { return m.IsChain() && describeRule(m.Wrappers[0]) == "wrapper [nice]" }
	if len(layers) == 0 || !slices.ContainsFunc(layers[0].Matches, nice) {
		t.Errorf("layers = %+v, want the peel through nice listed at the head", layers)
	}
}
