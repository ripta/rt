package approve

import (
	"fmt"
	"slices"
)

// SessionAllow builds an exact or prefix allow rule for the session layer. It runs the checks a
// remembered project rule passes, and writes nothing. The rule is compiled against the store's
// project root, as a project remember is.
func (s *Store) SessionAllow(kind RuleKind, tokens []string) (Rule, error) {
	var rule Rule

	switch kind {
	case KindExact:
		rule = Rule{Exact: slices.Clone(tokens), kind: KindExact}
	case KindPrefix:
		rule = Rule{Prefix: slices.Clone(tokens), kind: KindPrefix}
	default:
		return Rule{}, fmt.Errorf("refusing to remember a %s rule for the session: only exact and prefix rules can be remembered", kind)
	}

	rule, err := s.prepareRemembered(rule)
	if err != nil {
		return Rule{}, err
	}

	compileMatch(&rule, s.projectRoot)
	rule.layer = layerSession

	return rule, nil
}

// WithSessionAllows returns a ruleset that holds rs and the session allows. The result shares rs's
// deny, restrict, and sandbox data. It never writes into rs, so a ruleset the store's atomic pointer
// holds stays immutable. Every appended rule carries the session layer, whatever layer the caller
// built it with.
//
// A rule needs no ordering. The ranking never reads the position of a rule in the list.
func (rs *Ruleset) WithSessionAllows(rules []Rule) *Ruleset {
	if len(rules) == 0 {
		return rs
	}

	next := *rs
	next.Allow = slices.Concat(rs.Allow, rules)

	for i := len(rs.Allow); i < len(next.Allow); i++ {
		next.Allow[i].layer = layerSession
	}

	return &next
}

// Layer is the label of the layer the rule came from.
func (r *Rule) Layer() string { return r.layer.String() }

// SamePayload reports whether two rules have the same kind and match text.
func SamePayload(a, b *Rule) bool { return payloadEqual(a, b) }
