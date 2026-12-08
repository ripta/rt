package approvecmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/model"
)

// runCheck executes `cg check` with args, isolated from the real user config:
// HOME points at an empty temp dir so DefaultGlobalPath finds nothing, and
// CLAUDE_PROJECT_DIR points at root so DefaultProjectRoot doesn't fall back to
// the test binary's working directory. projectYAML, when non-empty, is written
// to root/.cg.yaml before the command runs.
func runCheck(t *testing.T, root, projectYAML string, args ...string) (stdout string, err error) {
	t.Helper()

	t.Setenv("HOME", t.TempDir())
	if projectYAML != "" {
		if writeErr := os.WriteFile(filepath.Join(root, ".cg.yaml"), []byte(projectYAML), 0o644); writeErr != nil {
			t.Fatalf("write .cg.yaml: %v", writeErr)
		}
	}
	t.Setenv("CLAUDE_PROJECT_DIR", root)

	var buf bytes.Buffer
	c := NewCheckCommand()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs(args)

	err = c.Execute()
	return buf.String(), err
}

// exitCode extracts the code cmd/cg/main.go would exit with for err.
func exitCode(t *testing.T, err error) int {
	t.Helper()
	if err == nil {
		return 0
	}
	var exitErr *model.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected *model.ExitError, got %T: %v", err, err)
	}
	return exitErr.Code
}

func TestCheckAllowRuns(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nallow:\n  - prefix: [git, status]\n", "--", "git", "status")
	if exitCode(t, err) != 0 {
		t.Fatalf("exit code = %d, want 0; err = %v", exitCode(t, err), err)
	}
	if !strings.HasPrefix(out, "run: git status") {
		t.Errorf("stdout = %q, want it to start with %q", out, "run: git status")
	}
}

func TestCheckDenyRefuses(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\ndeny:\n  - prefix: [rm, -rf]\n    message: delete specific paths instead\n", "--", "rm", "-rf", "x")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; err = %v", exitCode(t, err), err)
	}
	if !strings.Contains(out, "rule: deny") {
		t.Errorf("stdout = %q, want it to name the deny rule", out)
	}
	if !strings.Contains(out, "delete specific paths instead") {
		t.Errorf("stdout = %q, want the rule message", out)
	}
}

func TestCheckBuiltinDenyRefuses(t *testing.T) {
	root := t.TempDir()
	_, err := runCheck(t, root, "version: 1\n", "--", "sh", "-c", "echo hi")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; err = %v", exitCode(t, err), err)
	}
}

func TestCheckRestrictRefuses(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nrestrict:\n  - prefix: [echo]\n    message: only echo hi is permitted here\n", "--", "echo", "bye")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; err = %v", exitCode(t, err), err)
	}
	if !strings.Contains(out, "rule: restrict") {
		t.Errorf("stdout = %q, want it to name the restrict rule", out)
	}
}

func TestCheckUnmatchedPrompts(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\n", "--", "git", "status")
	if exitCode(t, err) != 3 {
		t.Fatalf("exit code = %d, want 3; err = %v", exitCode(t, err), err)
	}
	if !strings.HasPrefix(out, "prompt: git status") {
		t.Errorf("stdout = %q, want it to start with %q", out, "prompt: git status")
	}
}

func TestCheckEnvOverrideDowngradesAllow(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nallow:\n  - prefix: [make]\n", "--env", "LD_PRELOAD=evil.so", "--", "make")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; err = %v", exitCode(t, err), err)
	}
	if !strings.Contains(out, "LD_PRELOAD") {
		t.Errorf("stdout = %q, want the offending var named", out)
	}
	if !strings.Contains(out, "permit_unsafe_envs") {
		t.Errorf("stdout = %q, want a hint about permit_unsafe_envs", out)
	}
}

func TestCheckEnvOverrideRefusesUnmatched(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\n", "--env", "LD_PRELOAD=evil.so", "--", "mystery-tool")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; err = %v", exitCode(t, err), err)
	}
	if !strings.Contains(out, "LD_PRELOAD") {
		t.Errorf("stdout = %q, want the offending var named", out)
	}
}

