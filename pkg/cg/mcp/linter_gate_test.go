package mcp

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

const lostSandboxRules = "version: 3\nsandboxes:\n  go:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n" +
	"allow:\n  - wrapper: [docker, exec, web]\n  - prefix: [make]\n    sandbox: go\n"

func lostSandboxCall(env map[string]string, argv ...string) approvalCall {
	resolved, _ := model.ResolveCommand(argv, "")

	return approvalCall{
		Tool: "cg_run", Argvs: [][]string{argv}, Resolutions: []*model.Resolution{resolved},
		Env: env, CanPrompt: true,
	}
}

// TestGateRefusesAWrapperThatLosesTheSandbox catches a gate that runs a sandboxed command in a
// container, including under --blindly-allow, and a tests: entry that counts that refusal.
func TestGateRefusesAWrapperThatLosesTheSandbox(t *testing.T) {
	f := newSandboxFixture(t)
	f.Probe = fakeProbe(model.SandboxApplies, "")
	f.write("p.sb", "(version 1)\n", 0o644)

	for name, g := range map[string]*gate{
		"enforce":         f.load(lostSandboxRules, false),
		"--blindly-allow": f.load(lostSandboxRules, true),
	} {
		_, err := g.checkOffering(lostSandboxCall(nil, "docker", "exec", "web", "make"), nil)

		var refusal *gateRefusal
		if !errors.As(err, &refusal) || refusal.reason != reasonSandbox {
			t.Fatalf("%s: err = %v, want a sandbox refusal", name, err)
		}
		for _, part := range []string{`sandbox "go"`, "wrapper [docker, exec, web]"} {
			if !strings.Contains(err.Error(), part) {
				t.Errorf("%s: error %q lacks %q", name, err, part)
			}
		}
	}

	g := f.load(lostSandboxRules, false)
	j := NewTestJudge("")(g.store.Ruleset(), "", approve.TestCall{Argv: []string{"docker", "exec", "web", "make"}})
	if j.Decision != approve.DecisionRefuse || j.Lost == "" {
		t.Errorf("judgement = %+v, want a refusal marked as a lost sandbox", j)
	}
}

// TestGateEnvRefusalSaysWhyAChainIsStrict catches an env refusal of an ordinary name that gives the
// caller no reason an ordinary name needs a permit.
func TestGateEnvRefusalSaysWhyAChainIsStrict(t *testing.T) {
	f := newSandboxFixture(t)
	g := f.load("version: 3\nallow:\n  - wrapper: [direnv, exec, .]\n  - prefix: [make]\n", false)

	_, err := g.checkOffering(lostSandboxCall(map[string]string{"FOO": "1"}, "direnv", "exec", ".", "make"), nil)

	var refusal *gateRefusal
	if !errors.As(err, &refusal) || refusal.reason != reasonUnsafeEnv {
		t.Fatalf("err = %v, want an env refusal", err)
	}
	if !strings.Contains(err.Error(), "guarded program") {
		t.Errorf("error %q does not say why the name needs a permit", err)
	}
}

type faultedGateTest struct {
	name  string
	rules string
}

var faultedGateTests = []faultedGateTest{
	{name: "the faulted rule alone", rules: "  - wrapper: [nice, ./mywatch]\n"},
	{name: "beside a shorter rule that passes", rules: "  - wrapper: [nice]\n  - wrapper: [nice, ./mywatch]\n"},
	{name: "a faulted inner layer", rules: "  - wrapper: [nice]\n  - wrapper: [./mywatch]\n"},
}

// TestGateRefusesAFaultedRuleOverASandboxedCommand catches the gate running a sandboxed command bare
// because its wrapper rule stopped peeling, at the outer layer or at an inner one, or because a
// shorter rule passes beside the faulted one.
func TestGateRefusesAFaultedRuleOverASandboxedCommand(t *testing.T) {
	for _, test := range faultedGateTests {
		for _, blindly := range []bool{false, true} {
			name := test.name
			if blindly {
				name += " under --blindly-allow"
			}

			t.Run(name, func(t *testing.T) {
				f := newSandboxFixture(t)
				f.Probe = fakeProbe(model.SandboxApplies, "")
				f.write("p.sb", "(version 1)\n", 0o644)

				watch := f.write(filepath.Join(f.Scripts, "watch"), "#!/bin/sh\n", 0o755)
				if err := os.Symlink(watch, filepath.Join(f.Root, "mywatch")); err != nil {
					t.Fatal(err)
				}

				g := f.load("version: 3\nsandboxes:\n  go:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n"+
					"allow:\n"+test.rules+"  - prefix: [ls]\n    sandbox: go\n", blindly)

				argv := []string{"nice", "./mywatch", "ls"}
				resolved, _ := model.ResolveCommand(argv, f.Root)
				_, err := g.checkOffering(approvalCall{
					Tool: "cg_run", Argvs: [][]string{argv}, Resolutions: []*model.Resolution{resolved},
					Cwd: f.Root, CanPrompt: true,
				}, nil)

				var refusal *gateRefusal
				if !errors.As(err, &refusal) || refusal.reason != reasonSandbox {
					t.Fatalf("err = %v, want a sandbox refusal", err)
				}
			})
		}
	}
}
