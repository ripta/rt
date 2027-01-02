package approve

import (
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ripta/rt"
	"github.com/ripta/rt/pkg/cg/readmesection"
)

// referenceRowRE matches one row of the reference's shape table.
var referenceRowRE = regexp.MustCompile("^\\| `([^`]+)` \\| (?:none|`\\[([^`]*)\\]`) \\|$")

var (
	referenceItemRE = regexp.MustCompile("`([A-Za-z0-9_-]+)`")
	referenceGlueRE = regexp.MustCompile(`^(?:\s|,|\band\b|\bor\b)*$`)
)

// rulesReference returns the part of the README that `cg help rules` prints.
func rulesReference(t *testing.T) string {
	t.Helper()

	section, err := readmesection.Between(rt.README, "<!-- cg-rules:begin -->", "<!-- cg-rules:end -->", "rules")
	if err != nil {
		t.Fatalf("README rules section: %v", err)
	}

	return section
}

// referenceShapes reads the shape table. An entry maps to the tokens of its example rule, or to ""
// when the table says it has none.
func referenceShapes(t *testing.T) map[string]string {
	t.Helper()

	_, rest, ok := strings.Cut(rulesReference(t), "The list holds these entries.")
	if !ok {
		t.Fatal("the rules reference has no shape table")
	}
	table, _, ok := strings.Cut(rest, "That is the whole list.")
	if !ok {
		t.Fatal("the rules reference's shape table has no end")
	}

	out := make(map[string]string)
	for _, line := range strings.Split(table, "\n") {
		if !strings.HasPrefix(line, "| `") {
			continue
		}

		m := referenceRowRE.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("unreadable table row: %q", line)
		}
		if _, dup := out[m[1]]; dup {
			t.Fatalf("the table names %q twice", m[1])
		}
		out[m[1]] = strings.ReplaceAll(m[2], ",", "")
	}

	return out
}

// TestRulesReferenceNamesEveryEntry ties the shape table to the list in both directions.
//
// An example rule has to pass the linter, and has to be rejected with any one token after the
// entry's words dropped. So a shape the code tightens or stops requiring fails too. It cannot catch a
// token the code starts to accept in another spelling, and it does not check the prose that says what
// each uppercase word stands for.
func TestRulesReferenceNamesEveryEntry(t *testing.T) {
	t.Parallel()

	shapes := referenceShapes(t)

	var names []string
	for i := range wrapperEntries {
		entry := &wrapperEntries[i]
		name := entry.name()
		names = append(names, name)

		example, ok := shapes[name]
		if !ok {
			t.Errorf("the table lacks %q", name)
			continue
		}

		if (entry.shape == nil) != (example == "") {
			t.Errorf("%q: the table's shape is %q, but the entry has a shape: %v", name, example, entry.shape != nil)
			continue
		}
		if entry.shape == nil {
			continue
		}

		tokens := strings.Fields(example)
		if !strings.HasPrefix(example+" ", name+" ") {
			t.Errorf("%q: the example %q does not start with the entry", name, example)
		}
		if why := lintWrapper(tokens, ruleNames(tokens)); why != "" {
			t.Errorf("%q: the example %q is rejected: %s", name, example, why)
		}
		for j := len(entry.words); j < len(tokens); j++ {
			short := slices.Delete(slices.Clone(tokens), j, j+1)
			if lintWrapper(short, ruleNames(short)) == "" {
				t.Errorf("%q: the example %q passes without %q", name, example, tokens[j])
			}
		}
	}

	for name := range shapes {
		if !slices.Contains(names, name) {
			t.Errorf("the table lists %q, which the code does not hold", name)
		}
	}
}

type referenceSetTest struct {
	name string
	// begin and end bound a sentence's list of backticked names.
	begin, end string
	want       []string
}