func TestCheckMissingCommandIsUsageError(t *testing.T) {
	root := t.TempDir()
	_, err := runCheck(t, root, "version: 1\n")
	if exitCode(t, err) != 2 {
		t.Fatalf("exit code = %d, want 2; err = %v", exitCode(t, err), err)
	}
}

func TestCheckMalformedConfigIsUsageError(t *testing.T) {
	root := t.TempDir()
	_, err := runCheck(t, root, "version: 1\ndeny:\n  - message: nothing to match\n", "--", "git", "status")
	if exitCode(t, err) != 2 {
		t.Fatalf("exit code = %d, want 2; err = %v", exitCode(t, err), err)
	}
}

func TestCheckOutputJSON(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nallow:\n  - prefix: [git, status]\n", "--output", "json", "--", "git", "status")
	if exitCode(t, err) != 0 {
		t.Fatalf("exit code = %d, want 0; err = %v", exitCode(t, err), err)
	}

	var res checkResult
	if jsonErr := json.Unmarshal([]byte(out), &res); jsonErr != nil {
		t.Fatalf("unmarshalling %q: %v", out, jsonErr)
	}
	if res.Decision != "run" {
		t.Errorf("decision = %q, want %q", res.Decision, "run")
	}
	if res.Section != "allow" {
		t.Errorf("section = %q, want %q", res.Section, "allow")
	}
	if res.Rule == nil || res.Rule.Kind != "prefix" {
		t.Errorf("rule = %+v, want a prefix rule", res.Rule)
	}
}

func TestCheckProjectConfigFlag(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "alt.yaml"), []byte("version: 1\nallow:\n  - prefix: [git, status]\n"), 0o644); err != nil {
		t.Fatalf("write alt.yaml: %v", err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("CLAUDE_PROJECT_DIR", root)

	var buf bytes.Buffer
	c := NewCheckCommand()
	c.SetOut(&buf)
	c.SetErr(&buf)
	c.SetArgs([]string{"--project-config", "alt.yaml", "--", "git", "status"})

	err := c.Execute()
	if exitCode(t, err) != 0 {
		t.Fatalf("exit code = %d, want 0; err = %v", exitCode(t, err), err)
	}
}

func TestCheckShellAllowRuns(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nallow:\n  - prefix: [git]\n", "--shell", "--", "git status && git branch")
	if exitCode(t, err) != 0 {
		t.Fatalf("exit code = %d, want 0; err = %v", exitCode(t, err), err)
	}
	if !strings.HasPrefix(out, "run: git status && git branch") {
		t.Errorf("stdout = %q, want it to start with the aggregate run line", out)
	}
	if strings.Count(out, "\n[") != 2 {
		t.Errorf("stdout = %q, want two per-command entries", out)
	}
}

func TestCheckShellDetectsChainedDeny(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nallow:\n  - prefix: [git, status]\ndeny:\n  - prefix: [git, branch]\n    message: no branch changes\n",
		"--shell", "--", "git status && git branch")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; err = %v", exitCode(t, err), err)
	}
	if !strings.HasPrefix(out, "refuse: git status && git branch") {
		t.Errorf("stdout = %q, want the aggregate to refuse", out)
	}
	if !strings.Contains(out, "[1] run: git status") {
		t.Errorf("stdout = %q, want the first command to run", out)
	}
	if !strings.Contains(out, "[2] refuse: git branch") || !strings.Contains(out, "no branch changes") {
		t.Errorf("stdout = %q, want the second command refused with its message", out)
	}
}

func TestCheckShellRecursesCommandSubstitution(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nallow:\n  - prefix: [echo]\ndeny:\n  - prefix: [git, branch]\n    message: no branch changes\n",
		"--shell", "--", "echo $(git branch)")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; err = %v", exitCode(t, err), err)
	}
	if !strings.Contains(out, "[1] run: echo") {
		t.Errorf("stdout = %q, want the outer echo to run", out)
	}
	if !strings.Contains(out, "[2] refuse: git branch") {
		t.Errorf("stdout = %q, want the command substitution's git branch caught and refused", out)
	}
}

