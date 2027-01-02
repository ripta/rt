package approve

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// ruleKindKeys are the five mutually exclusive rule-kind keys. Exactly one must
// appear in each allow/deny/restrict entry.
var ruleKindKeys = ruleKinds()

// latestVersion is the newest rules file version cg reads.
const latestVersion = 3

// ruleSection identifies which top-level sequence a rule belongs to. It drives
// the field constraints: message is valid on deny and restrict, permit_unsafe_envs
// only on allow.
type ruleSection int

const (
	sectionDeny ruleSection = iota
	sectionAllow
	sectionRestrict
)

// ParseDocument decodes one approve.yaml layer's bytes into both a yaml.Node
// (retained for later round-trip writes) and a validated, compiled Document.
// Errors carry the offending line; callers wrap them with the file path.
//
// A leading ~ in a rule's first token expands against the process home directory and the system
// user database. The store parses with the home directory it read at load instead.
func ParseDocument(raw []byte) (*yaml.Node, *Document, error) {
	return parseDocument(raw, newTildeEnv(nil, nil))
}

// parseDocument is ParseDocument with the tilde environment supplied, so every parse in one
// session expands with the same home directory.
func parseDocument(raw []byte, env *tildeEnv) (*yaml.Node, *Document, error) {
	var node yaml.Node
	if err := yaml.Unmarshal(raw, &node); err != nil {
		return nil, nil, err
	}

	var doc Document
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, nil, err
	}

	if err := validateDocument(&node, &doc, env); err != nil {
		return nil, nil, err
	}

	return &node, &doc, nil
}

// validateDocument enforces the version and mode, then validates and compiles
// every allow/deny entry. It pairs each typed rule with its source node by
// index so error messages can carry a line number and so the single rule kind
// can be recorded on the typed rule.
//
// Every rule in the document is checked before validateDocument returns, so a
// file with several broken rules reports all of them in one error rather than
// just the first; the version check is the exception, since an unknown schema
// version means the rest of the document cannot be trusted to have decoded
// against the expected shape at all.
func validateDocument(node *yaml.Node, doc *Document, env *tildeEnv) error {
	if doc.Version < 1 || doc.Version > latestVersion {
		return ErrUnknownVersion
	}

	var errs []error

	root := rootMapping(node)

	errs = append(errs, refuseBinaryTags(root)...)

	if doc.Version >= 2 {
		errs = append(errs, strictKeys(root)...)
		errs = append(errs, validateSandboxes(root)...)
	} else if sandboxes := findMapValue(root, "sandboxes"); sandboxes != nil {
		errs = append(errs, fmt.Errorf("line %d: %w", sandboxes.Line, ErrSandboxNeedsV2))
	} else if doc.Sandboxes != nil {
		errs = append(errs, fmt.Errorf("a merge or an alias key brings in sandboxes: %w", ErrSandboxNeedsV2))
	}

	switch doc.Mode {
	case "", ModeEnforce, ModeAllowAll, ModeDenyAll:
	default:
		errs = append(errs, fmt.Errorf("%w: %q", ErrUnknownMode, doc.Mode))
	}

	errs = append(errs, validateEntries(findMapValue(root, "deny"), doc.Deny, sectionDeny, doc.Version, env)...)
	errs = append(errs, validateEntries(findMapValue(root, "allow"), doc.Allow, sectionAllow, doc.Version, env)...)
	errs = append(errs, validateEntries(findMapValue(root, "restrict"), doc.Restrict, sectionRestrict, doc.Version, env)...)

	return errors.Join(errs...)
}

// refuseBinaryTags reports each !!binary value in the document. The decoder would read the encoded
// text, while a JSON Schema in an editor sees only the encoding.
//
// The value of the tests key is left to ParseTests, since a malformed test must not stop a server. A
// value there that the rest of the file names through an alias is still reported.
func refuseBinaryTags(root *yaml.Node) []error {
	if root == nil {
		return nil
	}

	var errs []error

	seen := map[*yaml.Node]bool{}

	for i := 0; i+1 < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]

		errs = append(errs, binaryTagErrors(key, seen)...)
		if resolveAlias(key).Value != "tests" {
			errs = append(errs, binaryTagErrors(value, seen)...)
		}
	}

	return errs
}

