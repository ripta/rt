package approve

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
)

type yamlTagTest struct {
	Name  string
	Place keyPlace
	Type  reflect.Type
	// Untagged lists the keys the place takes that no struct field decodes.
	Untagged []string
}

var yamlTagTests = []yamlTagTest{
	{Name: "root", Place: placeRoot, Type: reflect.TypeFor[Document](), Untagged: []string{"tests"}},
	{Name: "rule", Place: placeRule, Type: reflect.TypeFor[Rule]()},
	{Name: "sandbox", Place: placeSandbox, Type: reflect.TypeFor[SandboxDef]()},
	{Name: "seatbelt", Place: placeSeatbelt, Type: reflect.TypeFor[SeatbeltDef]()},
}

// yamlKeys lists the keys yaml.v3 decodes into t's fields.
func yamlKeys(t reflect.Type) []string {
	var keys []string

	for field := range t.Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("yaml"), ",")
		if !field.IsExported() || name == "-" {
			continue
		}

		if name == "" {
			name = strings.ToLower(field.Name)
		}

		keys = append(keys, name)
	}

	return keys
}

func sorted(names []string) []string {
	return slices.Sorted(slices.Values(names))
}

// Catches a field added to a rules file type, and so accepted by a version 1 load, that the table
// does not list.
func TestFormatKeysMatchYAMLTags(t *testing.T) {
	t.Parallel()

	for _, test := range yamlTagTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			want := sorted(append(yamlKeys(test.Type), test.Untagged...))
			if got := sorted(keyNames(test.Place)); !slices.Equal(got, want) {
				t.Errorf("table keys = %q, want the YAML tags %q", got, want)
			}
		})
	}
}

// ruleKeyTest is a rule carrying one key, and the error the loader gives it where the key does not
// belong.
type ruleKeyTest struct {
	Name       string
	Rule       string
	SectionErr error
	VersionErr error
}

var ruleKeyTests = []ruleKeyTest{
	{Name: "exact", Rule: `{exact: [make]}`},
	{Name: "prefix", Rule: `{prefix: [make]}`},
	{Name: "wrapper", Rule: `{wrapper: [nice, -n, "19"]}`, SectionErr: ErrWrapperNotOnAllow},
	{Name: "glob", Rule: `{glob: 'make *'}`},
	{Name: "regex", Rule: `{regex: '^make '}`},
	{Name: "as_basename", Rule: `{regex: '^make ', as_basename: true}`},
	{Name: "message", Rule: `{prefix: [make], message: no}`, SectionErr: ErrMessageOnAllow},
	{Name: "permit_unsafe_envs", Rule: `{prefix: [make], permit_unsafe_envs: [PATH]}`, SectionErr: ErrPermitNotOnAllow},
	{Name: "sandbox", Rule: `{prefix: [make], sandbox: go}`, SectionErr: ErrSandboxNotOnPlain, VersionErr: ErrSandboxNeedsV2},
}

var sectionNames = map[ruleSection]string{
	sectionDeny:     "deny",
	sectionAllow:    "allow",
	sectionRestrict: "restrict",
}

func findKey(t *testing.T, place keyPlace, name string) formatKey {
	t.Helper()

	i := slices.IndexFunc(formatKeys, func(k formatKey) bool { return k.place == place && k.name == name })
	if i < 0 {
		t.Fatalf("key %q is not in the table", name)
	}

	return formatKeys[i]
}

