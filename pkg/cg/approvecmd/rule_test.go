package approvecmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// ruleEnv is an isolated home and project for a `cg rule` run. HOME is always a temp dir, so a
// --global test never touches the real ~/.config/cg/approve.yaml.
type ruleEnv struct {
	Home string
	Root string
}

func newRuleEnv(t *testing.T) ruleEnv {
	t.Helper()

	env := ruleEnv{Home: t.TempDir(), Root: t.TempDir()}
	t.Setenv("HOME", env.Home)
	t.Setenv("CLAUDE_PROJECT_DIR", env.Root)

	return env
}

func (e ruleEnv) project() string { return filepath.Join(e.Root, ".cg.yaml") }
func (e ruleEnv) global() string  { return filepath.Join(e.Home, ".config", "cg", "approve.yaml") }

func (e ruleEnv) write(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readRuleFile(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

type ruleRun struct {
	Stdout string
	Stderr string
	Code   int
}

func execRule(t *testing.T, root *cobra.Command, args []string) ruleRun {
	t.Helper()

	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(args)

	err := root.Execute()

	code := 0
	if err != nil {
		var exitErr *model.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("expected *model.ExitError, got %T: %v", err, err)
		}
		code = exitErr.Code
	}

	return ruleRun{Stdout: stdout.String(), Stderr: stderr.String(), Code: code}
}

// runRule executes `cg rule` as the root command, so the invocation name falls back to cg.
func runRule(t *testing.T, args ...string) ruleRun {
	t.Helper()

	return execRule(t, NewRuleCommand(), args)
}

// runRuleUnder mounts the group at `<top> cg rule`, as a multicall binary does.
func runRuleUnder(t *testing.T, top string, args ...string) ruleRun {
	t.Helper()

	root := &cobra.Command{Use: top, SilenceErrors: true, SilenceUsage: true}
	cg := &cobra.Command{Use: "cg", SilenceErrors: true, SilenceUsage: true}
	cg.AddCommand(NewRuleCommand())
	root.AddCommand(cg)

	return execRule(t, root, append([]string{"cg", "rule"}, args...))
}

func decodeJSON(t *testing.T, raw string, into any) {
	t.Helper()

	if err := json.Unmarshal([]byte(raw), into); err != nil {
		t.Fatalf("decoding %q: %v", raw, err)
	}
}

type ruleArgvErrorTest struct {
	Name   string
	Args   []string
	Stderr string
}

var ruleArgvErrorTests = []ruleArgvErrorTest{
	{Name: "missing dash", Args: []string{"add", "allow", "--kind", "prefix", "git"},
		Stderr: "the rule's tokens must follow --, such as: rule add allow --kind prefix -- git status\n"},
	{Name: "no section", Args: []string{"add", "--kind", "prefix", "--", "git"},
		Stderr: "expected exactly one section (deny, allow, or restrict) before --, got 0 arguments\n"},
	{Name: "two sections", Args: []string{"add", "allow", "deny", "--kind", "prefix", "--", "git"},
		Stderr: "expected exactly one section (deny, allow, or restrict) before --, got 2 arguments\n"},
	{Name: "bad section", Args: []string{"add", "permit", "--kind", "prefix", "--", "git"},
		Stderr: "unknown section \"permit\" (expected deny, allow, or restrict)\n"},
	{Name: "missing kind", Args: []string{"add", "allow", "--", "git"},
		Stderr: "--kind is required (exact, prefix, wrapper, glob, or regex)\n"},
	{Name: "bad kind", Args: []string{"add", "allow", "--kind", "fuzzy", "--", "git"},
		Stderr: "unknown --kind \"fuzzy\" (expected exact, prefix, wrapper, glob, or regex)\n"},
	{Name: "no tokens", Args: []string{"add", "allow", "--kind", "prefix", "--"},
		Stderr: "no rule tokens after --\n"},
	{Name: "glob with two patterns", Args: []string{"add", "allow", "--kind", "glob", "--", "a*", "b*"},
		Stderr: "a glob rule takes exactly one pattern after --, got 2 arguments\n"},
	{Name: "regex with two patterns", Args: []string{"rm", "deny", "--kind", "regex", "--", "a", "b"},
		Stderr: "a regex rule takes exactly one pattern after --, got 2 arguments\n"},
	{Name: "rm shares the shape checks", Args: []string{"rm", "deny", "--kind", "prefix"},
		Stderr: "the rule's tokens must follow --, such as: rule rm allow --kind prefix -- git status\n"},
	{Name: "unknown flag", Args: []string{"add", "--bogus"},
		Stderr: "unknown flag: --bogus\n"},
	{Name: "bad output", Args: []string{"ls", "-o", "yaml"},
		Stderr: "unsupported --output value: \"yaml\" (supported: text, json)\n"},
	{Name: "ls takes no arguments", Args: []string{"ls", "extra"},
		Stderr: "unexpected argument \"extra\": rule ls takes none\n"},
	{Name: "unknown subcommand", Args: []string{"list"},
		Stderr: "unknown command \"list\" for \"rule\"\n"},
}

func TestRuleArgvErrorsExitTwo(t *testing.T) {
	for _, test := range ruleArgvErrorTests {
		t.Run(test.Name, func(t *testing.T) {
			env := newRuleEnv(t)

			got := runRule(t, test.Args...)
			if got.Code != 2 || got.Stderr != test.Stderr || got.Stdout != "" {
				t.Errorf("exit %d, stderr %q, stdout %q; want exit 2, stderr %q, empty stdout", got.Code, got.Stderr, got.Stdout, test.Stderr)
			}

			if _, err := os.Stat(env.project()); err == nil {
				t.Error("a rejected invocation created the project file")
			}
		})
	}
}

func TestRuleGroupWithNoArgsPrintsHelp(t *testing.T) {
	newRuleEnv(t)

	got := runRule(t)
	if got.Code != 0 || !strings.Contains(got.Stdout, "Available Commands:") {
		t.Errorf("exit %d, stdout %q; want exit 0 with the command list", got.Code, got.Stdout)
	}
}

func TestRuleMissingProjectRootExitsTwo(t *testing.T) {
	newRuleEnv(t)
	missing := filepath.Join(t.TempDir(), "nope")

	got := runRule(t, "ls", "--project-root", missing)
	if got.Code != 2 || !strings.Contains(got.Stderr, "set --project-root") {
		t.Errorf("exit %d, stderr %q; want exit 2 naming --project-root", got.Code, got.Stderr)
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	got = runRule(t, "ls", "--project-root", file)
	if got.Code != 2 || !strings.Contains(got.Stderr, "is not a directory") {
		t.Errorf("exit %d, stderr %q; want exit 2 for a file root", got.Code, got.Stderr)
	}
}

func TestRuleBrokenProjectFileExitsTwo(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\nallow:\n  - prefix: [git\n")

	for _, args := range [][]string{
		{"ls"},
		{"add", "allow", "--kind", "prefix", "--", "git"},
		{"rm", "allow", "--kind", "prefix", "--", "git"},
	} {
		got := runRule(t, args...)
		if got.Code != 2 || !strings.Contains(got.Stderr, "loading approval rules:") || !strings.Contains(got.Stderr, "run `cg lint`") {
			t.Errorf("%v: exit %d, stderr %q; want exit 2 pointing at cg lint", args, got.Code, got.Stderr)
		}
	}
}

type ruleErrorMapTest struct {
	Name string
	Err  error
	Code string
	Exit int
}

var ruleErrorMapTests = []ruleErrorMapTest{
	{Name: "conflict", Code: ruleCodeConflict, Exit: 1,
		Err: &approve.RuleConflictError{Layer: "project", Section: approve.SectionDeny, Path: "/p/.cg.yaml", Existing: approve.NewRule(approve.KindPrefix, []string{"rm"}, "")}},
	{Name: "not found", Code: ruleCodeNotFound, Exit: 1,
		Err: &approve.RuleNotFoundError{Layer: "project", Section: approve.SectionDeny, Path: "/p/.cg.yaml", Rule: "prefix [rm]"}},
	{Name: "lock timeout", Code: ruleCodeLockTimeout, Exit: 1,
		Err: fmt.Errorf("%w: /p", approve.ErrLockTimeout)},
	{Name: "loader rejection", Code: ruleCodeInvalid, Exit: 1,
		Err: fmt.Errorf("rejecting prefix [git]: %w", errors.Join(approve.ErrInvalidRule, approve.ErrMessageOnAllow))},
	{Name: "rejection is matched by identity, not text", Code: ruleCodeFailed, Exit: 1,
		Err: errors.New("rejecting prefix [git]: message is not valid on an allow rule")},
	{Name: "I/O failure", Code: ruleCodeFailed, Exit: 1,
		Err: fmt.Errorf("writing project rules: %w", os.ErrPermission)},
	{Name: "built-in layer", Code: ruleCodeFailed, Exit: 1,
		Err: approve.ErrBuiltinRule},
}

func TestRuleErrorMapping(t *testing.T) {
	for _, test := range ruleErrorMapTests {
		t.Run(test.Name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			c := &cobra.Command{Use: "x"}
			c.SetOut(&stdout)
			c.SetErr(&stderr)

			rule := approve.NewRule(approve.KindPrefix, []string{"rm"}, "")
			err := reportRuleRefusal(c, "json", "project", "/p/.cg.yaml", approve.SectionDeny, rule, test.Err, "add")

			var exitErr *model.ExitError
			if !errors.As(err, &exitErr) || exitErr.Code != test.Exit {
				t.Fatalf("err = %v, want exit %d", err, test.Exit)
			}
			if stderr.Len() != 0 {
				t.Errorf("stderr = %q, want empty under -o json", stderr.String())
			}

			var got ruleRefusal
			decodeJSON(t, stdout.String(), &got)
			if got.Error.Code != test.Code {
				t.Errorf("code = %q, want %q", got.Error.Code, test.Code)
			}
			if got.Path != "/p/.cg.yaml" {
				t.Errorf("path = %q, want the target file", got.Path)
			}
			if got.Version != ruleJSONVersion || ruleJSONVersion != 1 {
				t.Errorf("version = %d, want %d, the version the contract documents", got.Version, ruleJSONVersion)
			}
		})
	}
}

type ruleAddTest struct {
	Name    string
	Args    []string
	Section string
	Want    string
}

var ruleAddTests = []ruleAddTest{
	{Name: "exact allow", Args: []string{"allow", "--kind", "exact", "--", "make", "test"}, Section: "allow", Want: "exact: [make, test]"},
	{Name: "prefix allow", Args: []string{"allow", "--kind", "prefix", "--", "git", "status"}, Section: "allow", Want: "prefix: [git, status]"},
	{Name: "wrapper allow", Args: []string{"allow", "--kind", "wrapper", "--", "nice", "-n", "19"}, Section: "allow", Want: "wrapper: [nice, -n, \"19\"]"},
	{Name: "glob deny", Args: []string{"deny", "--kind", "glob", "--", "rm -rf *"}, Section: "deny", Want: "glob: rm -rf *"},
	{Name: "regex restrict", Args: []string{"restrict", "--kind", "regex", "--", "^kubectl "}, Section: "restrict", Want: "regex:"},
	{Name: "deny message", Args: []string{"deny", "--kind", "prefix", "--message", "use make", "--", "go", "build"}, Section: "deny", Want: "message: use make"},
	{Name: "restrict message", Args: []string{"restrict", "--kind", "prefix", "--message", "stay in scope", "--", "kubectl"}, Section: "restrict", Want: "message: stay in scope"},
	{Name: "as basename on a glob", Args: []string{"allow", "--kind", "glob", "--as-basename", "--", "git *"}, Section: "allow", Want: "as_basename: true"},
	{Name: "permit unsafe envs", Args: []string{"allow", "--kind", "prefix", "--permit-unsafe-env", "PAGER", "--permit-unsafe-env", "EDITOR", "--", "git"}, Section: "allow", Want: "permit_unsafe_envs: [PAGER, EDITOR]"},
}

func TestRuleAddAcrossKindsSectionsAndFields(t *testing.T) {
	for _, test := range ruleAddTests {
		t.Run(test.Name, func(t *testing.T) {
			env := newRuleEnv(t)

			got := runRule(t, append([]string{"add"}, test.Args...)...)
			if got.Code != 0 {
				t.Fatalf("exit %d, stderr %q", got.Code, got.Stderr)
			}
			if !strings.HasPrefix(got.Stdout, "added: "+test.Section+" ") {
				t.Errorf("stdout = %q, want it to open with the outcome and section", got.Stdout)
			}
			if !strings.Contains(got.Stdout, "project: "+env.project()+"\n") {
				t.Errorf("stdout = %q, want the absolute project path", got.Stdout)
			}

			file := readRuleFile(t, env.project())
			if !strings.Contains(file, test.Section+":") || !strings.Contains(file, test.Want) {
				t.Errorf("file = %q, want section %s and %q", file, test.Section, test.Want)
			}
		})
	}
}

func TestRuleAddSandboxedAllow(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, filepath.Join(env.Root, "go.sb"), "(version 1)\n(allow default)\n")
	env.write(t, env.project(), "version: 2\nsandboxes:\n  go:\n    seatbelt: {profile: go.sb, already_sandboxed: run}\n")

	got := runRule(t, "add", "allow", "--kind", "prefix", "--sandbox", "go", "--", "go", "test")
	if got.Code != 0 {
		t.Fatalf("exit %d, stderr %q", got.Code, got.Stderr)
	}
	if !strings.Contains(readRuleFile(t, env.project()), "sandbox: go") {
		t.Errorf("file = %q, want the sandbox field", readRuleFile(t, env.project()))
	}
	if !strings.Contains(got.Stdout, "sandbox=go") {
		t.Errorf("stdout = %q, want the sandbox shown", got.Stdout)
	}
}

func TestRuleAddFieldTheSectionDropsExitsOne(t *testing.T) {
	env := newRuleEnv(t)

	got := runRule(t, "add", "allow", "--kind", "prefix", "--message", "no", "--", "git")
	if got.Code != 1 || !strings.Contains(got.Stderr, "cannot add rule:") {
		t.Errorf("exit %d, stderr %q; want exit 1 from the loader's own check", got.Code, got.Stderr)
	}
	if _, err := os.Stat(env.project()); err == nil {
		t.Error("a refused add created the project file")
	}
}

func TestRuleAddIsIdempotent(t *testing.T) {
	env := newRuleEnv(t)
	args := []string{"add", "allow", "--kind", "prefix", "--", "git", "status"}

	first := runRule(t, args...)
	if first.Code != 0 || !strings.HasPrefix(first.Stdout, "added:") || !strings.Contains(first.Stdout, "Restart or reconnect") {
		t.Fatalf("first add: exit %d, stdout %q", first.Code, first.Stdout)
	}
	before := readRuleFile(t, env.project())

	second := runRule(t, args...)
	if second.Code != 0 || !strings.HasPrefix(second.Stdout, "unchanged:") {
		t.Fatalf("second add: exit %d, stdout %q, stderr %q", second.Code, second.Stdout, second.Stderr)
	}
	if strings.Contains(second.Stdout, "Restart") {
		t.Errorf("an unchanged add printed a restart notice: %q", second.Stdout)
	}
	if readRuleFile(t, env.project()) != before {
		t.Error("an unchanged add rewrote the file")
	}
}

func TestRuleAddConflictThenReplace(t *testing.T) {
	env := newRuleEnv(t)
	base := []string{"add", "deny", "--kind", "prefix"}

	runRule(t, append(base, "--message", "old", "--", "go", "build")...)
	before := readRuleFile(t, env.project())

	conflict := runRule(t, append(base, "--message", "new", "--", "go", "build")...)
	if conflict.Code != 1 || !strings.Contains(conflict.Stderr, `message "old"`) || !strings.Contains(conflict.Stderr, "--replace") {
		t.Fatalf("conflict: exit %d, stderr %q; want exit 1 naming the existing rule and --replace", conflict.Code, conflict.Stderr)
	}
	if readRuleFile(t, env.project()) != before {
		t.Error("a conflicting add changed the file")
	}

	replaced := runRule(t, append(base, "--replace", "--message", "new", "--", "go", "build")...)
	if replaced.Code != 0 || !strings.HasPrefix(replaced.Stdout, "replaced:") {
		t.Fatalf("replace: exit %d, stdout %q, stderr %q", replaced.Code, replaced.Stdout, replaced.Stderr)
	}

	file := readRuleFile(t, env.project())
	if strings.Contains(file, "old") || !strings.Contains(file, "new") {
		t.Errorf("file = %q, want the message swapped", file)
	}
}

func TestRuleSameIdentityInAnotherSectionOrLayerIsNoConflict(t *testing.T) {
	env := newRuleEnv(t)

	for _, args := range [][]string{
		{"add", "deny", "--kind", "prefix", "--message", "a", "--", "go"},
		{"add", "restrict", "--kind", "prefix", "--message", "b", "--", "go"},
		{"add", "--global", "deny", "--kind", "prefix", "--message", "c", "--", "go"},
	} {
		if got := runRule(t, args...); got.Code != 0 || !strings.HasPrefix(got.Stdout, "added:") {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, got.Code, got.Stdout, got.Stderr)
		}
	}

	if !strings.Contains(readRuleFile(t, env.global()), "message: c") {
		t.Error("the global write missed its file")
	}
}

