package approve

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type ruleFiles struct {
	Root       string
	GlobalPath string
	Project    string
}

// newRuleFiles writes the two layer files, either of which may be empty to leave it absent.
func newRuleFiles(t *testing.T, global, project string) ruleFiles {
	t.Helper()

	root := t.TempDir()
	f := ruleFiles{Root: root, GlobalPath: filepath.Join(t.TempDir(), "cg", "approve.yaml"), Project: filepath.Join(root, ".cg.yaml")}

	if global != "" {
		writeFileMode(t, f.GlobalPath, global, 0o600)
	}
	if project != "" {
		writeFileMode(t, f.Project, project, 0o600)
	}

	return f
}

func (f ruleFiles) load(t *testing.T) *Store {
	t.Helper()

	s, err := Load(LoadOptions{GlobalPath: f.GlobalPath, ProjectRoot: f.Root})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	return s
}

func readFile(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	return string(raw)
}

// summaries lists the file rules of a freshly loaded store as `layer section kind payload fields`.
func (f ruleFiles) summaries(t *testing.T) []string {
	t.Helper()

	var out []string
	for _, l := range f.load(t).ListRules() {
		if l.Layer == BuiltinLayerLabel {
			continue
		}

		line := l.Layer + " " + string(l.Section) + " " + describeRule(&l.Rule)
		if fields := describeFields(&l.Rule); fields != "no other fields" {
			line += " " + fields
		}
		out = append(out, line)
	}

	return out
}

type addRemoveTest struct {
	Name    string
	Layer   string
	Section Section
	Rule    Rule
	// Want is the summary of the rule once added.
	Want string
}

func withMessage(r Rule, msg string) Rule {
	r.Message = msg

	return r
}

var addRemoveTests = []addRemoveTest{
	{
		Name: "project allow", Layer: ProjectLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindPrefix, []string{"git", "status"}, ""),
		Want: "project allow prefix [git, status]",
	},
	{
		Name: "project deny with message", Layer: ProjectLayerLabel, Section: SectionDeny,
		Rule: withMessage(NewRule(KindPrefix, []string{"git", "push"}, ""), "no pushing"),
		Want: `project deny prefix [git, push] message "no pushing"`,
	},
	{
		Name: "project restrict with message", Layer: ProjectLayerLabel, Section: SectionRestrict,
		Rule: withMessage(NewRule(KindGlob, nil, "curl *"), "use the fetch tool"),
		Want: `project restrict glob "curl *" message "use the fetch tool"`,
	},
	{
		Name: "global allow wrapper", Layer: GlobalLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindWrapper, []string{"nice", "-n", "19"}, ""),
		Want: "global allow wrapper [nice, -n, 19]",
	},
	{
		Name: "global deny", Layer: GlobalLayerLabel, Section: SectionDeny,
		Rule: withMessage(NewRule(KindRegex, nil, "^rm .*-rf"), "careful"),
		Want: `global deny regex "^rm .*-rf" message "careful"`,
	},
	{
		Name: "global restrict", Layer: GlobalLayerLabel, Section: SectionRestrict,
		Rule: withMessage(NewRule(KindExact, []string{"ssh", "host"}, ""), "no ssh"),
		Want: `global restrict exact [ssh, host] message "no ssh"`,
	},
}

func TestAddAndRemoveEachLayerAndSection(t *testing.T) {
	t.Parallel()

	for _, test := range addRemoveTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			f := newRuleFiles(t, "", "")
			s := f.load(t)

			res, err := s.Add(test.Layer, test.Section, test.Rule, AddOptions{Strategy: WriteFresh})
			if err != nil {
				t.Fatalf("Add: %v", err)
			}
			if res.Outcome != OutcomeAdded {
				t.Errorf("outcome = %q, want added", res.Outcome)
			}

			wantPath := f.Project
			if test.Layer == GlobalLayerLabel {
				wantPath = f.GlobalPath
			}
			if res.Path != wantPath {
				t.Errorf("path = %q, want %q", res.Path, wantPath)
			}

			if got := f.summaries(t); !slices.Equal(got, []string{test.Want}) {
				t.Errorf("after add = %q, want %q", got, test.Want)
			}

			res, err = s.Remove(test.Layer, test.Section, test.Rule, WriteFresh)
			if err != nil {
				t.Fatalf("Remove: %v", err)
			}
			if res.Outcome != OutcomeRemoved || res.Count != 1 {
				t.Errorf("remove result = %+v, want removed with count 1", res)
			}

			if got := f.summaries(t); len(got) != 0 {
				t.Errorf("after remove = %q, want none", got)
			}
		})
	}
}

type addOutcomeTest struct {
	Name     string
	File     string
	Section  Section
	Rule     Rule
	Replace  bool
	Want     Outcome
	WantErr  error
	WantRule []string
	// WantWrite says whether the file bytes may change.
	WantWrite bool
}

func withEnvs(r Rule, envs ...string) Rule {
	r.PermitUnsafeEnvs = envs

	return r
}

