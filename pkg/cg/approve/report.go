package approve

import (
	"runtime"

	"github.com/ripta/rt/pkg/cg/model"
)

// RuleInfo is the JSON-facing description of one rule.
type RuleInfo struct {
	Kind    string `json:"kind"`
	Pattern string `json:"pattern"`
	Message string `json:"message,omitempty"`
	Sandbox string `json:"sandbox,omitempty"`
}

// ChainInfo is the JSON-facing description of one layer of a wrapper chain, from the typed command
// inward. Resolved is the path an inner layer's executable resolved to, and is empty when it did not
// resolve. Candidates and PathForm describe the deciding set of the step that settled the layer.
type ChainInfo struct {
	Offset     int         `json:"offset"`
	Command    []string    `json:"command"`
	Resolved   string      `json:"resolved,omitempty"`
	Wrappers   []RuleInfo  `json:"wrappers,omitempty"`
	Step       string      `json:"step"`
	Rule       *RuleInfo   `json:"rule,omitempty"`
	Candidates []RuleInfo  `json:"candidates,omitempty"`
	PathForm   bool        `json:"path_form,omitempty"`
	Matches    []MatchInfo `json:"matches,omitempty"`
}

// MatchInfo is the JSON-facing description of one allow that matched a layer. Rule is set for an
// ordinary rule. A wrapper chain that competed with the ordinary rules sets Wrappers, the wrapper rules
// the peel chose, and Inner, the rules the inner layer settled on.
//
// Count, Kind, Form, and Layer are the rank the match competed at. Deciding marks the deciding set.
type MatchInfo struct {
	Rule     *RuleInfo  `json:"rule,omitempty"`
	Wrappers []RuleInfo `json:"wrappers,omitempty"`
	Inner    []RuleInfo `json:"inner,omitempty"`
	Count    int        `json:"count"`
	Kind     string     `json:"kind"`
	Form     string     `json:"form"`
	Layer    string     `json:"layer"`
	Deciding bool       `json:"deciding"`
}

// SkipInfo is the JSON-facing description of a wrapper rule that matched a layer and did not peel.
type SkipInfo struct {
	Offset int      `json:"offset"`
	Rule   RuleInfo `json:"rule"`
	Reason string   `json:"reason"`
}

// SandboxInfo describes the sandbox a command would run under. Applicable is false when the
// definition has no block for this platform, and a run is then refused. Class is the load probe's
// classification, and ProbeStderr the launcher's message behind it. The probe ran in the process that
// loaded the rules, and ProbeScope says which process that was.
type SandboxInfo struct {
	Name             string   `json:"name"`
	File             string   `json:"file"`
	Platform         string   `json:"platform"`
	Backends         []string `json:"backends,omitempty"`
	Applicable       bool     `json:"applicable"`
	Profile          string   `json:"profile,omitempty"`
	AlreadySandboxed string   `json:"already_sandboxed,omitempty"`
	Proxy            string   `json:"proxy,omitempty"`
	Params           []string `json:"params,omitempty"`
	Class            string   `json:"class,omitempty"`
	ProbeStderr      string   `json:"probe_stderr,omitempty"`
	ProbeScope       string   `json:"probe_scope,omitempty"`
}

// VerdictInfo describes why a verdict came out as it did: the deciding rule or rules, the wrapper
// chain, and the allows that matched, ranked. Section names the rule list that decided.
//
// Deciding lists every rule of a tie, the matching rules no other outranks. It is empty when one rule
// decided, which Rule then names. Matches lists every allow that matched the typed command's layer,
// ranked, and each chain entry carries the same list for its own layer.
type VerdictInfo struct {
	Section    string      `json:"section,omitempty"`
	Rule       *RuleInfo   `json:"rule,omitempty"`
	Deciding   []RuleInfo  `json:"deciding,omitempty"`
	Restricted bool        `json:"restricted,omitempty"`
	BadEnvs    []string    `json:"bad_envs,omitempty"`
	Chain      []ChainInfo `json:"chain,omitempty"`
	Skipped    []SkipInfo  `json:"skipped,omitempty"`
	Matches    []MatchInfo `json:"matches,omitempty"`
}

// ReportOptions says what a verdict report carries.
//
// ProbeScope labels a sandbox's probe result with the process that ran the probe. ProbeStderr keeps
// the launcher's message, which a caller that must not show probe output leaves off. NoMatches skips
// the explanation of outranked matches.
type ReportOptions struct {
	ProbeScope  string
	ProbeStderr bool
	NoMatches   bool
}

// DescribeVerdict builds the report of a verdict. layers is the explanation of its matches, and may
// be nil.
func DescribeVerdict(v Verdict, layers []LayerMatches) VerdictInfo {
	res := VerdictInfo{
		Section:    RuleSection(v),
		Restricted: v.Restricted,
		BadEnvs:    v.BadEnvs,
	}

	if v.Rule != nil {
		info := RuleInfoFor(v.Rule)
		res.Rule = &info
	}

	if len(v.Deciding) > 1 {
		for _, r := range v.Deciding {
			res.Deciding = append(res.Deciding, RuleInfoFor(r))
		}
	}

	for _, cl := range v.Chain {
		info := ChainInfoFrom(cl)
		if lm, ok := LayerAt(layers, cl.Offset); ok {
			info.Matches = MatchInfosFrom(lm)
		}

		res.Chain = append(res.Chain, info)
	}

	if lm, ok := LayerAt(layers, 0); ok {
		res.Matches = MatchInfosFrom(lm)
	}

	for _, sk := range v.Skipped {
		res.Skipped = append(res.Skipped, SkipInfo{Offset: sk.Offset, Rule: RuleInfoFor(sk.Rule), Reason: sk.String()})
	}

	return res
}

