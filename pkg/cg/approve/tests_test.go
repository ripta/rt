package approve

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

type parseTestsTest struct {
	Name       string
	YAML       string
	WantCount  int
	WantErrors []string
}

var parseTestsTests = []parseTestsTest{
	{Name: "no tests section", YAML: "version: 1\n"},
	{
		Name:      "every field",
		YAML:      "version: 2\ntests:\n  - command: [make, test]\n    expect: run\n    sandbox: build\n    cwd: sub\n    env: {A: b}\n  - shell: git status && ls\n    expect: prompt\n",
		WantCount: 2,
	},
	{Name: "tests is not a list", YAML: "version: 1\ntests: yes\n", WantErrors: []string{"line 2: tests must be a list"}},
	{Name: "an entry is not a mapping", YAML: "version: 1\ntests:\n  - nope\n", WantErrors: []string{"line 3: a test must be a mapping"}},
	{Name: "expect outside the three words", YAML: "version: 1\ntests:\n  - command: [ls]\n    expect: allow\n", WantErrors: []string{`line 4: expect "allow" is not one of run, refuse, or prompt`}},
	{Name: "expect missing", YAML: "version: 1\ntests:\n  - command: [ls]\n", WantErrors: []string{"line 3: a test needs expect"}},
	{Name: "command and shell", YAML: "version: 1\ntests:\n  - command: [ls]\n    shell: ls\n    expect: run\n", WantErrors: []string{"line 3: a test takes command or shell, not both"}},
	{Name: "neither command nor shell", YAML: "version: 1\ntests:\n  - expect: run\n", WantErrors: []string{"line 3: a test needs command or shell"}},
	{Name: "command is a string", YAML: "version: 1\ntests:\n  - command: ls\n    expect: run\n", WantErrors: []string{"line 3: command must be a non-empty list"}},
	{Name: "empty command", YAML: "version: 1\ntests:\n  - command: []\n    expect: run\n", WantErrors: []string{"line 3: command must be a non-empty list"}},
	{Name: "unknown key", YAML: "version: 1\ntests:\n  - command: [ls]\n    expect: run\n    rule: x\n", WantErrors: []string{`line 5: unknown key "rule" in a test`}},
	{Name: "env is a list", YAML: "version: 1\ntests:\n  - command: [ls]\n    expect: run\n    env: [A]\n", WantErrors: []string{"line 5: env must be a mapping of strings"}},
	{
		Name:       "a good entry survives a bad one",
		YAML:       "version: 1\ntests:\n  - command: [ls]\n    expect: nope\n  - command: [ls]\n    expect: run\n",
		WantCount:  1,
		WantErrors: []string{"line 4: expect"},
	},
}

func TestParseTests(t *testing.T) {
	for _, test := range parseTestsTests {
		t.Run(test.Name, func(t *testing.T) {
			entries, errs := ParseTests([]byte(test.YAML))

			if len(entries) != test.WantCount {
				t.Errorf("entries = %d, want %d", len(entries), test.WantCount)
			}

			got := IssueMessages(errors.Join(errs...))
			if len(got) != len(test.WantErrors) {
				t.Fatalf("errors = %q, want %d", got, len(test.WantErrors))
			}

			for i, want := range test.WantErrors {
				if !strings.Contains(got[i], want) {
					t.Errorf("error %d = %q, want it to contain %q", i, got[i], want)
				}
			}
		})
	}
}

// The server never validates the tests value. Only the tools that check tests parse it. A version 2
// file whose tests value is nonsense must still load and apply its rules.
func TestVersion2AcceptsAnyTestsValue(t *testing.T) {
	for _, value := range []string{"tests: nonsense", "tests: [1, 2]", "tests: {a: b}", "tests:\n  - command: 3\n    expect: allow"} {
		root := writeProject(t, "version: 2\nallow:\n  - prefix: [echo]\n"+value+"\n")

		s, err := Load(LoadOptions{GlobalPath: root + "/none.yaml", ProjectRoot: root})
		if err != nil {
			t.Fatalf("%s: Load() = %v, want the file to load", value, err)
		}

		if got := decisionFor(s.Ruleset(), "echo"); got != DecisionRun {
			t.Errorf("%s: echo = %v, want the rules to apply as without the key", value, got)
		}
	}
}

func TestVersion2StillRejectsOtherUnknownKeys(t *testing.T) {
	root := writeProject(t, "version: 2\ntest: []\n")

	_, err := Load(LoadOptions{GlobalPath: root + "/none.yaml", ProjectRoot: root})
	if err == nil || !slices.Contains(IssueMessages(err), `line 2: unknown key "test" in the rules file`) {
		t.Errorf("Load() = %v, want the typo of the tests key refused", err)
	}
}

type parseShellTest struct {
	Name         string
	YAML         string
	WantCommands int
	WantError    string
}

var parseShellTests = []parseShellTest{
	{Name: "one command", YAML: "version: 1\ntests:\n  - shell: git status\n    expect: run\n", WantCommands: 1},
	{Name: "chained commands", YAML: "version: 1\ntests:\n  - shell: git status && ls | wc\n    expect: run\n", WantCommands: 3},
	{Name: "a substitution is a command", YAML: "version: 1\ntests:\n  - shell: echo $(date)\n    expect: run\n", WantCommands: 2},
	{Name: "a string that does not parse", YAML: "version: 1\ntests:\n  - shell: echo 'unterminated\n    expect: run\n", WantError: "line 3: shell does not parse as Bash"},
	{Name: "a string with no command", YAML: "version: 1\ntests:\n  - shell: \"# nothing\"\n    expect: run\n", WantError: "line 3: shell holds no command"},
	{
		Name:      "a sandbox on a string of two commands",
		YAML:      "version: 1\ntests:\n  - shell: make a && make b\n    sandbox: build\n    expect: run\n",
		WantError: "line 4: sandbox needs a shell string of one command, and this one runs 2",
	},
	{Name: "a sandbox on a string of one command", YAML: "version: 1\ntests:\n  - shell: make a\n    sandbox: build\n    expect: run\n", WantCommands: 1},
}

