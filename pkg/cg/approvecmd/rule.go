package approvecmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// ruleTargetOptions holds the persistent flags of `cg rule`: where the rules files are and how
// the command prints.
type ruleTargetOptions struct {
	ProjectRoot   string
	ProjectConfig []string
	Output        string
}

// ruleSpec holds the flags that spell a rule, shared by `cg rule add` and `cg rule rm`. A remove
// accepts them and ignores all but the kind, since a rule's identity is its kind and payload.
type ruleSpec struct {
	Kind             string
	Message          string
	Sandbox          string
	AsBasename       bool
	PermitUnsafeEnvs []string
}

type ruleListOptions struct {
	ruleTargetOptions
}

type ruleAddOptions struct {
	ruleTargetOptions
	ruleSpec

	Global  bool
	Replace bool
}

type ruleRemoveOptions struct {
	ruleTargetOptions
	ruleSpec

	Global bool
}

// ruleJSONVersion is the version of the `cg rule -o json` payloads: the `ls` result, the write
// result, and the refusal object. A rename or removal of a field, a state, a section, or a layer
// label is a breaking change and bumps it. A field added to a payload does not.
const ruleJSONVersion = 1

// ruleJSON is a rule as `cg rule` prints it. It carries the fields `add` and `rm` take, so a
// listed rule can be fed back as an argv.
type ruleJSON struct {
	Kind             string   `json:"kind"`
	Tokens           []string `json:"tokens,omitempty"`
	Pattern          string   `json:"pattern,omitempty"`
	Message          string   `json:"message,omitempty"`
	AsBasename       bool     `json:"as_basename,omitempty"`
	PermitUnsafeEnvs []string `json:"permit_unsafe_envs,omitempty"`
	Sandbox          string   `json:"sandbox,omitempty"`
}

// ruleListedJSON is one rule of `cg rule ls` with the layer and section it sits in.
type ruleListedJSON struct {
	Layer   string   `json:"layer"`
	Section string   `json:"section"`
	Rule    ruleJSON `json:"rule"`
}

// ruleListPaths names the files `add` and `rm` write: the global file and the project file.
type ruleListPaths struct {
	Global  string `json:"global"`
	Project string `json:"project"`
}

// ruleListResult is the `cg rule ls -o json` payload.
type ruleListResult struct {
	Version     int                `json:"version"`
	ProjectRoot string             `json:"project_root"`
	Paths       ruleListPaths      `json:"paths"`
	Files       []approve.RuleFile `json:"files"`
	Rules       []ruleListedJSON   `json:"rules"`
}

// ruleWriteResult is the `cg rule add` and `cg rule rm` payload for a write that went through,
// including an add that changed nothing.
type ruleWriteResult struct {
	Version         int      `json:"version"`
	Outcome         string   `json:"outcome"`
	Layer           string   `json:"layer"`
	Section         string   `json:"section"`
	Path            string   `json:"path"`
	Rule            ruleJSON `json:"rule"`
	Count           int      `json:"count"`
	RestartRequired bool     `json:"restart_required"`
	Warnings        []string `json:"warnings,omitempty"`
}

// Refusal codes of ruleErrorJSON.
const (
	ruleCodeConflict    = "conflict"
	ruleCodeNotFound    = "not_found"
	ruleCodeLockTimeout = "lock_timeout"
	ruleCodeInvalid     = "invalid"
	ruleCodeFailed      = "failed"
)

type ruleErrorJSON struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ruleRefusal is the `-o json` payload of a write that failed. It goes to stdout with exit 1.
type ruleRefusal struct {
	Version   int                    `json:"version"`
	Error     ruleErrorJSON          `json:"error"`
	Layer     string                 `json:"layer"`
	Section   string                 `json:"section"`
	Path      string                 `json:"path"`
	Rule      ruleJSON               `json:"rule"`
	Existing  *ruleJSON              `json:"existing,omitempty"`
	Elsewhere []approve.RuleLocation `json:"elsewhere,omitempty"`
}