func TestRuleRemoveTakesEveryMatchAndIgnoresMetadata(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\ndeny:\n  - prefix: [go, build]\n    message: one\n  - prefix: [go, build]\n    message: two\n  - prefix: [go, vet]\n")

	got := runRule(t, "rm", "deny", "--kind", "prefix", "--message", "unrelated", "--sandbox", "x", "--as-basename", "--permit-unsafe-env", "A", "--", "go", "build")
	if got.Code != 0 || !strings.HasPrefix(got.Stdout, "removed: deny prefix [go, build]\n") || !strings.Contains(got.Stdout, "2 entries") {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.Code, got.Stdout, got.Stderr)
	}

	file := readRuleFile(t, env.project())
	if strings.Contains(file, "build") || !strings.Contains(file, "vet") {
		t.Errorf("file = %q, want both build entries gone and vet kept", file)
	}
}

type ruleNotFoundTest struct {
	Name    string
	Project string
	Global  string
	Args    []string
	Stderr  []string
}

var ruleNotFoundTests = []ruleNotFoundTest{
	{Name: "in another section", Project: "version: 1\nallow:\n  - prefix: [git]\n",
		Args: []string{"rm", "deny", "--kind", "prefix", "--", "git"}, Stderr: []string{"the same rule is in: project allow"}},
	{Name: "in the other layer", Global: "version: 1\ndeny:\n  - prefix: [git]\n",
		Args: []string{"rm", "deny", "--kind", "prefix", "--", "git"}, Stderr: []string{"the same rule is in: global deny"}},
	{Name: "a built-in", Args: []string{"rm", "deny", "--global", "--kind", "prefix", "--", "bash"},
		Stderr: []string{"built-in deny", "built-in rules are compiled in and cannot be removed"}},
	{Name: "nowhere", Project: "version: 1\nallow:\n  - prefix: [git]\n",
		Args: []string{"rm", "allow", "--kind", "prefix", "--", "hg"}, Stderr: []string{"no allow rule prefix [hg] in the project rules"}},
}

