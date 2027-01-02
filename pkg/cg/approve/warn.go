package approve

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// WarningKind classifies a warning about a rules file. Warnings never stop a file from loading.
type WarningKind int

const (
	// WarnDanglingFlag marks a wrapper rule that ends on a bare flag, which may be
	// waiting for a value the wrapper then reads from the inner command.
	WarnDanglingFlag WarningKind = iota
	// WarnDashFirstToken marks a deny or restrict rule whose first token starts with '-'.
	WarnDashFirstToken
	// WarnCoveredByAllow marks a wrapper rule that a prefix allow makes pointless.
	WarnCoveredByAllow
	// WarnDeadByDeny marks a wrapper rule that a deny rule makes dead.
	WarnDeadByDeny
	// WarnInertRule marks an allow rule whose ~user cannot be resolved on this machine. It
	// matches no command, so a command it was meant to allow prompts.
	WarnInertRule
	// WarnShadowedProjectFile marks a project rules file that exists but never loads, because an
	// earlier candidate does. An edit to it has no effect.
	WarnShadowedProjectFile
	// WarnUnknownKey marks a key of a version 1 file that cg does not know. The loader ignores it, so
	// a misspelled key loses its setting in silence.
	WarnUnknownKey
)

// Warning is one non-fatal finding about a rule, a pair of rules, or a rules file.
type Warning struct {
	Kind    WarningKind
	Message string
}

// Warnings reports every warning for the merged ruleset: the findings about single
// rules, then the findings that need the merged view. Built-in deny rules take
// part in both.
func (rs *Ruleset) Warnings() []Warning {
	out := ruleWarnings("deny", rs.Deny)
	out = append(out, ruleWarnings("allow", rs.Allow)...)
	out = append(out, ruleWarnings("restrict", rs.Restrict)...)

	return append(out, rs.coverageWarnings()...)
}

// Warnings reports the warnings of the live ruleset, which includes rules a
// remember added since load.
//
// The merged ruleset carries no layer provenance, so the inert-rule findings come from the layers
// and name their file.
func (s *Store) Warnings() []Warning {
	out := s.Ruleset().Warnings()

	s.mu.Lock()
	defer s.mu.Unlock()

	for _, layer := range []Layer{s.Global, s.Project} {
		if layer.Doc != nil {
			out = append(out, inertWarnings(layer.Doc.Allow, layer.Path+": ")...)
		}
	}

	return out
}

// versionHeader is the one field of a rules file that the unknown-key check decodes.
type versionHeader struct {
	Version int `yaml:"version"`
}

// unknownKeyWarnings reports each key of a version 1 file that cg does not know, among the root keys
// and the rule keys. Later versions refuse such a key at load.
//
// It reads the file's bytes and not the loaded document, so it also reports on a file that fails to
// load, where a misspelled key may be the cause. Aliases and merges are followed, since a key that
// arrives through one is ignored too. A mapping that several rules share is reported once.
func unknownKeyWarnings(raw []byte) []Warning {
	var node yaml.Node
	if err := yaml.Unmarshal(raw, &node); err != nil {
		return nil
	}

	root := rootMapping(&node)
	if root == nil {
		return nil
	}

	// The decoder reads the version as the loader does, such as 1.5 as 1.
	var header versionHeader
	if err := node.Decode(&header); err != nil || header.Version != 1 {
		return nil
	}

	var out []Warning

	check := func(key *yaml.Node, where string, known func(string) bool) (string, bool) {
		var name string
		if err := key.Decode(&name); err != nil {
			return "", false
		}

		if !known(name) {
			out = append(out, Warning{
				Kind: WarnUnknownKey,
				Message: fmt.Sprintf("line %d: unknown key %s in %s. cg ignores it in a version 1 file, so it has no effect",
					key.Line, quoteName(name), where),
			})
		}

		return name, true
	}

	isRootKey, isRuleKey := isKeyOf(placeRoot), isKeyOf(placeRule)
	sections := map[string][]*yaml.Node{}

	walkMapping(root, map[*yaml.Node]bool{}, func(key, value *yaml.Node) {
		if name, ok := check(key, "the rules file", isRootKey); ok {
			sections[name] = append(sections[name], value)
		}
	})

	seen := map[*yaml.Node]bool{}

	for _, section := range ruleSectionNames {
		for _, rule := range sectionRules(sections[section.key], seen) {
			walkMapping(rule, seen, func(key, _ *yaml.Node) { check(key, section.noun, isRuleKey) })
		}
	}

	return out
}