// NewRuleCommand returns the `cg rule` group: list, add, and remove approval rules in the
// project file or the user's global file.
func NewRuleCommand() *cobra.Command {
	target := &ruleTargetOptions{}

	c := &cobra.Command{
		Use:   "rule",
		Short: "List, add, and remove cg_run approval rules",
		Long: "List, add, and remove approval rules in the project file and the user's global file.\n\n" +
			"A change never reaches a running `cg mcp`. Restart or reconnect the server to apply it.\n\n" +
			"Exit codes: 0 success, 1 a refused or failed change, 2 the invocation itself was invalid\n" +
			"(bad flags or arguments, or the rules files could not be loaded).\n\n" +
			"The rules reference is the `rules` help topic of cg.",

		Args:          cobra.ArbitraryArgs,
		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return cmd.Help()
			}

			return usageError(cmd, "unknown command %q for %q", args[0], cmd.CommandPath())
		},
	}

	c.PersistentFlags().StringVar(&target.ProjectRoot, "project-root", "",
		"directory the project rules file is resolved against (default CLAUDE_PROJECT_DIR, else the current directory)")
	c.PersistentFlags().StringSliceVar(&target.ProjectConfig, "project-config", nil,
		"project-specific approval rules files, tried in order (first existing wins; default "+strings.Join(approve.DefaultProjectFiles(), ", ")+"). A relative value joins the project root. An absolute value, or one starting with ~, names that exact file")
	c.PersistentFlags().StringVarP(&target.Output, "output", "o", "text", "output format: text or json")

	c.SetFlagErrorFunc(func(cmd *cobra.Command, err error) error {
		return usageError(cmd, "%v", err)
	})

	c.AddCommand(newRuleListCommand(target))
	c.AddCommand(newRuleAddCommand(target))
	c.AddCommand(newRuleRemoveCommand(target))

	return c
}

// usageError reports a bad invocation on stderr and returns exit code 2.
func usageError(cmd *cobra.Command, format string, args ...any) error {
	fmt.Fprintf(cmd.ErrOrStderr(), format+"\n", args...)

	return &model.ExitError{Code: 2}
}

func newRuleListCommand(target *ruleTargetOptions) *cobra.Command {
	opts := &ruleListOptions{}

	return &cobra.Command{
		Use:   "ls",
		Short: "List the rules of every layer",
		Long: "List the built-in, global, and project rules, each with its section. The built-in layer\n" +
			"is compiled in and cannot be changed. A project file that exists and is ignored because an\n" +
			"earlier candidate loads is listed as ignored.",

		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageError(cmd, "unexpected argument %q: %s takes none", args[0], cmd.CommandPath())
			}

			return nil
		},
		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.ruleTargetOptions = *target
			return opts.run(cmd)
		},
	}
}

func newRuleAddCommand(target *ruleTargetOptions) *cobra.Command {
	opts := &ruleAddOptions{}

	c := &cobra.Command{
		Use:   "add SECTION --kind KIND [flags] -- TOKENS...",
		Short: "Add a rule to the project file or the global file",
		Long: "Add a rule to the allow, deny, or restrict section of the project file, or of the global\n" +
			"file with --global. KIND is exact, prefix, wrapper, glob, or regex. Put the rule's tokens\n" +
			"after --: any number for exact, prefix, and wrapper, and exactly one pattern for glob and\n" +
			"regex.\n\n" +
			"A rule's identity is its kind and payload. With no such rule in the section, the rule is\n" +
			"added. With one that matches in every field, nothing changes. With one that differs in any\n" +
			"other field, the add is refused unless --replace swaps every such entry in one write.\n\n" +
			"A rule that the loader would reject, such as --message on an allow rule, exits 1 and writes\n" +
			"nothing.\n\n" +
			"Example: cg rule add deny --kind prefix --message 'use make test' -- go test",

		Args:          ruleArgs,
		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: func(cmd *cobra.Command, args []string) error {
			opts.ruleTargetOptions = *target
			return opts.run(cmd, args)
		},
	}

	opts.bind(c.Flags())
	c.Flags().BoolVar(&opts.Global, "global", false, "write the user's global file instead of the project file")
	c.Flags().BoolVar(&opts.Replace, "replace", false, "swap an existing rule with the same kind and payload that differs in another field")

	return c
}