func TestCheckShellPreservesQuotedLiteral(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nallow:\n  - prefix: [git, commit]\n",
		"--shell", "--", `git commit -m "fix && feature"`)
	if exitCode(t, err) != 0 {
		t.Fatalf("exit code = %d, want 0; err = %v", exitCode(t, err), err)
	}
	if strings.Count(out, "\n[") != 1 {
		t.Errorf("stdout = %q, want a quoted && to stay inside one command, not split it into two", out)
	}
	if !strings.Contains(out, "fix && feature") {
		t.Errorf("stdout = %q, want the quoted literal text preserved", out)
	}
}

func TestCheckShellWrongArgCountIsUsageError(t *testing.T) {
	root := t.TempDir()
	if _, err := runCheck(t, root, "version: 1\n", "--shell", "--", "git status", "git branch"); exitCode(t, err) != 2 {
		t.Fatalf("two positionals: exit code = %d, want 2; err = %v", exitCode(t, err), err)
	}
	if _, err := runCheck(t, root, "version: 1\n", "--shell"); exitCode(t, err) != 2 {
		t.Fatalf("no positionals: exit code = %d, want 2; err = %v", exitCode(t, err), err)
	}
}

func TestCheckShellParseErrorIsUsageError(t *testing.T) {
	root := t.TempDir()
	_, err := runCheck(t, root, "version: 1\n", "--shell", "--", "git status &&")
	if exitCode(t, err) != 2 {
		t.Fatalf("exit code = %d, want 2; err = %v", exitCode(t, err), err)
	}
}

func TestCheckShellEmptyStringIsUsageError(t *testing.T) {
	root := t.TempDir()
	_, err := runCheck(t, root, "version: 1\n", "--shell", "--", "")
	if exitCode(t, err) != 2 {
		t.Fatalf("exit code = %d, want 2; err = %v", exitCode(t, err), err)
	}
}

func TestCheckShellOutputJSON(t *testing.T) {
	root := t.TempDir()
	out, err := runCheck(t, root, "version: 1\nallow:\n  - prefix: [git, status]\ndeny:\n  - prefix: [git, branch]\n    message: no branch changes\n",
		"--shell", "--output", "json", "--", "git status && git branch")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; err = %v", exitCode(t, err), err)
	}

	var res checkShellResult
	if jsonErr := json.Unmarshal([]byte(out), &res); jsonErr != nil {
		t.Fatalf("unmarshalling %q: %v", out, jsonErr)
	}
	if res.Shell != "git status && git branch" {
		t.Errorf("shell = %q, want the original string", res.Shell)
	}
	if res.Decision != "refuse" {
		t.Errorf("decision = %q, want %q", res.Decision, "refuse")
	}
	if len(res.Commands) != 2 {
		t.Fatalf("commands = %+v, want 2 entries", res.Commands)
	}
	if res.Commands[0].Decision != "run" || res.Commands[1].Decision != "refuse" {
		t.Errorf("commands = %+v, want [run, refuse]", res.Commands)
	}
}

const undercountRules = "version: 1\nallow:\n  - prefix: [git, push]\n  - regex: '^git (push|pull) --force( |$)'\n    as_basename: true\n"