var addOutcomeTests = []addOutcomeTest{
	{
		Name:    "absent rule is added",
		Section: SectionAllow,
		File:    "version: 1\nallow:\n  - prefix: [make]\n",
		Rule:    NewRule(KindPrefix, []string{"go", "test"}, ""), Want: OutcomeAdded, WantWrite: true,
		WantRule: []string{"project allow prefix [go, test]", "project allow prefix [make]"},
	},
	{
		Name:    "same kind and payload in every field is unchanged",
		Section: SectionAllow,
		File:    "version: 1\nallow:\n  - prefix: [make]\n    permit_unsafe_envs: [GOFLAGS]\n",
		Rule:    withEnvs(NewRule(KindPrefix, []string{"make"}, ""), "GOFLAGS"), Want: OutcomeUnchanged,
		WantRule: []string{"project allow prefix [make] permit_unsafe_envs GOFLAGS"},
	},
	{
		Name:    "same payload under another kind is a different rule",
		Section: SectionAllow,
		File:    "version: 1\nallow:\n  - exact: [make]\n",
		Rule:    NewRule(KindPrefix, []string{"make"}, ""), Want: OutcomeAdded, WantWrite: true,
		WantRule: []string{"project allow exact [make]", "project allow prefix [make]"},
	},
	{
		Name:    "a different message conflicts",
		Section: SectionDeny,
		File:    "version: 1\ndeny:\n  - prefix: [git, push]\n    message: old\n",
		Rule:    withMessage(NewRule(KindPrefix, []string{"git", "push"}, ""), "new"), WantErr: ErrRuleConflict,
		WantRule: []string{`project deny prefix [git, push] message "old"`},
	},
	{
		Name:    "a missing message conflicts",
		Section: SectionDeny,
		File:    "version: 1\ndeny:\n  - prefix: [git, push]\n    message: old\n",
		Rule:    NewRule(KindPrefix, []string{"git", "push"}, ""), WantErr: ErrRuleConflict,
		WantRule: []string{`project deny prefix [git, push] message "old"`},
	},
	{
		Name:    "widened permit_unsafe_envs conflicts",
		Section: SectionAllow,
		File:    "version: 1\nallow:\n  - prefix: [make]\n",
		Rule:    withEnvs(NewRule(KindPrefix, []string{"make"}, ""), "GOFLAGS"), WantErr: ErrRuleConflict,
		WantRule: []string{"project allow prefix [make]"},
	},
	{
		Name:    "a different as_basename conflicts",
		Section: SectionAllow,
		File:    "version: 1\nallow:\n  - glob: 'make *'\n",
		Rule:    func() Rule { r := NewRule(KindGlob, nil, "make *"); r.AsBasename = true; return r }(), WantErr: ErrRuleConflict,
		WantRule: []string{`project allow glob "make *"`},
	},
	{
		Name:    "replace swaps a differing rule",
		Section: SectionDeny,
		File:    "version: 1\ndeny:\n  - prefix: [git, push]\n    message: old\n",
		Rule:    withMessage(NewRule(KindPrefix, []string{"git", "push"}, ""), "new"), Replace: true, Want: OutcomeReplaced, WantWrite: true,
		WantRule: []string{`project deny prefix [git, push] message "new"`},
	},
	{
		Name:    "replace of an identical rule is unchanged",
		Section: SectionDeny,
		File:    "version: 1\ndeny:\n  - prefix: [git, push]\n    message: same\n",
		Rule:    withMessage(NewRule(KindPrefix, []string{"git", "push"}, ""), "same"), Replace: true, Want: OutcomeUnchanged,
		WantRule: []string{`project deny prefix [git, push] message "same"`},
	},
	{
		Name:    "replace swaps every entry with the kind and payload in one write",
		Section: SectionDeny,
		File:    "version: 1\ndeny:\n  - prefix: [git, push]\n    message: one\n  - prefix: [git, push]\n    message: two\n  - prefix: [git, pull]\n",
		Rule:    withMessage(NewRule(KindPrefix, []string{"git", "push"}, ""), "three"), Replace: true, Want: OutcomeReplaced, WantWrite: true,
		WantRule: []string{"project deny prefix [git, pull]", `project deny prefix [git, push] message "three"`},
	},
	{
		Name:    "the same rule in another section is not a conflict",
		Section: SectionDeny,
		File:    "version: 1\nallow:\n  - prefix: [git, push]\n",
		Rule:    withMessage(NewRule(KindPrefix, []string{"git", "push"}, ""), "no"), Want: OutcomeAdded, WantWrite: true,
		WantRule: []string{`project deny prefix [git, push] message "no"`, "project allow prefix [git, push]"},
	},
}

