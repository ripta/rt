package approve

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ripta/rt/pkg/cg/model"
)

// evalJudge is a judge over the ruleset's own evaluation, without the gate. The gate's judge is
// tested in package mcp, where the gate lives. These tests pin the suite's comparison and the
// ruleset it builds.
func evalJudge(rs *Ruleset, _ string, call TestCall) TestJudgement {
	resolved, _ := model.ResolveCommand(call.Argv, call.Cwd)
	v := rs.Evaluate(Subject{Argv: call.Argv, Canonical: resolved.CanonicalArgv(), Resolved: resolved.ResolvedArgv()}, call.Env, CommandResolver(call.Cwd))

	j := TestJudgement{Decision: v.Decision, Sandbox: v.Sandbox(), Rule: v.Rule}

	if j.Sandbox != "" {
		sb, ok := rs.Sandbox(j.Sandbox)

		switch {
		case !ok:
			j.Block = BlockUndefined
		case sb.Seatbelt == nil || sb.Seatbelt.Class != model.SandboxApplies:
			j.Block, j.Detail = BlockHost, "this machine cannot apply the profile"
		}
	}

	return j
}

// suiteFixture writes a global and a project file and returns the suite of one layer.
func (f *sandboxFixture) suite(global, project string, which ruleLayer) (TestSuite, bool) {
	f.t.Helper()

	if global != "" {
		f.write(f.Global, global)
	}

	f.write(".cg.yaml", project)
	f.write("p.sb", "(version 1)\n")

	g, p, err := Diagnose(f.options())
	if err != nil {
		f.t.Fatal(err)
	}

	merged := DiagnoseMerged(g, p)

	if which == layerGlobal {
		return DiagnoseTests(g, merged)
	}

	return DiagnoseTests(p, merged)
}

const suiteRules = `version: 2
sandboxes:
  build:
    seatbelt: {profile: p.sb, already_sandboxed: refuse}
allow:
  - prefix: [echo]
  - prefix: [make, test]
    sandbox: build
deny:
  - prefix: [git, push]
`

// withCI adds an allow rule that names a sandbox the file does not define.
func withCI(rules string) string {
	return strings.Replace(rules, "  - prefix: [echo]\n", "  - prefix: [echo]\n  - prefix: [go, test]\n    sandbox: ci\n", 1)
}

type suiteRunTest struct {
	CI         bool
	Name       string
	Tests      string
	Class      model.SandboxClass
	WantStatus string
	WantReason string
}

