package approve

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

const (
	rootNoun     = "the rules file"
	denyNoun     = "a deny rule"
	allowNoun    = "an allow rule"
	restrictNoun = "a restrict rule"
)

func unknownKeyMessage(line int, key, noun string) string {
	return fmt.Sprintf("line %d: unknown key %q in %s. cg ignores it in a version 1 file, so it has no effect", line, key, noun)
}

func unknownKeys(warnings []Warning) []string {
	var out []string

	for _, w := range warnings {
		if w.Kind == WarnUnknownKey {
			out = append(out, w.Message)
		}
	}

	return out
}

// diagnoseProject lints one project file with no global file.
func diagnoseProject(t *testing.T, root string, files ...string) LayerDiagnosis {
	t.Helper()

	_, project, err := Diagnose(LoadOptions{
		GlobalPath:   filepath.Join(t.TempDir(), "absent.yaml"),
		ProjectRoot:  root,
		ProjectFiles: files,
	})
	if err != nil {
		t.Fatalf("Diagnose() error: %v", err)
	}

	return project
}

type unknownKeyTest struct {
	Name string
	YAML string
	Want []string

	// Fails is set when the file has a load error, which the warning appears beside.
	Fails bool
}

var unknownKeyTests = []unknownKeyTest{
	{
		Name: "a misspelled key in each section and at the root",
		YAML: "version: 1\nalow: []\nrestrict:\n  - {prefix: [c], mesage: x}\nallow:\n  - {prefix: [b], sandbx: go}\ndeny:\n  - prefix: [a]\n    mesage: x\n",
		Want: []string{
			unknownKeyMessage(2, "alow", rootNoun),
			unknownKeyMessage(9, "mesage", denyNoun),
			unknownKeyMessage(6, "sandbx", allowNoun),
			unknownKeyMessage(4, "mesage", restrictNoun),
		},
	},
	{
		Name: "a merge key is not unknown",
		YAML: "version: 1\ndeny:\n  - {prefix: [a], <<: {message: x}}\n",
	},
	{
		Name: "a typo inside a merged rule mapping",
		YAML: "version: 1\ndeny:\n  - prefix: [a]\n    <<:\n      mesage: x\n",
		Want: []string{unknownKeyMessage(5, "mesage", denyNoun)},
	},
	{
		Name: "a typo inside a merged root mapping",
		YAML: "version: 1\n<<:\n  mod: enforce\n",
		Want: []string{unknownKeyMessage(3, "mod", rootNoun)},
	},
	{
		Name: "a list of merges",
		YAML: "version: 1\ndeny:\n  - prefix: [a]\n    <<: [{mesage: x}, {mesag: y}]\n",
		Want: []string{unknownKeyMessage(4, "mesage", denyNoun), unknownKeyMessage(4, "mesag", denyNoun)},
	},
	{
		Name:  "a section that a root merge brings in",
		YAML:  "version: 1\n<<: {deny: [{prefix: [a], mesage: x}]}\n",
		Want:  []string{unknownKeyMessage(2, "mesage", denyNoun)},
		Fails: true,
	},
	{
		Name: "a quoted << is an ordinary key",
		YAML: "version: 1\ndeny:\n  - {prefix: [a], \"<<\": x}\n",
		Want: []string{unknownKeyMessage(3, "<<", denyNoun)},
	},
	{
		Name: "an alias key that stands for a known key",
		YAML: "version: 1\ntests:\n  - &k message\ndeny:\n  - prefix: [a]\n    *k : x\n",
	},
	{
		Name: "an alias key that stands for an unknown key",
		YAML: "version: 1\ntests:\n  - &k mesage\ndeny:\n  - prefix: [a]\n    *k : x\n",
		Want: []string{unknownKeyMessage(6, "mesage", denyNoun)},
	},
	{
		Name:  "an aliased rule",
		YAML:  "version: 1\nx: &r {prefix: [a], mesage: x}\ndeny: [*r]\nallow: [*r]\n",
		Want:  []string{unknownKeyMessage(2, "x", rootNoun), unknownKeyMessage(2, "mesage", denyNoun)},
		Fails: true,
	},
	{
		Name:  "an aliased section",
		YAML:  "version: 1\nx: &s [{prefix: [a], mesage: x}]\ndeny: *s\n",
		Want:  []string{unknownKeyMessage(2, "x", rootNoun), unknownKeyMessage(2, "mesage", denyNoun)},
		Fails: true,
	},
	{
		Name: "a mapping that two rules merge is reported once",
		YAML: "version: 1\ndeny:\n  - {prefix: [a], <<: &m {mesage: x}}\n  - {prefix: [b], <<: *m}\nrestrict:\n  - {prefix: [c], <<: *m}\n",
		Want: []string{unknownKeyMessage(3, "mesage", denyNoun)},
	},
	{
		Name:  "a rule that merges itself",
		YAML:  "version: 1\nallow:\n  - &a {prefix: [a], mesage: x, <<: *a}\n",
		Want:  []string{unknownKeyMessage(3, "mesage", allowNoun)},
		Fails: true,
	},
	{
		Name:  "a !!binary key that decodes to a known key",
		YAML:  "version: 1\ndeny:\n  - {prefix: [a], !!binary bWVzc2FnZQ==: x}\n",
		Fails: true,
	},
	{
		Name:  "a !!binary key that decodes to an unknown key",
		YAML:  "version: 1\ndeny:\n  - {prefix: [a], !!binary bWVzYWdl: x}\n",
		Want:  []string{unknownKeyMessage(3, "mesage", denyNoun)},
		Fails: true,
	},
	{
		Name: "a key with a terminal escape",
		YAML: "version: 1\ndeny:\n  - {prefix: [a], \"\\e[31m\": x}\n",
		Want: []string{unknownKeyMessage(3, "\x1b[31m", denyNoun)},
	},
	{
		Name: "a fractional version that loads as 1",
		YAML: "version: 1.5\nalow: []\n",
		Want: []string{unknownKeyMessage(2, "alow", rootNoun)},
	},
	{
		Name:  "a misspelled rule kind, beside its load error",
		YAML:  "version: 1\ndeny:\n  - prefx: [go]\n",
		Want:  []string{unknownKeyMessage(3, "prefx", denyNoun)},
		Fails: true,
	},
	{
		Name:  "beside a mode error",
		YAML:  "version: 1\nmode: loose\nalow: []\n",
		Want:  []string{unknownKeyMessage(3, "alow", rootNoun)},
		Fails: true,
	},
	{
		Name: "a second document is not read",
		YAML: "version: 1\n---\nalow: []\n",
	},
	{
		Name: "an unknown key in a tests entry",
		YAML: "version: 1\ntests:\n  - {command: [ls], expect: run, mesage: x}\n",
	},
	{
		Name:  "sandboxes at version 1 has its own error",
		YAML:  "version: 1\nsandboxes: {go: {bogus: 1}}\nallow:\n  - {prefix: [a], sandbox: go}\n",
		Fails: true,
	},
	{Name: "an empty file", YAML: "", Fails: true},
	{Name: "a root that is not a mapping", YAML: "[alow]\n", Fails: true},
	{Name: "a file that does not parse", YAML: "version: 1\nalow: [\n", Fails: true},
	{Name: "no version", YAML: "alow: []\n", Fails: true},
	{Name: "a misspelled version", YAML: "verison: 1\n", Fails: true},
	{Name: "a quoted version", YAML: "version: \"1\"\nalow: []\n", Fails: true},
	{Name: "a duplicated version", YAML: "version: 1\nversion: 1\nalow: []\n", Fails: true},
	{Name: "version 0", YAML: "version: 0\nalow: []\n", Fails: true},
	{Name: "version 2 reports an error instead", YAML: "version: 2\nalow: []\n", Fails: true},
	{Name: "version 3 reports an error instead", YAML: "version: 3\nalow: []\n", Fails: true},
	{Name: "version 4", YAML: "version: 4\nalow: []\n", Fails: true},
}

