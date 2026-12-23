package approve

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Section names one of the three rule sequences of a rules file. Its value is the YAML key.
type Section string

const (
	SectionDeny     Section = "deny"
	SectionAllow    Section = "allow"
	SectionRestrict Section = "restrict"
)

// sections lists every section in the order a lister reports them.
var sections = []Section{SectionDeny, SectionAllow, SectionRestrict}

// ParseSection reads a section name.
func ParseSection(name string) (Section, error) {
	for _, section := range sections {
		if string(section) == name {
			return section, nil
		}
	}

	return "", fmt.Errorf("unknown section %q (expected deny, allow, or restrict)", name)
}

func (s Section) internal() ruleSection {
	switch s {
	case SectionDeny:
		return sectionDeny
	case SectionRestrict:
		return sectionRestrict
	}

	return sectionAllow
}

// Outcome says what a write did.
type Outcome string

const (
	OutcomeAdded     Outcome = "added"
	OutcomeUnchanged Outcome = "unchanged"
	OutcomeReplaced  Outcome = "replaced"
	OutcomeRemoved   Outcome = "removed"
)

// WriteResult reports a write. Path is the absolute path of the rules file the write targeted,
// whether or not it changed. Count is how many existing entries a replace swapped out or a remove
// deleted, and is zero for an add.
type WriteResult struct {
	Outcome Outcome
	Path    string
	Count   int
}

// AddOptions parameterizes Add.
type AddOptions struct {
	// Replace swaps every entry that shares the new rule's kind and payload for the new rule, in
	// one write, when any of them differs from it in another field. Without it such an entry is a
	// conflict.
	Replace bool

	// Strategy says how the write reconciles with the file on disk. A one-shot caller uses
	// WriteFresh.
	Strategy WriteStrategy
}

// Errors a generic write reports, matched with errors.Is.
var (
	// ErrBuiltinRule reports an attempt to write the built-in layer. Its rules are compiled in.
	ErrBuiltinRule = errors.New("built-in rules are compiled in and cannot be added or removed")
	// ErrRuleNotFound reports that a remove matched nothing. The error is a *RuleNotFoundError.
	ErrRuleNotFound = errors.New("rule not found")
	// ErrRuleConflict reports an add that meets a rule with the same kind and payload but different
	// fields. The error is a *RuleConflictError.
	ErrRuleConflict = errors.New("a rule with that kind and payload exists with different fields")
)

// ErrInvalidRule reports a write refused for the content of the rule: the loader's per-section
// field rules, an empty token, or a rendered file that no longer loads, such as a sandbox the file
// does not define. An I/O failure is not one. Match it with errors.Is.
var ErrInvalidRule = errors.New("invalid rule")

// invalidRuleError wraps a rejection of a rule's content so errors.Is matches ErrInvalidRule and
// the loader's own sentinel both.
type invalidRuleError struct{ Err error }

func (e *invalidRuleError) Error() string { return e.Err.Error() }

func (e *invalidRuleError) Unwrap() error { return e.Err }

func (e *invalidRuleError) Is(target error) bool { return target == ErrInvalidRule }

// ErrEmptyToken reports an authored exact, prefix, or wrapper rule with an empty token. An empty
// token names no program or argument, so the rule could only be a mistake.
var ErrEmptyToken = errors.New("a rule token must not be empty")

// RuleLocation is a place a rule exists, for the hint a failed remove gives. It is part of the
// versioned `cg rule` JSON, so a rename of a JSON tag, a section string, or a layer label is a
// breaking change.
type RuleLocation struct {
	Layer   string  `json:"layer"`
	Section Section `json:"section"`
}

func (l RuleLocation) String() string {
	if l.Layer == BuiltinLayerLabel {
		return "built-in " + string(l.Section)
	}

	return l.Layer + " " + string(l.Section)
}

// RuleNotFoundError is a remove that matched no entry. Elsewhere lists where the same kind and
// payload exist instead, so a mistargeted remove can say where to aim.
type RuleNotFoundError struct {
	Layer     string
	Section   Section
	Path      string
	Rule      string
	Elsewhere []RuleLocation
}

