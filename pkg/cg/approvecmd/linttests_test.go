package approvecmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/ripta/rt/pkg/cg/approve"
)

const lintTestsRules = "version: 1\nallow:\n  - prefix: [echo]\ndeny:\n  - prefix: [git, push]\n"

func lintJSON(t *testing.T, home, root, project string) (lintResult, int) {
	t.Helper()

	out, err := runLintAt(t, home, root, project, "-o", "json")

	var res lintResult
	if jsonErr := json.Unmarshal([]byte(out), &res); jsonErr != nil {
		t.Fatalf("lint output %q is not JSON: %v", out, jsonErr)
	}

	return res, exitCode(t, err)
}

func writeGlobal(t *testing.T, home, content string) {
	t.Helper()

	writeFile(t, home, ".config/cg/approve.yaml", content)
}

func TestLintRunsTheTestsOfBothFilesOnTheirOwn(t *testing.T) {
	for _, version := range []string{"1", "2"} {
		t.Run("version "+version, func(t *testing.T) {
			home, root := t.TempDir(), t.TempDir()

			writeGlobal(t, home, "version: "+version+"\nallow:\n  - prefix: [date]\ntests:\n  - command: [date]\n    expect: run\n  - command: [echo]\n    expect: prompt\n")

			res, code := lintJSON(t, home, root, "version: "+version+"\nallow:\n  - prefix: [echo]\ntests:\n  - command: [echo, hi]\n    expect: run\n  - command: [date]\n    expect: prompt\n")

			if code != 0 {
				t.Errorf("exit = %d, want 0", code)
			}

			for name, layer := range map[string]lintLayerResult{"global": res.Global, "project": res.Project} {
				if layer.Tests == nil || !layer.Tests.Evaluated || layer.Tests.Count != 2 || layer.Tests.Passed != 2 {
					t.Errorf("%s tests = %+v, want both entries judged on the file's own rules and passing", name, layer.Tests)
				}
			}
		})
	}
}

func TestLintExitsOneOnATestMismatch(t *testing.T) {
	const project = lintTestsRules + "tests:\n  - command: [echo, hi]\n    expect: run\n  - command: [git, push]\n    expect: run\n"

	root := t.TempDir()

	out, err := runLint(t, root, project)
	if got := exitCode(t, err); got != 1 {
		t.Fatalf("exit = %d, want 1; out = %q", got, out)
	}

	for _, want := range []string{"tests: 1 passed, 1 failed, 0 skipped", "test failed: line 9: `git push`: expected run, got refuse"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q missing %q", out, want)
		}
	}

	res, code := lintJSON(t, t.TempDir(), root, "")
	if code != 1 || res.Project.Tests == nil || res.Project.Tests.Failed != 1 {
		t.Fatalf("json tests = %+v, exit %d", res.Project.Tests, code)
	}

	failed := res.Project.Tests.Results[1]
	if failed.Status != approve.TestFail || failed.Expect != "run" || failed.Actual != "refuse" || failed.Line != 9 {
		t.Errorf("failed result = %+v, want the test, the expected verdict, and the actual one", failed)
	}
}

func TestLintCleanTestsReadAsOk(t *testing.T) {
	out, err := runLint(t, t.TempDir(), lintTestsRules+"tests:\n  - command: [echo, hi]\n    expect: run\n")

	if exitCode(t, err) != 0 || !strings.Contains(out, "(ok, 1 tests passed)") {
		t.Errorf("exit = %d, out = %q, want a clean file that says its tests passed", exitCode(t, err), out)
	}
}

func TestLintReportsAMalformedTestEntry(t *testing.T) {
	out, err := runLint(t, t.TempDir(), lintTestsRules+"tests:\n  - command: [echo]\n    expect: allow\n")

	if exitCode(t, err) != 1 || !strings.Contains(out, `expect "allow" is not one of run, refuse, or prompt`) {
		t.Errorf("exit = %d, out = %q, want the malformed entry reported with its line", exitCode(t, err), out)
	}
}

func TestLintPassesATestWithANoteWhenTheMergedRulesDiffer(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()

	writeGlobal(t, home, "version: 1\ndeny:\n  - prefix: [echo]\n    message: no\n")

	out, err := runLintAt(t, home, root, lintTestsRules+"tests:\n  - command: [echo, hi]\n    expect: run\n")
	if exitCode(t, err) != 0 {
		t.Fatalf("exit = %d, want a pass, since the note never fails a test; out = %q", exitCode(t, err), out)
	}

	for _, want := range []string{"test note: line 7: `echo hi`: the merged rules on this machine give refuse, not run with no sandbox: a rule in the global file decides"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q missing %q", out, want)
		}
	}
}

const lintSandboxRules = "version: 2\nsandboxes:\n  go:\n    seatbelt: {profile: go.sb, already_sandboxed: run}\nallow:\n  - prefix: [echo]\n    sandbox: go\n  - prefix: [date]\n    sandbox: ci\n"

