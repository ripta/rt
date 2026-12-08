package approve

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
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
		Name:       "a shell string over the limit is never parsed",
		YAML:       "version: 1\ntests:\n  - shell: '" + strings.Repeat("{ ", MaxShellTestBytes) + "'\n    expect: run\n",
		WantErrors: []string{fmt.Sprintf("line 3: shell is %d bytes, over the limit of %d", 2*MaxShellTestBytes, MaxShellTestBytes)},
	},
	{
		Name:      "a shell string at the limit still parses",
		YAML:      "version: 1\ntests:\n  - shell: 'echo " + strings.Repeat("a", MaxShellTestBytes-5) + "'\n    expect: run\n",
		WantCount: 1,
	},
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

type testsValueTest struct {
	Name  string
	Value string
}

// Every value a user might leave under the reserved key. The alias targets the allow list, which the
// shared base below anchors, so it is a well-formed alias to a list of rules and not a list of tests.
var testsValueTests = []testsValueTest{
	{Name: "string scalar", Value: "tests: nonsense"},
	{Name: "list of ints", Value: "tests: [1, 2]"},
	{Name: "map", Value: "tests: {a: b}"},
	{Name: "malformed entry", Value: "tests:\n  - command: 3\n    expect: allow"},
	{Name: "empty value", Value: "tests:"},
	{Name: "tilde null", Value: "tests: ~"},
	{Name: "empty list", Value: "tests: []"},
	{Name: "alias to the allow list", Value: "tests: *rules"},
}

type testsLayerTest struct {
	Name    string
	Version string
	Global  bool
}

var testsLayerTests = []testsLayerTest{
	{Name: "project v1", Version: "1"},
	{Name: "project v2", Version: "2"},
	{Name: "global v1", Version: "1", Global: true},
	{Name: "global v2", Version: "2", Global: true},
}

// decisionsOfRules records what a loaded file decides for one command of each kind.
func decisionsOfRules(t *testing.T, version, body string, global bool) map[string]Decision {
	t.Helper()

	var opts LoadOptions
	if global {
		dir := t.TempDir()
		path := dir + "/global.yaml"
		if err := os.WriteFile(path, []byte("version: "+version+"\n"+body), 0o600); err != nil {
			t.Fatal(err)
		}

		opts = LoadOptions{GlobalPath: path, ProjectRoot: dir}
	} else {
		root := writeProject(t, "version: "+version+"\n"+body)
		opts = LoadOptions{GlobalPath: root + "/none.yaml", ProjectRoot: root}
	}

	s, err := Load(opts)
	if err != nil {
		t.Fatalf("Load() = %v, want the file to load", err)
	}

	return map[string]Decision{
		"echo":     decisionFor(s.Ruleset(), "echo"),
		"ls":       decisionFor(s.Ruleset(), "ls"),
		"git push": decisionFor(s.Ruleset(), "git", "push"),
	}
}

// The server never validates the tests value. Only the tools that check tests parse it. A file whose
// tests value is nonsense must load, in either version and either layer, and decide every command as
// the same file without the key. This is the contract that lets an older reader keep a newer file.
func TestLoadAcceptsAnyTestsValue(t *testing.T) {
	const rules = "allow: &rules\n  - prefix: [echo]\ndeny:\n  - prefix: [git, push]\n"

	for _, layer := range testsLayerTests {
		want := decisionsOfRules(t, layer.Version, rules, layer.Global)
		if want["echo"] != DecisionRun || want["ls"] != DecisionPrompt || want["git push"] != DecisionRefuse {
			t.Fatalf("%s: baseline decisions = %v, want run, prompt, and refuse", layer.Name, want)
		}

		for _, test := range testsValueTests {
			t.Run(layer.Name+"/"+test.Name, func(t *testing.T) {
				got := decisionsOfRules(t, layer.Version, rules+test.Value+"\n", layer.Global)

				for argv, decision := range want {
					if got[argv] != decision {
						t.Errorf("%s = %v, want %v as without the key", argv, got[argv], decision)
					}
				}
			})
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

// testsSection renders the tests key and its value, comments included, through the encoder. Two
// sections that render the same hold the same value and the same comments, whatever the bytes around
// them look like. It returns "" when the file has no tests key.
func testsSection(t *testing.T, raw []byte) string {
	t.Helper()

	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parsing %q: %v", raw, err)
	}

	if len(doc.Content) == 0 {
		t.Fatalf("parsing %q: the document is empty", raw)
	}

	root := doc.Content[0]
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value != "tests" {
			continue
		}

		out, err := yaml.Marshal(&yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: root.Content[i : i+2]})
		if err != nil {
			t.Fatalf("rendering the tests section: %v", err)
		}

		return string(out)
	}

	return ""
}