// binaryTagErrors reports each !!binary node under n, following aliases. Each node is visited once, so
// a cycle ends and a repeated alias costs no extra work.
func binaryTagErrors(n *yaml.Node, seen map[*yaml.Node]bool) []error {
	n = resolveAlias(n)
	if n == nil || seen[n] {
		return nil
	}
	seen[n] = true

	var errs []error

	if n.ShortTag() == "!!binary" {
		errs = append(errs, fmt.Errorf("line %d: %w", n.Line, ErrBinaryTag))
	}

	for _, child := range n.Content {
		errs = append(errs, binaryTagErrors(child, seen)...)
	}

	return errs
}

// validateEntries validates each entry in a deny, allow, or restrict sequence,
// records its rule kind on the matching typed rule, expands a leading ~ in the first token, and
// compiles glob/regex patterns. seq is the YAML sequence node and may be nil when the key is
// absent. It collects every entry's error rather than stopping at the first, so a
// caller sees every broken rule in the sequence at once; an entry whose
// validateRule fails skips compileRule, since the rule kind compileRule relies
// on was not established.
func validateEntries(seq *yaml.Node, rules []Rule, section ruleSection, version int, env *tildeEnv) []error {
	var errs []error
	for i := range rules {
		var entry *yaml.Node
		if seq != nil && i < len(seq.Content) {
			entry = seq.Content[i]
		}

		if err := validateRule(entry, &rules[i], section, version); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := env.expandRule(&rules[i], section); err != nil {
			line := 0
			if entry != nil {
				line = entry.Line
			}
			errs = append(errs, fmt.Errorf("line %d: %w", line, err))
			continue
		}
		if err := compileRule(&rules[i]); err != nil {
			errs = append(errs, err)
		}
	}

	return errs
}

// validateRule inspects the entry's mapping keys to enforce exactly one rule
// kind and the per-section field constraints, then records the kind on the typed
// rule. Inspecting the node keys distinguishes a present-but-empty value from an
// absent key, which the typed decode alone cannot.
func validateRule(entry *yaml.Node, rule *Rule, section ruleSection, version int) error {
	line := 0
	if entry != nil {
		line = entry.Line
	}

	var kinds []RuleKind
	var hasMessage, hasPermit, hasAsBasename, hasSandbox bool
	if entry != nil && entry.Kind == yaml.MappingNode {
		for k := 0; k+1 < len(entry.Content); k += 2 {
			key := entry.Content[k].Value
			if kind, ok := ruleKindKeys[key]; ok {
				kinds = append(kinds, kind)
				continue
			}
			switch key {
			case "message":
				hasMessage = true
			case "permit_unsafe_envs":
				hasPermit = true
			case "as_basename":
				hasAsBasename = true
			case "sandbox":
				hasSandbox = true
			}
		}
	}

	switch {
	case len(kinds) == 0:
		return fmt.Errorf("line %d: %w", line, ErrNoRuleKind)
	case len(kinds) > 1:
		return fmt.Errorf("line %d: %w", line, ErrMultipleRuleKinds)
	}

	if hasMessage && section == sectionAllow {
		return fmt.Errorf("line %d: %w", line, ErrMessageOnAllow)
	}
	if hasPermit && section != sectionAllow {
		return fmt.Errorf("line %d: %w", line, ErrPermitNotOnAllow)
	}
	if kinds[0] == KindWrapper && section != sectionAllow {
		return fmt.Errorf("line %d: %w", line, ErrWrapperNotOnAllow)
	}
	if hasAsBasename && (kinds[0] == KindExact || kinds[0] == KindPrefix || kinds[0] == KindWrapper) {
		return fmt.Errorf("line %d: %w", line, ErrAsBasenameOnTokens)
	}

	// A version 1 rule can also take sandbox from a merge, which leaves no key of that name.
	if hasSandbox || (version < 2 && rule.Sandbox != "") {
		switch {
		case version < 2:
			return fmt.Errorf("line %d: %w", line, ErrSandboxNeedsV2)
		case section != sectionAllow || kinds[0] == KindWrapper:
			return fmt.Errorf("line %d: %w", line, ErrSandboxNotOnPlain)
		case rule.Sandbox == "":
			return fmt.Errorf("line %d: %w", line, ErrSandboxEmptyName)
		case slices.ContainsFunc(rule.PermitUnsafeEnvs, func(name string) bool { return strings.HasPrefix(name, "DYLD_") }):
			return fmt.Errorf("line %d: %w", line, ErrSandboxWithDYLD)
		}
	}

	rule.kind, rule.version = kinds[0], version
	if rule.kind == KindWrapper {
		if err := lintLoadedRule(rule, version, line); err != nil {
			return err
		}
	}
	if section == sectionAllow && dashFirstToken(rule) {
		return fmt.Errorf("line %d: %w", line, ErrDashFirstToken)
	}

	return nil
}