// sectionRules lists the entries of the sequences among a section key's values. A sequence already in
// seen is skipped. Many merged mappings may name one sequence, and listing it for each would cost the
// product of the two counts.
func sectionRules(values []*yaml.Node, seen map[*yaml.Node]bool) []*yaml.Node {
	var rules []*yaml.Node

	for _, value := range values {
		seq := resolveAlias(value)
		if seq.Kind != yaml.SequenceNode || seen[seq] {
			continue
		}
		seen[seq] = true

		rules = append(rules, seq.Content...)
	}

	return rules
}

// shadowedFileWarning reports the project candidates that exist but are ignored. Only the first
// candidate that exists loads, so an edit to a shadowed file does nothing, even after a restart.
func shadowedFileWarning(files []RuleFile) (Warning, bool) {
	var loaded string
	var ignored []string

	for _, file := range files {
		switch file.State {
		case RuleFileLoaded:
			loaded = file.Path
		case RuleFileShadowed:
			ignored = append(ignored, file.Path)
		}
	}

	if len(ignored) == 0 {
		return Warning{}, false
	}

	return Warning{
		Kind: WarnShadowedProjectFile,
		Message: fmt.Sprintf("more than one project rules file exists. Only the first one found loads: %s loads, and %s ignored",
			loaded, joinIgnored(ignored)),
	}, true
}

// joinIgnored lists paths for a sentence that ends in "ignored".
func joinIgnored(paths []string) string {
	if len(paths) == 1 {
		return paths[0] + " is"
	}

	return strings.Join(paths, ", ") + " are"
}

// documentWarnings reports the findings about single rules in one layer. They
// need no merged view, so a layer can be checked alone.
func documentWarnings(doc *Document) []Warning {
	if doc == nil {
		return nil
	}

	out := ruleWarnings("deny", doc.Deny)
	out = append(out, ruleWarnings("allow", doc.Allow)...)
	out = append(out, ruleWarnings("restrict", doc.Restrict)...)

	return append(out, inertWarnings(doc.Allow, "")...)
}

// inertWarnings reports each allow rule whose ~user could not be resolved. prefix leads the
// message when the caller does not already name the layer file.
func inertWarnings(rules []Rule, prefix string) []Warning {
	var out []Warning

	for i := range rules {
		if !rules[i].inert {
			continue
		}

		out = append(out, Warning{
			Kind: WarnInertRule,
			Message: fmt.Sprintf("%sallow %s matches no command, so it never allows anything: %s",
				prefix, labelRule(&rules[i]), rules[i].inertReason),
		})
	}

	return out
}

// ruleWarnings reports the findings about single rules in one section. Allow rules skip the
// dash check because the loader already rejects them.
func ruleWarnings(section string, rules []Rule) []Warning {
	var out []Warning

	for i := range rules {
		rule := &rules[i]
		label := section + " " + labelRule(rule)

		switch {
		case rule.kind == KindWrapper:
			out = append(out, wrapperWarnings(rule, label)...)
		case section != "allow" && (rule.kind == KindExact || rule.kind == KindPrefix) && dashFirstToken(rule):
			out = append(out, Warning{
				Kind: WarnDashFirstToken,
				Message: fmt.Sprintf("%s starts with '-', so it can never match a command's program. "+
					"A command whose first token starts with '-' is never judged on its own.", label),
			})
		}
	}

	return out
}

// wrapperWarnings reports the findings that depend only on a wrapper rule's own tokens.
func wrapperWarnings(rule *Rule, label string) []Warning {
	var out []Warning

	tokens := rule.Wrapper
	if len(tokens) == 0 {
		return nil
	}

	if danglingFlag(tokens[len(tokens)-1]) {
		out = append(out, Warning{
			Kind: WarnDanglingFlag,
			Message: fmt.Sprintf("%s ends on a bare flag. If the flag takes a value, the wrapper reads the "+
				"inner command's first token as that value, and cg judges a different command than the one that "+
				"runs. A rule ending in a boolean flag, such as [caffeinate, -i], also warns. Appending -- "+
				"changes what the rule matches, so it does not silence this warning.", label),
		})
	}

	return out
}

