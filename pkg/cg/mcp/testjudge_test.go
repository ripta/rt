package mcp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// TestTestVerdictEqualsCheckVerdict holds the tests' judge to cg_check's restart verdict across the
// gate's own fixtures. A judge with branches of its own would drift from the gate. A command whose
// sandbox cannot apply is judged as the rule's run with a block, where cg_check reports the refusal or
// prompt the gate makes of it. Both must agree on whether a block exists, and on everything else.
func TestTestVerdictEqualsCheckVerdict(t *testing.T) {
	for _, test := range equalityCases() {
		t.Run(test.Name, func(t *testing.T) {
			g, argv := test.Build(t)

			env := test.Env

			fresh := approve.LoadFresh(context.Background(), g.store.LoadOptions(), nil, false)
			if fresh.Rules == nil {
				t.Fatalf("issues = %+v", fresh.Issues)
			}

			j := NewTestJudge("")(fresh.Rules, fresh.ProjectPath, approve.TestCall{Argv: argv, Env: env})

			// The reference is cg_check from a gate that is never blindly allow, since the judge is too.
			ref := &gate{store: g.store}

			out := mustCheck(t, ref, checkCaps{CanPrompt: true, MultiRound: true}, checkInput{Commands: [][]string{argv}, Env: env})
			r := out.Commands[0].Restart

			if r == nil {
				t.Fatalf("restart = %+v, want a restart verdict", out.Restart)
			}

			wantBlock := r.Sandbox != nil && (r.Decision != "run" || r.SandboxSkipped != "")
			if (j.Block != approve.BlockNone) != wantBlock {
				t.Errorf("block = %q (%s), cg_check = %s sandbox %v skipped %q, want agreement on whether the sandbox applies", j.Block, j.Detail, r.Decision, r.Sandbox, r.SandboxSkipped)
			}

			if !wantBlock && j.Decision.Word() != r.Decision {
				t.Errorf("decision = %s, cg_check restart = %s", j.Decision.Word(), r.Decision)
			}

			if j.Decision == approve.DecisionRun && j.Sandbox != sandboxName(r.Sandbox) {
				t.Errorf("sandbox = %q, cg_check restart = %q", j.Sandbox, sandboxName(r.Sandbox))
			}

			if wantBlock && j.Decision != approve.DecisionRun {
				t.Errorf("decision = %s under a block, want the rule's own run so a sandbox refusal never reads as the refusal a test expects", j.Decision.Word())
			}
		})
	}
}

// The judge never takes --blindly-allow, which would let every command run. A test that expects a
// prompt must pass whatever flags the server runs with.
func TestCheckTestsIgnoreBlindlyAllow(t *testing.T) {
	g := newTestGate(t, "version: 1\n", true)

	out := mustCheck(t, g, checkCaps{}, checkInput{
		Commands:  [][]string{{"ls"}},
		Candidate: strPtr("version: 1\ntests:\n  - command: [ls]\n    expect: prompt\n  - command: [sh, -c, x]\n    expect: refuse\n"),
	})

	if out.Commands[0].Live.Decision != "run" {
		t.Fatalf("live = %s, want run under --blindly-allow", out.Commands[0].Live.Decision)
	}

	if out.Tests == nil || out.Tests.Passed != 2 {
		t.Errorf("tests = %s, want both to pass on the file's own rules", marshalled(t, out.Tests))
	}
}

// A client that cannot prompt makes cg_run refuse a command no rule matches. A test expects what the
// rules decide, a prompt, and not that refusal.
func TestCheckTestsJudgeThePromptNotTheFailClosedRefusal(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	out := mustCheck(t, g, checkCaps{}, checkInput{
		Commands:  [][]string{{"ls"}},
		Candidate: strPtr("version: 1\ntests:\n  - command: [ls]\n    expect: prompt\n"),
	})

	if got := out.Commands[0].Restart; got == nil || !got.FailClosed {
		t.Fatalf("restart = %+v, want the fail-closed refusal for this client", got)
	}

	if out.Tests == nil || out.Tests.Passed != 1 {
		t.Errorf("tests = %s, want the prompt expectation to pass", marshalled(t, out.Tests))
	}
}