// TestCheckListsAPatternRankedBelowAPrefix pins the undercount risk: a pattern the ranking counts at
// 1 matched, and the broader-looking prefix at 2 decides. Without the listing, the user cannot tell
// that rule from one that did not match.
func TestCheckListsAPatternRankedBelowAPrefix(t *testing.T) {
	out, err := runCheck(t, t.TempDir(), undercountRules, "--", "git", "push", "--force")
	if exitCode(t, err) != 0 {
		t.Fatalf("exit code = %d, want 0; out = %s", exitCode(t, err), out)
	}

	for _, want := range []string{
		"matching allows, most specific first:",
		"deciding  prefix [git, push] (count 2, prefix, bare, project)",
		`outranked regex "^git (push|pull) --force( |$)" (count 1, pattern, bare, project)`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	if strings.Index(out, "deciding  prefix") > strings.Index(out, "outranked regex") {
		t.Errorf("the deciding rule should list first:\n%s", out)
	}

	jsonOut, _ := runCheck(t, t.TempDir(), undercountRules, "--output", "json", "--", "git", "push", "--force")

	var res checkResult
	if jsonErr := json.Unmarshal([]byte(jsonOut), &res); jsonErr != nil {
		t.Fatalf("unmarshalling %q: %v", jsonOut, jsonErr)
	}

	if len(res.Matches) != 2 {
		t.Fatalf("matches = %+v, want 2", res.Matches)
	}

	first, second := res.Matches[0], res.Matches[1]
	if first.Rule == nil || first.Rule.Kind != "prefix" || first.Count != 2 || first.Kind != "prefix" || first.Form != "bare" || first.Layer != "project" || !first.Deciding {
		t.Errorf("first match = %+v, want the deciding prefix at count 2", first)
	}
	if second.Rule == nil || second.Rule.Kind != "regex" || second.Count != 1 || second.Kind != "pattern" || second.Deciding {
		t.Errorf("second match = %+v, want the outranked regex at count 1", second)
	}
}

func TestCheckListsNothingWhenNoAllowMatched(t *testing.T) {
	out, _ := runCheck(t, t.TempDir(), undercountRules, "--output", "json", "--", "make", "test")

	var res checkResult
	if jsonErr := json.Unmarshal([]byte(out), &res); jsonErr != nil {
		t.Fatalf("unmarshalling %q: %v", out, jsonErr)
	}
	if len(res.Matches) != 0 || strings.Contains(out, `"matches"`) {
		t.Errorf("matches = %+v, want none: %s", res.Matches, out)
	}

	text, _ := runCheck(t, t.TempDir(), undercountRules, "--", "make", "test")
	if strings.Contains(text, "matching allows") {
		t.Errorf("text should not list matches:\n%s", text)
	}
}

func TestCheckHintsPointAtRulesHelp(t *testing.T) {
	root := t.TempDir()

	out, _ := runCheck(t, root, "version: 1\n", "--", "git", "status")
	if !strings.Contains(out, "`cg help rules`") {
		t.Errorf("no-rule hint lacks the pointer: %q", out)
	}

	out, _ = runCheck(t, root, "version: 1\nallow:\n  - prefix: [echo]\n", "--env", "LD_PRELOAD=x", "--", "echo", "hi")
	if !strings.Contains(out, "`cg help rules`") {
		t.Errorf("env hint lacks the pointer: %q", out)
	}

	out, _ = runCheck(t, root, "version: 1\ndeny:\n  - prefix: [rm]\n", "--", "rm", "x")
	if strings.Contains(out, "help rules") {
		t.Errorf("deny verdict carries a pointer: %q", out)
	}
}

func TestRulesHelpCommandUnderMulticall(t *testing.T) {
	rt := &cobra.Command{Use: "rt"}
	cg := &cobra.Command{Use: "cg"}
	check := NewCheckCommand()
	rt.AddCommand(cg)
	cg.AddCommand(check)

	if got := rulesHelpCommand(check); got != "rt cg help rules" {
		t.Errorf("rulesHelpCommand = %q, want rt cg help rules", got)
	}
	if got := rulesHelpCommand(NewLintCommand()); got != "cg help rules" {
		t.Errorf("parentless rulesHelpCommand = %q, want cg help rules", got)
	}
}

func TestCheckAndLintHelpDocumentStdinCandidate(t *testing.T) {
	for _, c := range []*cobra.Command{NewCheckCommand(), NewLintCommand()} {
		if !strings.Contains(c.Long, "--project-config /dev/stdin") {
			t.Errorf("%s help does not document --project-config /dev/stdin", c.Name())
		}
	}
}

// An unmatched command with a blocked env passes both the env hint and the prompt hint. The
// pointer must still print once per output, shell mode included.
func TestCheckRulesPointerPrintsOnce(t *testing.T) {
	root := t.TempDir()

	out, _ := runCheck(t, root, "version: 1\n", "--env", "LD_PRELOAD=x", "--", "git", "status")
	if n := strings.Count(out, "help rules"); n != 1 {
		t.Errorf("pointer appears %d times, want 1: %q", n, out)
	}

	out, _ = runCheck(t, root, "version: 1\n", "--shell", "--", "git status && git log")
	if n := strings.Count(out, "help rules"); n != 1 {
		t.Errorf("shell mode pointer appears %d times, want 1: %q", n, out)
	}
}