func TestAddOutcomes(t *testing.T) {
	t.Parallel()

	for _, test := range addOutcomeTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			f := newRuleFiles(t, "", test.File)
			s := f.load(t)

			res, err := s.Add(ProjectLayerLabel, test.Section, test.Rule, AddOptions{Replace: test.Replace, Strategy: WriteFresh})
			switch {
			case test.WantErr != nil:
				if !errors.Is(err, test.WantErr) {
					t.Fatalf("Add error = %v, want %v", err, test.WantErr)
				}
				var conflict *RuleConflictError
				if !errors.As(err, &conflict) || conflict.Existing.kind != test.Rule.kind {
					t.Errorf("conflict error = %#v, want it to name the existing rule", conflict)
				}
			case err != nil:
				t.Fatalf("Add: %v", err)
			case res.Outcome != test.Want:
				t.Errorf("outcome = %q, want %q", res.Outcome, test.Want)
			}

			if got := readFile(t, f.Project) != test.File; got != test.WantWrite {
				t.Errorf("file rewritten = %v, want %v", got, test.WantWrite)
			}

			got := f.summaries(t)
			slices.Sort(got)
			want := slices.Clone(test.WantRule)
			slices.Sort(want)
			if !slices.Equal(got, want) {
				t.Errorf("rules after = %q, want %q", got, want)
			}
		})
	}
}

func TestAddReplaceKeepsTheFirstEntrysComments(t *testing.T) {
	t.Parallel()

	f := newRuleFiles(t, "", "version: 1\ndeny:\n  # why git push is denied\n  - prefix: [git, push]\n    message: old\n")
	s := f.load(t)

	rule := withMessage(NewRule(KindPrefix, []string{"git", "push"}, ""), "new")
	if _, err := s.Add(ProjectLayerLabel, SectionDeny, rule, AddOptions{Replace: true, Strategy: WriteFresh}); err != nil {
		t.Fatal(err)
	}

	if got := readFile(t, f.Project); !strings.Contains(got, "# why git push is denied") || !strings.Contains(got, "message: new") {
		t.Errorf("file after replace:\n%s\nwant the comment kept and the message swapped", got)
	}
}

func TestAddSandboxIsAFieldNotIdentity(t *testing.T) {
	t.Parallel()

	f := newSandboxFixture(t)
	f.write("go.sb", sandboxProfileText)
	s := f.mustLoad("", goSandboxYAML)

	plain := NewRule(KindPrefix, []string{"go", "test"}, "")
	if _, err := s.Add(ProjectLayerLabel, SectionAllow, plain, AddOptions{Strategy: WriteFresh}); !errors.Is(err, ErrRuleConflict) {
		t.Fatalf("Add of the unsandboxed rule = %v, want a conflict with the sandboxed one", err)
	}

	sandboxed := plain
	sandboxed.Sandbox = "go"
	res, err := s.Add(ProjectLayerLabel, SectionAllow, sandboxed, AddOptions{Strategy: WriteFresh})
	if err != nil || res.Outcome != OutcomeUnchanged {
		t.Errorf("Add of the sandboxed rule = %+v, %v, want unchanged", res, err)
	}

	res, err = s.Add(ProjectLayerLabel, SectionAllow, plain, AddOptions{Replace: true, Strategy: WriteFresh})
	if err != nil || res.Outcome != OutcomeReplaced {
		t.Errorf("replace = %+v, %v, want replaced", res, err)
	}
}

type addRejectedTest struct {
	Name    string
	File    string
	Section Section
	Rule    Rule
	Want    error
}

var addRejectedTests = []addRejectedTest{
	{Name: "message on allow", Section: SectionAllow, Rule: withMessage(NewRule(KindPrefix, []string{"make"}, ""), "x"), Want: ErrMessageOnAllow},
	{Name: "permit_unsafe_envs on deny", Section: SectionDeny, Rule: withEnvs(NewRule(KindPrefix, []string{"make"}, ""), "A"), Want: ErrPermitNotOnAllow},
	{Name: "wrapper on restrict", Section: SectionRestrict, Rule: NewRule(KindWrapper, []string{"nice"}, ""), Want: ErrWrapperNotOnAllow},
	{Name: "as_basename on prefix", Section: SectionAllow, Rule: func() Rule { r := NewRule(KindPrefix, []string{"make"}, ""); r.AsBasename = true; return r }(), Want: ErrAsBasenameOnTokens},
	{Name: "dash first token", Section: SectionAllow, Rule: NewRule(KindPrefix, []string{"-n"}, ""), Want: ErrDashFirstToken},
	{Name: "empty payload", Section: SectionAllow, Rule: NewRule(KindPrefix, nil, "")},
	{
		Name: "sandbox in a version 1 file", File: "version: 1\n", Section: SectionAllow,
		Rule: func() Rule { r := NewRule(KindPrefix, []string{"make"}, ""); r.Sandbox = "go"; return r }(), Want: ErrSandboxNeedsV2,
	},
	{Name: "regex that does not compile", Section: SectionAllow, Rule: NewRule(KindRegex, nil, "(")},
}

