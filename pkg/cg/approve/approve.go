// Package approve implements the cg_run approval gate: a layered YAML rules
// file, a load-once config store, and an argv-native matcher that decides
// whether a command runs, is refused, or needs an interactive prompt.
//
// The matcher operates on the real argv tokens cg execs, so there is no command
// string an attacker-controlled argument can break out of. Pattern kinds
// (glob/regex) match against a canonical quoted-argv join that is built only for
// matching and never passed to a shell.
package approve

import (
	"errors"
	"regexp"
	"sync"
	"sync/atomic"

	"gopkg.in/yaml.v3"
)

// Mode is the top-level enforcement mode for a ruleset.
type Mode string

const (
	// ModeEnforce consults deny/allow rules and prompts on no match. It is the
	// default when a file omits the mode key.
	ModeEnforce Mode = "enforce"
	// ModeAllowAll short-circuits every command to run.
	ModeAllowAll Mode = "allow-all"
	// ModeDenyAll short-circuits every command to refuse.
	ModeDenyAll Mode = "deny-all"
)

// RuleKind identifies which of the five matching strategies a rule uses. Each
// rule carries exactly one; the loader enforces that.
type RuleKind int

const (
	// KindExact compares the full argv element-wise.
	KindExact RuleKind = iota
	// KindPrefix compares the leading argv tokens element-wise.
	KindPrefix
	// KindGlob matches a flat glob, compiled to RE2, against the quoted join.
	KindGlob
	// KindRegex matches an RE2 pattern against the quoted join.
	KindRegex
	// KindWrapper names a token prefix that re-executes the rest of the argv. It is
	// valid only under allow and never runs a command by itself. It acts through a
	// peel, which judges the tokens after the prefix as a command of their own.
	KindWrapper
)

// String names a kind the way a rules file spells it.
func (k RuleKind) String() string {
	switch k {
	case KindExact:
		return "exact"
	case KindPrefix:
		return "prefix"
	case KindWrapper:
		return "wrapper"
	case KindGlob:
		return "glob"
	case KindRegex:
		return "regex"
	}

	return "unknown"
}

// Rule is one allow, deny, or restrict entry. Exactly one of Exact/Prefix/Wrapper/Glob/Regex is
// populated after validation, and kind records which.
//
// Message is valid on deny and restrict rules. PermitUnsafeEnvs is valid only on allow rules.
// Sandbox is valid only on a plain allow rule and needs a version 2 file.
//
// For prefix, exact, and wrapper rules the match form is inferred from the shape of the first
// token. A bare program name matches the invoked basename. An absolute or project-relative path
// matches the canonical or resolved executable path.
//
// AsBasename is meaningful only on glob and regex rules, where there is no token to read. It
// selects the basename quoted join over the canonical one. The loader rejects as_basename on
// prefix, exact, and wrapper rules, where the token shape already settles the form.
//
// wantBasename, cmpArgv, and baseArgv are derived at load by compileMatch. wantBasename selects
// the basename form for matching. cmpArgv holds the prefix, exact, or wrapper comparison tokens,
// with a relative first token resolved against the project root.
//
// baseArgv is cmpArgv with its first token reduced to a basename. It is set only for a path-form
// rule, where it lets a deny match an inner layer of a wrapper chain by program name.
//
// A first token that starts with ~ is a third shape: home-relative. Such a rule is never
// project-relative. An inert rule is an allow rule whose ~user could not be resolved, and it
// matches no command. The decoded document keeps the ~ spelling.
type Rule struct {
	Exact   []string `yaml:"exact,omitempty"`
	Prefix  []string `yaml:"prefix,omitempty"`
	Wrapper []string `yaml:"wrapper,omitempty"`
	Glob    string   `yaml:"glob,omitempty"`
	Regex   string   `yaml:"regex,omitempty"`

	AsBasename       bool     `yaml:"as_basename,omitempty"`
	Message          string   `yaml:"message,omitempty"`
	PermitUnsafeEnvs []string `yaml:"permit_unsafe_envs,omitempty"`

	// Sandbox names the sandbox an exact, prefix, glob, or regex allow rule runs its command under.
	// It is empty for an unsandboxed rule.
	Sandbox string `yaml:"sandbox,omitempty"`

	kind         RuleKind
	compiled     *regexp.Regexp
	wantBasename bool
	relative     bool
	cmpArgv      []string
	baseArgv     []string

	// layer is the file the rule came from, and rankCount and rankShape are what the specificity
	// ranking reads from its match. The loader sets layer. compileMatch sets the other two.
	layer     ruleLayer
	rankCount int
	rankShape rankShape

	// version is the version of the file the rule came from. It survives the layer merge, since a
	// wrapper rule on a guarded program peels only from a version 3 file.
	version int

	tilde       bool
	tildeHead   string
	inert       bool
	inertReason string
}

