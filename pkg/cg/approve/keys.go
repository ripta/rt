package approve

import "slices"

// keyPlace is the kind of mapping a rules file key sits in.
type keyPlace int

const (
	placeRoot keyPlace = iota
	placeRule
	placeSandbox
	placeSeatbelt
	placeTest
)

// formatKey is one key of the rules file format.
type formatKey struct {
	name  string
	place keyPlace

	// desc is user-facing text, such as what an editor shows on hover.
	desc string

	// minVersion is the first file version that takes the key, and zero means every version.
	minVersion int

	// sections lists the sequences that take a rule key. It is nil in every other place.
	sections []ruleSection

	// isKind marks the rule-kind keys, of which a rule takes exactly one. kind is set only with it.
	isKind bool
	kind   RuleKind
}

// ruleSectionName is the key of a rule sequence, and how a message names one of its rules.
type ruleSectionName struct {
	key, noun string
	section   ruleSection
}

// ruleSectionNames is in the order that decides which rule a shared mapping is reported under.
var ruleSectionNames = []ruleSectionName{
	{key: "deny", noun: "a deny rule", section: sectionDeny},
	{key: "allow", noun: "an allow rule", section: sectionAllow},
	{key: "restrict", noun: "a restrict rule", section: sectionRestrict},
}

var (
	allSections    = []ruleSection{sectionDeny, sectionAllow, sectionRestrict}
	allowSection   = []ruleSection{sectionAllow}
	refuseSections = []ruleSection{sectionDeny, sectionRestrict}
)

// formatKeys lists every key of the format.
//
// A key the loader or the tests parser is to know has to be listed here, since their unknown-key
// checks read this table.
//
// The field rules of each section stay in validateRule, and a test keeps the two in step.
var formatKeys = []formatKey{
	{name: "version", place: placeRoot,
		desc: "Rules format version: 1, 2, or 3. Sandboxes need 2, and a wrapper rule on a guarded program needs 3."},
	{name: "mode", place: placeRoot,
		desc: "enforce, the default, applies the rules and prompts when none match. allow-all ignores deny, restrict, and env checks but keeps sandboxes, and deny-all refuses every command."},
	{name: "deny", place: placeRoot,
		desc: "Rules that refuse a command. A deny match wins over every allow and restrict rule."},
	{name: "allow", place: placeRoot,
		desc: "Rules that run a command without a prompt. The most specific matching rule decides."},
	{name: "restrict", place: placeRoot,
		desc: "Rules that refuse a command they match, unless an allow rule also matches it. They do not prompt."},
	{name: "sandboxes", place: placeRoot, minVersion: 2,
		desc: "Named sandboxes that allow rules refer to with their sandbox key. Needs version 2 or later."},
	{name: "tests", place: placeRoot,
		desc: "Commands and the verdict this file should give each. cg lint and cg_check check them, and they never stop the server from loading."},

	{name: "exact", place: placeRule, sections: allSections, isKind: true, kind: KindExact,
		desc: "Matches the whole command, token for token. A bare first token matches the program name, and a path pins the executable."},
	{name: "prefix", place: placeRule, sections: allSections, isKind: true, kind: KindPrefix,
		desc: "Matches a command that starts with these tokens. A bare first token matches the program name, and a path pins the executable."},
	{name: "wrapper", place: placeRule, sections: allowSection, isKind: true, kind: KindWrapper,
		desc: "Tokens that make a program run the rest of its arguments as a command, such as [nice, -n, \"19\"]. That command must be allowed on its own."},
	{name: "glob", place: placeRule, sections: allSections, isKind: true, kind: KindGlob,
		desc: "Matches the whole quoted command line, where * is any text and ? is one character. The line starts with the program's full path."},
	{name: "regex", place: placeRule, sections: allSections, isKind: true, kind: KindRegex,
		desc: "RE2 regular expression matched against the quoted command line, which starts with the program's full path. Without ^ it can match anywhere."},
	{name: "as_basename", place: placeRule, sections: allSections,
		desc: "Matches a glob or regex against the program's name instead of its full path. Not valid on other rules."},
	{name: "message", place: placeRule, sections: refuseSections,
		desc: "Text shown when this rule refuses a command."},
	{name: "permit_unsafe_envs", place: placeRule, sections: allowSection,
		desc: "Environment variables, such as PATH, that the caller may set although cg would otherwise refuse them."},
	{name: "sandbox", place: placeRule, sections: allowSection, minVersion: 2,
		desc: "Name of a sandbox, defined in the sandboxes section, that the command runs in. Not valid on a wrapper rule."},

	{name: "seatbelt", place: placeSandbox, minVersion: 2,
		desc: "The macOS Seatbelt settings of this sandbox. A platform with no block refuses to run the command."},

	{name: "profile", place: placeSeatbelt, minVersion: 2,
		desc: "Path to the Seatbelt profile. A relative path works only in a project file, and resolves against the project root."},
	{name: "already_sandboxed", place: placeSeatbelt, minVersion: 2,
		desc: "What to do when cg already runs inside a sandbox: run without the profile, refuse, or ask."},
	{name: "proxy", place: placeSeatbelt, minVersion: 2,
		desc: "Proxy URL for the sandboxed command, set in HTTP_PROXY, HTTPS_PROXY, and their lowercase forms. NO_PROXY is set for loopback."},
	{name: "params", place: placeSeatbelt, minVersion: 2,
		desc: "Extra parameters passed to the profile with -D. Each value must be a string, and HOME and PROJECT_PATH are reserved."},

	{name: "command", place: placeTest,
		desc: "The command to judge, as a list of arguments. A test takes command or shell, not both."},
	{name: "shell", place: placeTest,
		desc: "A Bash string of at most 4096 bytes. Every command it runs is judged."},
	{name: "cwd", place: placeTest,
		desc: "Directory the command resolves against. It defaults to the project root, and a relative path joins it."},
	{name: "env", place: placeTest,
		desc: "Environment variables the call sets, as a mapping of strings. Dangerous names are checked as on a real call."},
	{name: "expect", place: placeTest,
		desc: "The verdict the file should give: run, refuse, or prompt."},
	{name: "sandbox", place: placeTest,
		desc: "Sandbox that a test expecting run should use. Leave it out when the command runs with none."},
}

// keyNames lists the names of the keys valid at place, in table order.
func keyNames(place keyPlace) []string {
	var names []string

	for _, key := range formatKeys {
		if key.place == place {
			names = append(names, key.name)
		}
	}

	return names
}

// isKeyOf returns a predicate for whether a name is a key at place.
func isKeyOf(place keyPlace) func(string) bool {
	names := keyNames(place)

	return func(name string) bool { return slices.Contains(names, name) }
}

func ruleKinds() map[string]RuleKind {
	kinds := map[string]RuleKind{}

	for _, key := range formatKeys {
		if key.isKind {
			kinds[key.name] = key.kind
		}
	}

	return kinds
}