func (e *RuleNotFoundError) Error() string {
	msg := fmt.Sprintf("no %s rule %s in the %s rules %s", e.Section, e.Rule, e.Layer, e.Path)
	if len(e.Elsewhere) == 0 {
		return msg
	}

	places := make([]string, len(e.Elsewhere))
	for i, loc := range e.Elsewhere {
		places[i] = loc.String()
	}

	return msg + "; the same rule is in: " + strings.Join(places, ", ")
}

func (e *RuleNotFoundError) Is(target error) bool { return target == ErrRuleNotFound }

// RuleConflictError is an add that would silently change an existing rule. Existing is the first
// entry that differs from the new rule.
type RuleConflictError struct {
	Layer    string
	Section  Section
	Path     string
	Existing Rule
}

func (e *RuleConflictError) Error() string {
	return fmt.Sprintf("the %s %s rules %s already hold %s with different fields (%s)",
		e.Layer, e.Section, e.Path, describeRule(&e.Existing), describeFields(&e.Existing))
}

func (e *RuleConflictError) Is(target error) bool { return target == ErrRuleConflict }

// describeFields renders the non-identity fields of a rule, or "no other fields".
func describeFields(r *Rule) string {
	var parts []string
	if r.Message != "" {
		parts = append(parts, fmt.Sprintf("message %q", r.Message))
	}
	if r.AsBasename {
		parts = append(parts, "as_basename")
	}
	if len(r.PermitUnsafeEnvs) > 0 {
		parts = append(parts, "permit_unsafe_envs "+strings.Join(r.PermitUnsafeEnvs, ", "))
	}
	if r.Sandbox != "" {
		parts = append(parts, fmt.Sprintf("sandbox %q", r.Sandbox))
	}
	if len(parts) == 0 {
		return "no other fields"
	}

	return strings.Join(parts, ", ")
}

// NewRule builds a rule of a kind. tokens is the payload of an exact, prefix, or wrapper rule, and
// pattern the payload of a glob or regex rule. The caller sets Message, AsBasename,
// PermitUnsafeEnvs, and Sandbox on the result as the rule needs.
func NewRule(kind RuleKind, tokens []string, pattern string) Rule {
	rule := Rule{kind: kind}

	switch kind {
	case KindExact:
		rule.Exact = slices.Clone(tokens)
	case KindPrefix:
		rule.Prefix = slices.Clone(tokens)
	case KindWrapper:
		rule.Wrapper = slices.Clone(tokens)
	case KindGlob:
		rule.Glob = pattern
	case KindRegex:
		rule.Regex = pattern
	}

	return rule
}

// ListedRule is one rule of one layer and section.
type ListedRule struct {
	Layer   string
	Section Section
	Rule    Rule
}