type rememberTestsValueTest struct {
	Name string
	File string
}

// Each file keeps its tests key in a place and with a value that the writer's own node handling could
// disturb. The alias targets a list inside a rule, so appending a rule never reaches it.
var rememberTestsValueTests = []rememberTestsValueTest{
	{Name: "scalar last", File: "allow:\n  - prefix: [make]\n# head\ntests: nonsense # line\n"},
	{Name: "map last", File: "allow:\n  - prefix: [make]\n# head\ntests:\n  a: b # line\n  c: [1, 2]\n"},
	{Name: "null last", File: "allow:\n  - prefix: [make]\n# head\ntests: # line\n"},
	{Name: "empty list last", File: "allow:\n  - prefix: [make]\n# head\ntests: [] # line\n"},
	{Name: "alias last", File: "allow:\n  - prefix: &p [make]\n# head\ntests: *p # line\n"},
	{Name: "list before allow", File: "# head\ntests:\n  - command: [make]\n    expect: run # line\nallow:\n  - prefix: [make]\n"},
	{Name: "scalar before allow", File: "# head\ntests: nonsense # line\nallow:\n  - prefix: [make]\n"},
	{Name: "map before allow", File: "# head\ntests:\n  a: b # line\nallow:\n  - prefix: [make]\n"},
	{Name: "null before allow", File: "# head\ntests: # line\nallow:\n  - prefix: [make]\n"},
	{Name: "list and no allow", File: "# head\ntests:\n  - command: [make]\n    expect: run # line\n"},
	{Name: "scalar and no allow", File: "# head\ntests: nonsense # line\n"},
	{Name: "map and no allow", File: "# head\ntests:\n  a: b # line\n"},
}

// A tests value of any shape, in any key order, must come through remember with the same value and
// the same comments, under every write strategy and both versions. The layouts cover a tests key
// before the allow key, and a file with no allow key, which the writer appends after the section.
func TestRememberKeepsAnyTestsValue(t *testing.T) {
	for _, test := range rememberTestsValueTests {
		for _, version := range []string{"1", "2"} {
			for _, strategy := range []WriteStrategy{WriteDirect, WriteOverwrite, WriteReloadMerge} {
				t.Run(fmt.Sprintf("%s/v%s/strategy %d", test.Name, version, strategy), func(t *testing.T) {
					content := "version: " + version + "\n" + test.File
					root := writeProject(t, content)
					s := loadProject(t, root)

					if err := s.AppendProjectAllowPrefix([]string{"go", "test"}, strategy); err != nil {
						t.Fatalf("append: %v", err)
					}

					raw, err := os.ReadFile(ProjectPath(root, ""))
					if err != nil {
						t.Fatal(err)
					}

					want := testsSection(t, []byte(content))
					if !strings.Contains(want, "# head") || !strings.Contains(want, "# line") {
						t.Fatalf("fixture section = %q, want both comments attached to it", want)
					}

					if got := testsSection(t, raw); got != want {
						t.Errorf("tests section after remember:\n%s\nwant:\n%s\nfile:\n%s", got, want, raw)
					}

					if got := loadProject(t, root).Ruleset().Match(identitySubject([]string{"go", "test", "./..."})); got.Decision != DecisionRun {
						t.Errorf("the remembered rule = %v, want run", got.Decision)
					}
				})
			}
		}
	}
}