func newRuleRemoveCommand(target *ruleTargetOptions) *cobra.Command {
	opts := &ruleRemoveOptions{}

	c := &cobra.Command{
		Use:   "rm SECTION --kind KIND [flags] -- TOKENS...",
		Short: "Remove a rule from the project file or the global file",
		Long: "Remove every rule with the given kind and payload from a section of the project file, or\n" +
			"of the global file with --global. The rule is spelled as it is for `add`. The other rule\n" +
			"flags are accepted and ignored.\n\n" +
			"When no such rule is in that section of that file, the command exits 1 and says where the\n" +
			"same rule exists instead. A built-in rule is compiled in and cannot be removed.",

		Args:          ruleArgs,
		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: func(cmd *cobra.Command, args []string) error {
			opts.ruleTargetOptions = *target
			return opts.run(cmd, args)
		},
	}

	opts.bind(c.Flags())
	c.Flags().BoolVar(&opts.Global, "global", false, "remove from the user's global file instead of the project file")

	return c
}

func (s *ruleSpec) bind(flags *pflag.FlagSet) {
	flags.StringVar(&s.Kind, "kind", "", "rule kind: exact, prefix, wrapper, glob, or regex")
	flags.StringVar(&s.Message, "message", "", "message shown when a deny or restrict rule refuses a command")
	flags.StringVar(&s.Sandbox, "sandbox", "", "name of the sandbox an allow rule runs its command under")
	flags.BoolVar(&s.AsBasename, "as-basename", false, "match a glob or regex rule against the basename form of the command")
	flags.StringArrayVar(&s.PermitUnsafeEnvs, "permit-unsafe-env", nil, "environment variable an allow rule lets through (repeatable)")
}

// ruleArgs validates the argv shape of `add` and `rm`.
func ruleArgs(cmd *cobra.Command, args []string) error {
	kindFlag := cmd.Flags().Lookup("kind")
	_, _, err := parseRuleArgs(cmd, args, kindFlag.Value.String())
	if err != nil {
		return usageError(cmd, "%v", err)
	}

	return nil
}

// parseRuleArgs splits `SECTION -- TOKENS...` and checks the shape against the kind.
func parseRuleArgs(cmd *cobra.Command, args []string, kindName string) (approve.Section, approve.Rule, error) {
	dash := cmd.ArgsLenAtDash()
	if dash < 0 {
		return "", approve.Rule{}, errors.New("the rule's tokens must follow --, such as: " + cmd.CommandPath() + " allow --kind prefix -- git status")
	}

	before, after := args[:dash], args[dash:]
	if len(before) != 1 {
		return "", approve.Rule{}, fmt.Errorf("expected exactly one section (deny, allow, or restrict) before --, got %d arguments", len(before))
	}

	section, err := approve.ParseSection(before[0])
	if err != nil {
		return "", approve.Rule{}, err
	}

	kind, err := parseRuleKind(kindName)
	if err != nil {
		return "", approve.Rule{}, err
	}

	if len(after) == 0 {
		return "", approve.Rule{}, errors.New("no rule tokens after --")
	}

	switch kind {
	case approve.KindGlob, approve.KindRegex:
		if len(after) != 1 {
			return "", approve.Rule{}, fmt.Errorf("a %s rule takes exactly one pattern after --, got %d arguments", kind, len(after))
		}

		return section, approve.NewRule(kind, nil, after[0]), nil
	}

	return section, approve.NewRule(kind, after, ""), nil
}