// Catches a table entry whose sections or minimum version differ from what validateRule enforces.
func TestFormatKeysMatchRuleLoader(t *testing.T) {
	t.Parallel()

	var probed []string
	for _, test := range ruleKeyTests {
		probed = append(probed, test.Name)
	}

	if got, want := sorted(keyNames(placeRule)), sorted(probed); !slices.Equal(got, want) {
		t.Fatalf("table rule keys = %q, probed keys = %q", got, want)
	}

	for _, test := range ruleKeyTests {
		for section, sectionName := range sectionNames {
			for version := 1; version <= guardedVersion; version++ {
				t.Run(fmt.Sprintf("%s in %s at version %d", test.Name, sectionName, version), func(t *testing.T) {
					t.Parallel()

					key := findKey(t, placeRule, test.Name)
					raw := fmt.Sprintf("version: %d\n%s:\n  - %s\n", version, sectionName, test.Rule)
					_, doc, err := ParseDocument([]byte(raw))

					switch {
					case version < key.minVersion:
						if test.VersionErr == nil || !errors.Is(err, test.VersionErr) {
							t.Errorf("ParseDocument error = %v, want %v", err, test.VersionErr)
						}
					case !slices.Contains(key.sections, section):
						if test.SectionErr == nil || !errors.Is(err, test.SectionErr) {
							t.Errorf("ParseDocument error = %v, want %v", err, test.SectionErr)
						}
					case err != nil:
						t.Errorf("ParseDocument: %v", err)
					case key.isKind:
						rules := slices.Concat(doc.Deny, doc.Allow, doc.Restrict)
						if got := rules[0].Kind(); got != key.kind || got.String() != key.name {
							t.Errorf("rule kind = %v, table kind = %v", got, key.kind)
						}
					}
				})
			}
		}
	}
}

// mappingKeyTest is the body of a rules file that carries one key outside a rule.
type mappingKeyTest struct {
	Name  string
	Place keyPlace
	Body  string
}

const seatbeltBase = `profile: /p.sb, already_sandboxed: run`

var mappingKeyTests = []mappingKeyTest{
	{Name: "version", Place: placeRoot},
	{Name: "mode", Place: placeRoot, Body: `mode: enforce`},
	{Name: "deny", Place: placeRoot, Body: `deny: []`},
	{Name: "allow", Place: placeRoot, Body: `allow: []`},
	{Name: "restrict", Place: placeRoot, Body: `restrict: []`},
	{Name: "sandboxes", Place: placeRoot, Body: `sandboxes: {}`},
	{Name: "tests", Place: placeRoot, Body: `tests: []`},
	{Name: "seatbelt", Place: placeSandbox, Body: `sandboxes: {go: {seatbelt: {` + seatbeltBase + `}}}`},
	{Name: "profile", Place: placeSeatbelt, Body: `sandboxes: {go: {seatbelt: {` + seatbeltBase + `}}}`},
	{Name: "already_sandboxed", Place: placeSeatbelt, Body: `sandboxes: {go: {seatbelt: {` + seatbeltBase + `}}}`},
	{Name: "proxy", Place: placeSeatbelt, Body: `sandboxes: {go: {seatbelt: {` + seatbeltBase + `, proxy: 'http://localhost:3128'}}}`},
	{Name: "params", Place: placeSeatbelt, Body: `sandboxes: {go: {seatbelt: {` + seatbeltBase + `, params: {A: "1"}}}}`},
}

// Catches a table key the loader rejects as unknown, or one whose minimum version differs from the
// loader's. Versions 2 and 3 reject unknown keys, so a load there proves the loader knows the key.
func TestFormatKeysMatchMappingLoader(t *testing.T) {
	t.Parallel()

	for _, place := range []keyPlace{placeRoot, placeSandbox, placeSeatbelt} {
		var probed []string
		for _, test := range mappingKeyTests {
			if test.Place == place {
				probed = append(probed, test.Name)
			}
		}

		if got, want := sorted(keyNames(place)), sorted(probed); !slices.Equal(got, want) {
			t.Fatalf("table keys at place %d = %q, probed keys = %q", place, got, want)
		}
	}

	for _, test := range mappingKeyTests {
		for version := 1; version <= guardedVersion; version++ {
			t.Run(fmt.Sprintf("%s at version %d", test.Name, version), func(t *testing.T) {
				t.Parallel()

				key := findKey(t, test.Place, test.Name)
				_, _, err := ParseDocument(fmt.Appendf(nil, "version: %d\n%s\n", version, test.Body))

				switch {
				case version < key.minVersion:
					if !errors.Is(err, ErrSandboxNeedsV2) {
						t.Errorf("ParseDocument error = %v, want %v", err, ErrSandboxNeedsV2)
					}
				case err != nil:
					t.Errorf("ParseDocument: %v", err)
				}
			})
		}
	}
}

// testKeyTest is a test entry whose one fault is the value of the named key, so the error shows that
// the parser reads the key.
type testKeyTest struct {
	Name    string
	Entry   string
	WantErr string
}