func TestParseTestsShell(t *testing.T) {
	for _, test := range parseShellTests {
		t.Run(test.Name, func(t *testing.T) {
			entries, errs := ParseTests([]byte(test.YAML))

			if test.WantError != "" {
				got := IssueMessages(errors.Join(errs...))
				if len(entries) != 0 || len(got) != 1 || !strings.Contains(got[0], test.WantError) {
					t.Errorf("entries = %d, errors = %q, want one error containing %q", len(entries), got, test.WantError)
				}

				return
			}

			if len(errs) != 0 || len(entries) != 1 || len(entries[0].ShellCommands) != test.WantCommands {
				t.Errorf("entries = %+v, errors = %v, want %d commands", entries, errs, test.WantCommands)
			}
		})
	}
}

// A version 1 file ignores unknown top-level keys, so a cg that predates tests: loads a version 1
// file that carries it and enforces its rules. An old binary cannot run here. This pins the loader
// behavior the older binaries share, which is the only thing that makes the claim hold.
func TestVersion1IgnoresUnknownTopLevelKeys(t *testing.T) {
	root := writeProject(t, "version: 1\nfuture: {a: b}\nallow:\n  - prefix: [echo]\ntests:\n  - command: [echo]\n    expect: refuse\n")

	s, err := Load(LoadOptions{GlobalPath: root + "/none.yaml", ProjectRoot: root})
	if err != nil {
		t.Fatalf("Load() = %v, want a version 1 file with an unknown key to load", err)
	}

	if got := decisionFor(s.Ruleset(), "echo"); got != DecisionRun {
		t.Errorf("echo = %v, want the rules to apply", got)
	}
}

// A test that fails never reaches the server. The loader holds the tests section as an opaque node,
// so a failing entry changes neither the rules nor whether the file loads.
func TestLoadIgnoresFailingTests(t *testing.T) {
	const rules = "version: 2\nallow:\n  - prefix: [echo]\ndeny:\n  - prefix: [git, push]\n"

	plain := writeProject(t, rules)
	failing := writeProject(t, rules+"tests:\n  - command: [echo]\n    expect: refuse\n  - command: [git, push]\n    expect: run\n")

	for _, root := range []string{plain, failing} {
		s, err := Load(LoadOptions{GlobalPath: root + "/none.yaml", ProjectRoot: root})
		if err != nil {
			t.Fatalf("Load(%s) = %v", root, err)
		}

		for argv, want := range map[string]Decision{"echo": DecisionRun, "ls": DecisionPrompt} {
			if got := decisionFor(s.Ruleset(), argv); got != want {
				t.Errorf("%s: %s = %v, want %v", root, argv, got, want)
			}
		}

		if got := decisionFor(s.Ruleset(), "git", "push"); got != DecisionRefuse {
			t.Errorf("%s: git push = %v, want refuse", root, got)
		}
	}
}

type rememberKeepsTestsTest struct {
	Name     string
	Version  string
	Strategy WriteStrategy
}

var rememberKeepsTestsTests = []rememberKeepsTestsTest{
	{Name: "direct v1", Version: "1", Strategy: WriteDirect},
	{Name: "direct v2", Version: "2", Strategy: WriteDirect},
	{Name: "overwrite v1", Version: "1", Strategy: WriteOverwrite},
	{Name: "overwrite v2", Version: "2", Strategy: WriteOverwrite},
	{Name: "reload-merge v1", Version: "1", Strategy: WriteReloadMerge},
	{Name: "reload-merge v2", Version: "2", Strategy: WriteReloadMerge},
}

// Remember is the only writer of a rules file. Every strategy it writes with must carry the tests
// section through, comments and a malformed entry included, since the server never validates it.
func TestRememberKeepsTests(t *testing.T) {
	const tests = "# what the file must keep deciding\ntests:\n  - command: [echo, hi] # a comment\n    expect: run\n  - command: [echo]\n    expect: allow\n"

	for _, test := range rememberKeepsTestsTests {
		t.Run(test.Name, func(t *testing.T) {
			root := writeProject(t, "version: "+test.Version+"\nallow:\n  - prefix: [make]\n"+tests)
			s := loadProject(t, root)

			if err := s.AppendProjectAllowPrefix([]string{"go", "test"}, test.Strategy); err != nil {
				t.Fatalf("append: %v", err)
			}

			raw, err := os.ReadFile(ProjectPath(root, ""))
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(string(raw), tests) {
				t.Errorf("file after remember:\n%s\nwant the tests section kept whole:\n%s", raw, tests)
			}

			entries, errs := ParseTests(raw)
			if len(entries) != 1 || len(errs) != 1 {
				t.Errorf("tests after remember = %d entries, %d errors, want 1 and 1", len(entries), len(errs))
			}

			if got := loadProject(t, root).Ruleset().Match(identitySubject([]string{"go", "test", "./..."})); got.Decision != DecisionRun {
				t.Errorf("the remembered rule = %v, want run", got.Decision)
			}
		})
	}
}