var suiteRunTests = []suiteRunTest{
	{Name: "an allowed command runs", Tests: "  - command: [echo, hi]\n    expect: run\n", WantStatus: TestPass},
	{Name: "an allowed command expected to refuse", Tests: "  - command: [echo, hi]\n    expect: refuse\n", WantStatus: TestFail, WantReason: "expected refuse, got run with no sandbox"},
	{Name: "a deny refuses", Tests: "  - command: [git, push]\n    expect: refuse\n", WantStatus: TestPass},
	{Name: "a denied command expected to run", Tests: "  - command: [git, push]\n    expect: run\n", WantStatus: TestFail, WantReason: "expected run, got refuse"},
	{Name: "no rule prompts", Tests: "  - command: [curl, x]\n    expect: prompt\n", WantStatus: TestPass},
	{Name: "a sandbox the test names", Tests: "  - command: [make, test]\n    expect: run\n    sandbox: build\n", WantStatus: TestPass},
	{
		Name: "a sandboxed run fails a test that names no sandbox", Tests: "  - command: [make, test]\n    expect: run\n",
		WantStatus: TestFail, WantReason: `expected run with no sandbox, got run under sandbox "build"`,
	},
	{
		Name: "a test that names a sandbox the rule does not", Tests: "  - command: [echo, hi]\n    expect: run\n    sandbox: build\n",
		WantStatus: TestFail, WantReason: `expected run under sandbox "build", got run with no sandbox`,
	},
	{
		Name: "a sandbox name that differs", Tests: "  - command: [make, test]\n    expect: run\n    sandbox: other\n",
		WantStatus: TestFail, WantReason: `expected run under sandbox "other", got run under sandbox "build"`,
	},
	{
		Name: "a host that cannot apply the matching sandbox", Tests: "  - command: [make, test]\n    expect: run\n    sandbox: build\n", Class: model.SandboxNested,
		WantStatus: TestSkipped, WantReason: "cannot apply the profile",
	},
	{
		Name: "a mismatch fails whatever the host", Tests: "  - command: [make, test]\n    expect: run\n", Class: model.SandboxNested,
		WantStatus: TestFail, WantReason: `got run under sandbox "build"`,
	},
	{
		Name: "a sandbox refusal never satisfies refuse", Tests: "  - command: [make, test]\n    expect: refuse\n", Class: model.SandboxNested,
		WantStatus: TestFail, WantReason: `expected refuse, got run under sandbox "build"`,
	},
	{
		CI: true, Name: "a sandbox only the other file defines", Tests: "  - command: [go, test]\n    expect: run\n    sandbox: ci\n",
		WantStatus: TestSkipped, WantReason: `sandbox "ci" is defined only in the other rules file`,
	},
	{
		CI: true, Name: "a sandbox only the other file defines still fails a test that names none", Tests: "  - command: [go, test]\n    expect: run\n",
		WantStatus: TestFail, WantReason: `got run under sandbox "ci"`,
	},
	{Name: "a shell string compares the aggregate", Tests: "  - shell: echo a && git push\n    expect: refuse\n", WantStatus: TestPass},
	{
		Name: "a late deny beats an early sandbox block", Tests: "  - shell: make test && git push\n    expect: refuse\n", Class: model.SandboxNested,
		WantStatus: TestPass,
	},
	{Name: "a shell string does not compare sandbox names", Tests: "  - shell: echo a && make test\n    expect: run\n", WantStatus: TestPass},
	{
		Name: "a shell string with a command whose sandbox cannot apply is skipped", Tests: "  - shell: echo a && make test\n    expect: run\n", Class: model.SandboxNested,
		WantStatus: TestSkipped, WantReason: "`make test`: this machine cannot apply the profile",
	},
	{
		CI: true, Name: "a shell string with a command whose sandbox is undefined is skipped", Tests: "  - shell: echo a && go test\n    expect: run\n",
		WantStatus: TestSkipped, WantReason: "`go test`: sandbox \"ci\" is defined only in the other rules file",
	},
	{Name: "a shell string that refuses is judged whatever a sandbox does", Tests: "  - shell: make test && git push\n    expect: refuse\n", Class: model.SandboxNested, WantStatus: TestPass},
	{
		Name: "a shell string that refuses against a run expectation fails", Tests: "  - shell: make test && git push\n    expect: run\n", Class: model.SandboxNested,
		WantStatus: TestFail, WantReason: "expected run, got refuse",
	},
	{Name: "a shell string that prompts", Tests: "  - shell: echo a && curl x\n    expect: prompt\n", WantStatus: TestPass},
	{
		Name: "a shell string with the wrong aggregate", Tests: "  - shell: echo a && git push\n    expect: run\n",
		WantStatus: TestFail, WantReason: "expected run, got refuse",
	},
	{Name: "a one-command shell string is judged like a command", Tests: "  - shell: make test\n    expect: run\n    sandbox: build\n", WantStatus: TestPass},
}

func TestSuiteRun(t *testing.T) {
	for _, test := range suiteRunTests {
		t.Run(test.Name, func(t *testing.T) {
			f := newSandboxFixture(t)
			if test.Class != "" {
				f.Class = test.Class
			}

			rules := suiteRules
			if test.CI {
				rules = withCI(rules)
			}

			suite, ok := f.suite("", rules+"tests:\n"+test.Tests, layerProject)
			if !ok {
				t.Fatal("no suite")
			}

			report := suite.Run(evalJudge)

			if !report.Evaluated || len(report.Results) != 1 {
				t.Fatalf("report = %+v, want one evaluated result", report)
			}

			got := report.Results[0]
			if got.Status != test.WantStatus || !strings.Contains(got.Reason, test.WantReason) {
				t.Errorf("result = %+v, want status %s and a reason containing %q", got, test.WantStatus, test.WantReason)
			}
		})
	}
}

type mergedNoteTest struct {
	Name     string
	Global   string
	Project  string
	Layer    ruleLayer
	WantNote string
}

