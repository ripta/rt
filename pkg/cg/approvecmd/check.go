// Package approvecmd implements the `cg check` and `cg lint` subcommands. It
// lives outside package cg because it depends on package approve, which
// itself depends on package cg (for EscapeArgs); package cg cannot import
// approve directly without an import cycle, the same constraint that already
// puts `cg mcp` in its own package.
package approvecmd

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// checkOptions holds the flags for `cg check`.
type checkOptions struct {
	Cwd           string
	Env           map[string]string
	ProjectConfig []string
	Output        string
	Shell         bool
}

// checkResult is the `cg check --output json` payload: the evaluated command,
// the verdict, and the rule that produced it, when there is one.
type checkResult struct {
	Command  []string          `json:"command"`
	Decision string            `json:"decision"`
	Section  string            `json:"section,omitempty"`
	Rule     *approve.RuleInfo `json:"rule,omitempty"`

	// Deciding lists every rule of a tie: the matching rules no other outranks. It is empty when
	// one rule decided, which Rule then names.
	Deciding   []approve.RuleInfo  `json:"deciding,omitempty"`
	Restricted bool                `json:"restricted,omitempty"`
	BadEnvs    []string            `json:"bad_envs,omitempty"`
	Chain      []approve.ChainInfo `json:"chain,omitempty"`
	Skipped    []approve.SkipInfo  `json:"skipped,omitempty"`

	// Sandbox is the sandbox the command would run under, from the deciding rule. It is absent for
	// an unsandboxed command, under allow-all as well.
	Sandbox *approve.SandboxInfo `json:"sandbox,omitempty"`

	// Matches lists every allow that matched the typed command's layer, ranked. Each chain entry
	// carries the same list for its own layer.
	Matches []approve.MatchInfo `json:"matches,omitempty"`

	// Warnings describe the loaded rules, not this command, and do not affect the
	// verdict. A --shell run carries them once, on the aggregate payload.
	Warnings []string `json:"warnings,omitempty"`
}

// checkShellResult is the `cg check --shell --output json` payload: the
// original shell string, the aggregate decision across every command it
// contains, and one checkResult per extracted command.
type checkShellResult struct {
	Shell    string        `json:"shell"`
	Decision string        `json:"decision"`
	Commands []checkResult `json:"commands"`
	Warnings []string      `json:"warnings,omitempty"`
}

// probeScopeShell labels a probe result as the state of the shell cg check runs in. The server probes
// its own process at start, and a shell inside a sandbox does not mean the server is.
const probeScopeShell = "shell"

// sandboxInfoFor describes the sandbox a verdict runs under, or returns nil for none. The probe ran
// in this process, so a nesting result describes the shell cg check runs in, not the server.
func sandboxInfoFor(rs *approve.Ruleset, v approve.Verdict) *approve.SandboxInfo {
	return approve.SandboxInfoFor(rs, v, approve.ReportOptions{ProbeScope: probeScopeShell, ProbeStderr: true})
}