func TestRuleRemoveNotFoundHints(t *testing.T) {
	for _, test := range ruleNotFoundTests {
		t.Run(test.Name, func(t *testing.T) {
			env := newRuleEnv(t)
			if test.Project != "" {
				env.write(t, env.project(), test.Project)
			}
			if test.Global != "" {
				env.write(t, env.global(), test.Global)
			}

			got := runRule(t, test.Args...)
			if got.Code != 1 || got.Stdout != "" {
				t.Fatalf("exit %d, stdout %q; want exit 1 and empty stdout", got.Code, got.Stdout)
			}
			for _, want := range test.Stderr {
				if !strings.Contains(got.Stderr, want) {
					t.Errorf("stderr = %q, want %q", got.Stderr, want)
				}
			}
		})
	}
}

func TestRuleGlobalWritesTheGlobalFile(t *testing.T) {
	env := newRuleEnv(t)

	got := runRule(t, "add", "--global", "allow", "--kind", "prefix", "--", "git")
	if got.Code != 0 || !strings.Contains(got.Stdout, "global: "+env.global()+"\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.Code, got.Stdout, got.Stderr)
	}
	if _, err := os.Stat(env.project()); err == nil {
		t.Error("--global wrote the project file")
	}

	got = runRule(t, "rm", "--global", "allow", "--kind", "prefix", "--", "git")
	if got.Code != 0 || !strings.HasPrefix(got.Stdout, "removed:") {
		t.Fatalf("rm: exit %d, stdout %q, stderr %q", got.Code, got.Stdout, got.Stderr)
	}
}