func TestAddRejectsWhatTheLoaderRejects(t *testing.T) {
	t.Parallel()

	for _, test := range addRejectedTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			f := newRuleFiles(t, "", test.File)
			s := f.load(t)

			_, err := s.Add(ProjectLayerLabel, test.Section, test.Rule, AddOptions{Strategy: WriteFresh})
			if err == nil {
				t.Fatal("Add succeeded, want a refusal")
			}
			if test.Want != nil && !errors.Is(err, test.Want) {
				t.Errorf("Add error = %v, want %v", err, test.Want)
			}

			if _, statErr := os.Stat(f.Project); test.File == "" && statErr == nil {
				t.Errorf("a refused add created %s", f.Project)
			}
		})
	}
}

type removeMissingTest struct {
	Name      string
	Global    string
	Project   string
	Section   Section
	Rule      Rule
	WantWhere []string
}

var removeMissingTests = []removeMissingTest{
	{
		Name: "nothing anywhere", Project: "version: 1\n", Section: SectionAllow,
		Rule: NewRule(KindPrefix, []string{"git"}, ""),
	},
	{
		Name: "in another section", Project: "version: 1\ndeny:\n  - prefix: [git]\n", Section: SectionAllow,
		Rule: NewRule(KindPrefix, []string{"git"}, ""), WantWhere: []string{"project deny"},
	},
	{
		Name: "in the other layer", Global: "version: 1\nallow:\n  - prefix: [git]\n", Section: SectionAllow,
		Rule: NewRule(KindPrefix, []string{"git"}, ""), WantWhere: []string{"global allow"},
	},
	{
		Name: "in a file and as a built-in", Global: "version: 1\nallow:\n  - prefix: [bash]\n", Section: SectionDeny,
		Rule: NewRule(KindPrefix, []string{"bash"}, ""), WantWhere: []string{"global allow", "builtin deny"},
	},
	{
		Name: "no project file at all", Section: SectionDeny,
		Rule: NewRule(KindPrefix, []string{"git"}, ""),
	},
}

func TestRemoveMissingRule(t *testing.T) {
	t.Parallel()

	for _, test := range removeMissingTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			f := newRuleFiles(t, test.Global, test.Project)
			s := f.load(t)

			_, err := s.Remove(ProjectLayerLabel, test.Section, test.Rule, WriteFresh)
			if !errors.Is(err, ErrRuleNotFound) {
				t.Fatalf("Remove error = %v, want ErrRuleNotFound", err)
			}

			var nf *RuleNotFoundError
			if !errors.As(err, &nf) {
				t.Fatalf("error %v is not a *RuleNotFoundError", err)
			}

			var where []string
			for _, loc := range nf.Elsewhere {
				where = append(where, loc.Layer+" "+string(loc.Section))
			}
			if !slices.Equal(where, test.WantWhere) {
				t.Errorf("elsewhere = %q, want %q", where, test.WantWhere)
			}
			if len(test.WantWhere) > 0 && !strings.Contains(err.Error(), "the same rule is in") {
				t.Errorf("message %q does not say where the rule is", err)
			}

			if _, statErr := os.Stat(f.Project); test.Project == "" && statErr == nil {
				t.Errorf("a failed remove created %s", f.Project)
			}
		})
	}
}

func TestRemoveIgnoresFieldsAndRemovesEveryEntry(t *testing.T) {
	t.Parallel()

	f := newRuleFiles(t, "", "version: 1\ndeny:\n  - prefix: [git, push]\n    message: one\n  - prefix: [git, push]\n    message: two\n  - prefix: [git, pull]\n")
	s := f.load(t)

	res, err := s.Remove(ProjectLayerLabel, SectionDeny, NewRule(KindPrefix, []string{"git", "push"}, ""), WriteFresh)
	if err != nil {
		t.Fatal(err)
	}
	if res.Count != 2 {
		t.Errorf("count = %d, want 2", res.Count)
	}

	if got := f.summaries(t); !slices.Equal(got, []string{"project deny prefix [git, pull]"}) {
		t.Errorf("rules after = %q", got)
	}
}

func TestBuiltinLayerIsReadOnly(t *testing.T) {
	t.Parallel()

	s := newRuleFiles(t, "", "").load(t)
	rule := NewRule(KindPrefix, []string{"bash"}, "")

	if _, err := s.Remove(BuiltinLayerLabel, SectionDeny, rule, WriteFresh); !errors.Is(err, ErrBuiltinRule) {
		t.Errorf("Remove error = %v, want ErrBuiltinRule", err)
	}
	if _, err := s.Add(BuiltinLayerLabel, SectionDeny, rule, AddOptions{Strategy: WriteFresh}); !errors.Is(err, ErrBuiltinRule) {
		t.Errorf("Add error = %v, want ErrBuiltinRule", err)
	}
	if _, err := s.Add("elsewhere", SectionDeny, rule, AddOptions{}); err == nil {
		t.Error("Add to an unknown layer succeeded")
	}
}

