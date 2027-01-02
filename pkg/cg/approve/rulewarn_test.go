package approve

import (
	"testing"
)

type ruleWarningsTest struct {
	Name    string
	Global  string
	Project string
	Layer   string
	Section Section
	Rule    Rule
	Want    []WarningKind
}

var ruleWarningsTests = []ruleWarningsTest{
	{
		Name:    "a clean wrapper rule warns nothing",
		Project: "version: 1\nallow:\n  - wrapper: [nice, -n, \"19\"]\n",
		Layer:   ProjectLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindWrapper, []string{"nice", "-n", "19"}, ""),
	},
	{
		Name:    "a dangling flag warns on the wrapper itself",
		Project: "version: 1\nallow:\n  - wrapper: [sudo, -u]\n  - wrapper: [nice, -n, \"19\"]\n",
		Layer:   ProjectLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindWrapper, []string{"sudo", "-u"}, ""),
		Want: []WarningKind{WarnDanglingFlag},
	},
	{
		Name:    "a warning about a different rule is left out",
		Project: "version: 1\nallow:\n  - wrapper: [sudo, -u]\n  - prefix: [make]\n",
		Layer:   ProjectLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindPrefix, []string{"make"}, ""),
	},
	{
		Name:    "a wrapper covered by a prefix allow in the other layer warns",
		Global:  "version: 1\nallow:\n  - prefix: [nice]\n",
		Project: "version: 1\nallow:\n  - wrapper: [nice, -n, \"19\"]\n",
		Layer:   ProjectLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindWrapper, []string{"nice", "-n", "19"}, ""),
		Want: []WarningKind{WarnCoveredByAllow},
	},
	{
		Name:    "the covering prefix allow reports the pair too",
		Global:  "version: 1\nallow:\n  - prefix: [nice]\n",
		Project: "version: 1\nallow:\n  - wrapper: [nice, -n, \"19\"]\n",
		Layer:   GlobalLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindPrefix, []string{"nice"}, ""),
		Want: []WarningKind{WarnCoveredByAllow},
	},
	{
		Name:    "a prefix deny that kills a wrapper warns on the deny",
		Project: "version: 1\ndeny:\n  - prefix: [nice]\nallow:\n  - wrapper: [nice, -n, \"19\"]\n",
		Layer:   ProjectLayerLabel, Section: SectionDeny,
		Rule: NewRule(KindPrefix, []string{"nice"}, ""),
		Want: []WarningKind{WarnDeadByDeny},
	},
	{
		Name:    "an unrelated prefix in the same layer is not paired",
		Project: "version: 1\nallow:\n  - prefix: [make]\n  - wrapper: [nice, -n, \"19\"]\n",
		Layer:   ProjectLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindPrefix, []string{"make"}, ""),
	},
	{
		Name:    "a rule the store does not hold warns nothing",
		Project: "version: 1\nallow:\n  - wrapper: [sudo, -u]\n",
		Layer:   ProjectLayerLabel, Section: SectionAllow,
		Rule: NewRule(KindWrapper, []string{"sudo", "-g"}, ""),
	},
	{
		Name:    "the built-in layer warns nothing",
		Project: "version: 1\nallow:\n  - wrapper: [sudo, -u]\n",
		Layer:   BuiltinLayerLabel, Section: SectionDeny,
		Rule: NewRule(KindWrapper, []string{"sudo", "-u"}, ""),
	},
}

func TestRuleWarnings(t *testing.T) {
	for _, test := range ruleWarningsTests {
		t.Run(test.Name, func(t *testing.T) {
			s := newRuleFiles(t, test.Global, test.Project).load(t)

			var got []WarningKind
			for _, w := range s.RuleWarnings(test.Layer, test.Section, test.Rule) {
				got = append(got, w.Kind)
			}

			if len(got) != len(test.Want) {
				t.Fatalf("warnings = %v, want %v", got, test.Want)
			}
			for i := range got {
				if got[i] != test.Want[i] {
					t.Fatalf("warnings = %v, want %v", got, test.Want)
				}
			}
		})
	}
}

// A rule added through the store carries its warnings right after the write, for each outcome.
func TestRuleWarningsAfterAdd(t *testing.T) {
	f := newRuleFiles(t, "", "version: 1\nallow:\n  - prefix: [sudo]\n")
	s := f.load(t)
	rule := NewRule(KindWrapper, []string{"sudo", "-u"}, "")

	for _, want := range []Outcome{OutcomeAdded, OutcomeUnchanged} {
		res, err := s.Add(ProjectLayerLabel, SectionAllow, rule, AddOptions{Strategy: WriteFresh})
		if err != nil || res.Outcome != want {
			t.Fatalf("Add = %+v, %v; want outcome %s", res, err, want)
		}

		kinds := map[WarningKind]bool{}
		for _, w := range s.RuleWarnings(ProjectLayerLabel, SectionAllow, rule) {
			kinds[w.Kind] = true
		}
		if !kinds[WarnDanglingFlag] || !kinds[WarnCoveredByAllow] {
			t.Errorf("after %s, warning kinds = %v, want dangling flag and covered by allow", want, kinds)
		}
	}
}

func TestPatternQuotesAmbiguousTokens(t *testing.T) {
	cases := []struct {
		Name   string
		Tokens []string
		Want   string
	}{
		{"plain tokens stay bare", []string{"git", "status", "-n"}, "[git, status, -n]"},
		{"a token with a space is quoted", []string{"git status"}, `["git status"]`},
		{"a token with a comma is quoted", []string{"a,b", "c"}, `["a,b", c]`},
		{"an empty token is visible", []string{"git", ""}, `[git, ""]`},
		{"a quote is escaped", []string{`a"b`}, `["a\"b"]`},
	}

	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			rule := NewRule(KindPrefix, test.Tokens, "")
			if got := rule.Pattern(); got != test.Want {
				t.Errorf("Pattern() = %s, want %s", got, test.Want)
			}
		})
	}
}

type printableTokenTest struct {
	Name  string
	Token string
	Want  string
}

var printableTokenTests = []printableTokenTest{
	{Name: "a terminal escape is quoted", Token: "a\x1bc", Want: `["a\x1bc"]`},
	{Name: "a bell is quoted", Token: "a\a", Want: `["a\a"]`},
	{Name: "a carriage return is quoted", Token: "a\rb", Want: `["a\rb"]`},
	{Name: "a delete is quoted", Token: "a\x7f", Want: `["a\x7f"]`},
	{Name: "a C1 control is quoted", Token: "a\u009b", Want: `["a\u009b"]`},
	{Name: "a bidi override is quoted", Token: "a\u202eb", Want: `["a\u202eb"]`},
	{Name: "a no-break space is quoted", Token: "a\u00a0b", Want: `["a\u00a0b"]`},
	{Name: "invalid UTF-8 is quoted", Token: "a\x9b", Want: `["a\x9b"]`},
	{Name: "printable non-ASCII stays bare", Token: "naïve/日本", Want: "[naïve/日本]"},
	{Name: "a written replacement character stays bare", Token: "a\ufffd", Want: "[a\ufffd]"},
	{Name: "a backslash stays bare", Token: `a\b`, Want: `[a\b]`},
}

func TestPatternQuotesUnprintableTokens(t *testing.T) {
	t.Parallel()

	for _, test := range printableTokenTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			rule := NewRule(KindPrefix, []string{test.Token}, "")
			if got := rule.Pattern(); got != test.Want {
				t.Errorf("Pattern() = %q, want %q", got, test.Want)
			}
		})
	}
}