// Kind reports which matching strategy this rule uses, set by the loader.
func (r *Rule) Kind() RuleKind { return r.kind }

// String renders a rule as its kind and pattern, such as `wrapper [nice, -n, 19]`.
func (r *Rule) String() string { return describeRule(r) }

// Document is the typed decode of one approve.yaml layer.
type Document struct {
	Version  int    `yaml:"version"`
	Mode     Mode   `yaml:"mode,omitempty"`
	Deny     []Rule `yaml:"deny,omitempty"`
	Allow    []Rule `yaml:"allow,omitempty"`
	Restrict []Rule `yaml:"restrict,omitempty"`

	// Sandboxes defines named sandboxes, which allow rules refer to. It needs version 2.
	Sandboxes map[string]SandboxDef `yaml:"sandboxes,omitempty"`
}

// Layer is one decoded file plus its provenance. Node and Snapshot are held for
// later round-trip writes and divergence detection; the matcher never reads
// them. A missing file yields Present=false with the other fields zero.
type Layer struct {
	Path     string
	Node     *yaml.Node
	Doc      *Document
	Snapshot []byte
	Present  bool
}

// Ruleset is the frozen, merged policy the matcher evaluates. It is built once
// at load and never mutated; the matcher consults only this and never touches
// disk itself.
//
// checkoutAlias is the one injected lookup that does, as Resolver is for inner layers. A nil lookup
// means relative rules name only the project root's path.
type Ruleset struct {
	Mode     Mode
	Deny     []Rule
	Allow    []Rule
	Restrict []Rule

	// Sandboxes holds the merged, frozen sandbox definitions by name. A remembered rule never changes
	// it, so every swap of the live ruleset carries the same map.
	Sandboxes map[string]*Sandbox

	checkoutAlias func(path string) string
	projectRoot   string
	tilde         *tildeEnv
}

// Store owns the two layers and the live ruleset. It performs disk I/O at load
// time and again only when a remembered rule is persisted to the project file.
//
// The ruleset is held behind an atomic pointer so the matcher always reads an
// immutable snapshot: a remember-accept builds a new ruleset and swaps the
// pointer rather than mutating the live one, which keeps Match race-free against
// a concurrent persist. mu serializes the project write path so concurrent
// writers cannot interleave a read-modify-write of the file.
type Store struct {
	Global  Layer
	Project Layer

	// projectRoot is the directory relative-path rule tokens resolve against,
	// fixed at load. The live-append path reuses it so a remembered relative rule
	// anchors the same way a reloaded one would.
	projectRoot string

	// tilde is the home directory and user lookup the load read. Every later parse and compile
	// in the session uses it, never a fresh $HOME.
	tilde *tildeEnv

	// projectFiles holds every project candidate with its state at load.
	projectFiles []RuleFile

	// opts are the load options, with the project root and global path resolved. See LoadOptions.
	opts LoadOptions

	// lock bounds the wait for the rules file's directory lock. See dirLock.
	lock dirLock

	mu    sync.Mutex
	rules atomic.Pointer[Ruleset]
}