func TestListRulesLabelsEveryLayer(t *testing.T) {
	t.Parallel()

	f := newRuleFiles(t, "version: 1\nallow:\n  - prefix: [ls]\nrestrict:\n  - prefix: [curl]\n    message: no\n", "version: 1\ndeny:\n  - prefix: [rm]\n")
	listed := f.load(t).ListRules()

	var got, builtins []string
	for _, l := range listed {
		if l.Layer == BuiltinLayerLabel {
			if l.Section != SectionDeny {
				t.Errorf("built-in rule %s is in section %s, want deny", describeRule(&l.Rule), l.Section)
			}

			builtins = append(builtins, describeRule(&l.Rule))

			continue
		}

		got = append(got, l.Layer+" "+string(l.Section)+" "+l.Rule.Pattern())
	}

	if !slices.Contains(builtins, "prefix [sh]") {
		t.Errorf("built-in rules = %q, want prefix [sh] among them", builtins)
	}

	if len(listed) > 0 && listed[0].Layer != BuiltinLayerLabel {
		t.Errorf("first listed rule is %s, want the built-ins first", listed[0].Layer)
	}

	want := []string{"global allow [ls]", "global restrict [curl]", "project deny [rm]"}
	if !slices.Equal(got, want) {
		t.Errorf("file rules = %q, want %q", got, want)
	}
}

// A rules file may carry a tests section and comments. Every add and remove must hand them back whole.
func TestWritesKeepTestsAndComments(t *testing.T) {
	t.Parallel()

	const tests = "# what the file must keep deciding\ntests:\n  - command: [echo, hi] # a comment\n    expect: run\n  - command: [echo]\n    expect: allow\n"

	for _, layer := range []string{ProjectLayerLabel, GlobalLayerLabel} {
		t.Run(layer, func(t *testing.T) {
			t.Parallel()

			file := "# header\nversion: 1\nallow:\n  # keep make\n  - prefix: [make]\n" + tests
			f := newRuleFiles(t, "", "")
			path := f.Project
			if layer == GlobalLayerLabel {
				path = f.GlobalPath
			}
			writeFileMode(t, path, file, 0o600)
			s := f.load(t)

			rule := NewRule(KindPrefix, []string{"go", "test"}, "")
			if _, err := s.Add(layer, SectionAllow, rule, AddOptions{Strategy: WriteFresh}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Remove(layer, SectionAllow, rule, WriteFresh); err != nil {
				t.Fatal(err)
			}

			got := readFile(t, path)
			for _, want := range []string{"# header", "# keep make", tests} {
				if !strings.Contains(got, want) {
					t.Errorf("file after add and remove:\n%s\nwant it to keep %q", got, want)
				}
			}
		})
	}
}

// The restrict section had no write support. Reload-merge dropped its in-memory rules, and the
// canonical sort left it unsorted.
func TestReloadMergeKeepsInMemoryRestrict(t *testing.T) {
	t.Parallel()

	f := newRuleFiles(t, "", "version: 1\nrestrict:\n  - prefix: [curl]\n    message: use fetch\n")
	s := f.load(t)

	if err := os.WriteFile(f.Project, []byte("version: 1\nallow:\n  - prefix: [make]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := s.AppendProjectAllowPrefix([]string{"go", "test"}, WriteReloadMerge); err != nil {
		t.Fatal(err)
	}

	got := f.summaries(t)
	want := []string{`project restrict prefix [curl] message "use fetch"`, "project allow prefix [go, test]", "project allow prefix [make]"}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("rules after reload-merge = %q, want %q", got, want)
	}
}

func TestWriteSortsAndDedupesRestrict(t *testing.T) {
	t.Parallel()

	f := newRuleFiles(t, "", "version: 1\nrestrict:\n  - prefix: [zz]\n  - prefix: [curl]\n    message: a\n  - prefix: [curl]\n    message: a\n  - prefix: [curl]\n    message: b\n")
	s := f.load(t)

	if _, err := s.Add(ProjectLayerLabel, SectionRestrict, NewRule(KindPrefix, []string{"aa"}, ""), AddOptions{Strategy: WriteFresh}); err != nil {
		t.Fatal(err)
	}

	got := f.summaries(t)
	want := []string{
		"project restrict prefix [aa]",
		`project restrict prefix [curl] message "a"`,
		`project restrict prefix [curl] message "b"`,
		"project restrict prefix [zz]",
	}
	if !slices.Equal(got, want) {
		t.Errorf("restrict after write = %q, want %q", got, want)
	}
}

// Remember keeps appending beside a hand-written rule that has the same payload and other fields.
// Only the explicit add refuses.
func TestRememberStillAppendsBesideAnEntryWithOtherFields(t *testing.T) {
	t.Parallel()

	f := newRuleFiles(t, "", "version: 1\nallow:\n  - prefix: [make]\n    permit_unsafe_envs: [GOFLAGS]\n")
	s := f.load(t)

	if err := s.AppendProjectAllowPrefix([]string{"make"}, WriteDirect); err != nil {
		t.Fatal(err)
	}

	got := f.summaries(t)
	want := []string{"project allow prefix [make]", "project allow prefix [make] permit_unsafe_envs GOFLAGS"}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("rules after remember = %q, want %q", got, want)
	}
}