func TestRuleProjectRootFlagBeatsEnvironment(t *testing.T) {
	env := newRuleEnv(t)
	other := t.TempDir()

	got := runRule(t, "add", "--project-root", other, "allow", "--kind", "prefix", "--", "git")
	if got.Code != 0 || !strings.Contains(got.Stdout, "project: "+filepath.Join(other, ".cg.yaml")+"\n") {
		t.Fatalf("exit %d, stdout %q, stderr %q", got.Code, got.Stdout, got.Stderr)
	}
	if _, err := os.Stat(env.project()); err == nil {
		t.Error("the write went to CLAUDE_PROJECT_DIR")
	}
}

func TestRuleWritesTheLoadedCandidateNotAShadowedOne(t *testing.T) {
	env := newRuleEnv(t)
	loaded := filepath.Join(env.Root, ".cg.yaml")
	shadowed := filepath.Join(env.Root, ".claude", "cg.yaml")
	env.write(t, loaded, "version: 1\n")
	env.write(t, shadowed, "version: 1\nallow:\n  - prefix: [hg]\n")

	got := runRule(t, "add", "allow", "--kind", "prefix", "--", "git")
	if got.Code != 0 || !strings.Contains(got.Stdout, "project: "+loaded+"\n") {
		t.Fatalf("exit %d, stdout %q", got.Code, got.Stdout)
	}
	if strings.Contains(readRuleFile(t, shadowed), "git") {
		t.Error("the write reached the shadowed file")
	}

	ls := runRule(t, "ls")
	if !strings.Contains(ls.Stdout, "  ignored: "+shadowed+"\n") {
		t.Errorf("ls = %q, want the shadowed file listed as ignored", ls.Stdout)
	}

	custom := filepath.Join(env.Root, "rules.yaml")
	got = runRule(t, "add", "--project-config", "rules.yaml", "allow", "--kind", "prefix", "--", "make")
	if got.Code != 0 || !strings.Contains(got.Stdout, "project: "+custom+"\n") {
		t.Fatalf("--project-config: exit %d, stdout %q, stderr %q", got.Code, got.Stdout, got.Stderr)
	}
}