func TestCheckReportsTestResults(t *testing.T) {
	const rules = "version: 1\nallow:\n  - prefix: [echo]\ndeny:\n  - prefix: [git, push]\n"
	const tests = "tests:\n  - command: [echo, hi]\n    expect: run\n  - command: [git, push]\n    expect: run\n  - shell: echo a && git push\n    expect: refuse\n"

	g := newTestGate(t, rules, false)

	for name, in := range map[string]checkInput{
		"candidate": {Commands: [][]string{{"echo"}}, Candidate: strPtr(rules + tests)},
		"on disk":   {Commands: [][]string{{"echo"}}},
	} {
		if name == "on disk" {
			rewriteProject(t, g, rules+tests)
		}

		out := mustCheck(t, g, checkCaps{}, in)

		if out.Tests == nil || !out.Tests.Evaluated || out.Tests.Count != 3 || out.Tests.Passed != 2 || out.Tests.Failed != 1 {
			t.Fatalf("%s: tests = %s, want 2 passed and 1 failed", name, marshalled(t, out.Tests))
		}

		failed := out.Tests.Results[1]
		if failed.Status != approve.TestFail || failed.Line != 9 || failed.Reason != "expected run, got refuse" {
			t.Errorf("%s: failed result = %+v, want the line, expected, and actual verdicts", name, failed)
		}
	}
}

func testSandboxFixture(t *testing.T) *sandboxFixture {
	t.Helper()

	f := newSandboxFixture(t)
	f.Probe = fakeProbe(model.SandboxApplies, "")
	f.write("p.sb", "(version 1)\n", 0o644)

	return f
}

const sandboxTestRules = "version: 2\nsandboxes:\n  build:\n    seatbelt: {profile: p.sb, already_sandboxed: refuse}\nallow:\n  - prefix: [echo]\n    sandbox: build\n"

func TestCheckTestSandboxNameMismatchFails(t *testing.T) {
	g := testSandboxFixture(t).load(sandboxTestRules, false)

	tests := map[string]string{
		"names the wrong sandbox": "  - command: [echo]\n    expect: run\n    sandbox: other\n",
		"names none":              "  - command: [echo]\n    expect: run\n",
	}

	for name, entry := range tests {
		out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(sandboxTestRules + "tests:\n" + entry)})

		if out.Tests == nil || out.Tests.Failed != 1 || !strings.Contains(out.Tests.Results[0].Reason, `got run under sandbox "build"`) {
			t.Errorf("%s: tests = %s, want the sandbox mismatch to fail", name, marshalled(t, out.Tests))
		}
	}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(sandboxTestRules + "tests:\n  - command: [echo]\n    expect: run\n    sandbox: build\n")})
	if out.Tests.Passed != 1 {
		t.Errorf("tests = %s, want the matching sandbox to pass", marshalled(t, out.Tests))
	}
}

func TestCheckTestSkippedWhenTheHostCannotApplyTheSandbox(t *testing.T) {
	f := testSandboxFixture(t)
	f.Platform = "linux"

	g := f.load(sandboxTestRules, false)

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(sandboxTestRules + "tests:\n  - command: [echo]\n    expect: run\n    sandbox: build\n")})

	if out.Tests == nil || out.Tests.Skipped != 1 || !strings.Contains(out.Tests.Results[0].Reason, "no block for this platform") {
		t.Errorf("tests = %s, want skipped with the gate's own reason", marshalled(t, out.Tests))
	}
}