func TestLintSandboxTests(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skipf("profiles are read and compiled on darwin only, not %s", runtime.GOOS)
	}

	root := t.TempDir()
	writeProfile(t, root, "(version 1)\n(allow default)\n")

	t.Run("a test that names no sandbox fails when the rule sandboxes the run", func(t *testing.T) {
		res, code := lintJSON(t, t.TempDir(), root, strings.Replace(lintSandboxRules, "  - prefix: [date]\n    sandbox: ci\n", "", 1)+"tests:\n  - command: [echo, hi]\n    expect: run\n")

		got := res.Project.Tests.Results[0]
		if code != 1 || got.Status != approve.TestFail || !strings.Contains(got.Reason, `expected run with no sandbox, got run under sandbox "go"`) {
			t.Errorf("exit %d, result = %+v, want the sandbox to fail the test on any host", code, got)
		}
	})

	t.Run("a sandbox defined only in the other file is skipped", func(t *testing.T) {
		home := t.TempDir()
		writeGlobal(t, home, "version: 2\nsandboxes:\n  ci:\n    seatbelt: {profile: "+filepath.Join(root, "go.sb")+", already_sandboxed: run}\n")

		res, code := lintJSON(t, home, root, lintSandboxRules+"tests:\n  - command: [date]\n    expect: run\n    sandbox: ci\n")

		got := res.Project.Tests.Results[0]
		if code != 0 || got.Status != approve.TestSkipped || !strings.Contains(got.Reason, `sandbox "ci" is defined only in the other rules file`) {
			t.Errorf("exit %d, result = %+v, want skipped with that reason and no failure", code, got)
		}
	})
}

func TestLintResolvesATestsRelativeCwdAgainstTheProjectRoot(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}

	writeFile(t, root, "bin/tool", "#!/bin/sh\n")
	if err := os.Chmod(filepath.Join(root, "bin/tool"), 0o755); err != nil {
		t.Fatal(err)
	}

	sub := filepath.Join(root, "elsewhere")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	t.Chdir(sub)

	project := "version: 1\nallow:\n  - exact: [" + filepath.Join(root, "bin/tool") + "]\ntests:\n  - command: [./tool]\n    cwd: bin\n    expect: run\n  - command: [./tool]\n    expect: prompt\n"

	res, code := lintJSON(t, t.TempDir(), root, project)
	if code != 0 || res.Project.Tests == nil || res.Project.Tests.Passed != 2 {
		t.Errorf("exit %d, tests = %+v, want the relative cwd to join the project root and an omitted cwd to be the root, from any directory", code, res.Project.Tests)
	}
}

func TestLintRunsTheReadableLayersTestsWhenTheGlobalFileIsUnreadable(t *testing.T) {
	home := unreadableGlobalHome(t)
	root := t.TempDir()

	const project = lintTestsRules + "tests:\n  - command: [echo, hi]\n    expect: run\n  - command: [git, push]\n    expect: run\n"

	res, code := lintJSON(t, home, root, project)

	if code != 1 || res.Global.ReadError == "" || res.Global.Tests != nil {
		t.Fatalf("exit %d, global = %+v, want the unreadable layer in its own field and no tests from it", code, res.Global)
	}

	if res.Project.Tests == nil || res.Project.Tests.Passed != 1 || res.Project.Tests.Failed != 1 || res.Project.ReadError != "" {
		t.Errorf("project = %+v, want its tests judged on their own, apart from the global read error", res.Project)
	}

	out, _ := runLintAt(t, home, root, "", "-o", "text")
	for _, want := range []string{"unreadable:", "test failed: line 9: `git push`"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q missing %q", out, want)
		}
	}
}

func TestLintTestsNeverGateWhatTheyDescribe(t *testing.T) {
	root := t.TempDir()

	const project = lintTestsRules + "tests:\n  - command: [echo]\n    expect: refuse\n"

	if _, err := runLint(t, root, project); exitCode(t, err) != 1 {
		t.Fatalf("exit = %d, want the failing test reported", exitCode(t, err))
	}

	out, err := runCheck(t, root, "", "echo", "hi")
	if exitCode(t, err) != 0 || !strings.Contains(out, "run") {
		t.Errorf("cg check after a failing test: exit %d, out %q, want the rules to apply as written", exitCode(t, err), out)
	}
}

func TestLintRunsAFilesTestsWhenTheOtherFileDoesNotParse(t *testing.T) {
	home, root := t.TempDir(), t.TempDir()

	writeGlobal(t, home, "version: 1\nallow: nope\n")

	res, code := lintJSON(t, home, root, lintTestsRules+"tests:\n  - command: [echo, hi]\n    expect: run\n")

	if code != 1 || len(res.Global.Issues) == 0 || res.Global.Tests != nil {
		t.Fatalf("exit %d, global = %+v, want the parse error and no tests from that file", code, res.Global)
	}

	if res.Project.Tests == nil || res.Project.Tests.Passed != 1 || !res.Merged.Skipped {
		t.Errorf("project tests = %+v, merged skipped = %v, want the project's test judged although the merged pass was skipped", res.Project.Tests, res.Merged.Skipped)
	}
}
