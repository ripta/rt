package mcp

import (
	"fmt"
	"slices"

	"github.com/ripta/rt/pkg/cg/approve"
)

// capList keeps the first max items and returns how many it left out. The kept slice never aliases
// the spare capacity of items.
func capList[T any](items []T, max int) ([]T, int) {
	if len(items) <= max {
		return items, 0
	}

	return items[:max:max], len(items) - max
}

// capMarked keeps the first max items and ends the list with the marker for the rest.
func capMarked[T any](items []T, max int, marker func(more int) T) []T {
	kept, more := capList(items, max)
	if more == 0 {
		return items
	}

	return append(kept, marker(more))
}

// omitted counts what a bound left out of the lists of one verdict, by list name.
type omitted map[string]int

// capVerdictList keeps the first maxCheckVerdictItems items of a list and counts the rest under name.
func capVerdictList[T any](o omitted, name string, items []T) []T {
	kept, more := capList(items, maxCheckVerdictItems)
	if more > 0 {
		o[name] += more
	}

	return kept
}

func (o omitted) notes() []string {
	if len(o) == 0 {
		return nil
	}

	names := make([]string, 0, len(o))
	for name := range o {
		names = append(names, name)
	}

	slices.Sort(names)

	notes := make([]string, len(names))
	for i, name := range names {
		notes[i] = fmt.Sprintf("%s: %d more are not shown", name, o[name])
	}

	return notes
}

// bound cuts every list and every piece of text in a verdict that the candidate rules or the command
// list can grow. The deciding rule is never dropped, since it is a field of its own and not a list
// entry. A cut list says so in NotShown. Lists are copied before their text is cut, because some
// alias the loaded ruleset and the call's own argv.
func (v *checkVerdict) bound() {
	o := omitted{}

	v.Refusal = clipTo(v.Refusal, maxCheckMessage)
	v.SandboxSkipped = clipTo(v.SandboxSkipped, maxCheckMessage)

	pins := capVerdictList(o, "pinned_inner", v.PinnedInner)
	v.PinnedInner = make([]checkPin, len(pins))

	for i, pin := range pins {
		v.PinnedInner[i] = checkPin{Offset: pin.Offset, Path: clipText(pin.Path)}
	}

	if len(v.PinnedInner) == 0 {
		v.PinnedInner = nil
	}

	v.Section = clipText(v.Section)
	v.Rule = clipRulePtr(v.Rule)
	v.Deciding = clipRules(o, "deciding", v.Deciding)
	v.Matches = clipMatches(o, "matches", v.Matches)

	v.BadEnvs = capVerdictList(o, "bad_envs", v.BadEnvs)
	v.BadEnvs = clipStrings(v.BadEnvs)

	chain := capVerdictList(o, "chain", v.Chain)
	if chain != nil {
		bounded := make([]approve.ChainInfo, len(chain))

		for i, layer := range chain {
			layer.Command = clipArgv(layer.Command)
			layer.Resolved = clipText(layer.Resolved)
			layer.Step = clipText(layer.Step)
			layer.Wrappers = clipRules(o, "chain wrappers", layer.Wrappers)
			layer.Rule = clipRulePtr(layer.Rule)
			layer.Candidates = clipRules(o, "chain candidates", layer.Candidates)
			layer.Matches = clipMatches(o, "chain matches", layer.Matches)
			bounded[i] = layer
		}

		v.Chain = bounded
	}

	skipped := capVerdictList(o, "skipped", v.Skipped)
	if skipped != nil {
		bounded := make([]approve.SkipInfo, len(skipped))

		for i, skip := range skipped {
			skip.Rule = clipRule(skip.Rule)
			skip.Reason = clipText(skip.Reason)
			bounded[i] = skip
		}

		v.Skipped = bounded
	}

	if sb := v.Sandbox; sb != nil {
		bounded := *sb
		bounded.Name, bounded.File, bounded.Platform = clipText(sb.Name), clipText(sb.File), clipText(sb.Platform)
		bounded.Profile, bounded.AlreadySandboxed, bounded.Proxy = clipText(sb.Profile), clipText(sb.AlreadySandboxed), clipText(sb.Proxy)
		bounded.Class, bounded.ProbeStderr, bounded.ProbeScope = clipText(sb.Class), clipText(sb.ProbeStderr), clipText(sb.ProbeScope)
		bounded.Backends = clipStrings(capVerdictList(o, "sandbox backends", sb.Backends))
		bounded.Params = clipStrings(capVerdictList(o, "sandbox params", sb.Params))
		v.Sandbox = &bounded
	}

	v.NotShown = o.notes()
}

func clipRule(r approve.RuleInfo) approve.RuleInfo {
	return approve.RuleInfo{Kind: clipText(r.Kind), Pattern: clipText(r.Pattern), Message: clipTo(r.Message, maxCheckMessage), Sandbox: clipText(r.Sandbox)}
}

func clipRulePtr(r *approve.RuleInfo) *approve.RuleInfo {
	if r == nil {
		return nil
	}

	bounded := clipRule(*r)

	return &bounded
}

func clipRules(o omitted, name string, rules []approve.RuleInfo) []approve.RuleInfo {
	kept := capVerdictList(o, name, rules)
	if len(kept) == 0 {
		return nil
	}

	out := make([]approve.RuleInfo, len(kept))
	for i, r := range kept {
		out[i] = clipRule(r)
	}

	return out
}

func clipMatches(o omitted, name string, matches []approve.MatchInfo) []approve.MatchInfo {
	kept := capVerdictList(o, name, matches)
	if len(kept) == 0 {
		return nil
	}

	out := make([]approve.MatchInfo, len(kept))
	for i, m := range kept {
		m.Rule = clipRulePtr(m.Rule)
		m.Wrappers = clipRules(o, name+" wrappers", m.Wrappers)
		m.Inner = clipRules(o, name+" inner rules", m.Inner)
		m.Kind, m.Form, m.Layer = clipText(m.Kind), clipText(m.Form), clipText(m.Layer)
		out[i] = m
	}

	return out
}

func clipStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}

	out := make([]string, len(items))
	for i, item := range items {
		out[i] = clipText(item)
	}

	return out
}

// clipArgv cuts an argv to maxCheckText bytes in total, element by element, and drops the rest
// behind an ellipsis. It returns a copy.
func clipArgv(argv []string) []string {
	out := make([]string, 0, len(argv))
	budget := maxCheckText

	for _, arg := range argv {
		if budget <= 0 {
			return append(out, "…")
		}

		out = append(out, clipTo(arg, budget))
		budget -= len(arg)
	}

	return out
}

// boundTestResult shortens the text of a result to maxCheckText bytes, marked with an ellipsis. A
// command is cut element by element and the rest dropped. Every string field of a result is cut,
// since the candidate sets all of them.
func boundTestResult(r *approve.TestResult) {
	r.Shell, r.Reason, r.Note = clipText(r.Shell), clipText(r.Reason), clipText(r.Note)
	r.Expect, r.Sandbox, r.ActualSandbox = clipText(r.Expect), clipText(r.Sandbox), clipText(r.ActualSandbox)
	r.Status, r.Actual = clipText(r.Status), clipText(r.Actual)
	r.Command = clipArgv(r.Command)
}