// Report describes a verdict the caller already holds, with the outranked matches the explain path
// finds for the same command. The explanation never feeds back into the verdict. A caller that acts on
// v must keep acting on v alone.
func (rs *Ruleset) Report(subj Subject, v Verdict, env map[string]string, resolve Resolver, opts ReportOptions) (VerdictInfo, *SandboxInfo) {
	var layers []LayerMatches
	if !opts.NoMatches {
		layers = rs.Explain(subj, env, resolve)
	}

	return DescribeVerdict(v, layers), SandboxInfoFor(rs, v, opts)
}

// LayerAt finds the explained layer at an offset.
func LayerAt(layers []LayerMatches, offset int) (LayerMatches, bool) {
	for _, lm := range layers {
		if lm.Offset == offset {
			return lm, true
		}
	}

	return LayerMatches{}, false
}

// MatchInfosFrom describes the matches of one layer, in ranked order.
func MatchInfosFrom(lm LayerMatches) []MatchInfo {
	var out []MatchInfo

	for _, m := range lm.Matches {
		info := MatchInfo{Count: m.Count, Kind: m.Kind, Form: FormName(m), Layer: m.Layer, Deciding: m.Deciding()}

		if m.Rule != nil {
			rule := RuleInfoFor(m.Rule)
			info.Rule = &rule
		}

		for _, r := range m.Wrappers {
			info.Wrappers = append(info.Wrappers, RuleInfoFor(r))
		}

		for _, r := range m.Inner {
			info.Inner = append(info.Inner, RuleInfoFor(r))
		}

		out = append(out, info)
	}

	return out
}

// FormName names the match form a rule competed in: path or bare.
func FormName(m Match) string {
	if m.PathForm {
		return "path"
	}

	return "bare"
}

// RuleInfoFor describes a rule.
func RuleInfoFor(r *Rule) RuleInfo {
	return RuleInfo{Kind: r.Kind().String(), Pattern: r.Pattern(), Message: r.Message, Sandbox: r.Sandbox}
}

// ChainInfoFrom describes one chain layer, without its matches.
func ChainInfoFrom(cl ChainLayer) ChainInfo {
	info := ChainInfo{
		Offset:   cl.Offset,
		Command:  cl.Argv,
		Resolved: ResolvedPath(cl.Resolution),
		Step:     cl.Step.String(),
		PathForm: cl.PathForm,
	}

	for _, r := range cl.Wrappers {
		info.Wrappers = append(info.Wrappers, RuleInfoFor(r))
	}

	if cl.Rule != nil {
		rule := RuleInfoFor(cl.Rule)
		info.Rule = &rule
	}

	for _, r := range cl.Candidates {
		info.Candidates = append(info.Candidates, RuleInfoFor(r))
	}

	return info
}

// ResolvedPath is the executable path an inner layer resolved to, or empty when it did not resolve.
func ResolvedPath(res *model.Resolution) string {
	if res == nil || (res.Resolved == "" && res.Canonical == "") {
		return ""
	}

	return res.RulePath()
}

// SandboxInfoFor describes the sandbox a verdict runs under, or returns nil for none.
func SandboxInfoFor(rs *Ruleset, v Verdict, opts ReportOptions) *SandboxInfo {
	name := v.Sandbox()
	if name == "" {
		return nil
	}

	info := &SandboxInfo{Name: name, Platform: runtime.GOOS}

	sb, ok := rs.Sandbox(name)
	if !ok {
		return info
	}

	info.File, info.Backends = sb.File, sb.Declared

	if sb.Seatbelt != nil {
		info.Applicable = true
		info.Profile = sb.Seatbelt.Profile
		info.AlreadySandboxed = string(sb.Seatbelt.AlreadySandboxed)
		info.Proxy = sb.Seatbelt.Proxy
		info.Params = sb.Seatbelt.Defines
		info.Class = string(sb.Seatbelt.Class)
		info.ProbeScope = opts.ProbeScope

		if opts.ProbeStderr {
			info.ProbeStderr = sb.Seatbelt.ProbeStderr
		}
	}

	return info
}

// RuleSection names which rule list decided v: allow, deny, or restrict. Rule is nil for allow-all,
// deny-all, prompt, and a refusal from the dangerous-env gate on an unmatched command, so it returns
// empty then.
func RuleSection(v Verdict) string {
	switch {
	case v.Rule == nil:
		return ""
	case v.Restricted:
		return "restrict"
	case v.Decision == DecisionRun || len(v.BadEnvs) > 0 || v.SandboxLoss != nil || lastStep(v) == StepTieRefusal:
		return "allow"
	default:
		return "deny"
	}
}

// lastStep is the step that settled the layer behind the verdict: the last chain layer's, or the
// typed command's when no wrapper was involved.
func lastStep(v Verdict) Step {
	if n := len(v.Chain); n > 0 {
		return v.Chain[n-1].Step
	}

	return v.Step
}

// Word names a decision as run, refuse, or prompt, the words `cg check` prints.
func (d Decision) Word() string {
	switch d {
	case DecisionRun:
		return "run"
	case DecisionRefuse:
		return "refuse"
	default:
		return "prompt"
	}
}