var mergedNoteTests = []mergedNoteTest{
	{
		Name:     "a global deny",
		Global:   "version: 1\ndeny:\n  - prefix: [echo]\n",
		Project:  "version: 1\nallow:\n  - prefix: [echo]\ntests:\n  - command: [echo, hi]\n    expect: run\n",
		Layer:    layerProject,
		WantNote: "the merged rules on this machine give refuse, not run with no sandbox: a rule in the global file decides",
	},
	{
		Name:     "the global mode",
		Global:   "version: 1\nmode: allow-all\n",
		Project:  "version: 1\ntests:\n  - command: [curl, x]\n    expect: prompt\n",
		Layer:    layerProject,
		WantNote: "the merged rules on this machine give run with no sandbox, not prompt: the global file sets mode allow-all",
	},
	{
		Name:     "a project deny seen from a global test",
		Global:   "version: 1\nallow:\n  - prefix: [echo]\ntests:\n  - command: [echo, hi]\n    expect: run\n",
		Project:  "version: 1\ndeny:\n  - prefix: [echo]\n",
		Layer:    layerGlobal,
		WantNote: "give refuse, not run with no sandbox: a rule in the project file decides",
	},
	{
		Name:    "agreeing merged rules add no note",
		Global:  "version: 1\n",
		Project: "version: 1\nallow:\n  - prefix: [echo]\ntests:\n  - command: [echo, hi]\n    expect: run\n",
		Layer:   layerProject,
	},
}

// A test judges its own file. The global file's deny and mode never decide it, and only add a note
// that names where the difference comes from.
func TestSuiteRunNotesADifferentMergedVerdict(t *testing.T) {
	for _, test := range mergedNoteTests {
		t.Run(test.Name, func(t *testing.T) {
			f := newSandboxFixture(t)

			suite, ok := f.suite(test.Global, test.Project, test.Layer)
			if !ok {
				t.Fatal("no suite")
			}

			got := suite.Run(evalJudge).Results[0]

			if got.Status != TestPass {
				t.Errorf("status = %s (%s), want the file's own verdict to pass", got.Status, got.Reason)
			}
			if test.WantNote == "" && got.Note != "" || !strings.Contains(got.Note, test.WantNote) {
				t.Errorf("note = %q, want it to contain %q", got.Note, test.WantNote)
			}
		})
	}
}

func TestSuiteRunUsesTheProjectModeOverTheGlobalOne(t *testing.T) {
	f := newSandboxFixture(t)

	suite, ok := f.suite("version: 1\nmode: deny-all\n", "version: 1\nmode: allow-all\ntests:\n  - command: [curl, x]\n    expect: run\n", layerProject)
	if !ok {
		t.Fatal("no suite")
	}

	got := suite.Run(evalJudge).Results[0]
	if got.Status != TestPass || got.Note != "" {
		t.Errorf("result = %+v, want a pass under the project's own mode and no note, since the project mode wins the merge", got)
	}
}

// cwdTest names the expected directory with {root} for the project root and {home} for the home
// directory, which the fixture picks at run time.
type cwdTest struct {
	Cwd  string
	Want string
}

var cwdTests = []cwdTest{
	{Cwd: "", Want: "{root}"},
	{Cwd: "sub", Want: "{root}/sub"},
	{Cwd: "/abs/dir", Want: "/abs/dir"},
	{Cwd: "~/work", Want: "{home}/work"},
}

func TestSuiteRunResolvesCwd(t *testing.T) {
	f := newSandboxFixture(t)

	for _, test := range cwdTests {
		want := strings.NewReplacer("{root}", f.Root, "{home}", f.Home).Replace(test.Want)

		yaml := "version: 1\ntests:\n  - command: [echo]\n    expect: prompt\n"
		if test.Cwd != "" {
			yaml += "    cwd: " + test.Cwd + "\n"
		}

		suite, ok := f.suite("", yaml, layerProject)
		if !ok {
			t.Fatal("no suite")
		}

		var seen string

		suite.Run(func(rs *Ruleset, path string, call TestCall) TestJudgement {
			seen = call.Cwd

			return evalJudge(rs, path, call)
		})

		if seen != want {
			t.Errorf("cwd %q judged in %q, want %q", test.Cwd, seen, want)
		}
	}
}