// LayerPath returns the absolute path of the rules file a write to the layer targets, or the empty
// string for a layer that is not a file.
func (s *Store) LayerPath(layer string) string {
	t, err := s.writableTarget(layer)
	if err != nil {
		return ""
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	abs, err := filepath.Abs(t.layer.Path)
	if err != nil {
		return t.layer.Path
	}

	return abs
}

// ListRules lists every rule the store loaded: the built-in deny set, then the global file, then the
// project file. Within a layer the sections come in the order deny, allow, restrict, and a section's
// rules keep the order of their file. The list reflects the load, plus any write this store made.
func (s *Store) ListRules() []ListedRule {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []ListedRule

	for _, rule := range builtinDenyRules() {
		out = append(out, ListedRule{Layer: BuiltinLayerLabel, Section: SectionDeny, Rule: rule})
	}

	for _, t := range []layerTarget{s.target(GlobalLayerLabel), s.target(ProjectLayerLabel)} {
		if t.layer.Doc == nil {
			continue
		}

		for _, section := range sections {
			for _, rule := range docSection(t.layer.Doc, section) {
				out = append(out, ListedRule{Layer: t.name, Section: section, Rule: rule})
			}
		}
	}

	return out
}

func docSection(doc *Document, section Section) []Rule {
	switch section {
	case SectionDeny:
		return doc.Deny
	case SectionRestrict:
		return doc.Restrict
	}

	return doc.Allow
}

// layerTarget is a writable layer: its label, the store's copy of it, and its rank.
type layerTarget struct {
	name  string
	layer *Layer
	kind  ruleLayer
}

// target resolves a layer label the caller already checked.
func (s *Store) target(name string) layerTarget {
	if name == GlobalLayerLabel {
		return layerTarget{name: name, layer: &s.Global, kind: layerGlobal}
	}

	return layerTarget{name: ProjectLayerLabel, layer: &s.Project, kind: layerProject}
}

// writableTarget resolves the layer of a write. The built-in layer is not a file.
func (s *Store) writableTarget(name string) (layerTarget, error) {
	switch name {
	case GlobalLayerLabel, ProjectLayerLabel:
		return s.target(name), nil
	case BuiltinLayerLabel:
		return layerTarget{}, ErrBuiltinRule
	}

	return layerTarget{}, fmt.Errorf("unknown layer %q (expected %s or %s)", name, ProjectLayerLabel, GlobalLayerLabel)
}

// Add writes a rule into a section of a layer. layer is ProjectLayerLabel or GlobalLayerLabel.
//
// A rule's identity here is its kind and payload. With no such rule in the section the rule is added.
// With one that matches in every field the call changes nothing. With one that differs in any other
// field the call is a conflict, unless opts.Replace swaps every such entry for the new rule in one
// write.
//
// The rule must be one the loader accepts in that section, or Add fails with the loader's error.
// The write takes the rules file's directory lock, then follows the strategy, renders, re-parses,
// and renames atomically. The store's own copy of the layer follows the write. The live ruleset
// does not. A caller that needs the new rule to match in this process loads a new store.
//
// A running `cg mcp` never calls Add for the global layer, so a gated command cannot widen the
// policy of a session in progress.
func (s *Store) Add(layer string, section Section, rule Rule, opts AddOptions) (WriteResult, error) {
	mode := addIdentity
	if opts.Replace {
		mode = addReplace
	}

	return s.addRule(layer, section, rule, mode, opts.Strategy, nil)
}

type addMode int

const (
	// addIdentity refuses to change an entry with the same kind and payload.
	addIdentity addMode = iota
	// addReplace swaps every entry with the same kind and payload.
	addReplace
	// addAppend appends the entry, and leaves the file's whole-entry dedupe to drop an exact
	// duplicate. The remember path uses it, so a remembered rule sits beside a hand-written rule
	// that has the same payload and other fields, as it always has.
	addAppend
)

// addRule is the one add every writer shares. onWritten runs under the store's locks after a write
// that changed the file.
func (s *Store) addRule(layer string, section Section, rule Rule, mode addMode, strategy WriteStrategy, onWritten func()) (WriteResult, error) {
	t, err := s.writableTarget(layer)
	if err != nil {
		return WriteResult{}, err
	}
	if _, err := ParseSection(string(section)); err != nil {
		return WriteResult{}, err
	}
	if err := validateAuthored(&rule, section); err != nil {
		return WriteResult{}, &invalidRuleError{Err: fmt.Errorf("rejecting %s: %w", describeRule(&rule), err)}
	}

	return s.writeLayer(t, strategy, true, onWritten, func(root *yaml.Node, path string) (Outcome, int, bool, error) {
		// A file this write creates declares the version its first rule needs. An existing file
		// keeps its version, so the render check refuses the rule instead.
		if !t.layer.Present && guardedWrapper(&rule) {
			if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
				setVersion(root, guardedVersion)
			}
		}

		seq := ensureSeq(root, string(section))
		entry := buildRuleEntry(&rule, section)

		if mode == addAppend {
			seq.Content = append(seq.Content, entry)
			return OutcomeAdded, 0, true, nil
		}

		var matches []int
		var differing *Rule
		for i, n := range seq.Content {
			existing, ok := decodeEntry(n)
			if !ok || !payloadEqual(&existing, &rule) {
				continue
			}

			matches = append(matches, i)
			if !sameFields(&existing, &rule) && differing == nil {
				differing = &existing
			}
		}

		switch {
		case len(matches) == 0:
			seq.Content = append(seq.Content, entry)
			return OutcomeAdded, 0, true, nil
		case differing == nil:
			return OutcomeUnchanged, 0, false, nil
		case mode != addReplace:
			return "", 0, false, &RuleConflictError{Layer: t.name, Section: section, Path: path, Existing: *differing}
		}

		first := seq.Content[matches[0]]
		entry.HeadComment, entry.LineComment, entry.FootComment = first.HeadComment, first.LineComment, first.FootComment

		kept := make([]*yaml.Node, 0, len(seq.Content)-len(matches)+1)
		for i, n := range seq.Content {
			switch {
			case i == matches[0]:
				kept = append(kept, entry)
			case !slices.Contains(matches, i):
				kept = append(kept, n)
			}
		}
		seq.Content = kept

		return OutcomeReplaced, len(matches), true, nil
	})
}

