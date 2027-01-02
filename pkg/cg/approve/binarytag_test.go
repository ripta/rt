package approve

import (
	"errors"
	"strings"
	"testing"
)

type binaryTagTest struct {
	Name string
	YAML string

	// WantLines are the lines refused, in order. None means the file loads.
	WantLines []string
}

var binaryTagTests = []binaryTagTest{
	{Name: "a rule token", YAML: "version: 1\nallow:\n  - prefix: [!!binary bWFrZQ==]\n", WantLines: []string{"line 3"}},
	{Name: "a mode", YAML: "version: 1\nmode: !!binary ZW5mb3JjZQ==\n", WantLines: []string{"line 2"}},
	{
		Name:      "a sandbox setting",
		YAML:      "version: 2\nsandboxes:\n  go:\n    seatbelt:\n      profile: go.sb\n      already_sandboxed: !!binary cnVu\n",
		WantLines: []string{"line 6"},
	},
	{
		Name:      "a params key",
		YAML:      "version: 2\nsandboxes:\n  go: {seatbelt: {profile: go.sb, already_sandboxed: run, params: {!!binary QQ==: x}}}\n",
		WantLines: []string{"line 3"},
	},
	{Name: "the tag in its long form", YAML: "version: 1\nallow:\n  - prefix: [!<tag:yaml.org,2002:binary> bWFrZQ==]\n", WantLines: []string{"line 3"}},
	{Name: "a key cg ignores in a version 1 file", YAML: "version: 1\nextra: !!binary bWFrZQ==\n", WantLines: []string{"line 2"}},
	{
		Name:      "every one is reported, once each",
		YAML:      "version: 1\ndeny:\n  - prefix: [&a !!binary bWFrZQ==]\n  - prefix: [*a]\nallow:\n  - prefix: [!!binary bHM=]\n",
		WantLines: []string{"line 3", "line 6"},
	},
	{
		Name:      "a value that a rule takes from the tests section",
		YAML:      "version: 1\ntests:\n  - &a !!binary bWFrZQ==\nallow:\n  - prefix: [*a]\n",
		WantLines: []string{"line 3"},
	},

	// A malformed test never stops a server.
	{Name: "a test entry", YAML: "version: 1\ntests:\n  - command: [!!binary bWFrZQ==]\n    expect: run\n"},
	{Name: "the encoded text with no tag", YAML: "version: 1\nallow:\n  - prefix: [bWFrZQ==]\n"},
}

// TestParseDocumentRefusesBinaryTag catches a value that the loader decodes and that an editor's schema
// can only see encoded.
func TestParseDocumentRefusesBinaryTag(t *testing.T) {
	t.Parallel()

	for _, test := range binaryTagTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			_, _, err := ParseDocument([]byte(test.YAML))
			if len(test.WantLines) == 0 {
				if err != nil {
					t.Fatalf("ParseDocument() error = %v, want the file to load", err)
				}

				return
			}

			if !errors.Is(err, ErrBinaryTag) {
				t.Fatalf("ParseDocument() error = %v, want %v", err, ErrBinaryTag)
			}

			var got []string
			for _, line := range strings.Split(err.Error(), "\n") {
				if strings.Contains(line, ErrBinaryTag.Error()) {
					got = append(got, strings.SplitN(line, ":", 2)[0])
				}
			}

			if strings.Join(got, ", ") != strings.Join(test.WantLines, ", ") {
				t.Errorf("refused %q, want %q", got, test.WantLines)
			}
		})
	}
}

func TestParseTestsRefusesBinaryTag(t *testing.T) {
	t.Parallel()

	entries, errs := ParseTests([]byte("version: 1\ntests:\n  - command: [!!binary bWFrZQ==]\n    expect: run\n  - command: [ls]\n    expect: run\n"))

	if len(errs) != 1 || !errors.Is(errs[0], ErrBinaryTag) || !strings.HasPrefix(errs[0].Error(), "line 3: ") {
		t.Errorf("ParseTests() errors = %v, want one %v at line 3", errs, ErrBinaryTag)
	}

	if len(entries) != 1 {
		t.Errorf("ParseTests() kept %d entries, want the one without the tag", len(entries))
	}
}