// danglingFlag reports whether a wrapper rule's last token is a bare flag: exactly
// -X for one character other than '-', or --word with no '='. A flag that carries
// its value, such as -n19 or --user=bob, and the -- separator are not bare.
func danglingFlag(token string) bool {
	switch {
	case len(token) == 2:
		return token[0] == '-' && token[1] != '-'
	case strings.HasPrefix(token, "--"):
		return len(token) > 2 && !strings.Contains(token, "=")
	}

	return false
}

// coverageWarnings reports the wrapper rules that a prefix allow or a prefix deny
// covers. Only these findings need the merged view.
func (rs *Ruleset) coverageWarnings() []Warning {
	var out []Warning

	for i := range rs.Allow {
		wrapper := &rs.Allow[i]
		if wrapper.kind != KindWrapper {
			continue
		}

		for j := range rs.Allow {
			if w, ok := coveredByAllowWarning(&rs.Allow[j], wrapper); ok {
				out = append(out, w)
			}
		}

		for j := range rs.Deny {
			if w, ok := deadByDenyWarning(&rs.Deny[j], wrapper); ok {
				out = append(out, w)
			}
		}
	}

	return out
}

// coveredByAllowWarning reports a wrapper rule that a prefix allow makes pointless.
func coveredByAllowWarning(cover, wrapper *Rule) (Warning, bool) {
	if cover.kind != KindPrefix || !tokensCover(cover, wrapper) {
		return Warning{}, false
	}

	return Warning{
		Kind: WarnCoveredByAllow,
		Message: fmt.Sprintf("allow %s covers every command %s matches, so it decides only "+
			"when the inner command has no rule of its own. A rule that matches the inner command "+
			"outranks the prefix. Narrow the prefix rule or remove it to have the wrapper rule "+
			"judge every inner command.", labelRule(cover), "allow "+labelRule(wrapper)),
	}, true
}

// deadByDenyWarning reports a wrapper rule that a prefix deny makes dead.
func deadByDenyWarning(cover, wrapper *Rule) (Warning, bool) {
	if cover.kind != KindPrefix || !tokensCover(cover, wrapper) {
		return Warning{}, false
	}

	return Warning{
		Kind: WarnDeadByDeny,
		Message: fmt.Sprintf("deny %s refuses every command %s matches, so the "+
			"wrapper rule is dead.", labelRule(cover), "allow "+labelRule(wrapper)),
	}, true
}

// tokensCover reports whether the cover rule's tokens are a leading prefix of the
// wrapper rule's tokens, equal length included. The first token compares by basename
// when the two differ in shape, because remember writes path-form rules and people
// write bare-name wrapper rules. The rest compare byte-exact.
func tokensCover(cover, wrapper *Rule) bool {
	if cover.inert || wrapper.inert {
		return false
	}

	c, w := compareTokens(cover), compareTokens(wrapper)
	if len(c) == 0 || len(c) > len(w) {
		return false
	}

	if hasPathSeparator(c[0]) == hasPathSeparator(w[0]) {
		if c[0] != w[0] {
			return false
		}
	} else if filepath.Base(c[0]) != filepath.Base(w[0]) {
		return false
	}

	for i := 1; i < len(c); i++ {
		if c[i] != w[i] {
			return false
		}
	}

	return true
}

// compareTokens returns the tokens a rule matches by: the load-resolved ones when the
// rule was compiled, otherwise the tokens as written.
func compareTokens(rule *Rule) []string {
	if rule.cmpArgv != nil {
		return rule.cmpArgv
	}

	return tokensOf(rule)
}

// describeRule renders a rule as its kind and pattern, such as `wrapper [nice, -n, 19]`.
func describeRule(rule *Rule) string {
	pattern := rule.Pattern()
	if pattern == "" {
		return "rule"
	}

	return rule.kind.String() + " " + pattern
}