func TestSuiteRunBounds(t *testing.T) {
	f := newSandboxFixture(t)

	var tests strings.Builder

	tests.WriteString("version: 1\ntests:\n")

	for range 5 {
		tests.WriteString("  - command: [echo]\n    expect: prompt\n")
	}

	tests.WriteString("  - shell: echo 1; echo 2; echo 3\n    expect: prompt\n")

	t.Run("entries", func(t *testing.T) {
		suite, _ := f.suite("", tests.String(), layerProject)
		suite.Limits = TestLimits{MaxEntries: 2}

		report := suite.Run(evalJudge)
		if len(report.Results) != 2 || report.Unevaluated != 4 || report.Count != 6 {
			t.Errorf("report = %+v, want 2 judged and 4 left unevaluated", report)
		}
	})

	t.Run("shell commands", func(t *testing.T) {
		suite, _ := f.suite("", tests.String(), layerProject)
		suite.Limits = TestLimits{MaxShellCommands: 2}

		last := suite.Run(evalJudge).Results[5]
		if last.Status != TestSkipped || !strings.Contains(last.Reason, "runs 3 commands, over the 2") {
			t.Errorf("result = %+v, want the long shell string skipped", last)
		}
	})

	t.Run("a call that ends", func(t *testing.T) {
		suite, _ := f.suite("", tests.String(), layerProject)

		calls := 0
		suite.Limits = TestLimits{Stopped: func() bool { calls++; return calls > 3 }}

		report := suite.Run(evalJudge)
		if len(report.Results) != 3 || report.Unevaluated != 3 {
			t.Errorf("report = %+v, want the run to stop once the call ends", report)
		}
	})
}

func TestSuiteReportsMalformedEntriesBesideResults(t *testing.T) {
	f := newSandboxFixture(t)

	suite, _ := f.suite("", "version: 1\ntests:\n  - command: [echo]\n    expect: allow\n  - command: [echo]\n    expect: prompt\n", layerProject)
	report := suite.Run(evalJudge)

	if report.Count != 1 || report.Passed != 1 || len(report.Issues) != 1 || report.Clean() {
		t.Errorf("report = %+v, want the good entry judged and the bad one an issue", report)
	}
}

func TestDiagnoseTestsSkipsFilesWithNothingToRun(t *testing.T) {
	f := newSandboxFixture(t)

	if _, ok := f.suite("", "version: 1\nallow:\n  - prefix: [echo]\n", layerProject); ok {
		t.Error("a file with no tests section built a suite")
	}

	if _, ok := f.suite("", "version: 1\ntests:\n  - command: [echo]\n    expect: allow\n", layerProject); !ok {
		t.Error("a file whose only entry is malformed built no suite, so lint could not report it")
	}

	f.write(".cg.yaml", "version: 1\nbad: [\ntests:\n  - command: [echo]\n    expect: run\n")

	_, p, err := Diagnose(f.options())
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := DiagnoseTests(p, MergedDiagnosis{}); ok {
		t.Error("a file that did not parse built a suite")
	}
}

// A lint run builds each layer's sandboxes for the merged pass and again for the layer's own tests.
// One profile must still be probed once, since a probe costs a sandbox-exec.
func TestDiagnoseProbesAProfileOnce(t *testing.T) {
	f := newSandboxFixture(t)

	if _, ok := f.suite("", suiteRules+"tests:\n  - command: [make, test]\n    expect: run\n    sandbox: build\n", layerProject); !ok {
		t.Fatal("no suite")
	}

	if len(f.Probes) != 1 {
		t.Errorf("probes = %d, want one for the one profile text", len(f.Probes))
	}
}