// Remove deletes every entry with the rule's kind and payload from a section of a layer. Fields
// other than kind and payload are ignored. It fails with a *RuleNotFoundError when nothing matches,
// and the error names where the same rule exists instead. Removing from the built-in layer fails
// with ErrBuiltinRule.
//
// The write follows the same path as Add, and the same note about the live ruleset holds.
func (s *Store) Remove(layer string, section Section, rule Rule, strategy WriteStrategy) (WriteResult, error) {
	t, err := s.writableTarget(layer)
	if err != nil {
		return WriteResult{}, err
	}
	if _, err := ParseSection(string(section)); err != nil {
		return WriteResult{}, err
	}

	return s.writeLayer(t, strategy, false, nil, func(root *yaml.Node, path string) (Outcome, int, bool, error) {
		seq := findSeq(root, string(section))

		var kept []*yaml.Node
		removed := 0
		if seq != nil {
			for _, n := range seq.Content {
				if existing, ok := decodeEntry(n); ok && payloadEqual(&existing, &rule) {
					removed++
					continue
				}
				kept = append(kept, n)
			}
		}

		if removed == 0 {
			return "", 0, false, &RuleNotFoundError{
				Layer: t.name, Section: section, Path: path, Rule: describeRule(&rule),
				Elsewhere: s.elsewhere(t, section, &rule, root),
			}
		}

		seq.Content = kept

		return OutcomeRemoved, removed, true, nil
	})
}

// elsewhere finds where a rule exists outside the section a remove aimed at. root is the target
// layer's current document. The other layer is read from the store's copy.
func (s *Store) elsewhere(t layerTarget, section Section, rule *Rule, root *yaml.Node) []RuleLocation {
	var out []RuleLocation

	for _, other := range sections {
		if other == section {
			continue
		}
		if seq := findSeq(root, string(other)); seq != nil && seqHolds(seq, rule) {
			out = append(out, RuleLocation{Layer: t.name, Section: other})
		}
	}

	otherName := GlobalLayerLabel
	if t.name == GlobalLayerLabel {
		otherName = ProjectLayerLabel
	}
	if doc := s.target(otherName).layer.Doc; doc != nil {
		for _, other := range sections {
			if containsPayload(docSection(doc, other), rule) {
				out = append(out, RuleLocation{Layer: otherName, Section: other})
			}
		}
	}

	if containsPayload(builtinDenyRules(), rule) {
		out = append(out, RuleLocation{Layer: BuiltinLayerLabel, Section: SectionDeny})
	}

	return out
}

func seqHolds(seq *yaml.Node, rule *Rule) bool {
	return slices.ContainsFunc(seq.Content, func(n *yaml.Node) bool {
		existing, ok := decodeEntry(n)
		return ok && payloadEqual(&existing, rule)
	})
}

func containsPayload(rules []Rule, rule *Rule) bool {
	return slices.ContainsFunc(rules, func(r Rule) bool { return payloadEqual(&r, rule) })
}

// mutation changes the document root of a write. It reports the outcome, how many entries it
// touched, and whether the file must be written. path is the target file, for error messages.
type mutation func(root *yaml.Node, path string) (outcome Outcome, count int, changed bool, err error)