// The strategies other than WriteFresh keep working on the global layer.
func TestAddGlobalWithEveryStrategy(t *testing.T) {
	t.Parallel()

	strategies := map[string]WriteStrategy{"direct": WriteDirect, "overwrite": WriteOverwrite, "reload-merge": WriteReloadMerge, "fresh": WriteFresh}

	for name, strategy := range strategies {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			f := newRuleFiles(t, "version: 1\nallow:\n  - prefix: [ls]\n", "")
			s := f.load(t)

			if _, err := s.Add(GlobalLayerLabel, SectionAllow, NewRule(KindPrefix, []string{"cat"}, ""), AddOptions{Strategy: strategy}); err != nil {
				t.Fatal(err)
			}

			got := f.summaries(t)
			if !slices.Equal(got, []string{"global allow prefix [cat]", "global allow prefix [ls]"}) {
				t.Errorf("rules = %q", got)
			}
		})
	}
}

func TestAddGlobalDirectRefusesADivergedFile(t *testing.T) {
	t.Parallel()

	f := newRuleFiles(t, "version: 1\nallow:\n  - prefix: [ls]\n", "")
	s := f.load(t)

	if err := os.WriteFile(f.GlobalPath, []byte("version: 1\nallow:\n  - prefix: [other]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := s.Add(GlobalLayerLabel, SectionAllow, NewRule(KindPrefix, []string{"cat"}, ""), AddOptions{Strategy: WriteDirect})
	if !errors.Is(err, ErrProjectChanged) {
		t.Errorf("Add error = %v, want ErrProjectChanged", err)
	}
}

// A write through a symlinked rules file must replace the file the link names, and keep the link.
func TestAddThroughSymlinkedRulesFile(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	real := filepath.Join(t.TempDir(), "specs", "cg.yaml")
	writeFileMode(t, real, "version: 1\nallow:\n  - prefix: [make]\n", 0o640)
	symlink(t, real, filepath.Join(root, ".cg.yaml"))

	s, err := Load(LoadOptions{GlobalPath: filepath.Join(t.TempDir(), "none.yaml"), ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.Add(ProjectLayerLabel, SectionAllow, NewRule(KindPrefix, []string{"go"}, ""), AddOptions{Strategy: WriteFresh}); err != nil {
		t.Fatal(err)
	}

	info, err := os.Lstat(filepath.Join(root, ".cg.yaml"))
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("project file is no longer a symlink: %v, %v", info, err)
	}
	if got := readFile(t, real); !strings.Contains(got, "prefix: [go]") || !strings.Contains(got, "prefix: [make]") {
		t.Errorf("the linked file after add:\n%s", got)
	}
	if stat, err := os.Stat(real); err != nil || stat.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v, want 0640 kept", stat, err)
	}
}

// fakeClock stands in for the lock's wait. Each sleep moves the clock by the duration and runs hook.
type fakeClock struct {
	now    time.Time
	sleeps int
	hook   func(n int)
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(d time.Duration) {
	c.sleeps++
	c.now = c.now.Add(d)
	if c.hook != nil {
		c.hook(c.sleeps)
	}
}

func (c *fakeClock) lock(timeout time.Duration) dirLock {
	return dirLock{Timeout: timeout, Poll: time.Second, Now: c.Now, Sleep: c.Sleep}
}

// holdDirLock takes the flock another process would hold on a rules file's directory.
func holdDirLock(t *testing.T, dir string) (release func()) {
	t.Helper()

	f, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}

	released := false
	release = func() {
		if !released {
			released = true

			// A parallel test's fork shares this open file description until the child execs. The
			// flock belongs to the description, so closing alone leaves the child holding the lock.
			// The fake clock spends the writer's whole wait inside that window.
			syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
			f.Close()
		}
	}
	t.Cleanup(release)

	return release
}

type lockWriteTest struct {
	Name string
	// Write makes one write through the store.
	Write func(s *Store) error
}

var lockWriteTests = []lockWriteTest{
	{Name: "generic add", Write: func(s *Store) error {
		_, err := s.Add(ProjectLayerLabel, SectionAllow, NewRule(KindPrefix, []string{"go"}, ""), AddOptions{Strategy: WriteFresh})
		return err
	}},
	{Name: "generic remove", Write: func(s *Store) error {
		_, err := s.Remove(ProjectLayerLabel, SectionAllow, NewRule(KindPrefix, []string{"make"}, ""), WriteFresh)
		return err
	}},
	{Name: "remember", Write: func(s *Store) error { return s.AppendProjectAllowPrefix([]string{"go"}, WriteDirect) }},
}

func TestLockTimesOutWithoutWriting(t *testing.T) {
	t.Parallel()

	for _, test := range lockWriteTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			const file = "version: 1\nallow:\n  - prefix: [make]\n"
			f := newRuleFiles(t, "", file)
			s := f.load(t)

			clock := &fakeClock{now: time.Unix(0, 0)}
			s.lock = clock.lock(5 * time.Second)
			holdDirLock(t, f.Root)

			err := test.Write(s)
			if !errors.Is(err, ErrLockTimeout) {
				t.Fatalf("write error = %v, want ErrLockTimeout", err)
			}
			if clock.sleeps != 5 {
				t.Errorf("polled %d times, want 5 over a 5 second wait", clock.sleeps)
			}
			if got := readFile(t, f.Project); got != file {
				t.Errorf("file changed under a held lock:\n%s", got)
			}
		})
	}
}

