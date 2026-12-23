package approve

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ripta/rt/pkg/cg/model"
)

func skipReasons(v Verdict) []SkipReason {
	out := make([]SkipReason, len(v.Skipped))
	for i, sk := range v.Skipped {
		out[i] = sk.Reason
	}

	return out
}

// linkedAt is where a program token is found before its link is followed. A path is read against
// the project root, and a bare name is found on a stand-in PATH.
func linkedAt(token string) string {
	if strings.ContainsRune(token, filepath.Separator) {
		return filepath.Join("/proj", token)
	}

	return filepath.Join("/opt/bin", token)
}

type matchTimeTest struct {
	name  string
	rules []string
	deny  []string
	argv  string
	env   []string
	// links maps a program token to the file it is a symlink to. Its resolved form stays at the
	// link, and its canonical form is the file.
	links map[string]string
	// modes are the modes the case holds in. An empty list means enforce.
	modes []Mode

	want     Decision
	wantStep Step
	// wantExact is set when an exact rule must be the one that decides.
	wantExact   bool
	wantSandbox string
	wantLost    bool
	wantBadEnvs []string
	wantSkips   []SkipReason
	// wantChain is the number of chain layers, or zero when not checked.
	wantChain int
}

var bothModes = []Mode{ModeEnforce, ModeAllowAll}