// A load that failed still judges the tests that need no profile. A test that names a sandbox of the
// file is skipped, since the load did not check the profile and cg_check never probes beyond it.
func TestCheckTestSkippedWhenTheRestartDidNotCheckTheProfile(t *testing.T) {
	f := testSandboxFixture(t)
	g := f.load(sandboxTestRules, false)

	f.write("no-global.yaml", "version: 1\nallow: nope\n", 0o644)

	in := checkInput{
		Commands:  [][]string{{"echo"}},
		Candidate: strPtr(sandboxTestRules + "tests:\n  - command: [echo]\n    expect: run\n    sandbox: build\n  - command: [curl, x]\n    expect: prompt\n"),
	}

	out := mustCheck(t, g, checkCaps{}, in)

	if out.Restart.wouldStart() {
		t.Fatal("the restart load succeeded, want it to fail on the global file")
	}

	if out.Tests == nil || out.Tests.Skipped != 1 || out.Tests.Passed != 1 || !strings.Contains(out.Tests.Results[0].Reason, "was not checked") {
		t.Errorf("tests = %s, want the sandbox test skipped as unchecked and the other judged", marshalled(t, out.Tests))
	}
}

func TestCheckTestsAreNotJudgedWhenAGuardTripped(t *testing.T) {
	f := testSandboxFixture(t)
	g := f.load(sandboxTestRules, false)

	if err := syscall.Mkfifo(filepath.Join(f.Root, "no-global.yaml"), 0o600); err != nil {
		t.Skipf("no fifo here: %v", err)
	}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(sandboxTestRules + "tests:\n  - command: [echo]\n    expect: run\n    sandbox: build\n")})

	if out.Restart.State != restartNotEvaluated || out.Tests == nil || out.Tests.Evaluated || out.Tests.Count != 1 || out.Tests.NotEvaluated == "" {
		t.Errorf("restart %s, tests = %s, want the tests counted and not judged, with the reason", out.Restart.State, marshalled(t, out.Tests))
	}
}

func TestCheckTestsStopWhenTheCallEnds(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := handleCheck(ctx, g, runOrigin{}, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}, Candidate: strPtr("version: 1\ntests:\n  - command: [ls]\n    expect: prompt\n")})
	if err != nil {
		t.Fatal(err)
	}

	if out.Tests == nil || len(out.Tests.Results) != 0 || out.Tests.Unevaluated != 1 {
		t.Errorf("tests = %s, want the entry left unevaluated once the call ended", marshalled(t, out.Tests))
	}
}

func TestCheckBoundsTheTestsOfACandidate(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	var b strings.Builder

	b.WriteString("version: 1\ntests:\n")

	for range maxCheckTests + 5 {
		b.WriteString("  - command: [ls]\n    expect: prompt\n")
	}

	b.WriteString("  - shell: " + strings.Repeat("ls; ", maxCheckShellCommands) + "ls\n    expect: prompt\n")

	t.Run("entries", func(t *testing.T) {
		out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}, Candidate: strPtr(b.String())})

		if got := len(out.Tests.Results); got != maxCheckTests || out.Tests.Unevaluated != 6 {
			t.Errorf("judged %d, unevaluated %d, want %d judged and 6 left", got, out.Tests.Unevaluated, maxCheckTests)
		}
	})

	t.Run("shell commands", func(t *testing.T) {
		candidate := "version: 1\ntests:\n  - shell: " + strings.Repeat("ls; ", maxCheckShellCommands) + "ls\n    expect: prompt\n"
		out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}, Candidate: strPtr(candidate)})

		got := out.Tests.Results[0]
		if got.Status != approve.TestSkipped || !strings.Contains(got.Reason, fmt.Sprintf("over the %d", maxCheckShellCommands)) {
			t.Errorf("result = %+v, want a shell string over the bound skipped", got)
		}
	})
}

// A project file outside the tree has its tests neither judged nor quoted, as its load issues are
// not. The count and the cause stay.
func TestCheckTestsOfAFileOutsideTheTreeAreNotJudged(t *testing.T) {
	root, outside := t.TempDir(), filepath.Join(t.TempDir(), "outside.yaml")
	writeFileAt(t, outside, "version: 1\ntests:\n  - command: [secret-command]\n    expect: run\n")

	if err := os.Symlink(outside, filepath.Join(root, ".cg.yaml")); err != nil {
		t.Fatal(err)
	}

	g := newTestGateAt(t, root, "", false)

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}})

	if out.Tests == nil || out.Tests.Evaluated || out.Tests.Count != 1 || len(out.Tests.Results) != 0 || strings.Contains(marshalled(t, out), "secret-command") {
		t.Errorf("tests = %s, want the count and no judged or quoted command", marshalled(t, out.Tests))
	}
}