func TestDiagnoseWarnsAboutUnknownVersion1Keys(t *testing.T) {
	t.Parallel()

	for _, test := range unknownKeyTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			project := diagnoseProject(t, writeProject(t, test.YAML))

			if got := unknownKeys(project.Warnings); !slices.Equal(got, test.Want) {
				t.Errorf("unknown-key warnings = %q, want %q", got, test.Want)
			}
			if failed := project.Err != nil; failed != test.Fails {
				t.Errorf("load error = %v, want an error: %v", project.Err, test.Fails)
			}
		})
	}
}

func TestUnknownKeyWarningsOrder(t *testing.T) {
	t.Parallel()

	root := writeProject(t, "version: 1\nalow: []\ndeny:\n  - {prefix: [-n], mesage: x}\n")
	touch(t, root, ".claude/cg.yaml")

	got := diagnoseProject(t, root).Warnings

	var kinds []WarningKind
	for _, w := range got {
		kinds = append(kinds, w.Kind)
	}

	want := []WarningKind{WarnDashFirstToken, WarnUnknownKey, WarnUnknownKey, WarnShadowedProjectFile}
	if !slices.Equal(kinds, want) {
		t.Errorf("warning kinds = %v, want %v: %+v", kinds, want, got)
	}
}

// A candidate piped in on /dev/stdin yields its bytes once, so a second read of the file would find
// nothing to warn about.
func TestUnknownKeyWarningFromAPipe(t *testing.T) {
	t.Parallel()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	if _, err := w.WriteString("version: 1\nalow: []\n"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	project := diagnoseProject(t, t.TempDir(), fmt.Sprintf("/dev/fd/%d", r.Fd()))

	want := []string{unknownKeyMessage(2, "alow", rootNoun)}
	if got := unknownKeys(project.Warnings); project.Err != nil || !slices.Equal(got, want) {
		t.Errorf("error = %v, unknown-key warnings = %q, want %q", project.Err, got, want)
	}
}

// Lint and the schema mark the same misspelled keys. The other files that the schema alone refuses
// are no typo, and neither is any file that passes it.
func TestUnknownKeyWarningsAgreeWithSchema(t *testing.T) {
	t.Parallel()

	for _, test := range schemaCases() {
		if test.Verdict != passes && test.Verdict != stricter {
			continue
		}

		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			got := unknownKeys(unknownKeyWarnings([]byte(test.YAML)))

			switch {
			case test.Rule == ruleUnknownV1 && len(got) == 0:
				t.Errorf("no unknown-key warning for %q", test.YAML)
			case test.Rule != ruleUnknownV1 && len(got) > 0:
				t.Errorf("unknown-key warnings = %s, want none", strings.Join(got, "; "))
			}
		})
	}
}

// Many merged mappings may name one section, so listing its rules for each would cost the product
// of the two counts. The warnings come out the same either way, so the test reads the listing.
func TestSectionRulesListsASharedSequenceOnce(t *testing.T) {
	t.Parallel()

	first, second := &yaml.Node{Kind: yaml.MappingNode}, &yaml.Node{Kind: yaml.MappingNode}
	seq := &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{first, second}}
	alias := &yaml.Node{Kind: yaml.AliasNode, Alias: seq}
	seen := map[*yaml.Node]bool{}

	want := []*yaml.Node{first, second}
	if got := sectionRules([]*yaml.Node{seq, alias, alias}, seen); !slices.Equal(got, want) {
		t.Errorf("listed %d rules, want %d", len(got), len(want))
	}

	if got := sectionRules([]*yaml.Node{alias}, seen); len(got) != 0 {
		t.Errorf("a later section listed %d rules again, want none", len(got))
	}
}