type rememberDivergedTest struct {
	Name     string
	Loaded   string
	OnDisk   string
	Strategy WriteStrategy
	// Want names whose section the file holds afterward: "loaded", "disk", or "none".
	Want string
}

const (
	divergedBase  = "version: 2\nallow:\n  - prefix: [make]\n"
	divergedA     = "tests:\n  - command: [make]\n    expect: run\n"
	divergedB     = "# edited by hand\ntests:\n  - command: [make]\n    expect: prompt # now\n  - shell: make a\n    expect: run\n"
	divergedBBare = "tests: edited\n"
)

var rememberDivergedTests = []rememberDivergedTest{
	{Name: "reload-merge keeps a section edited after load", Loaded: divergedBase + divergedA, OnDisk: divergedBase + divergedB, Strategy: WriteReloadMerge, Want: "disk"},
	{Name: "reload-merge keeps a section added after load", Loaded: divergedBase, OnDisk: divergedBase + divergedB, Strategy: WriteReloadMerge, Want: "disk"},
	{Name: "reload-merge keeps a non-list section added after load", Loaded: divergedBase, OnDisk: divergedBase + divergedBBare, Strategy: WriteReloadMerge, Want: "disk"},
	{Name: "reload-merge keeps a section when the disk dropped the rules", Loaded: divergedBase + divergedA, OnDisk: "version: 2\n" + divergedB, Strategy: WriteReloadMerge, Want: "disk"},
	{Name: "reload-merge does not bring back a section deleted on disk", Loaded: divergedBase + divergedA, OnDisk: divergedBase, Strategy: WriteReloadMerge, Want: "none"},
	{Name: "overwrite replaces the disk with the loaded section", Loaded: divergedBase + divergedA, OnDisk: divergedBase + divergedB, Strategy: WriteOverwrite, Want: "loaded"},
	{Name: "overwrite drops a section added after load", Loaded: divergedBase, OnDisk: divergedBase + divergedB, Strategy: WriteOverwrite, Want: "none"},
	{Name: "direct refuses and leaves a section edited after load", Loaded: divergedBase + divergedA, OnDisk: divergedBase + divergedB, Strategy: WriteDirect, Want: "disk"},
}

// Reload-merge rebases on the disk, so a tests section a person edits while cg runs survives a
// remember. Overwrite writes the snapshot loaded at start and drops every change made since, tests
// included. That is its documented contract, and the user picks it at the prompt. Direct refuses.
func TestRememberWithADivergedDisk(t *testing.T) {
	for _, test := range rememberDivergedTests {
		t.Run(test.Name, func(t *testing.T) {
			root := writeProject(t, test.Loaded)
			s := loadProject(t, root)

			path := ProjectPath(root, "")
			if err := os.WriteFile(path, []byte(test.OnDisk), 0o600); err != nil {
				t.Fatal(err)
			}

			err := s.AppendProjectAllowPrefix([]string{"go", "test"}, test.Strategy)
			if test.Strategy == WriteDirect {
				if !errors.Is(err, ErrProjectChanged) {
					t.Fatalf("append = %v, want ErrProjectChanged", err)
				}
			} else if err != nil {
				t.Fatalf("append: %v", err)
			}

			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			want := map[string]string{
				"loaded": testsSection(t, []byte(test.Loaded)),
				"disk":   testsSection(t, []byte(test.OnDisk)),
				"none":   "",
			}[test.Want]

			if got := testsSection(t, raw); got != want {
				t.Errorf("tests section = %q, want the %s section %q\nfile:\n%s", got, test.Want, want, raw)
			}
		})
	}
}