// NewCheckCommand returns the `cg check` subcommand. It evaluates a command
// against the cg_run approval rules without executing it, so a script or an
// operator can ask what would happen before running something for real.
func NewCheckCommand() *cobra.Command {
	opts := &checkOptions{}
	c := &cobra.Command{
		Use:   "check [flags] -- COMMAND [ARGS...]",
		Short: "Check whether the approval rules would run, refuse, or prompt for a command",
		Long: "Evaluate COMMAND against the cg_run approval rules without running it.\n\n" +
			"Exit codes report the verdict: 0 the command would run, 1 it would be\n" +
			"refused, 2 the invocation itself was invalid (bad flags, missing command,\n" +
			"or the approval rules failed to load), 3 no rule matched and it would\n" +
			"prompt for interactive approval.\n\n" +
			"With --shell, COMMAND is instead a single shell command string, e.g.\n" +
			"cg check --shell -- 'git status && git branch'. It is parsed as Bash and\n" +
			"every command it chains or nests, through &&, ||, |, ;, &, subshells, or\n" +
			"command substitution, is checked; the exit code and verdict reflect the\n" +
			"worst outcome across all of them: any refusal refuses, else any prompt\n" +
			"prompts, else it runs.\n\n" +
			"To check a candidate rules file before saving it, pipe it in and pass\n" +
			"--project-config /dev/stdin. The candidate replaces the project file only.\n\n" +
			"The rules reference is the `rules` help topic of cg.",

		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: opts.run,
	}

	c.Flags().StringVar(&opts.Cwd, "cwd", "", "working directory to resolve COMMAND against; defaults to the current directory")
	c.Flags().StringToStringVar(&opts.Env, "env", nil, "environment override to check for dangerous variables (repeatable, KEY=VALUE)")
	c.Flags().StringSliceVar(&opts.ProjectConfig, "project-config", nil,
		"project-specific approval rules files, tried in order (first existing wins; default "+strings.Join(approve.DefaultProjectFiles(), ", ")+"). A relative value joins the project root. An absolute value, or one starting with ~, names that exact file")
	c.Flags().StringVarP(&opts.Output, "output", "o", "text", "output format: text or json")
	c.Flags().BoolVar(&opts.Shell, "shell", false, "treat COMMAND as a single shell command string; check every command it chains or nests instead of a pre-split argv")

	// Stop flag parsing at the first positional so cg flags must precede the
	// program; everything after passes through to the checked command
	// untouched. The -- separator stays honored regardless.
	c.Flags().SetInterspersed(false)

	return c
}

func (opts *checkOptions) run(cmd *cobra.Command, args []string) error {
	switch opts.Output {
	case "text", "json":
	default:
		fmt.Fprintf(cmd.ErrOrStderr(), "unsupported --output value: %q (supported: text, json)\n", opts.Output)
		return &model.ExitError{Code: 2}
	}

	commands, shellSrc, err := opts.resolveCommands(cmd, args)
	if err != nil {
		return err
	}

	store, err := approve.Load(approve.LoadOptions{ProjectFiles: opts.ProjectConfig})
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "loading approval rules: %v\n", err)
		return &model.ExitError{Code: 2}
	}

	resolver := approve.CommandResolver(opts.Cwd)
	verdicts := make([]approve.Verdict, len(commands))
	results := make([]checkResult, len(commands))
	explained := make([][]approve.LayerMatches, len(commands))
	for i, argv := range commands {
		// A command that fails to resolve is not an error here: it just means
		// canonical/resolved path rules cannot match, mirroring how the cg_run gate
		// treats an unresolvable executable. See model.ResolveCommand and gate.check.
		resolved, _ := model.ResolveCommand(argv, opts.Cwd)
		subject := approve.Subject{Argv: argv, Canonical: resolved.CanonicalArgv(), Resolved: resolved.ResolvedArgv()}
		verdicts[i] = store.Ruleset().Evaluate(subject, opts.Env, resolver)
		explained[i] = store.Ruleset().Explain(subject, opts.Env, resolver)
		results[i] = checkResultFrom(argv, verdicts[i], explained[i])
		results[i].Sandbox = sandboxInfoFor(store.Ruleset(), verdicts[i])
	}

	aggregate := aggregateDecision(verdicts)

	warnings := approve.WarningMessages(store.Warnings())

	if opts.Output == "json" {
		var payload any
		if opts.Shell {
			payload = checkShellResult{Shell: shellSrc, Decision: decisionString(aggregate), Commands: results, Warnings: warnings}
		} else {
			results[0].Warnings = warnings
			payload = results[0]
		}
		if err := writeJSON(cmd.OutOrStdout(), payload); err != nil {
			return err
		}
	} else {
		if opts.Shell {
			writeCheckShellText(cmd.OutOrStdout(), shellSrc, commands, verdicts, explained, results, store.Project.Path)
		} else {
			writeCheckText(cmd.OutOrStdout(), commands[0], verdicts[0], explained[0], results[0].Sandbox, store.Project.Path)
		}

		writeRulesPointer(cmd.OutOrStdout(), rulesHelpCommand(cmd), verdicts)

		for _, warning := range warnings {
			fmt.Fprintf(cmd.ErrOrStderr(), "warning: %s\n", warning)
		}
	}

	switch aggregate {
	case approve.DecisionRun:
		return nil
	case approve.DecisionRefuse:
		return &model.ExitError{Code: 1}
	default:
		return &model.ExitError{Code: 3}
	}
}