var matchTimeTests = []matchTimeTest{
	{
		name:  "the deny hoist still follows a rule faulted for its shape",
		rules: []string{"wrapper mywatch"},
		deny:  []string{"rm"},
		argv:  "mywatch rm x",
		links: map[string]string{"mywatch": "/usr/bin/watch"},
		want:  DecisionRefuse, wantStep: StepDeny, wantSkips: []SkipReason{SkipContract}, wantChain: 2,
	},
	{
		name:  "the deny hoist still follows a rule faulted for its version",
		rules: []string{"v2wrapper mydocker exec web"},
		deny:  []string{"rm"},
		argv:  "mydocker exec web rm x",
		links: map[string]string{"mydocker": "/usr/bin/docker"},
		want:  DecisionRefuse, wantStep: StepDeny, wantSkips: []SkipReason{SkipVersion},
	},
	{
		name:  "a link to a listed program peels from a version 3 file",
		rules: []string{"wrapper mydirenv exec /foo", "make"},
		argv:  "mydirenv exec /foo make",
		links: map[string]string{"mydirenv": "/usr/bin/direnv"},
		want:  DecisionRun, wantStep: StepPeel,
	},
	{
		name:  "a link in the middle of a rule does not peel",
		rules: []string{"wrapper nice ./mywatch", "ls"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		want:  DecisionPrompt, wantSkips: []SkipReason{SkipContract},
	},

	{
		name:  "a link to docker in the middle of a rule peels",
		rules: []string{"wrapper nice ./mydocker exec web", "make"},
		argv:  "nice ./mydocker exec web make",
		links: map[string]string{"./mydocker": "/usr/bin/docker"},
		want:  DecisionRun, wantStep: StepPeel,
	},
	{
		name:  "a link to docker in the middle of a rule takes the env guard",
		rules: []string{"wrapper nice ./mydocker exec web", "make"},
		argv:  "nice ./mydocker exec web make",
		env:   []string{"FOO"},
		links: map[string]string{"./mydocker": "/usr/bin/docker"},
		want:  DecisionRefuse, wantBadEnvs: []string{"FOO"},
	},
	{
		name:  "a link to docker in the middle of a rule takes the sandbox guard",
		rules: []string{"wrapper nice ./mydocker exec web", "sandboxed make"},
		argv:  "nice ./mydocker exec web make",
		links: map[string]string{"./mydocker": "/usr/bin/docker"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true,
	},

	{
		name:  "a version 2 rule on a mid-rule link does not peel",
		rules: []string{"v2wrapper nice ./mydocker exec web", "make"},
		argv:  "nice ./mydocker exec web make",
		links: map[string]string{"./mydocker": "/usr/bin/docker"},
		want:  DecisionPrompt, wantSkips: []SkipReason{SkipVersion},
	},
	{
		name:  "a version 2 rule on a mid-rule link refuses a sandboxed command",
		rules: []string{"v2wrapper nice ./mydocker exec web", "sandboxed make"},
		argv:  "nice ./mydocker exec web make",
		links: map[string]string{"./mydocker": "/usr/bin/docker"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipVersion},
	},

	{
		name:  "a faulted rule alone refuses a sandboxed command",
		rules: []string{"wrapper nice ./mywatch", "sandboxed ls"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipContract},
	},
	{
		name:  "a faulted rule refuses beside a broader allow",
		rules: []string{"wrapper nice ./mywatch", "sandboxed ls", "nice"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "the refusal carries up from an inner layer",
		rules: []string{"wrapper nice", "wrapper ./mywatch", "sandboxed ls"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipContract},
	},

	{
		name:  "an exact allow outranks a faulted chain and runs with no sandbox of its own",
		rules: []string{"wrapper nice ./mywatch", "sandboxed ls", "exact nice ./mywatch ls"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepAllow, wantExact: true,
	},
	{
		name:  "an exact allow outranks a faulted chain and runs under its own sandbox",
		rules: []string{"wrapper nice ./mywatch", "sandboxed ls", "boxedexact nice ./mywatch ls"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepAllow, wantExact: true, wantSandbox: "lint",
	},

	{
		name: "a faulted rule yields to a longer sound rule that keeps the sandbox",
		rules: []string{
			"wrapper mydirenv exec /foo nice", "wrapper nice", "sandboxed make", "v2wrapper mydirenv exec /foo",
		},
		argv:  "mydirenv exec /foo nice make",
		links: map[string]string{"mydirenv": "/usr/bin/direnv"},
		modes: bothModes,
		want:  DecisionRun, wantSandbox: "go", wantSkips: []SkipReason{SkipVersion},
	},
	{
		name:  "a faulted rule yields to an identical sound rule that keeps the sandbox",
		rules: []string{"wrapper mydirenv exec /foo", "v2wrapper mydirenv exec /foo", "sandboxed make"},
		argv:  "mydirenv exec /foo make",
		links: map[string]string{"mydirenv": "/usr/bin/direnv"},
		modes: bothModes,
		want:  DecisionRun, wantSandbox: "go", wantSkips: []SkipReason{SkipVersion},
	},
	{
		name: "a faulted path rule refuses beside a bare rule of the same length",
		rules: []string{
			"v2wrapper /opt/bin/mydirenv exec /foo", "wrapper mydirenv exec /foo", "sandboxed /usr/bin/make",
			"mydirenv exec /foo make",
		},
		argv:  "mydirenv exec /foo make",
		links: map[string]string{"mydirenv": "/usr/bin/direnv", "make": "/usr/bin/make"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipVersion},
	},
	{
		name: "a faulted project rule refuses beside the same rule in the global file",
		rules: []string{
			"project v2wrapper mydirenv exec /foo", "global wrapper mydirenv exec /foo", "project sandboxed make",
			"global mydirenv exec /foo make",
		},
		argv:  "mydirenv exec /foo make",
		links: map[string]string{"mydirenv": "/usr/bin/direnv"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipVersion},
	},
	{
		name: "a faulted global rule yields to the same rule in the project file",
		rules: []string{
			"global v2wrapper mydirenv exec /foo", "project wrapper mydirenv exec /foo", "project sandboxed make",
		},
		argv:  "mydirenv exec /foo make",
		links: map[string]string{"mydirenv": "/usr/bin/direnv"},
		modes: bothModes,
		want:  DecisionRun, wantSandbox: "go", wantSkips: []SkipReason{SkipVersion},
	},
	{
		name:  "a faulted rule refuses beside a broader allow that names another sandbox",
		rules: []string{"wrapper nice ./mywatch", "sandboxed ls", "boxed nice"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipContract},
	},
	{
		name:  "a faulted rule refuses beside a broader allow that names the same sandbox",
		rules: []string{"wrapper nice ./mywatch", "sandboxed ls", "sandboxed nice"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipContract},
	},
	{
		name:  "a shorter faulted rule yields to a longer sound rule",
		rules: []string{"v2wrapper mydirenv exec /foo", "wrapper mydirenv exec /foo nice", "make", "sandboxed nice"},
		argv:  "mydirenv exec /foo nice make",
		links: map[string]string{"mydirenv": "/usr/bin/direnv"},
		modes: bothModes,
		want:  DecisionRun, wantSkips: []SkipReason{SkipVersion},
	},
	{
		name:  "an env refusal by an outranking allow is the same without the faulted rule",
		rules: []string{"wrapper nice ./mywatch", "sandboxed ls", "exact nice ./mywatch ls"},
		argv:  "nice ./mywatch ls",
		env:   []string{"BASH_ENV"},
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		want:  DecisionRefuse, wantBadEnvs: []string{"BASH_ENV"}, wantSkips: []SkipReason{SkipContract},
	},
	{
		name:  "a faulted inner layer refuses under an outer allow that names another sandbox",
		rules: []string{"wrapper nice", "wrapper ./mywatch", "sandboxed ls", "boxed nice"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "a faulted inner layer refuses under an outer allow that names the same sandbox",
		rules: []string{"wrapper nice", "wrapper ./mywatch", "sandboxed ls", "sandboxed nice"},
		argv:  "nice ./mywatch ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true,
	},

	{
		name: "an outranking allow decides over a faulted chain though the shorter rule would not",
		rules: []string{
			"wrapper nice ./mywatch", "wrapper nice", "sandboxed ls", "boxed nice ./mywatch ls -l",
			"./mywatch ls -l x",
		},
		argv:  "nice ./mywatch ls -l x",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepAllow, wantSandbox: "lint",
	},
	{
		name: "a second faulted rule does not hide the refusal of the first",
		rules: []string{
			"wrapper nice ./mywatch env", "wrapper nice", "wrapper ./mywatch", "sandboxed ls", "boxed env ls",
			"sandboxed nice",
		},
		argv:  "nice ./mywatch env ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "two faulted rules on separate layers refuse",
		rules: []string{"wrapper nice", "wrapper ./mywatch", "wrapper ./myssh", "sandboxed ls", "sandboxed nice"},
		argv:  "nice ./mywatch ./myssh ls",
		links: map[string]string{"./mywatch": "/usr/bin/watch", "./myssh": "/usr/bin/ssh"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name: "an allow ranked between a shorter chain and a faulted one does not decide",
		rules: []string{
			"wrapper nice", "wrapper nice ./mywatch", "sandboxed ./mywatch", "sandboxed ls -l", "boxed nice ./mywatch ls",
		},
		argv:  "nice ./mywatch ls -l",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "a tmux rule faulted for a split command refuses a sandboxed command",
		rules: []string{"wrapper tmux new-session --", "sandboxed make"},
		argv:  "tmux new-session -- make ; run-shell x",
		modes: bothModes,
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipRereads},
	},

	{
		name:  "npx keeps its entry though its file has another name",
		rules: []string{"wrapper npx", "make"},
		argv:  "npx make",
		links: map[string]string{"npx": "/opt/lib/npm/bin/npx-cli.js"},
		want:  DecisionPrompt, wantSkips: []SkipReason{SkipContract},
	},
	{
		name:  "npx keeps its env guard though its file has another name",
		rules: []string{"wrapper npx --package=p", "make"},
		argv:  "npx --package=p make",
		env:   []string{"FOO"},
		links: map[string]string{"npx": "/opt/lib/npm/bin/npx-cli.js"},
		want:  DecisionRefuse, wantBadEnvs: []string{"FOO"},
	},
	{
		name:  "the invoked name picks the entry when both names are listed",
		rules: []string{"wrapper docker exec web", "make"},
		argv:  "docker exec web make",
		links: map[string]string{"docker": "/opt/bin/mise"},
		want:  DecisionRun, wantStep: StepPeel,
	},
	{
		name:  "the guards apply for a listed canonical name under a listed invoked one",
		rules: []string{"wrapper watch -x", "sandboxed make"},
		argv:  "watch -x make",
		links: map[string]string{"watch": "/usr/bin/docker"},
		want:  DecisionRefuse, wantLost: true,
	},
	{
		name:  "the canonical name is read when no entry of the invoked name fits",
		rules: []string{"wrapper sudo", "ls"},
		argv:  "sudo ls",
		links: map[string]string{"sudo": "/usr/bin/watch"},
		want:  DecisionPrompt, wantSkips: []SkipReason{SkipContract},
	},

	{
		name: "a sandboxed allow that outranks the passing chain decides though the failed chain reaches no sandbox",
		rules: []string{
			"wrapper nice ./mywatch", "wrapper nice", "ls", "exact ./mywatch ls -l", "sandboxed nice ./mywatch ls -l",
		},
		argv:  "nice ./mywatch ls -l",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepAllow, wantSandbox: "go", wantSkips: []SkipReason{SkipContract},
	},
	{
		name: "a sandboxed allow that ties with the passing chain of an older rule decides",
		rules: []string{
			"v2wrapper nice ./mydirenv exec /foo", "wrapper nice", "ls", "exact ./mydirenv exec /foo ls -l",
			"sandboxed nice ./mydirenv exec /foo ls -l",
		},
		argv:  "nice ./mydirenv exec /foo ls -l",
		links: map[string]string{"./mydirenv": "/usr/bin/direnv"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepAllow, wantSandbox: "go", wantSkips: []SkipReason{SkipVersion},
	},
	{
		name: "a refusal behind a failed rule keeps the sandbox of the allow tied with the refusing chain",
		rules: []string{
			"wrapper nice ./mywatch", "preload wrapper nice", "preload ./mywatch", "preload sandboxed /usr/bin/x make",
			"wrapper x", "preload exact make",
		},
		argv:  "nice ./mywatch /usr/bin/x make",
		env:   []string{"LD_PRELOAD"},
		links: map[string]string{"./mywatch": "/usr/bin/watch", "/usr/bin/x": "/usr/bin/x"},
		want:  DecisionRefuse, wantLost: true, wantSkips: []SkipReason{SkipContract},
	},
	{
		name: "a refusal behind a failed rule stands though no sandbox is at stake",
		rules: []string{
			"wrapper nice ./mywatch", "preload wrapper nice", "preload ./mywatch", "wrapper x", "preload exact make",
		},
		argv:  "nice ./mywatch /usr/bin/x make",
		env:   []string{"LD_PRELOAD"},
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		want:  DecisionRefuse, wantBadEnvs: []string{"LD_PRELOAD"}, wantSkips: []SkipReason{SkipContract},
	},
	{
		name: "a failed inner rule does not let an outer chain outrank a sandboxed allow",
		rules: []string{
			"wrapper nohup", "wrapper nice ./mywatch", "wrapper nice", "ls", "exact ./mywatch ls -l",
			"sandboxed nohup nice ./mywatch ls -l",
		},
		argv:  "nohup nice ./mywatch ls -l",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepAllow, wantSandbox: "go", wantSkips: []SkipReason{SkipContract},
	},
	{
		name: "the rule-deleted outcome behind a failed inner rule does not bind an outer layer",
		rules: []string{
			"wrapper nohup", "wrapper nice ./mywatch", "wrapper nice", "ls", "boxedexact ./mywatch ls -l",
			"sandboxed nohup nice ./mywatch ls -l",
		},
		argv:  "nohup nice ./mywatch ls -l",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepAllow, wantSandbox: "go", wantSkips: []SkipReason{SkipContract},
	},
	{
		name: "a failed inner rule that would prompt leaves a sandboxed outer allow to decide",
		rules: []string{
			"wrapper nohup", "v2wrapper nice ./mydocker exec web", "wrapper nice", "./mydocker", "sandboxed nohup",
		},
		argv:  "nohup nice ./mydocker exec web make",
		links: map[string]string{"./mydocker": "/usr/bin/docker"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepAllow, wantSandbox: "go", wantSkips: []SkipReason{SkipVersion},
	},
	{
		name: "a passing wrapper chain outranks the bare allow that outranks the failed chain",
		rules: []string{
			"wrapper nice ./mywatch", "wrapper nice", "ls", "sandboxedexact ./mywatch ls -l", "nice ./mywatch ls",
		},
		argv:  "nice ./mywatch ls -l",
		links: map[string]string{"./mywatch": "/usr/bin/watch"},
		modes: bothModes,
		want:  DecisionRun, wantStep: StepPeel, wantSandbox: "go", wantSkips: []SkipReason{SkipContract},
	},
	{
		name: "a tied sandbox behind a remote program leaves an env refusal alone when no rule failed",
		rules: []string{
			"foo wrapper docker exec web", "wrapper nice", "foo exact make", "foo sandboxed /usr/bin/nice make",
		},
		argv:  "docker exec web /usr/bin/nice make",
		env:   []string{"FOO"},
		links: map[string]string{"/usr/bin/nice": "/usr/bin/nice"},
		want:  DecisionRefuse, wantStep: StepInner, wantBadEnvs: []string{"FOO"},
	},
}

// environ is the caller's env override for the case.
func (test *matchTimeTest) environ() map[string]string {
	env := map[string]string{}
	for _, name := range test.env {
		env[name] = "x"
	}

	return env
}

func (test *matchTimeTest) ruleset(mode Mode, reverse bool) *Ruleset {
	rs := &Ruleset{Mode: mode}
	for _, spec := range test.rules {
		rs.Allow = append(rs.Allow, ruleFrom(spec))
	}
	for _, spec := range test.deny {
		rs.Deny = append(rs.Deny, ruleFrom(spec))
	}
	if reverse {
		slices.Reverse(rs.Allow)
	}
	for i := range rs.Allow {
		compileMatch(&rs.Allow[i], "/proj")
	}
	for i := range rs.Deny {
		compileMatch(&rs.Deny[i], "/proj")
	}

	return rs
}

func (test *matchTimeTest) resolve(argv []string) *model.Resolution {
	res := &model.Resolution{Argv: argv}
	if target, ok := test.links[argv[0]]; ok {
		res.Resolved, res.Canonical = linkedAt(argv[0]), target
	}

	return res
}

func (test *matchTimeTest) subject() Subject {
	argv := strings.Fields(test.argv)
	subj := identitySubject(argv)
	if target, ok := test.links[argv[0]]; ok {
		subj.Canonical = append([]string{target}, argv[1:]...)
		subj.Resolved = append([]string{linkedAt(argv[0])}, argv[1:]...)
	}

	return subj
}

// TestEvaluateMatchTimeCheck catches a rule judged by the text it spells and not by the programs a
// command runs, and a rule that stops peeling taking a sandbox or a deny with it.
func TestEvaluateMatchTimeCheck(t *testing.T) {
	t.Parallel()

	for _, test := range matchTimeTests {
		modes := test.modes
		if len(modes) == 0 {
			modes = []Mode{ModeEnforce}
		}

		for _, mode := range modes {
			for _, reverse := range []bool{false, true} {
				name := test.name + " " + string(mode)
				if reverse {
					name += " reversed"
				}

				t.Run(name, func(t *testing.T) {
					t.Parallel()

					env := test.environ()

					got := test.ruleset(mode, reverse).Evaluate(test.subject(), env, test.resolve)

					if got.Decision != test.want {
						t.Fatalf("decision = %v, want %v (skips %v)", got.Decision, test.want, got.Skipped)
					}
					if test.wantStep != StepNone && got.Step != test.wantStep {
						t.Errorf("step = %v, want %v", got.Step, test.wantStep)
					}
					if test.wantExact && (got.Rule == nil || got.Rule.Kind() != KindExact) {
						t.Errorf("rule = %+v, want the exact rule", got.Rule)
					}
					if got.Sandbox() != test.wantSandbox {
						t.Errorf("sandbox = %q, want %q", got.Sandbox(), test.wantSandbox)
					}
					if (got.SandboxLoss != nil) != test.wantLost {
						t.Errorf("sandbox loss = %+v, want lost %v", got.SandboxLoss, test.wantLost)
					}
					if !slices.Equal(got.BadEnvs, test.wantBadEnvs) {
						t.Errorf("bad envs = %v, want %v", got.BadEnvs, test.wantBadEnvs)
					}
					if test.wantSkips != nil && !slices.Equal(skipReasons(got), test.wantSkips) {
						t.Errorf("skips = %v, want reasons %v", got.Skipped, test.wantSkips)
					}
					if test.wantChain > 0 && len(got.Chain) != test.wantChain {
						t.Errorf("chain length = %d, want %d", len(got.Chain), test.wantChain)
					}
				})
			}
		}
	}
}

type tiedStrictTest struct {
	name string
	// permit is what the ordinary allow permits. The wrapper and the inner rule permit FOO.
	permit []string

	want        Decision
	wantBadEnvs []string
}

var tiedStrictTests = []tiedStrictTest{
	{name: "without the permit", want: DecisionRefuse, wantBadEnvs: []string{"FOO"}},
	{name: "with the permit", permit: []string{"FOO"}, want: DecisionRun},
}

// TestEvaluateTiedAllowTakesTheChainStrictness catches an ordinary allow that ties with a chain
// through a guarded program being asked to permit only the dangerous names.
//
// The inner rule is the more specific kind and the outer allow the more specific form, so neither
// outranks the other.
func TestEvaluateTiedAllowTakesTheChainStrictness(t *testing.T) {
	t.Parallel()

	for _, test := range tiedStrictTests {
		for _, reverse := range []bool{false, true} {
			name := test.name
			if reverse {
				name += " reversed"
			}

			t.Run(name, func(t *testing.T) {
				t.Parallel()

				rs := buildWrapperRuleset(wrapperTest{allow: []Rule{
					permitting(ruleFrom("wrapper nice direnv exec /x"), "FOO"),
					permitting(ruleFrom("exact make"), "FOO"),
					permitting(ruleFrom("/usr/bin/nice direnv exec /x make"), test.permit...),
				}}, reverse)
				argv := strings.Fields("/usr/bin/nice direnv exec /x make")

				got := rs.Evaluate(identitySubject(argv), map[string]string{"FOO": "1"}, nil)
				if len(got.Deciding) != 2 {
					t.Fatalf("deciding = %d rules, want a tie of the allow and the chain", len(got.Deciding))
				}
				if got.Decision != test.want || !slices.Equal(got.BadEnvs, test.wantBadEnvs) {
					t.Errorf("decision = %v, bad envs = %v, want %v, %v", got.Decision, got.BadEnvs, test.want, test.wantBadEnvs)
				}
			})
		}
	}
}