type gateTestsFileTest struct {
	Name  string
	Rules string
}

const gateTestsRules = "allow: &rules\n  - prefix: [echo]\ndeny:\n  - prefix: [git, push]\n"

var gateTestsFileTests = []gateTestsFileTest{
	{Name: "no tests", Rules: "version: 1\n" + gateTestsRules},
	{Name: "v1 failing tests", Rules: "version: 1\n" + gateTestsRules + "tests:\n  - command: [echo]\n    expect: refuse\n  - command: [git, push]\n    expect: run\n"},
	{Name: "v2 failing tests", Rules: "version: 2\n" + gateTestsRules + "tests:\n  - command: [echo]\n    expect: refuse\n  - command: [git, push]\n    expect: run\n"},
	{Name: "v2 not a list", Rules: "version: 2\n" + gateTestsRules + "tests: nonsense\n"},
	{Name: "v2 null", Rules: "version: 2\n" + gateTestsRules + "tests:\n"},
	{Name: "v2 alias", Rules: "version: 2\n" + gateTestsRules + "tests: *rules\n"},
	{Name: "v1 map", Rules: "version: 1\n" + gateTestsRules + "tests: {a: b}\n"},
}

// The gate never reads tests. A version 2 file, and a value that is not a list, must allow and refuse
// the same commands as a file with no tests.
func TestGateIgnoresTests(t *testing.T) {
	for _, test := range gateTestsFileTests {
		t.Run(test.Name, func(t *testing.T) {
			g := newTestGate(t, test.Rules, false)

			for _, argv := range [][]string{{"echo", "hi"}, {"git", "push"}, {"ls"}} {
				resolved, _ := model.ResolveCommand(argv, "")
				_, err := g.checkOffering(approvalCall{Tool: "cg_run", Argvs: [][]string{argv}, Resolutions: []*model.Resolution{resolved}}, nil)

				refused := err != nil
				want := argv[0] != "echo"

				if refused != want {
					t.Errorf("%v refused = %v (%v), want %v", argv, refused, err, want)
				}
			}
		})
	}
}

// A candidate's test text comes back in the response. A test that carries a megabyte of command
// would otherwise return about a megabyte, so each echoed piece is cut and the line stays.
func TestCheckBoundsTheTextItEchoes(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	long := strings.Repeat("a", 150_000)
	candidate := "version: 1\ntests:\n  - command: [ls, " + long + ", " + long + "]\n    expect: allow\n  - command: [ls, " + long + ", " + long + "]\n    expect: run\n  - shell: ls " + strings.Repeat("a", approve.MaxShellTestBytes-10) + "\n    expect: prompt\n"

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}, Candidate: strPtr(candidate)})

	if out.Tests == nil || len(out.Tests.Results) != 2 {
		t.Fatalf("tests = %.300s, want two judged results", marshalled(t, out.Tests))
	}

	for _, r := range out.Tests.Results {
		text := len(r.Shell) + len(r.Reason) + len(r.Note)
		for _, arg := range r.Command {
			text += len(arg)
		}

		if text > 3*maxCheckText+16 || r.Line == 0 {
			t.Errorf("result echoes %d bytes at line %d, want at most about %d and the line kept", text, r.Line, 3*maxCheckText)
		}
	}

	if got := out.Tests.Results[1]; !strings.HasSuffix(got.Shell, "…") {
		t.Errorf("shell = %.40q, want it marked as cut", got.Shell)
	}

	if size := len(marshalled(t, out.Tests)); size > 20_000 {
		t.Errorf("tests block is %d bytes for a 1 MB candidate, want a bounded one", size)
	}
}
