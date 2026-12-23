package approve

import (
	"slices"
	"strings"
	"testing"
)

type faultedTest struct {
	name  string
	rules []string
	argv  string
	links map[string]string
	// broad is a prefix allow that covers the whole command, which enforce mode tries beside the rules.
	broad string
}

var faultedTests = []faultedTest{
	{
		name:  "a link in the tail beside a shorter rule",
		rules: []string{"wrapper nice", "wrapper nice ./mywatch", "sandboxed ls"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		broad: "nice",
	},
	{
		name:  "a version 2 rule beside a shorter rule",
		rules: []string{"wrapper nice", "v2wrapper nice ./mydocker exec web", "sandboxed make"},
		argv:  "nice ./mydocker exec web make",
		links: map[string]string{"./mydocker": "/usr/bin/docker"},
		broad: "nice",
	},
	{
		name:  "a link after a shape beside the shape",
		rules: []string{"wrapper direnv exec /foo", "wrapper direnv exec /foo ./mywatch", "sandboxed ls"},
		argv:  "direnv exec /foo ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		broad: "direnv",
	},
}

// TestEvaluateFaultedRuleKeepsTheSandbox catches a shorter passing rule that hides a faulted longer
// one, so the command the longer one sandboxed runs bare.
func TestEvaluateFaultedRuleKeepsTheSandbox(t *testing.T) {
	t.Parallel()

	for _, test := range faultedTests {
		for _, mode := range []Mode{ModeAllowAll, ModeEnforce} {
			for _, reverse := range []bool{false, true} {
				name := test.name + " " + string(mode)
				if reverse {
					name += " reversed"
				}

				t.Run(name, func(t *testing.T) {
					t.Parallel()

					var allow []Rule
					for _, spec := range test.rules {
						allow = append(allow, ruleFrom(spec))
					}
					if mode == ModeEnforce {
						allow = append(allow, prefixRule(test.broad))
					}

					rs := buildWrapperRuleset(wrapperTest{allow: allow}, reverse)
					rs.Mode = mode

					var calls []string
					argv := strings.Fields(test.argv)
					got := rs.Evaluate(identitySubject(argv), nil, stubResolver(test.links, &calls))

					if got.Decision != DecisionRefuse || got.SandboxLoss == nil {
						t.Errorf("decision = %v under sandbox %q, loss %+v, want a refusal that keeps the sandbox",
							got.Decision, got.Sandbox(), got.SandboxLoss)
					}
				})
			}
		}
	}
}

// TestEvaluateMatchTimeVersionCheck catches a rule from an older file peeling through a link to a
// listed program.
func TestEvaluateMatchTimeVersionCheck(t *testing.T) {
	t.Parallel()

	rs := buildWrapperRuleset(wrapperTest{
		allow: []Rule{ruleFrom("v2wrapper mydirenv exec /foo"), prefixRule("make")},
	}, false)

	var calls []string
	links := map[string]string{"mydirenv": "/usr/bin/direnv"}
	subj := identitySubject([]string{"mydirenv", "exec", "/foo", "make"})
	subj.Resolved = []string{links["mydirenv"], "exec", "/foo", "make"}

	got := rs.Evaluate(subj, nil, stubResolver(links, &calls))

	reasons := make([]SkipReason, len(got.Skipped))
	for i, sk := range got.Skipped {
		reasons[i] = sk.Reason
	}
	if got.Decision != DecisionPrompt || !slices.Equal(reasons, []SkipReason{SkipVersion}) {
		t.Errorf("decision = %v, skips = %v, want a prompt with a version skip", got.Decision, got.Skipped)
	}
}

// TestEvaluatePathWrapperVersionCheckKeepsTheSandbox catches a path-form rule on a link to podman,
// from a version 2 file, running its sandboxed command bare under allow-all.
func TestEvaluatePathWrapperVersionCheckKeepsTheSandbox(t *testing.T) {
	t.Parallel()

	wrapper := ruleFrom("v2wrapper ./mypodman exec web")
	sandboxed := ruleFrom("sandboxed make")
	compileMatch(&wrapper, "/proj")
	compileMatch(&sandboxed, "/proj")
	rs := &Ruleset{Mode: ModeAllowAll, Allow: []Rule{wrapper, sandboxed}}

	subj := Subject{
		Argv:      []string{"./mypodman", "exec", "web", "make"},
		Canonical: []string{"/proj/mypodman", "exec", "web", "make"},
		Resolved:  []string{"/usr/bin/podman", "exec", "web", "make"},
	}

	var calls []string
	got := rs.Evaluate(subj, nil, stubResolver(nil, &calls))

	if got.Decision != DecisionRefuse || got.SandboxLoss == nil || !strings.Contains(got.SandboxLoss.Cause, "version: 3") {
		t.Errorf("decision = %v, loss = %+v, want a refusal for the rule's version", got.Decision, got.SandboxLoss)
	}
}

// TestDockerComposeStandaloneKeepsTheSandbox catches the standalone compose binary running a
// sandboxed command in a container.
func TestDockerComposeStandaloneKeepsTheSandbox(t *testing.T) {
	t.Parallel()

	rs := buildWrapperRuleset(wrapperTest{
		allow: []Rule{ruleFrom("wrapper docker-compose exec web"), ruleFrom("sandboxed make")},
	}, false)

	got := rs.Evaluate(identitySubject(strings.Fields("docker-compose exec web make")), nil, nil)
	if got.Decision != DecisionRefuse || got.SandboxLoss == nil {
		t.Errorf("decision = %v under sandbox %q, want a refusal that keeps the sandbox", got.Decision, got.Sandbox())
	}
}

type multiCallTest struct {
	name  string
	rules []string
	argv  string
	env   []string
	// canonical is the file the program resolves to, as a mise shim resolves to mise.
	canonical string
	// want is a part of the skip or strictness text that names that file.
	want string
}

var multiCallTests = []multiCallTest{
	{
		name:      "a shim of a plain program is judged as the guarded program",
		rules:     []string{"go"},
		argv:      "go test",
		env:       []string{"CGO_ENABLED"},
		canonical: "/opt/bin/mise",
		want:      "go resolves to mise",
	},
	{
		name:      "a one token wrapper on a shim reads as a partial entry",
		rules:     []string{"wrapper foo", "make"},
		argv:      "foo make",
		canonical: "/opt/bin/mise",
		want:      "foo resolves to mise",
	},
}

func TestEvaluateMultiCallBinaries(t *testing.T) {
	t.Parallel()

	for _, test := range multiCallTests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var allow []Rule
			for _, spec := range test.rules {
				allow = append(allow, ruleFrom(spec))
			}
			rs := buildWrapperRuleset(wrapperTest{allow: allow}, false)

			argv := strings.Fields(test.argv)
			subj := identitySubject(argv)
			subj.Resolved = append([]string{test.canonical}, argv[1:]...)

			env := map[string]string{}
			for _, name := range test.env {
				env[name] = "0"
			}

			got := rs.Evaluate(subj, env, nil)

			said := got.StrictWhy
			for _, sk := range got.Skipped {
				said += " " + sk.String()
			}
			if got.Decision == DecisionRun || !strings.Contains(said, test.want) {
				t.Errorf("decision = %v, text = %q, want it to say %q", got.Decision, said, test.want)
			}
		})
	}
}

// TestEvaluateAllowOutranksAFaultedRule keeps the refusal from overriding an allow that names the
// whole command.
func TestEvaluateAllowOutranksAFaultedRule(t *testing.T) {
	t.Parallel()

	for _, test := range faultedTests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			argv := strings.Fields(test.argv)
			allow := []Rule{{kind: KindExact, Exact: argv}}
			for _, spec := range test.rules {
				allow = append(allow, ruleFrom(spec))
			}

			var calls []string
			got := buildWrapperRuleset(wrapperTest{allow: allow}, false).
				Evaluate(identitySubject(argv), nil, stubResolver(test.links, &calls))
			if got.Decision != DecisionRun {
				t.Errorf("decision = %v, want the exact allow to decide", got.Decision)
			}
		})
	}
}