func TestRuleAddKeepsCommentsAndTests(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\n# keep this note\nallow:\n  - prefix: [git] # trailing\ntests:\n  - command: [git, status]\n    expect: run\n")

	got := runRule(t, "add", "allow", "--kind", "prefix", "--", "make")
	if got.Code != 0 {
		t.Fatalf("exit %d, stderr %q", got.Code, got.Stderr)
	}

	file := readRuleFile(t, env.project())
	for _, want := range []string{"# keep this note", "# trailing", "tests:", "expect: run", "make"} {
		if !strings.Contains(file, want) {
			t.Errorf("file = %q, want it to keep %q", file, want)
		}
	}
}

func TestRuleAddThroughASymlinkedProjectFile(t *testing.T) {
	env := newRuleEnv(t)
	real := filepath.Join(t.TempDir(), "specs", "cg.yaml")
	env.write(t, real, "version: 1\n")
	if err := os.Symlink(real, env.project()); err != nil {
		t.Fatal(err)
	}

	got := runRule(t, "add", "allow", "--kind", "prefix", "--", "git")
	if got.Code != 0 {
		t.Fatalf("exit %d, stderr %q", got.Code, got.Stderr)
	}

	info, err := os.Lstat(env.project())
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("project file is no longer a symlink: %v, %v", info, err)
	}
	if !strings.Contains(readRuleFile(t, real), "git") {
		t.Error("the write did not reach the file the link names")
	}
}

func TestRuleAddWrapperWarnsAndExitsZero(t *testing.T) {
	newRuleEnv(t)

	got := runRule(t, "add", "allow", "--kind", "wrapper", "--", "sudo", "-u")
	if got.Code != 0 || !strings.HasPrefix(got.Stdout, "added:") {
		t.Fatalf("exit %d, stdout %q", got.Code, got.Stdout)
	}
	if !strings.HasPrefix(got.Stderr, "warning: allow wrapper [sudo, -u] ends on a bare flag") {
		t.Errorf("stderr = %q, want the dangling-flag warning", got.Stderr)
	}

	got = runRule(t, "add", "-o", "json", "allow", "--kind", "wrapper", "--", "sudo", "-u")

	var res ruleWriteResult
	decodeJSON(t, got.Stdout, &res)
	if res.Outcome != "unchanged" || len(res.Warnings) != 1 {
		t.Errorf("result = %+v, want unchanged with the warning still reported", res)
	}
}

func TestRuleAddJSON(t *testing.T) {
	env := newRuleEnv(t)

	got := runRule(t, "add", "-o", "json", "deny", "--kind", "prefix", "--message", "use make", "--", "go", "build")
	if got.Code != 0 || got.Stderr != "" {
		t.Fatalf("exit %d, stderr %q", got.Code, got.Stderr)
	}

	want := fmt.Sprintf(`{
  "version": 1,
  "outcome": "added",
  "layer": "project",
  "section": "deny",
  "path": %q,
  "rule": {
    "kind": "prefix",
    "tokens": [
      "go",
      "build"
    ],
    "message": "use make"
  },
  "count": 0,
  "restart_required": true
}
`, env.project())
	if got.Stdout != want {
		t.Errorf("stdout = %s\nwant %s", got.Stdout, want)
	}
}

