package approve

import (
	"errors"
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