// dashFirstToken reports whether an exact, prefix, or wrapper rule starts with a
// token that begins with '-'. Such an allow rule is the bypass itself: beside a
// wrapper rule, a command whose first token is the wrapper's flag would be judged
// as if the flag were a program.
func dashFirstToken(rule *Rule) bool {
	tokens := tokensOf(rule)

	return len(tokens) > 0 && strings.HasPrefix(tokens[0], "-")
}

// tokensOf returns the token list of an exact, prefix, or wrapper rule, and nil
// for the pattern kinds.
func tokensOf(rule *Rule) []string {
	switch rule.kind {
	case KindExact:
		return rule.Exact
	case KindPrefix:
		return rule.Prefix
	case KindWrapper:
		return rule.Wrapper
	}

	return nil
}

// compileRule compiles the RE2 pattern backing a glob or regex rule. exact and
// prefix rules need no compilation.
func compileRule(rule *Rule) error {
	switch rule.kind {
	case KindGlob:
		re, err := regexp.Compile(globToRegex(rule.Glob))
		if err != nil {
			return fmt.Errorf("compiling glob %s: %s", quoteText(rule.Glob), plainText(err.Error()))
		}
		rule.compiled = re
	case KindRegex:
		re, err := regexp.Compile(rule.Regex)
		if err != nil {
			return fmt.Errorf("compiling regex %s: %s", quoteText(rule.Regex), plainText(err.Error()))
		}
		rule.compiled = re
	}

	return nil
}

// globToRegex compiles a flat glob to an anchored RE2 pattern: '*' becomes '.*',
// '?' becomes '.', and every other regex metacharacter is escaped. The result
// is anchored at both ends because the prefix kind already covers leading-token
// matching, so a glob matches the whole quoted join.
func globToRegex(glob string) string {
	var b strings.Builder
	b.WriteByte('^')
	for _, r := range glob {
		switch r {
		case '*':
			b.WriteString(".*")
		case '?':
			b.WriteString(".")
		default:
			b.WriteString(regexp.QuoteMeta(string(r)))
		}
	}
	b.WriteByte('$')

	return b.String()
}

// rootMapping returns the root mapping node of a decoded document, or nil if the
// content is not a mapping.
func rootMapping(node *yaml.Node) *yaml.Node {
	n := node
	if n != nil && n.Kind == yaml.DocumentNode {
		if len(n.Content) == 0 {
			return nil
		}
		n = n.Content[0]
	}
	if n == nil || n.Kind != yaml.MappingNode {
		return nil
	}

	return n
}

// findMapValue returns the value node for key in a mapping node, or nil when the
// mapping or key is absent.
func findMapValue(mapping *yaml.Node, key string) *yaml.Node {
	if mapping == nil {
		return nil
	}
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		if mapping.Content[i].Value == key {
			return mapping.Content[i+1]
		}
	}

	return nil
}