func parseRuleKind(name string) (approve.RuleKind, error) {
	for _, kind := range []approve.RuleKind{approve.KindExact, approve.KindPrefix, approve.KindWrapper, approve.KindGlob, approve.KindRegex} {
		if kind.String() == name {
			return kind, nil
		}
	}

	if name == "" {
		return 0, errors.New("--kind is required (exact, prefix, wrapper, glob, or regex)")
	}

	return 0, fmt.Errorf("unknown --kind %q (expected exact, prefix, wrapper, glob, or regex)", name)
}

// withSpec sets the fields a spec carries onto a rule built from the payload.
func (s *ruleSpec) withSpec(rule approve.Rule) approve.Rule {
	rule.Message = s.Message
	rule.Sandbox = s.Sandbox
	rule.AsBasename = s.AsBasename
	rule.PermitUnsafeEnvs = slices.Clone(s.PermitUnsafeEnvs)

	return rule
}

// load validates the output format and loads the rules. It reports every failure as exit 2.
func (o *ruleTargetOptions) load(cmd *cobra.Command) (*approve.Store, string, error) {
	switch o.Output {
	case "text", "json":
	default:
		return nil, "", usageError(cmd, "unsupported --output value: %q (supported: text, json)", o.Output)
	}

	root := o.ProjectRoot
	if root == "" {
		def, err := approve.DefaultProjectRoot()
		if err != nil {
			return nil, "", usageError(cmd, "locating the project root: %v", err)
		}
		root = def
	}

	root, err := filepath.Abs(root)
	if err != nil {
		return nil, "", usageError(cmd, "locating the project root: %v", err)
	}

	info, err := os.Stat(root)
	switch {
	case err != nil:
		return nil, "", usageError(cmd, "project root: %v (set --project-root)", err)
	case !info.IsDir():
		return nil, "", usageError(cmd, "project root %s is not a directory (set --project-root)", root)
	}

	store, err := approve.Load(approve.LoadOptions{ProjectRoot: root, ProjectFiles: o.ProjectConfig})
	if err != nil {
		return nil, "", usageError(cmd, "loading approval rules: %v\nrun `%s lint` to see every problem", err, cgInvocation(cmd))
	}

	return store, root, nil
}

// cgInvocation names how cg is run, such as `cg` or `rt cg`, from a `rule` subcommand.
func cgInvocation(cmd *cobra.Command) string {
	if group := cmd.Parent(); group != nil {
		if invocation := model.CommandInvocation(group); invocation != "" {
			return invocation
		}
	}

	return "cg"
}

func layerName(global bool) string {
	if global {
		return approve.GlobalLayerLabel
	}

	return approve.ProjectLayerLabel
}

func (opts *ruleListOptions) run(cmd *cobra.Command) error {
	store, root, err := opts.load(cmd)
	if err != nil {
		return err
	}

	files := store.RuleFiles()
	listed := store.ListRules()

	if opts.Output == "json" {
		res := ruleListResult{
			Version:     ruleJSONVersion,
			ProjectRoot: root,
			Paths:       ruleListPaths{Global: absPath(store.Global.Path), Project: absPath(store.Project.Path)},
			Files:       files,
			Rules:       make([]ruleListedJSON, 0, len(listed)),
		}
		for _, l := range listed {
			res.Rules = append(res.Rules, ruleListedJSON{Layer: l.Layer, Section: string(l.Section), Rule: ruleToJSON(l.Rule)})
		}

		return writeJSON(cmd.OutOrStdout(), res)
	}

	writeRuleListText(cmd.OutOrStdout(), store, files, listed)

	return nil
}