func TestRuleRemoveJSON(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\nallow:\n  - glob: git *\n    as_basename: true\n")

	got := runRule(t, "rm", "-o", "json", "allow", "--kind", "glob", "--", "git *")
	if got.Code != 0 || got.Stderr != "" {
		t.Fatalf("exit %d, stderr %q", got.Code, got.Stderr)
	}

	want := fmt.Sprintf(`{
  "version": 1,
  "outcome": "removed",
  "layer": "project",
  "section": "allow",
  "path": %q,
  "rule": {
    "kind": "glob",
    "pattern": "git *"
  },
  "count": 1,
  "restart_required": true
}
`, env.project())
	if got.Stdout != want {
		t.Errorf("stdout = %s\nwant %s", got.Stdout, want)
	}
}

func TestRuleConflictAndNotFoundJSON(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\ndeny:\n  - prefix: [go]\n    message: old\nallow:\n  - prefix: [git]\n")

	got := runRule(t, "add", "-o", "json", "deny", "--kind", "prefix", "--message", "new", "--", "go")
	if got.Code != 1 || got.Stderr != "" {
		t.Fatalf("conflict: exit %d, stderr %q; want exit 1 with empty stderr", got.Code, got.Stderr)
	}

	wantConflict := fmt.Sprintf(`{
  "version": 1,
  "error": {
    "code": "conflict",
    "message": "the project deny rules %[1]s already hold prefix [go] with different fields (message \"old\")"
  },
  "layer": "project",
  "section": "deny",
  "path": %[1]q,
  "rule": {
    "kind": "prefix",
    "tokens": [
      "go"
    ],
    "message": "new"
  },
  "existing": {
    "kind": "prefix",
    "tokens": [
      "go"
    ],
    "message": "old"
  }
}
`, env.project())
	if got.Stdout != wantConflict {
		t.Errorf("conflict stdout = %s\nwant %s", got.Stdout, wantConflict)
	}

	got = runRule(t, "rm", "-o", "json", "deny", "--kind", "prefix", "--", "git")
	if got.Code != 1 || got.Stderr != "" {
		t.Fatalf("not found: exit %d, stderr %q", got.Code, got.Stderr)
	}

	wantMissing := fmt.Sprintf(`{
  "version": 1,
  "error": {
    "code": "not_found",
    "message": "no deny rule prefix [git] in the project rules %[1]s; the same rule is in: project allow"
  },
  "layer": "project",
  "section": "deny",
  "path": %[1]q,
  "rule": {
    "kind": "prefix",
    "tokens": [
      "git"
    ]
  },
  "elsewhere": [
    {
      "layer": "project",
      "section": "allow"
    }
  ]
}
`, env.project())
	if got.Stdout != wantMissing {
		t.Errorf("not-found stdout = %s\nwant %s", got.Stdout, wantMissing)
	}
}

func TestRuleListText(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\nallow:\n  - prefix: [git, status]\ndeny:\n  - prefix: [go]\n    message: use make\n")

	got := runRule(t, "ls")
	if got.Code != 0 || got.Stderr != "" {
		t.Fatalf("exit %d, stderr %q", got.Code, got.Stderr)
	}

	builtin := strings.Index(got.Stdout, "builtin: (compiled in)\n")
	global := strings.Index(got.Stdout, "global: "+env.global()+" (absent)\n")
	project := strings.Index(got.Stdout, "project: "+env.project()+"\n")
	if builtin != 0 || global < builtin || project < global {
		t.Fatalf("stdout = %q, want the builtin, global, and project headers in order", got.Stdout)
	}

	tail := got.Stdout[project:]
	if !strings.Contains(tail, "  deny prefix [go] message=\"use make\"\n") || !strings.Contains(tail, "  allow prefix [git, status]\n") {
		t.Errorf("project section = %q, want both rules with their fields", tail)
	}
}

func TestRuleListJSON(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\nallow:\n  - glob: git *\n    as_basename: true\n")

	got := runRule(t, "ls", "-o", "json")
	if got.Code != 0 || got.Stderr != "" {
		t.Fatalf("exit %d, stderr %q", got.Code, got.Stderr)
	}

	var res ruleListResult
	decodeJSON(t, got.Stdout, &res)

	if res.Version != 1 {
		t.Errorf("version = %d, want 1", res.Version)
	}
	if res.ProjectRoot != env.Root || res.Paths.Global != env.global() || res.Paths.Project != env.project() {
		t.Errorf("root and paths = %q, %+v", res.ProjectRoot, res.Paths)
	}
	if len(res.Files) == 0 || res.Files[0].Layer != "global" || res.Files[0].State != approve.RuleFileAbsent {
		t.Errorf("files = %+v, want the absent global file first", res.Files)
	}

	last := res.Rules[len(res.Rules)-1]
	if last.Layer != "project" || last.Section != "allow" || last.Rule.Kind != "glob" || last.Rule.Pattern != "git *" || !last.Rule.AsBasename {
		t.Errorf("last rule = %+v", last)
	}
	if res.Rules[0].Layer != "builtin" || res.Rules[0].Section != "deny" {
		t.Errorf("first rule = %+v, want a built-in deny", res.Rules[0])
	}
}

