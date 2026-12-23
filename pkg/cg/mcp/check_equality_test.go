package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// equalityCase builds a gate and the command to check against it. The cases reuse the fixtures of
// the gate's own tests, so cg_check is held to what those tests pin cg_run to.
type equalityCase struct {
	Name  string
	Env   map[string]string
	Build func(t *testing.T) (*gate, []string)
}

func equalityCases() []equalityCase {
	var cases []equalityCase

	for _, blindly := range []bool{false, true} {
		suffix := ""
		if blindly {
			suffix = " under blindly-allow"
		}

		for _, test := range nestedPolicyTests {
			cases = append(cases, equalityCase{
				Name: "nested: " + test.Name + suffix,
				Build: func(t *testing.T) (*gate, []string) {
					n := newNestedFixture(t, test.Class, test.Already, blindly)

					return n.Gate, n.command()
				},
			})
		}

		for _, test := range sandboxGateRefusalTests {
			cases = append(cases, equalityCase{
				Name: "sandbox refusal: " + test.Name + suffix,
				Build: func(t *testing.T) (*gate, []string) {
					f := newSandboxFixture(t)
					f.Platform = test.Platform
					f.Probe = fakeProbe(test.Class, test.Stderr)
					f.write("p.sb", "(version 1)\n", 0o644)

					command := test.Command
					if command == nil {
						command = []string{"echo", "hi"}
					}

					return f.load(sandboxGateRefusalRules, blindly), command
				},
			})
		}

		cases = append(cases,
			equalityCase{
				Name: "blindly-allow over a built-in deny" + suffix,
				Build: func(t *testing.T) (*gate, []string) {
					return newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", blindly), []string{"sh", "-c", "echo hi"}
				},
			},
			equalityCase{
				Name: "blindly-allow with no rule" + suffix,
				Build: func(t *testing.T) (*gate, []string) {
					return newTestGate(t, "version: 1\n", blindly), []string{"echo", "hi"}
				},
			},
			equalityCase{
				Name: "an env override the gate refuses" + suffix,
				Env:  map[string]string{"LD_PRELOAD": "evil.so"},
				Build: func(t *testing.T) (*gate, []string) {
					return newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", blindly), []string{"echo", "hi"}
				},
			},
		)
	}

	for _, test := range wrapperPinTests {
		cases = append(cases, equalityCase{
			Name: "wrapper pin: " + test.Name,
			Build: func(t *testing.T) (*gate, []string) {
				w := newWrapperEnv(t)

				return newTestGate(t, test.Rules(w), false), []string{"wrap", "tool"}
			},
		})
	}

	return append(cases,
		equalityCase{
			Name: "no rule matched",
			Build: func(t *testing.T) (*gate, []string) {
				return newTestGate(t, "version: 1\n", false), []string{"echo", "hi"}
			},
		},
		equalityCase{
			Name: "a deny rule",
			Build: func(t *testing.T) (*gate, []string) {
				return newTestGate(t, "version: 1\ndeny:\n  - prefix: [echo]\n    message: no\n", false), []string{"echo", "hi"}
			},
		},
		equalityCase{
			Name: "a rule remembered since load",
			Build: func(t *testing.T) (*gate, []string) {
				g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)

				if err := g.store.AppendProjectAllowPrefix([]string{"ls"}, approve.WriteDirect); err != nil {
					t.Fatalf("remembering a rule: %v", err)
				}

				return g, []string{"ls", "-l"}
			},
		},
	)
}

// withoutProbeText removes the probe's stderr from a live refusal, so it can be compared with the
// text a restart verdict gives, which never carries it.
func withoutProbeText(text string) string {
	return strings.NewReplacer(
		" (the profile check at load reported: "+nestedStderr+")", "",
		" (the profile check at load reported: sandbox-exec: something odd)", "",
		": "+nestedStderr, "",
		": sandbox-exec: something odd", "",
	).Replace(text)
}