var referenceSetTests = []referenceSetTest{
	{
		name: "dangerous names", begin: "The dangerous names are ", end: ".",
		want: slices.Collect(maps.Keys(dangerousEnvs)),
	},
	{name: "guarded programs", begin: "The guarded programs are ", end: ".", want: guardedPrograms},
	{
		name: "programs listed only with a flag", begin: "cg does not guard ", end: ", which the list",
		want: flagOnlyPrograms(),
	},
	{name: "remote programs", begin: "The remote programs are ", end: ".", want: remotePrograms},
}

// flagOnlyPrograms are the programs on the list that are not guarded.
func flagOnlyPrograms() []string {
	var out []string
	for i := range wrapperEntries {
		program := wrapperEntries[i].words[0]
		if !slices.Contains(guardedPrograms, program) && !slices.Contains(out, program) {
			out = append(out, program)
		}
	}

	return out
}

// Catches a name that joins or leaves one of the code's sets without the reference following.
func TestRulesReferenceListsTheSets(t *testing.T) {
	t.Parallel()

	reference := strings.Join(strings.Fields(rulesReference(t)), " ")

	for _, test := range referenceSetTests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			_, rest, ok := strings.Cut(reference, test.begin)
			if !ok {
				t.Fatalf("the rules reference lacks %q", test.begin)
			}
			list, _, ok := strings.Cut(rest, test.end)
			if !ok {
				t.Fatalf("the list after %q has no end", test.begin)
			}
			if glue := referenceItemRE.ReplaceAllString(list, ""); !referenceGlueRE.MatchString(glue) {
				t.Fatalf("the list after %q holds more than names: %q", test.begin, list)
			}

			var got []string
			for _, m := range referenceItemRE.FindAllStringSubmatch(list, -1) {
				got = append(got, m[1])
			}

			slices.Sort(got)
			want := slices.Sorted(slices.Values(test.want))
			if !slices.Equal(got, want) {
				t.Errorf("the reference lists %v, want %v", got, want)
			}
		})
	}
}

// referenceRuleName reads the rule a bullet names, which is its first sentence.
func referenceRuleName(bullet string) string {
	name, _, _ := strings.Cut(strings.ReplaceAll(bullet, "`", ""), ".")
	if name == "" {
		return ""
	}

	return strings.ToLower(name[:1]) + name[1:]
}

// Catches a lint-only rule that the schema cases declare and the reference does not list, and the
// reverse. A stricter rule is only looked for after the list, so one that the reference adds passes.
//
// It checks each rule's name, not the sentences that follow it.
func TestRulesReferenceListsLintOnlyRules(t *testing.T) {
	t.Parallel()

	_, rest, ok := strings.Cut(rulesReference(t), "Only `cg lint` finds these:")
	if !ok {
		t.Fatal("the rules reference has no lint-only list")
	}
	list, after, ok := strings.Cut(rest, "The schema is stricter than cg")
	if !ok {
		t.Fatal("the rules reference's lint-only list has no end")
	}

	var bullets []string

	open := false
	for _, line := range strings.Split(list, "\n") {
		switch {
		case strings.HasPrefix(line, "  - "):
			bullets, open = append(bullets, strings.TrimPrefix(line, "  - ")), true
		case open && strings.HasPrefix(line, "    "):
			bullets[len(bullets)-1] += " " + strings.TrimSpace(line)
		default:
			open = false
		}
	}

	var got []string
	for _, bullet := range bullets {
		got = append(got, referenceRuleName(bullet))
	}

	want := map[string]bool{}
	after, _, _ = strings.Cut(after, "\n#")
	after = strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(after, "`", "")), " "))

	for _, test := range schemaCases() {
		switch test.Verdict {
		case lintOnly:
			want[test.Rule] = true
		case stricter:
			if !strings.Contains(after, strings.ToLower(test.Rule)) {
				t.Errorf("the reference does not say the schema is stricter for %q", test.Rule)
			}
		}
	}
	for _, name := range got {
		if !want[name] {
			t.Errorf("the reference lists %q, which no case declares", name)
		}
	}
	for name := range want {
		if !slices.Contains(got, name) {
			t.Errorf("the reference lacks %q", name)
		}
	}
}