// writeLayer is the single path every rules write takes. It holds the store mutex and the file
// lock, builds the base document by the strategy, applies the mutation, then canonicalizes,
// renders, re-parses, and renames. create says whether the file's directory may be created.
// onWritten runs under the locks after a write that changed the file.
func (s *Store) writeLayer(t layerTarget, strategy WriteStrategy, create bool, onWritten func(), mutate mutation) (WriteResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	abs, err := filepath.Abs(t.layer.Path)
	if err != nil {
		return WriteResult{}, fmt.Errorf("resolving %s: %w", t.layer.Path, err)
	}
	result := WriteResult{Path: abs}

	real, err := resolveLink(t.layer.Path)
	if err != nil {
		return result, err
	}

	unlock, err := s.lockRules(real, create)
	if err != nil {
		return result, err
	}
	defer unlock()

	doc, err := s.baseDocument(t, strategy)
	if err != nil {
		return result, err
	}

	root := rootMapping(doc)
	if root == nil {
		return result, fmt.Errorf("%s document has no root mapping", t.name)
	}

	outcome, count, changed, err := mutate(root, abs)
	if err != nil {
		return result, err
	}
	result.Outcome, result.Count = outcome, count
	if !changed {
		return result, nil
	}

	canonicalizeRuleSeqs(root)

	data, err := renderDocument(doc)
	if err != nil {
		return result, fmt.Errorf("rendering %s rules: %w", t.name, err)
	}

	node, parsed, err := s.checkRendered(t, data)
	if err != nil {
		return result, fmt.Errorf("refusing to write %s: %w", t.layer.Path, &renderRejectedError{Err: err})
	}

	if err := atomicWrite(real, data); err != nil {
		return result, fmt.Errorf("writing %s rules: %w", t.name, err)
	}

	t.layer.Node, t.layer.Doc, t.layer.Snapshot, t.layer.Present = node, parsed, data, true

	if onWritten != nil {
		onWritten()
	}

	return result, nil
}

// validateAuthored applies the loader's per-section field rules to a rule before it is rendered,
// so a field the section would drop is an error and not a silent loss. The re-parse after the
// render covers what needs the whole file, such as the version and the sandbox definitions.
func validateAuthored(rule *Rule, section Section) error {
	payload := len(tokensOf(rule)) > 0 || rule.Glob != "" || rule.Regex != ""
	if !payload {
		return fmt.Errorf("a %s rule needs a payload", rule.kind)
	}

	if slices.Contains(tokensOf(rule), "") {
		return ErrEmptyToken
	}

	switch {
	case rule.Message != "" && section == SectionAllow:
		return ErrMessageOnAllow
	case len(rule.PermitUnsafeEnvs) > 0 && section != SectionAllow:
		return ErrPermitNotOnAllow
	case rule.kind == KindWrapper && section != SectionAllow:
		return ErrWrapperNotOnAllow
	case rule.AsBasename && (rule.kind == KindExact || rule.kind == KindPrefix || rule.kind == KindWrapper):
		return ErrAsBasenameOnTokens
	case rule.Sandbox != "" && (section != SectionAllow || rule.kind == KindWrapper):
		return ErrSandboxNotOnPlain
	case section == SectionAllow && dashFirstToken(rule):
		return ErrDashFirstToken
	case rule.Sandbox != "" && slices.ContainsFunc(rule.PermitUnsafeEnvs, func(name string) bool { return strings.HasPrefix(name, "DYLD_") }):
		return ErrSandboxWithDYLD
	}

	if rule.kind == KindWrapper {
		if why := lintWrapper(tokensOf(rule), ruleNames(tokensOf(rule)), false); why != "" {
			return fmt.Errorf("the rule %w: %s", ErrWrapperRejected, why)
		}
	}

	return nil
}

// decodeEntry decodes a rule entry node and sets its kind from the payload it holds. ok is false
// for an entry that holds no recognized payload.
func decodeEntry(n *yaml.Node) (Rule, bool) {
	var r Rule
	if err := n.Decode(&r); err != nil {
		return Rule{}, false
	}

	switch {
	case len(r.Exact) > 0:
		r.kind = KindExact
	case len(r.Prefix) > 0:
		r.kind = KindPrefix
	case len(r.Wrapper) > 0:
		r.kind = KindWrapper
	case r.Glob != "":
		r.kind = KindGlob
	case r.Regex != "":
		r.kind = KindRegex
	default:
		return Rule{}, false
	}

	return r, true
}

// sameFields compares every field of two rules that share a kind and payload.
func sameFields(a, b *Rule) bool {
	return a.AsBasename == b.AsBasename &&
		a.Message == b.Message &&
		a.Sandbox == b.Sandbox &&
		slices.Equal(a.PermitUnsafeEnvs, b.PermitUnsafeEnvs)
}

// cloneNode deep-copies a YAML node tree, so a write that fails leaves the store's copy as it was.
func cloneNode(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}

	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, child := range n.Content {
		c.Content[i] = cloneNode(child)
	}

	return &c
}