// assertVerdictIsRun compares what cg_check reports as live with what cg_run's own check decided.
func assertVerdictIsRun(t *testing.T, live checkVerdict, outcome gateOutcome, err error) {
	t.Helper()

	switch {
	case err != nil:
		if live.Decision != "refuse" || live.Refusal != refusalText(err) {
			t.Errorf("live = %s %q, want cg_run's refusal %q", live.Decision, live.Refusal, refusalText(err))
		}
		if payload := decodeTrailer(t, err.Error()); payload.Reason == string(reasonInternal) {
			t.Errorf("cg_run's refusal %q reports internal, want a code of its own", err)
		}
		if strings.Contains(live.Refusal, refusalPrefix) {
			t.Errorf("live refusal %q holds the trailer", live.Refusal)
		}
	case outcome.Pending != nil:
		if live.Decision != "prompt" {
			t.Errorf("live = %s, want prompt as cg_run asks", live.Decision)
		}
	default:
		if live.Decision != "run" {
			t.Fatalf("live = %s %q, want run as cg_run does", live.Decision, live.Refusal)
		}

		want := ""
		if sb := outcome.sandboxAt(0); sb != nil {
			want = sb.Name
		}
		if got := sandboxName(live.Sandbox); got != want {
			t.Errorf("live sandbox = %q, want %q", got, want)
		}
		if live.SandboxSkipped != outcome.skipAt(0) {
			t.Errorf("live skip = %q, want %q", live.SandboxSkipped, outcome.skipAt(0))
		}
		if want := pinsOf(outcome.Rewrites); !slices.Equal(live.PinnedInner, want) {
			t.Errorf("live pins = %v, want %v", live.PinnedInner, want)
		}
	}
}

// TestCheckLiveEqualsRunAcrossGateFixtures holds the live verdict to cg_run's decision. A second
// code path for the gate's branches would let the two drift, and a check that disagrees with cg_run
// is worse than none. Both clients are covered, one that can prompt and one that cannot.
func TestCheckLiveEqualsRunAcrossGateFixtures(t *testing.T) {
	for _, test := range equalityCases() {
		for _, canPrompt := range []bool{false, true} {
			name := test.Name
			if canPrompt {
				name += " with a prompting client"
			}

			t.Run(name, func(t *testing.T) {
				g, argv := test.Build(t)

				env := test.Env

				caps := checkCaps{CanPrompt: canPrompt, MultiRound: true}

				out, err := handleCheck(context.Background(), g, runOrigin{}, caps, checkInput{Commands: [][]string{argv}, Env: env})
				if err != nil {
					t.Fatalf("handleCheck: %v", err)
				}

				if g.pendingApps != nil {
					t.Fatal("cg_check touched the pending-approval store")
				}

				resolved, _ := model.ResolveCommand(argv, "")
				call := approvalCall{Tool: "cg_run", Argvs: [][]string{argv}, Resolutions: []*model.Resolution{resolved}, Env: env, CanPrompt: canPrompt, MultiRound: true}

				outcome, runErr := g.checkOffering(call, nil)
				assertVerdictIsRun(t, out.Commands[0].Live, outcome, runErr)
			})
		}
	}
}

// TestCheckLiveEqualsRestartWithNoFileChange covers the restart verdict. Nothing changed on disk
// since load, so a restarted server decides what this one does. The refusal text differs only by the
// probe's stderr, which a restart verdict never carries.
func TestCheckLiveEqualsRestartWithNoFileChange(t *testing.T) {
	for _, test := range equalityCases() {
		for _, canPrompt := range []bool{false, true} {
			name := test.Name
			if canPrompt {
				name += " with a prompting client"
			}

			t.Run(name, func(t *testing.T) {
				g, argv := test.Build(t)

				env := test.Env

				out, err := handleCheck(context.Background(), g, runOrigin{}, checkCaps{CanPrompt: canPrompt, MultiRound: true}, checkInput{Commands: [][]string{argv}, Env: env})
				if err != nil {
					t.Fatalf("handleCheck: %v", err)
				}

				cmd := out.Commands[0]

				if !out.Restart.wouldStart() || cmd.Restart == nil {
					t.Fatalf("restart = %+v, want a restart verdict", out.Restart)
				}
				if cmd.Differs || out.RestartRequired != "" {
					t.Errorf("differs = %v, restart_required = %q, want no difference", cmd.Differs, out.RestartRequired)
				}
				if got, want := cmd.Restart.Refusal, withoutProbeText(cmd.Live.Refusal); got != want {
					t.Errorf("restart refusal = %q, want %q", got, want)
				}
			})
		}
	}
}