// resolveCommands turns the command-line invocation into one or more argv
// slices to evaluate. Without --shell, args is used as a single argv
// unchanged. With --shell, args must hold exactly one shell command string,
// which extractShellCommands parses and walks for every command it contains.
func (opts *checkOptions) resolveCommands(cmd *cobra.Command, args []string) (commands [][]string, shellSrc string, err error) {
	if !opts.Shell {
		if len(args) == 0 {
			_ = cmd.Usage()
			return nil, "", &model.ExitError{Code: 2}
		}
		return [][]string{args}, "", nil
	}

	if len(args) != 1 {
		fmt.Fprintln(cmd.ErrOrStderr(), "--shell takes exactly one argument: the shell command string, e.g. cg check --shell -- 'git status && git branch'")
		return nil, "", &model.ExitError{Code: 2}
	}
	shellSrc = args[0]

	commands, parseErr := extractShellCommands(shellSrc)
	if parseErr != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "parsing shell command: %v\n", parseErr)
		return nil, "", &model.ExitError{Code: 2}
	}
	if len(commands) == 0 {
		fmt.Fprintln(cmd.ErrOrStderr(), "no command found in shell string")
		return nil, "", &model.ExitError{Code: 2}
	}

	return commands, shellSrc, nil
}

// aggregateDecision reduces per-command verdicts to one overall decision for
// --shell: any refusal refuses, else any prompt prompts, else it runs. This
// mirrors the deny > allow > restrict > prompt precedence Match already
// applies within a single command, extended across the commands a shell
// string contains.
func aggregateDecision(verdicts []approve.Verdict) approve.Decision {
	agg := approve.DecisionRun
	for _, v := range verdicts {
		switch v.Decision {
		case approve.DecisionRefuse:
			return approve.DecisionRefuse
		case approve.DecisionPrompt:
			agg = approve.DecisionPrompt
		}
	}
	return agg
}

// checkResultFrom builds the JSON payload for a verdict.
func checkResultFrom(argv []string, v approve.Verdict, layers []approve.LayerMatches) checkResult {
	info := approve.DescribeVerdict(v, layers)

	return checkResult{
		Command:    argv,
		Decision:   decisionString(v.Decision),
		Section:    info.Section,
		Rule:       info.Rule,
		Deciding:   info.Deciding,
		Restricted: info.Restricted,
		BadEnvs:    info.BadEnvs,
		Chain:      info.Chain,
		Skipped:    info.Skipped,
		Matches:    info.Matches,
	}
}

// writeCheckText renders a verdict as a short human-readable report.
func writeCheckText(w io.Writer, argv []string, v approve.Verdict, layers []approve.LayerMatches, sb *approve.SandboxInfo, projectPath string) {
	fmt.Fprintf(w, "%s: %s\n", decisionString(v.Decision), model.EscapeArgs(argv))

	if v.Rule != nil {
		kind := ""
		if v.Rule.Kind() == approve.KindWrapper {
			kind = "wrapper "
		}
		fmt.Fprintf(w, "  rule: %s %s%s\n", ruleSectionFor(v), kind, v.Rule.Pattern())
		if v.Rule.Message != "" {
			fmt.Fprintf(w, "  message: %s\n", v.Rule.Message)
		}
	}

	writeSandboxText(w, sb)
	writeTiedText(w, v)

	if len(v.Chain) == 0 {
		if lm, ok := approve.LayerAt(layers, 0); ok {
			writeMatchesText(w, lm, "  ")
		}
	}

	writeChainText(w, v, layers)

	if len(v.BadEnvs) > 0 {
		fmt.Fprintf(w, "  blocked env: %s\n", strings.Join(v.BadEnvs, ", "))
		if v.Rule != nil {
			fmt.Fprintln(w, "  hint: list them under permit_unsafe_envs to allow")
		} else {
			fmt.Fprintf(w, "  hint: add an allow rule with permit_unsafe_envs to %s\n", projectPath)
		}
	}

	if v.Decision == approve.DecisionPrompt {
		fmt.Fprintln(w, "  hint: no rule matched; cg_run would prompt for interactive approval, or fail closed without one")
	}
}