var testKeyTests = []testKeyTest{
	{Name: "command", Entry: `{command: make, expect: run}`, WantErr: "command must be a non-empty list"},
	{Name: "shell", Entry: `{shell: 'echo (', expect: run}`, WantErr: "shell does not parse as Bash"},
	{Name: "cwd", Entry: `{command: [make], cwd: '', expect: run}`, WantErr: "cwd must be a non-empty string"},
	{Name: "env", Entry: `{command: [make], env: 5, expect: run}`, WantErr: "env must be a mapping of strings"},
	{Name: "expect", Entry: `{command: [make], expect: maybe}`, WantErr: `expect "maybe" is not one of`},
	{Name: "sandbox", Entry: `{command: [make], sandbox: '', expect: run}`, WantErr: "sandbox must be a non-empty string"},
}

// Catches a test entry key the table lists and the parser does not read, or the reverse.
func TestFormatKeysMatchTestsParser(t *testing.T) {
	t.Parallel()

	var probed []string
	for _, test := range testKeyTests {
		probed = append(probed, test.Name)
	}

	if got, want := sorted(keyNames(placeTest)), sorted(probed); !slices.Equal(got, want) {
		t.Fatalf("table test keys = %q, probed keys = %q", got, want)
	}

	for _, test := range testKeyTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			if key := findKey(t, placeTest, test.Name); key.minVersion != 0 {
				t.Errorf("minVersion = %d, but the parser reads the key at every version", key.minVersion)
			}

			_, errs := ParseTests([]byte("version: 1\ntests:\n  - " + test.Entry + "\n"))
			if len(errs) != 1 || !strings.Contains(errs[0].Error(), test.WantErr) {
				t.Errorf("ParseTests errors = %v, want only %q", errs, test.WantErr)
			}
		})
	}
}

// Catches a `tests` key that the table lists and ParseTests no longer reads.
func TestFormatKeysTestsSection(t *testing.T) {
	t.Parallel()

	findKey(t, placeRoot, "tests")

	_, errs := ParseTests([]byte("version: 1\ntests: 5\n"))
	if len(errs) != 1 || !strings.Contains(errs[0].Error(), "tests must be a list") {
		t.Errorf("ParseTests errors = %v, want the list error", errs)
	}
}

func TestFormatKeysHaveDescriptions(t *testing.T) {
	t.Parallel()

	for _, key := range formatKeys {
		if strings.TrimSpace(key.desc) == "" {
			t.Errorf("key %q at place %d has no description", key.name, key.place)
		}
	}
}

type versionNameTest struct {
	Name string
	Text func(t *testing.T) string
	// Before is what the text says ahead of the versions.
	Before string
}

var versionNameTests = []versionNameTest{
	{Name: "the version key's description", Text: versionDescription},
	{Name: "ErrUnknownVersion", Text: func(*testing.T) string { return ErrUnknownVersion.Error() }},
	{Name: "the rules reference", Text: plainReference, Before: "declares version: "},
}

func versionDescription(t *testing.T) string {
	t.Helper()

	for _, key := range formatKeys {
		if key.place == placeRoot && key.name == "version" {
			return key.desc
		}
	}

	t.Fatal("the key table has no version key")

	return ""
}

// plainReference is the rules reference on one line, without its backticks.
func plainReference(t *testing.T) string {
	t.Helper()

	return strings.Join(strings.Fields(strings.ReplaceAll(rulesReference(t), "`", "")), " ")
}

// Catches a new version that the text naming the versions does not follow.
func TestAcceptedVersionsAreNamed(t *testing.T) {
	t.Parallel()

	var accepted []string

	for version := range guardedVersion + 3 {
		if _, _, err := ParseDocument(fmt.Appendf(nil, "version: %d\n", version)); err == nil {
			accepted = append(accepted, strconv.Itoa(version))
		}
	}

	if len(accepted) < 2 {
		t.Fatalf("accepted versions = %v, want at least two", accepted)
	}

	last := len(accepted) - 1
	named := strings.Join(accepted[:last], ", ") + ", or " + accepted[last]

	for _, test := range versionNameTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			if text, want := test.Text(t), test.Before+named; !strings.Contains(text, want) {
				t.Errorf("%q does not hold %q", text, want)
			}
		})
	}
}