// labelRule is describeRule for a message, which cuts a long rule. Many rules may share one long value
// through an alias, and a message names the rule to find it, not to copy it.
func labelRule(rule *Rule) string {
	short, wasCut := *rule, false

	cut := func(text string) string {
		kept := cutBytes(text, maxQuotedText)
		wasCut = wasCut || len(kept) < len(text)

		return kept
	}

	// The tokens are cut before they are rendered, so no copy of the whole value is made.
	cutTokens := func(tokens []string) []string {
		var kept []string

		for size := 0; len(kept) < len(tokens); {
			if size > maxQuotedText {
				wasCut = true

				break
			}

			token := cut(tokens[len(kept)])
			kept, size = append(kept, token), size+len(token)+1
		}

		return kept
	}

	short.Exact, short.Prefix, short.Wrapper = cutTokens(rule.Exact), cutTokens(rule.Prefix), cutTokens(rule.Wrapper)
	short.Glob, short.Regex = cut(rule.Glob), cut(rule.Regex)

	label := cut(describeRule(&short))
	if wasCut {
		return label + cutMark
	}

	return label
}

// Pattern renders the pattern side of a rule: the argv tokens for exact, prefix, and wrapper
// rules, and the quoted pattern string for glob and regex rules.
func (r *Rule) Pattern() string {
	switch r.kind {
	case KindExact:
		return renderTokens(r.Exact)
	case KindPrefix:
		return renderTokens(r.Prefix)
	case KindWrapper:
		return renderTokens(r.Wrapper)
	case KindGlob:
		return fmt.Sprintf("%q", r.Glob)
	case KindRegex:
		return fmt.Sprintf("%q", r.Regex)
	}

	return ""
}

// renderTokens renders argv tokens as a bracketed list. A token that is empty, or holds a space, a
// comma, a bracket, or a quote, is shown quoted, so `[git status]` as one token never reads as two.
//
// So is a token that is not plainly printable. A rules file may come with a cloned repository, and a
// raw control character in it would reach the terminal.
func renderTokens(tokens []string) string {
	parts := make([]string, len(tokens))
	for i, token := range tokens {
		parts[i] = token
		if token == "" || strings.ContainsAny(token, " ,[]\"'") || !printable(token) {
			parts[i] = strconv.Quote(token)
		}
	}

	return "[" + strings.Join(parts, ", ") + "]"
}

// printable reports whether s is valid UTF-8 that holds only printable characters. The only space it
// takes is the ASCII one.
func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsPrint(r) })
}

const (
	// maxQuotedName is far over the length of any real key or sandbox name.
	maxQuotedName = 128

	// maxQuotedText is over the length of any real path, and of nearly any real rule.
	maxQuotedText = 1024

	// cutMark follows text that a message cut short.
	cutMark = "... (cut)"
)

// quoteName quotes a key, name, or value of a rules file for a message, and cuts an over-long one.
func quoteName(s string) string { return quoteCut(s, maxQuotedName) }

// quoteText is quoteName for text that is rightly longer than a name, such as a path or a pattern.
func quoteText(s string) string { return quoteCut(s, maxQuotedText) }

// quoteCut quotes s, cut to at most max bytes.
//
// An alias repeats its anchor's whole text wherever it is used, at a few bytes a use. A message that
// repeated it in full would let a small file print output far larger than itself.
func quoteCut(s string, max int) string {
	if len(s) <= max {
		return strconv.Quote(s)
	}

	return strconv.Quote(cutBytes(s, max)) + cutMark
}

// plainText returns text for a message as it is when it is short and printable, and quoted otherwise.
func plainText(s string) string {
	if len(s) <= maxQuotedText && printable(s) {
		return s
	}

	return quoteText(s)
}

// CutText cuts text that a caller prints to the length that the package's own messages keep.
func CutText(s string) string {
	if len(s) <= maxQuotedText {
		return s
	}

	return cutBytes(s, maxQuotedText) + cutMark
}

// cutBytes returns at most max bytes of s, and does not split a character.
func cutBytes(s string, max int) string {
	if len(s) <= max {
		return s
	}

	// A rune is at most utf8.UTFMax bytes, which bounds the search in a string that is not UTF-8.
	cut := max
	for cut > max-utf8.UTFMax+1 && !utf8.RuneStart(s[cut]) {
		cut--
	}

	return s[:cut]
}

// WarningMessages reduces warnings to their text, for the output formats that show only the text.
// It returns nil for no warnings.
func WarningMessages(warnings []Warning) []string {
	var out []string
	for _, w := range warnings {
		out = append(out, w.Message)
	}

	return out
}