// writeRulesPointer prints one pointer to the rules reference when any verdict asks the agent to
// write a rule: a prompt with no rule matched, or a blocked env.
func writeRulesPointer(w io.Writer, rulesHelp string, verdicts []approve.Verdict) {
	for _, v := range verdicts {
		if v.Decision == approve.DecisionPrompt || len(v.BadEnvs) > 0 {
			fmt.Fprintf(w, "hint: run `%s` for the rule syntax\n", rulesHelp)
			return
		}
	}
}

// writeSandboxText names the sandbox a command would run under, and whether it can be applied.
func writeSandboxText(w io.Writer, sb *approve.SandboxInfo) {
	if sb == nil {
		return
	}

	if !sb.Applicable {
		fmt.Fprintf(w, "  sandbox: %s, which has no block for this platform (%s); defined in %s for: %s\n",
			sb.Name, sb.Platform, sb.File, strings.Join(sb.Backends, ", "))

		return
	}

	fmt.Fprintf(w, "  sandbox: %s (seatbelt profile %s, already_sandboxed: %s, probe in this shell: %s)\n", sb.Name, sb.Profile, sb.AlreadySandboxed, sb.Class)

	if sb.Class == string(model.SandboxNested) {
		fmt.Fprintln(w, "    this shell is inside a sandbox. The server checks its own state at start, and that can differ.")
	}
	if sb.Class != string(model.SandboxApplies) {
		fmt.Fprintf(w, "    probe stderr: %s\n", sb.ProbeStderr)
	}
	if sb.Proxy != "" {
		fmt.Fprintf(w, "    proxy: %s\n", sb.Proxy)
	}
}

// writeTiedText names every rule of a tie. The rules are equally specific, so they decide together.
func writeTiedText(w io.Writer, v approve.Verdict) {
	if len(v.Deciding) < 2 {
		return
	}

	fmt.Fprintf(w, "  decided together by %d equally specific rules:\n", len(v.Deciding))

	for _, r := range v.Deciding {
		fmt.Fprintf(w, "    %s", r.String())
		if r.Message != "" {
			fmt.Fprintf(w, ": %s", r.Message)
		}
		fmt.Fprintln(w)
	}
}

// writeChainText renders the wrapper chain behind a verdict, then the wrapper
// rules that matched and did not peel. Every layer of a chain must permit a
// dangerous override, so a refusal names the layer that refused it.
func writeChainText(w io.Writer, v approve.Verdict, layers []approve.LayerMatches) {
	if len(v.Chain) > 0 {
		fmt.Fprintln(w, "  chain:")
	}

	for i, cl := range v.Chain {
		fmt.Fprintf(w, "    [%d] %s", i, model.EscapeArgs(cl.Argv))
		if path := approve.ResolvedPath(cl.Resolution); path != "" {
			fmt.Fprintf(w, " (%s)", path)
		}
		fmt.Fprintln(w)

		if len(cl.Wrappers) > 0 {
			patterns := make([]string, len(cl.Wrappers))
			for j, r := range cl.Wrappers {
				patterns[j] = r.Pattern()
			}
			fmt.Fprintf(w, "        peeled by wrapper %s\n", strings.Join(patterns, " or "))
		}

		switch {
		case cl.Rule == nil:
			fmt.Fprintf(w, "        %s\n", cl.Step)
		case cl.Step == approve.StepPeel:
			fmt.Fprintf(w, "        peel runs, permitted by %s\n", chainRuleLabel(cl))
		case cl.Step == approve.StepInner:
			fmt.Fprintf(w, "        inner verdict stands, peel permitted by %s\n", chainRuleLabel(cl))
		case cl.Step == approve.StepEnvRefusal:
			fmt.Fprintf(w, "        %s: %s\n", cl.Step, chainRuleLabel(cl))
		default:
			fmt.Fprintf(w, "        %s\n", chainRuleLabel(cl))
		}

		if lm, ok := approve.LayerAt(layers, cl.Offset); ok {
			writeMatchesText(w, lm, "        ")
		}
	}

	if len(v.Chain) > 0 && len(v.BadEnvs) > 0 {
		fmt.Fprintf(w, "  env refused at layer [%d]\n", len(v.Chain)-1)
	}

	for _, sk := range v.Skipped {
		fmt.Fprintf(w, "  wrapper %s did not peel at offset %d: %s\n", sk.Rule.Pattern(), sk.Offset, sk.Reason)
	}
}