func TestLockWaitsForTheHolder(t *testing.T) {
	t.Parallel()

	f := newRuleFiles(t, "", "version: 1\nallow:\n  - prefix: [make]\n")
	s := f.load(t)

	release := holdDirLock(t, f.Root)
	clock := &fakeClock{now: time.Unix(0, 0), hook: func(n int) {
		if n == 2 {
			release()
		}
	}}
	s.lock = clock.lock(5 * time.Second)

	if _, err := s.Add(ProjectLayerLabel, SectionAllow, NewRule(KindPrefix, []string{"go"}, ""), AddOptions{Strategy: WriteFresh}); err != nil {
		t.Fatalf("Add: %v", err)
	}
	if clock.sleeps != 2 {
		t.Errorf("polled %d times, want 2", clock.sleeps)
	}
	if got := f.summaries(t); len(got) != 2 {
		t.Errorf("rules after = %q, want both", got)
	}
}

// The lock sits on the directory of the file a symlink names, so a writer through the link contends
// with a writer at the real path.
func TestLockFollowsSymlinkedRulesFile(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	realDir := t.TempDir()
	real := filepath.Join(realDir, "cg.yaml")
	writeFileMode(t, real, "version: 1\n", 0o600)
	symlink(t, real, filepath.Join(root, ".cg.yaml"))

	s, err := Load(LoadOptions{GlobalPath: filepath.Join(t.TempDir(), "none.yaml"), ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	clock := &fakeClock{now: time.Unix(0, 0)}
	s.lock = clock.lock(2 * time.Second)
	holdDirLock(t, realDir)

	_, err = s.Add(ProjectLayerLabel, SectionAllow, NewRule(KindPrefix, []string{"go"}, ""), AddOptions{Strategy: WriteFresh})
	if !errors.Is(err, ErrLockTimeout) {
		t.Errorf("Add error = %v, want ErrLockTimeout from the real file's directory", err)
	}
}

// Separate stores stand in for separate processes. Each read-modify-write is lost unless the lock
// serializes them, so every rule must survive.
func TestLockSerializesConcurrentWriters(t *testing.T) {
	t.Parallel()

	const writers = 8

	f := newRuleFiles(t, "", "version: 1\nallow:\n  - prefix: [make]\n")

	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i := range writers {
		wg.Add(1)
		go func() {
			defer wg.Done()

			s := f.load(t)
			s.lock = dirLock{Timeout: time.Minute, Sleep: func(time.Duration) { runtime.Gosched() }}

			rule := NewRule(KindPrefix, []string{"tool", string(rune('a' + i))}, "")
			_, err := s.Add(ProjectLayerLabel, SectionAllow, rule, AddOptions{Strategy: WriteFresh})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)

	for err := range errs {
		if err != nil {
			t.Errorf("Add: %v", err)
		}
	}

	if got := f.summaries(t); len(got) != writers+1 {
		t.Errorf("%d rules survived, want %d: %q", len(got), writers+1, got)
	}
}

type refusedWriteTest struct {
	Name     string
	Strategy WriteStrategy
	// Rule is written into a version 1 file with an allow section.
	Rule Rule
	// ReadOnly makes the file's directory unwritable, so the rename step fails.
	ReadOnly bool
	WantErr  error
}

func sandboxedRule() Rule {
	r := NewRule(KindPrefix, []string{"go", "build"}, "")
	r.Sandbox = "go"

	return r
}

var refusedWriteTests = []refusedWriteTest{
	{Name: "render refusal under direct", Strategy: WriteDirect, Rule: sandboxedRule(), WantErr: ErrSandboxNeedsV2},
	{Name: "render refusal under overwrite", Strategy: WriteOverwrite, Rule: sandboxedRule(), WantErr: ErrSandboxNeedsV2},
	{Name: "failed write under direct", Strategy: WriteDirect, Rule: NewRule(KindPrefix, []string{"go", "build"}, ""), ReadOnly: true},
	{Name: "failed write under overwrite", Strategy: WriteOverwrite, Rule: NewRule(KindPrefix, []string{"go", "build"}, ""), ReadOnly: true},
}

// A write that is refused after the document is built, or fails at the rename, must leave the
// store's own copy of the layer as it was. The write works on a copy of the in-memory document, and
// the copy is what a failure throws away.
func TestRefusedWriteLeavesTheStoreUnchanged(t *testing.T) {
	t.Parallel()

	for _, test := range refusedWriteTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			if test.ReadOnly && os.Geteuid() == 0 {
				t.Skip("root writes into a read-only directory")
			}

			const file = "version: 1\nallow:\n  - prefix: [make]\n"
			f := newRuleFiles(t, "", file)
			s := f.load(t)

			nodeBefore, err := renderDocument(s.Project.Node)
			if err != nil {
				t.Fatal(err)
			}
			docBefore, snapshotBefore, listedBefore := s.Project.Doc, slices.Clone(s.Project.Snapshot), s.ListRules()

			if test.ReadOnly {
				if err := os.Chmod(f.Root, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(f.Root, 0o700) })
			}

			_, err = s.Add(ProjectLayerLabel, SectionAllow, test.Rule, AddOptions{Strategy: test.Strategy})
			if err == nil {
				t.Fatal("Add succeeded, want a refusal")
			}
			if test.WantErr != nil && !errors.Is(err, test.WantErr) {
				t.Errorf("Add error = %v, want %v", err, test.WantErr)
			}

			nodeAfter, err := renderDocument(s.Project.Node)
			if err != nil {
				t.Fatal(err)
			}
			if string(nodeAfter) != string(nodeBefore) {
				t.Errorf("Node changed:\n%s\nwant:\n%s", nodeAfter, nodeBefore)
			}
			if s.Project.Doc != docBefore {
				t.Error("Doc was replaced")
			}
			if string(s.Project.Snapshot) != string(snapshotBefore) {
				t.Errorf("Snapshot changed to %q", s.Project.Snapshot)
			}
			if got := s.ListRules(); len(got) != len(listedBefore) {
				t.Errorf("ListRules holds %d rules, want %d", len(got), len(listedBefore))
			}
			if got := readFile(t, f.Project); got != file {
				t.Errorf("file changed:\n%s", got)
			}
		})
	}
}