func writeRuleListText(w io.Writer, store *approve.Store, files []approve.RuleFile, listed []approve.ListedRule) {
	header := func(layer, path string) {
		switch layer {
		case approve.BuiltinLayerLabel:
			fmt.Fprintf(w, "%s: (compiled in)\n", layer)
		case approve.GlobalLayerLabel:
			fmt.Fprintf(w, "%s: %s%s\n", layer, absPath(path), absentSuffix(store.Global.Present))
		default:
			fmt.Fprintf(w, "%s: %s%s\n", layer, absPath(path), absentSuffix(store.Project.Present))
		}
	}

	paths := map[string]string{approve.GlobalLayerLabel: store.Global.Path, approve.ProjectLayerLabel: store.Project.Path}

	for _, layer := range []string{approve.BuiltinLayerLabel, approve.GlobalLayerLabel, approve.ProjectLayerLabel} {
		header(layer, paths[layer])

		for _, l := range listed {
			if l.Layer == layer {
				rule := l.Rule
				fmt.Fprintf(w, "  %s %s%s\n", l.Section, rule.String(), ruleFieldsText(&rule))
			}
		}

		if layer == approve.ProjectLayerLabel {
			for _, file := range files {
				if file.State == approve.RuleFileShadowed {
					fmt.Fprintf(w, "  ignored: %s\n", absPath(file.Path))
				}
			}
		}
	}
}

func absentSuffix(present bool) string {
	if present {
		return ""
	}

	return " (absent)"
}

func absPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}

	return path
}

// ruleFieldsText renders the fields of a rule beyond its kind and payload, each with a leading space.
func ruleFieldsText(r *approve.Rule) string {
	var b strings.Builder

	if r.Message != "" {
		fmt.Fprintf(&b, " message=%q", r.Message)
	}
	if r.AsBasename {
		b.WriteString(" as_basename")
	}
	if len(r.PermitUnsafeEnvs) > 0 {
		fmt.Fprintf(&b, " permit_unsafe_envs=%s", strings.Join(r.PermitUnsafeEnvs, ","))
	}
	if r.Sandbox != "" {
		fmt.Fprintf(&b, " sandbox=%s", r.Sandbox)
	}

	return b.String()
}

func ruleToJSON(r approve.Rule) ruleJSON {
	out := ruleJSON{
		Kind:             r.Kind().String(),
		Message:          r.Message,
		AsBasename:       r.AsBasename,
		PermitUnsafeEnvs: r.PermitUnsafeEnvs,
		Sandbox:          r.Sandbox,
	}

	switch r.Kind() {
	case approve.KindExact:
		out.Tokens = r.Exact
	case approve.KindPrefix:
		out.Tokens = r.Prefix
	case approve.KindWrapper:
		out.Tokens = r.Wrapper
	case approve.KindGlob:
		out.Pattern = r.Glob
	case approve.KindRegex:
		out.Pattern = r.Regex
	}

	return out
}

func (opts *ruleAddOptions) run(cmd *cobra.Command, args []string) error {
	section, payload, err := parseRuleArgs(cmd, args, opts.Kind)
	if err != nil {
		return usageError(cmd, "%v", err)
	}

	store, _, err := opts.load(cmd)
	if err != nil {
		return err
	}

	rule := opts.withSpec(payload)
	layer := layerName(opts.Global)

	res, err := store.Add(layer, section, rule, approve.AddOptions{Replace: opts.Replace, Strategy: approve.WriteFresh})
	if err != nil {
		return reportRuleRefusal(cmd, opts.Output, layer, store.LayerPath(layer), section, rule, err, "add")
	}

	warnings := approve.WarningMessages(store.RuleWarnings(layer, section, rule))

	return reportRuleWrite(cmd, opts.Output, layer, section, rule, res, warnings)
}