func TestRuleListJSONWithNoFilesHasEmptyRulesNotNull(t *testing.T) {
	newRuleEnv(t)

	got := runRule(t, "ls", "-o", "json")
	if strings.Contains(got.Stdout, `"rules": null`) || strings.Contains(got.Stdout, `"files": null`) {
		t.Errorf("stdout = %q, want arrays", got.Stdout)
	}
}

// The listed JSON of each rule is the argv `add` takes, so a script can replay it. The replay of
// a rule already in the file is unchanged.
func TestRuleListRoundTripsIntoAdd(t *testing.T) {
	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\ndeny:\n  - regex: '^rm '\n    message: no\nallow:\n  - prefix: [git, status]\n    permit_unsafe_envs: [PAGER]\n  - glob: make *\n    as_basename: true\n  - wrapper: [nice, -n, \"19\"]\n")

	var res ruleListResult
	decodeJSON(t, runRule(t, "ls", "-o", "json").Stdout, &res)

	replayed := 0
	for _, listed := range res.Rules {
		if listed.Layer != "project" {
			continue
		}

		args := []string{"add", "-o", "json", listed.Section, "--kind", listed.Rule.Kind}
		if listed.Rule.Message != "" {
			args = append(args, "--message", listed.Rule.Message)
		}
		if listed.Rule.AsBasename {
			args = append(args, "--as-basename")
		}
		for _, name := range listed.Rule.PermitUnsafeEnvs {
			args = append(args, "--permit-unsafe-env", name)
		}
		if listed.Rule.Sandbox != "" {
			args = append(args, "--sandbox", listed.Rule.Sandbox)
		}
		args = append(args, "--")
		if listed.Rule.Pattern != "" {
			args = append(args, listed.Rule.Pattern)
		} else {
			args = append(args, listed.Rule.Tokens...)
		}

		got := runRule(t, args...)

		var out ruleWriteResult
		decodeJSON(t, got.Stdout, &out)
		if got.Code != 0 || out.Outcome != "unchanged" {
			t.Errorf("replay of %+v: exit %d, outcome %q, stdout %s", listed, got.Code, out.Outcome, got.Stdout)
		}

		replayed++
	}

	if replayed != 4 {
		t.Errorf("replayed %d project rules, want 4", replayed)
	}
}

func TestRuleRestartNoticeNamesTheMountedInvocation(t *testing.T) {
	newRuleEnv(t)

	got := runRuleUnder(t, "rt", "add", "allow", "--kind", "prefix", "--", "git")
	if got.Code != 0 || !strings.Contains(got.Stdout, "A running `rt cg mcp` does not see this change.") {
		t.Errorf("exit %d, stdout %q; want the notice to name `rt cg mcp`", got.Code, got.Stdout)
	}

	got = runRuleUnder(t, "rt", "ls", "--project-root", "/definitely/not/here")
	if got.Code != 2 {
		t.Fatalf("exit %d, want 2", got.Code)
	}

	env := newRuleEnv(t)
	env.write(t, env.project(), "version: 1\nallow: [")

	got = runRuleUnder(t, "rt", "ls")
	if !strings.Contains(got.Stderr, "run `rt cg lint`") {
		t.Errorf("stderr = %q, want the lint pointer to name `rt cg lint`", got.Stderr)
	}
}

func TestRuleEmptyTokenExitsOne(t *testing.T) {
	env := newRuleEnv(t)

	got := runRule(t, "add", "allow", "--kind", "prefix", "--", "")
	if got.Code != 1 || !strings.Contains(got.Stderr, "a rule token must not be empty") || got.Stdout != "" {
		t.Errorf("exit %d, stdout %q, stderr %q; want exit 1 naming the empty token", got.Code, got.Stdout, got.Stderr)
	}
	if _, err := os.Stat(env.project()); err == nil {
		t.Error("a refused add created the project file")
	}
}

func TestRuleTextShowsAmbiguousTokens(t *testing.T) {
	newRuleEnv(t)

	one := runRule(t, "add", "allow", "--kind", "exact", "--", "git status")
	if !strings.HasPrefix(one.Stdout, "added: allow exact [\"git status\"]\n") {
		t.Errorf("one token with a space: stdout = %q", one.Stdout)
	}

	two := runRule(t, "add", "allow", "--kind", "exact", "--", "git", "status")
	if !strings.HasPrefix(two.Stdout, "added: allow exact [git, status]\n") {
		t.Errorf("two tokens: stdout = %q", two.Stdout)
	}

	ls := runRule(t, "ls")
	if !strings.Contains(ls.Stdout, "  allow exact [\"git status\"]\n") || !strings.Contains(ls.Stdout, "  allow exact [git, status]\n") {
		t.Errorf("ls = %q, want both spellings told apart", ls.Stdout)
	}
}

type ruleInvalidTest struct {
	Name    string
	Project string
	Args    []string
	Global  bool
}