// Ruleset returns the current ruleset the matcher evaluates.
func (s *Store) Ruleset() *Ruleset { return s.rules.Load() }

// Subject is the command representation the matcher evaluates. Argv is the
// original argv as invoked. Canonical is the resolved, symlink-evaluated argv
// whose first element is the absolute executable path and whose tail mirrors
// Argv[1:]; it is nil when the executable could not be resolved or canonicalized.
// Resolved is the same argv before symlink evaluation. The two differ when the
// executable is reached through a symlink; for a multiplexer shim like rustup's
// cargo the resolved path is the only absolute form that still names the
// invoked tool.
//
// A path rule matches the canonical or the resolved form, and cannot match
// when Canonical is nil. A rule that matches by basename matches a form derived
// from filepath.Base(Argv[0]), the invoked token, so name-based rules still
// evaluate even when canonicalization fails.
type Subject struct {
	Argv      []string
	Canonical []string
	Resolved  []string
}

// Decision is the matcher's verdict for a command.
type Decision int

const (
	// DecisionRun means the command is allowed (allow-all or an allow match).
	DecisionRun Decision = iota
	// DecisionRefuse means the command is blocked (deny-all, a deny match, or an
	// in-scope restrict match with no allow carve-out).
	DecisionRefuse
	// DecisionPrompt means nothing matched; the caller should elicit approval.
	DecisionPrompt
)

// MatchResult carries the verdict plus the rule that produced it. Rule is the
// matched deny, allow, or restrict rule, and is nil for allow-all, deny-all, and
// prompt. Callers read Rule.Message on a deny or restrict and
// Rule.PermitUnsafeEnvs on an allow.
//
// Restricted reports that a DecisionRefuse came from the restrict tier rather
// than a deny rule, so callers can name the rule kind in a refusal message. It is
// false for every other verdict, including a deny refusal.
type MatchResult struct {
	Decision   Decision
	Rule       *Rule
	Restricted bool
}

// Loader and merge errors. They are wrapped with the file path and, where a
// node is available, the offending line.
var (
	ErrUnknownVersion     = errors.New("unknown version (expected 1, 2, or 3)")
	ErrUnknownMode        = errors.New("unknown mode (expected enforce, allow-all, or deny-all)")
	ErrNoRuleKind         = errors.New("rule has no rule-kind key (need one of exact, prefix, wrapper, glob, or regex)")
	ErrMultipleRuleKinds  = errors.New("rule has more than one rule-kind key")
	ErrMessageOnAllow     = errors.New("message is not valid on an allow rule; use a YAML comment instead")
	ErrPermitNotOnAllow   = errors.New("permit_unsafe_envs is valid only on an allow rule")
	ErrAsBasenameOnTokens = errors.New("as_basename is not valid on a prefix, exact, or wrapper rule; the first token's shape already settles the form (bare name matches the basename, a path matches the resolved or canonical path)")
	ErrWrapperNotOnAllow  = errors.New("wrapper is valid only on an allow rule; a deny or restrict rule uses prefix instead")
	ErrDashFirstToken     = errors.New("an allow rule's first token must not start with '-'; the wrapper, not the command, owns such a token")
	ErrBinaryTag          = errors.New("a !!binary value is not accepted; write the text itself")

	ErrSandboxNeedsV2    = errors.New("sandboxes and sandbox need `version: 2`; an older cg would ignore them and run the command unsandboxed")
	ErrSandboxNotOnPlain = errors.New("sandbox is valid only on an exact, prefix, glob, or regex allow rule; a wrapper takes the sandbox of the inner command's rule")
	ErrSandboxEmptyName  = errors.New("sandbox must name a sandbox defined under sandboxes")
	ErrSandboxWithDYLD   = errors.New("a rule that names a sandbox cannot permit a DYLD_ variable: sandbox-exec is protected by SIP, so the variable never reaches the command")
)