// An authored rule with an empty token names no program or argument. The refusal covers every
// section and token kind, and writes nothing.
func TestAddRefusesAnEmptyToken(t *testing.T) {
	for _, kind := range []RuleKind{KindExact, KindPrefix, KindWrapper} {
		t.Run(kind.String(), func(t *testing.T) {
			f := newRuleFiles(t, "", "")
			s := f.load(t)

			_, err := s.Add(ProjectLayerLabel, SectionAllow, NewRule(kind, []string{"git", ""}, ""), AddOptions{Strategy: WriteFresh})
			if !errors.Is(err, ErrEmptyToken) {
				t.Fatalf("Add error = %v, want ErrEmptyToken", err)
			}
			if _, statErr := os.Stat(f.Project); statErr == nil {
				t.Error("a refused add created the file")
			}
		})
	}
}

// A rejection of a rule's content matches ErrInvalidRule and the loader's own sentinel. A failure
// that is not about the content, and a built-in layer, do not.
func TestAddRejectionMatchesErrInvalidRuleByIdentity(t *testing.T) {
	t.Parallel()

	withMessage := NewRule(KindPrefix, []string{"git"}, "")
	withMessage.Message = "no"

	withSandbox := NewRule(KindPrefix, []string{"git"}, "")
	withSandbox.Sandbox = "nope"

	tests := []struct {
		Name    string
		Project string
		Rule    Rule
		Layer   string
		Also    error
		Invalid bool
	}{
		{Name: "message on allow", Rule: withMessage, Layer: ProjectLayerLabel, Also: ErrMessageOnAllow, Invalid: true},
		{Name: "empty token", Rule: NewRule(KindPrefix, []string{""}, ""), Layer: ProjectLayerLabel, Also: ErrEmptyToken, Invalid: true},
		{Name: "undefined sandbox in a version 2 file", Project: "version: 2\n", Rule: withSandbox, Layer: ProjectLayerLabel, Invalid: true},
		{Name: "sandbox in a version 1 file", Project: "version: 1\n", Rule: withSandbox, Layer: ProjectLayerLabel, Invalid: true},
		{Name: "built-in layer", Rule: NewRule(KindPrefix, []string{"git"}, ""), Layer: BuiltinLayerLabel},
	}

	for _, tt := range tests {
		t.Run(tt.Name, func(t *testing.T) {
			s := newRuleFiles(t, "", tt.Project).load(t)

			_, err := s.Add(tt.Layer, SectionAllow, tt.Rule, AddOptions{Strategy: WriteFresh})
			if err == nil {
				t.Fatal("Add succeeded")
			}
			if got := errors.Is(err, ErrInvalidRule); got != tt.Invalid {
				t.Errorf("errors.Is(ErrInvalidRule) = %v, want %v (err %v)", got, tt.Invalid, err)
			}
			if tt.Also != nil && !errors.Is(err, tt.Also) {
				t.Errorf("error %v no longer matches %v", err, tt.Also)
			}
		})
	}
}