func (opts *ruleRemoveOptions) run(cmd *cobra.Command, args []string) error {
	section, rule, err := parseRuleArgs(cmd, args, opts.Kind)
	if err != nil {
		return usageError(cmd, "%v", err)
	}

	store, _, err := opts.load(cmd)
	if err != nil {
		return err
	}

	layer := layerName(opts.Global)

	res, err := store.Remove(layer, section, rule, approve.WriteFresh)
	if err != nil {
		return reportRuleRefusal(cmd, opts.Output, layer, store.LayerPath(layer), section, rule, err, "remove")
	}

	return reportRuleWrite(cmd, opts.Output, layer, section, rule, res, nil)
}

func reportRuleWrite(cmd *cobra.Command, output, layer string, section approve.Section, rule approve.Rule, res approve.WriteResult, warnings []string) error {
	changed := res.Outcome != approve.OutcomeUnchanged

	if output == "json" {
		return writeJSON(cmd.OutOrStdout(), ruleWriteResult{
			Version:         ruleJSONVersion,
			Outcome:         string(res.Outcome),
			Layer:           layer,
			Section:         string(section),
			Path:            res.Path,
			Rule:            ruleToJSON(rule),
			Count:           res.Count,
			RestartRequired: changed,
			Warnings:        warnings,
		})
	}

	out := cmd.OutOrStdout()
	fmt.Fprintf(out, "%s: %s %s%s\n", res.Outcome, section, rule.String(), ruleFieldsText(&rule))
	fmt.Fprintf(out, "%s: %s\n", layer, res.Path)

	if res.Count > 1 {
		fmt.Fprintf(out, "%d entries with that kind and payload\n", res.Count)
	}

	if changed {
		fmt.Fprintf(out, "A running `%s mcp` does not see this change. Restart or reconnect it to apply the change.\n", cgInvocation(cmd))
	}

	for _, warning := range warnings {
		fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
	}

	return nil
}

// reportRuleRefusal prints a write that Add or Remove refused, and returns exit code 1. path is the
// absolute path of the target layer's file, which the refusal always names.
func reportRuleRefusal(cmd *cobra.Command, output, layer, path string, section approve.Section, rule approve.Rule, err error, verb string) error {
	refusal := ruleRefusal{
		Version: ruleJSONVersion,
		Error:   ruleErrorJSON{Code: ruleCodeFailed, Message: err.Error()},
		Layer:   layer,
		Section: string(section),
		Path:    path,
		Rule:    ruleToJSON(rule),
	}

	var hints []string

	var conflict *approve.RuleConflictError
	var missing *approve.RuleNotFoundError

	switch {
	case errors.As(err, &conflict):
		refusal.Error.Code = ruleCodeConflict
		existing := ruleToJSON(conflict.Existing)
		refusal.Existing = &existing
		hints = append(hints, "pass --replace to swap it for the new rule")
	case errors.As(err, &missing):
		refusal.Error.Code = ruleCodeNotFound
		refusal.Elsewhere = missing.Elsewhere
		if slices.ContainsFunc(missing.Elsewhere, func(l approve.RuleLocation) bool { return l.Layer == approve.BuiltinLayerLabel }) {
			hints = append(hints, "built-in rules are compiled in and cannot be removed")
		}
	case errors.Is(err, approve.ErrLockTimeout):
		refusal.Error.Code = ruleCodeLockTimeout
		hints = append(hints, "another process is writing the rules file. Try again")
	case errors.Is(err, approve.ErrInvalidRule):
		refusal.Error.Code = ruleCodeInvalid
		hints = append(hints, "the rule itself must change")
	}

	if output == "json" {
		if werr := writeJSON(cmd.OutOrStdout(), refusal); werr != nil {
			return werr
		}

		return &model.ExitError{Code: 1}
	}

	fmt.Fprintf(cmd.ErrOrStderr(), "cannot %s rule: %v\n", verb, err)
	fmt.Fprintf(cmd.ErrOrStderr(), "%s: %s\n", layer, path)
	for _, hint := range hints {
		fmt.Fprintf(cmd.ErrOrStderr(), "%s\n", hint)
	}

	return &model.ExitError{Code: 1}
}
