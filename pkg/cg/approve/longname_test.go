package approve

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// longName is far over what a message repeats, and holds '=' so that it is refused as a params key.
var longName = strings.Repeat("n", 10000) + "="

type aliasedNameTest struct {
	Name string
	YAML string
	// Want is the part of each message that leads up to the cut name.
	Want []string
}

// Every use of an alias is a few bytes of the file. A message that repeats the anchor's whole text
// for each one makes the output grow with the product of the two.
var aliasedNameTests = []aliasedNameTest{
	{
		Name: "an unknown key in a version 1 file",
		YAML: "version: 1\ntests:\n  - &a LONG\ndeny:\n  - {? *a : 1, prefix: [make]}\n  - {? *a : 1, prefix: [make]}\n",
		Want: []string{"line 5: unknown key ", "line 6: unknown key "},
	},
	{
		Name: "an alias key that stands for a long name",
		YAML: "version: 2\ntests:\n  - &a LONG\ndeny:\n  - {? *a : 1, prefix: [make]}\n  - {? *a : 1, prefix: [make]}\n",
		Want: []string{"line 5: key *a in a deny rule stands for ", "line 6: key *a in a deny rule stands for "},
	},
	{
		Name: "an already_sandboxed value",
		YAML: "version: 2\ntests:\n  - &a LONG\nsandboxes:\n  go: {seatbelt: {profile: /p.sb, already_sandboxed: *a}}\n",
		Want: []string{"already_sandboxed "},
	},
	{
		Name: "a sandbox name",
		// The merged definition is overridden, so the decoder does not refuse its params first.
		YAML: "version: 2\ntests:\n  - &a LONG\nsandboxes:\n  ? *a\n  : {}\n  <<: [{? *a : {bogus: 1, seatbelt: {params: 5}}}]\n",
		Want: []string{
			`unknown key "bogus" in sandbox `,
			": seatbelt needs a profile path",
			": seatbelt needs already_sandboxed",
			": params must be a mapping",
		},
	},
	{
		Name: "a sandbox name over values that are no mapping",
		YAML: "version: 2\ntests:\n  - &a LONG\n  - &b OTHER\nsandboxes:\n  ? *a\n  : {}\n  ? *b\n  : {}\n  <<: {? *a : 5, ? *b : {seatbelt: 5}}\n",
		Want: []string{" must be a mapping", ": seatbelt must be a mapping"},
	},
	{
		Name: "a params key",
		YAML: "version: 2\ntests:\n  - &a LONG\nsandboxes:\n  go: {seatbelt: {profile: /p.sb, already_sandboxed: run, params: {? *a : x}}}\n",
		Want: []string{`sandbox "go": params key `},
	},
	{
		// The definition is overridden, so the decoder never reads the tag it would refuse.
		Name: "a null params key",
		YAML: "version: 2\ntests:\n  - &a !!null LONG\nsandboxes:\n  go: {}\n  <<: {go: {seatbelt: {profile: /p.sb, already_sandboxed: run, params: {? *a : x}}}}\n",
		Want: []string{`sandbox "go": params key `},
	},
}

func TestMessagesCutALongAliasedName(t *testing.T) {
	t.Parallel()

	for _, test := range aliasedNameTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			raw := []byte(strings.NewReplacer("LONG", longName, "OTHER", "m"+longName).Replace(test.YAML))

			var messages []string
			if _, _, err := ParseDocument(raw); err != nil {
				messages = strings.Split(err.Error(), "\n")
			}
			messages = append(messages, unknownKeys(unknownKeyWarnings(raw))...)

			for _, want := range test.Want {
				found := 0
				for _, message := range messages {
					if strings.Contains(message, want) && strings.Contains(message, `n"... (cut)`) {
						found++
					}
				}
				if found == 0 {
					t.Errorf("no message with %q and a cut name among %d messages", want, len(messages))
				}
			}

			for _, message := range messages {
				if len(message) > 500 {
					t.Errorf("a message is %d bytes long, starting %q", len(message), message[:80])
				}
			}
		})
	}
}

type quoteNameTest struct {
	Name, In, Want string
}

var quoteNameTests = []quoteNameTest{
	{Name: "a short name", In: "mesage", Want: `"mesage"`},
	{Name: "at the limit", In: strings.Repeat("a", maxQuotedName), Want: `"` + strings.Repeat("a", maxQuotedName) + `"`},
	{Name: "one over", In: strings.Repeat("a", maxQuotedName+1), Want: `"` + strings.Repeat("a", maxQuotedName) + `"... (cut)`},
	{
		Name: "a rune across the limit",
		In:   strings.Repeat("a", maxQuotedName-1) + "\u20acz",
		Want: `"` + strings.Repeat("a", maxQuotedName-1) + `"... (cut)`,
	},
	{
		Name: "bytes that never start a rune",
		In:   strings.Repeat("\x80", maxQuotedName*2),
		Want: `"` + strings.Repeat(`\x80`, maxQuotedName-utf8.UTFMax+1) + `"... (cut)`,
	},
}

func TestQuoteName(t *testing.T) {
	t.Parallel()

	for _, test := range quoteNameTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			if got := quoteName(test.In); got != test.Want {
				t.Errorf("quoteName() = %s, want %s", got, test.Want)
			}
		})
	}
}