// writeMatchesText lists every allow that matched a layer, in ranked order. The deciding set is
// marked with a word, so the mark survives without color. A rule outranked by another still shows,
// which tells a rule that did not match from one that matched and ranked lower.
func writeMatchesText(w io.Writer, lm approve.LayerMatches, indent string) {
	if len(lm.Matches) == 0 {
		return
	}

	fmt.Fprintf(w, "%smatching allows, most specific first:\n", indent)

	for _, m := range lm.Matches {
		mark := "outranked"
		if m.Deciding() {
			mark = "deciding"
		}

		fmt.Fprintf(w, "%s  %-9s %s (count %d, %s, %s, %s)\n", indent, mark, matchLabel(m), m.Count, m.Kind, approve.FormName(m), m.Layer)
	}
}

// matchLabel names a match: the rule, or the wrapper chain with the rules its inner layer settled on.
func matchLabel(m approve.Match) string {
	if m.Rule != nil {
		return m.Rule.String()
	}

	wrappers := make([]string, len(m.Wrappers))
	for i, r := range m.Wrappers {
		wrappers[i] = r.Pattern()
	}

	inner := make([]string, len(m.Inner))
	for i, r := range m.Inner {
		inner[i] = r.String()
	}

	return fmt.Sprintf("wrapper %s over %s", strings.Join(wrappers, " or "), strings.Join(inner, " and "))
}

// chainRuleLabel names a chain layer's rule with the list it came from: a wrapper
// rule, or an allow, deny, or restrict rule by the step that settled the layer.
func chainRuleLabel(cl approve.ChainLayer) string {
	pattern := cl.Rule.Pattern()

	switch {
	case cl.Rule.Kind() == approve.KindWrapper:
		return "wrapper " + pattern
	case cl.Step == approve.StepDeny:
		return "deny " + pattern
	case cl.Step == approve.StepRestrict:
		return "restrict " + pattern
	default:
		return "allow " + pattern
	}
}

// writeCheckShellText renders the aggregate decision for the original shell
// string, followed by each extracted command's own verdict via writeCheckText.
func writeCheckShellText(w io.Writer, shellSrc string, commands [][]string, verdicts []approve.Verdict, explained [][]approve.LayerMatches, results []checkResult, projectPath string) {
	fmt.Fprintf(w, "%s: %s\n", decisionString(aggregateDecision(verdicts)), shellSrc)

	for i, argv := range commands {
		fmt.Fprintf(w, "\n[%d] ", i+1)
		writeCheckText(w, argv, verdicts[i], explained[i], results[i].Sandbox, projectPath)
	}
}

// decisionString renders a Decision for both the text and JSON outputs.
func decisionString(d approve.Decision) string { return d.Word() }

// ruleSectionFor names which rule list decided v: allow, deny, or restrict.
func ruleSectionFor(v approve.Verdict) string { return approve.RuleSection(v) }