// A candidate's tests are judged without reading or probing a profile. A profile the restart load
// froze is used. One it did not freeze is reported as unchecked, not as undefined.
func TestProjectTestsUseWhatTheRestartLoadFroze(t *testing.T) {
	const tests = "tests:\n  - command: [make, test]\n    expect: run\n    sandbox: build\n  - command: [echo]\n    expect: run\n"

	t.Run("frozen", func(t *testing.T) {
		f := newSandboxFixture(t)
		f.write("p.sb", "(version 1)\n")
		store := f.mustLoad("", suiteRules)

		probes := len(f.Probes)
		fresh := LoadFresh(context.Background(), store.LoadOptions(), []byte(suiteRules+tests), true)

		if fresh.Rules == nil {
			t.Fatalf("issues = %+v", fresh.Issues)
		}

		afterLoad := len(f.Probes)
		if afterLoad == probes {
			t.Fatal("the fresh load probed nothing")
		}

		suite, ok := fresh.ProjectTests(TestLimits{})
		if !ok {
			t.Fatal("no suite")
		}

		report := suite.Run(evalJudge)
		if report.Passed != 2 || len(f.Probes) != afterLoad {
			t.Errorf("report = %+v, probes %d -> %d, want both pass and no probe beyond the load", report, afterLoad, len(f.Probes))
		}
	})

	t.Run("a load that failed", func(t *testing.T) {
		f := newSandboxFixture(t)
		store := f.mustLoad("", "version: 1\n")
		f.write(f.Global, "version: 1\nallow: nope\n")

		fresh := LoadFresh(context.Background(), store.LoadOptions(), []byte(suiteRules+tests), true)
		if fresh.Rules != nil {
			t.Fatal("the load succeeded, want it to fail on the global file")
		}

		suite, ok := fresh.ProjectTests(TestLimits{})
		if !ok {
			t.Fatal("no suite")
		}

		report := suite.Run(evalJudge)
		if len(report.Results) != 2 || report.Results[0].Status != TestSkipped || !strings.Contains(report.Results[0].Reason, "was not checked") || report.Results[1].Status != TestPass {
			t.Errorf("report = %+v, want the sandbox test skipped as unchecked and the plain test judged", report)
		}
	})

	t.Run("a sandbox only the global file defines", func(t *testing.T) {
		f := newSandboxFixture(t)
		f.write("g.sb", "(version 1)\n")
		f.write(f.Global, "version: 2\nsandboxes:\n  build:\n    seatbelt: {profile: "+filepath.Join(f.Root, "g.sb")+", already_sandboxed: refuse}\n")

		store := f.mustLoad("", "version: 1\n")
		rules := "version: 2\nallow:\n  - prefix: [make, test]\n    sandbox: build\n"

		fresh := LoadFresh(context.Background(), store.LoadOptions(), []byte(rules+tests), true)
		if fresh.Rules == nil {
			t.Fatalf("issues = %+v", fresh.Issues)
		}

		suite, _ := fresh.ProjectTests(TestLimits{})
		got := suite.Run(evalJudge).Results[0]

		if got.Status != TestSkipped || !strings.Contains(got.Reason, "defined only in the other rules file") {
			t.Errorf("result = %+v, want skipped, since the project file does not define the sandbox", got)
		}
	})
}

func TestProjectTestsJudgeNothingWhenAGuardTripped(t *testing.T) {
	fresh := FreshLoad{
		ProjectSource: []byte("version: 1\ntests:\n  - command: [echo]\n    expect: run\n  - command: [echo]\n    expect: allow\n"),
		NotEvaluated:  &NotEvaluatedError{Path: "/p/x.sb", Reason: "is over its bound"},
	}

	suite, ok := fresh.ProjectTests(TestLimits{})
	if !ok {
		t.Fatal("no suite, want the entries counted")
	}

	report := suite.Run(func(*Ruleset, string, TestCall) TestJudgement {
		t.Error("the judge ran after a guard tripped")

		return TestJudgement{}
	})

	if report.Evaluated || report.Count != 1 || len(report.Issues) != 1 || !strings.Contains(report.NotEvaluated, "/p/x.sb is over its bound") {
		t.Errorf("report = %+v, want the count and the malformed entry kept, and no verdict", report)
	}
}

func TestTestJudgeSeesNoLiveRules(t *testing.T) {
	f := newSandboxFixture(t)

	suite, _ := f.suite("", "version: 1\ntests:\n  - command: [echo]\n    expect: prompt\n", layerProject)

	var seen *Ruleset

	suite.Run(func(rs *Ruleset, path string, call TestCall) TestJudgement {
		seen = rs

		return evalJudge(rs, path, call)
	})

	if seen == nil || seen.Mode != ModeEnforce || len(seen.Allow) != 0 {
		t.Errorf("the judge got %+v, want the file's own rules and nothing else", seen)
	}
}

func TestLenientOwnRulesetNeverReadsAsAPassUnderAnUndefinedName(t *testing.T) {
	f := newSandboxFixture(t)

	suite, ok := f.suite("", "version: 2\nallow:\n  - prefix: [go, test]\n    sandbox: ci\ntests:\n  - command: [go, test]\n    expect: run\n    sandbox: ci\n", layerProject)
	if !ok {
		t.Fatal("no suite")
	}

	rs := suite.own
	if _, defined := rs.Sandbox("ci"); defined {
		t.Fatal("the own ruleset defines a sandbox no file defines")
	}

	if got := suite.Run(evalJudge).Results[0]; got.Status != TestSkipped {
		t.Errorf("result = %+v, want skipped and not a pass", got)
	}
}