var ruleInvalidTests = []ruleInvalidTest{
	{Name: "message on an allow rule", Args: []string{"allow", "--kind", "prefix", "--message", "no", "--", "git"}},
	{Name: "empty token", Args: []string{"allow", "--kind", "prefix", "--", ""}},
	{Name: "sandbox the file does not define", Project: "version: 2\n", Args: []string{"allow", "--kind", "prefix", "--sandbox", "nope", "--", "git"}},
	{Name: "sandbox in a version 1 file", Project: "version: 1\n", Args: []string{"allow", "--kind", "prefix", "--sandbox", "nope", "--", "git"}},
	{Name: "as-basename on a prefix rule", Args: []string{"allow", "--kind", "prefix", "--as-basename", "--", "git"}},
	{Name: "as-basename on an exact rule", Args: []string{"deny", "--kind", "exact", "--as-basename", "--", "git"}},
	{Name: "as-basename on a wrapper rule", Args: []string{"allow", "--kind", "wrapper", "--as-basename", "--", "nice"}},
	{Name: "wrapper in the deny section", Args: []string{"deny", "--kind", "wrapper", "--", "nice"}},
	{Name: "permit-unsafe-env on a restrict rule", Args: []string{"restrict", "--kind", "prefix", "--permit-unsafe-env", "PAGER", "--", "git"}},
	{Name: "sandbox on a deny rule", Args: []string{"deny", "--kind", "prefix", "--sandbox", "x", "--", "git"}},
	{Name: "sandbox on a wrapper rule", Args: []string{"allow", "--kind", "wrapper", "--sandbox", "x", "--", "nice"}},
	{Name: "sandbox with a DYLD variable", Project: "version: 2\nsandboxes:\n  x:\n    seatbelt: {profile: x.sb, already_sandboxed: run}\n", Args: []string{"allow", "--kind", "prefix", "--sandbox", "x", "--permit-unsafe-env", "DYLD_LIBRARY_PATH", "--", "git"}},
	{Name: "allow rule whose first token starts with a dash", Args: []string{"allow", "--kind", "prefix", "--", "-x"}},
	{Name: "permit on a deny rule, global", Global: true, Args: []string{"deny", "--kind", "prefix", "--permit-unsafe-env", "PAGER", "--", "git"}},
}

// A rule the store rejects for its content reports invalid, and names the target file whether or not
// the file exists, so a client reads one shape for every refusal.
func TestRuleAddRejectedForContentReportsInvalidWithPath(t *testing.T) {
	for _, test := range ruleInvalidTests {
		t.Run(test.Name, func(t *testing.T) {
			env := newRuleEnv(t)
			if test.Project != "" {
				env.write(t, env.project(), test.Project)
				env.write(t, filepath.Join(env.Root, "x.sb"), "(version 1)\n")
			}

			args := []string{"add", "-o", "json"}
			want := env.project()
			if test.Global {
				args = append(args, "--global")
				want = env.global()
			}

			got := runRule(t, append(args, test.Args...)...)
			if got.Code != 1 || got.Stderr != "" {
				t.Fatalf("exit %d, stderr %q; want exit 1 with empty stderr", got.Code, got.Stderr)
			}

			var refusal ruleRefusal
			decodeJSON(t, got.Stdout, &refusal)

			if refusal.Error.Code != ruleCodeInvalid {
				t.Errorf("code = %q, want %q (message %q)", refusal.Error.Code, ruleCodeInvalid, refusal.Error.Message)
			}
			if refusal.Path != want {
				t.Errorf("path = %q, want %q", refusal.Path, want)
			}
			if !strings.Contains(got.Stdout, `"path":`) {
				t.Errorf("stdout has no path key: %s", got.Stdout)
			}
		})
	}
}

func TestRuleRefusalTextNamesTheFile(t *testing.T) {
	env := newRuleEnv(t)

	got := runRule(t, "add", "allow", "--kind", "prefix", "--message", "no", "--", "git")
	if got.Code != 1 || !strings.Contains(got.Stderr, "project: "+env.project()+"\n") {
		t.Errorf("exit %d, stderr %q; want exit 1 naming the project file", got.Code, got.Stderr)
	}
}

func TestRuleRemoveNotFoundFromGlobalNamesGlobalFile(t *testing.T) {
	env := newRuleEnv(t)

	got := runRule(t, "rm", "-o", "json", "--global", "deny", "--kind", "prefix", "--", "sh")

	var refusal ruleRefusal
	decodeJSON(t, got.Stdout, &refusal)

	if got.Code != 1 || refusal.Error.Code != ruleCodeNotFound || refusal.Path != env.global() {
		t.Errorf("exit %d, code %q, path %q; want not_found naming %s", got.Code, refusal.Error.Code, refusal.Path, env.global())
	}
}

// A client reads stdout as JSON only when the exit code is 0 or 1. A usage error exits 2 with its text
// on stderr and nothing on stdout, even under -o json.
func TestRuleUsageErrorUnderJSONPrintsNoJSON(t *testing.T) {
	newRuleEnv(t)

	for _, args := range [][]string{
		{"add", "-o", "json", "allow", "--kind", "prefix", "git"},
		{"add", "-o", "json", "--bogus"},
		{"rm", "-o", "json", "allow", "--kind", "fuzzy", "--", "git"},
		{"-o", "json", "list"},
	} {
		got := runRule(t, args...)
		if got.Code != 2 || got.Stdout != "" || got.Stderr == "" {
			t.Errorf("%v: exit %d, stdout %q, stderr %q; want exit 2, empty stdout, text on stderr", args, got.Code, got.Stdout, got.Stderr)
		}
	}
}
