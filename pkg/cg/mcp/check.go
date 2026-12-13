package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// maxCandidateBytes bounds the candidate rules text of one call. It is the size a captured stream
// is already held to, which no rules file comes near.
const maxCandidateBytes = maxStreamBytes

// maxCheckIssues caps each issue list of a response. A candidate of bad lines can hold tens of
// thousands of problems, and the first few say what to fix.
const maxCheckIssues = 50

// The processes a verdict's sandbox probe ran in.
const (
	probeScopeServerStart = "server start"
	probeScopeThisCall    = "this call"
)

// checkInput is the argument shape for `cg_check`.
type checkInput struct {
	Commands  [][]string        `json:"commands" jsonschema:"argv lists to check, each as cg_run would take it; at most 100"`
	Cwd       string            `json:"cwd,omitempty" jsonschema:"working directory to resolve the commands against, as for cg_run"`
	Env       map[string]string `json:"env,omitempty" jsonschema:"environment overrides to check for dangerous variables, as for cg_run"`
	Candidate *string           `json:"candidate,omitempty" jsonschema:"text of a project rules file that is not saved yet; it stands in for the project file in the restart verdict, and nothing is written"`
}

// checkOutput is the result shape for `cg_check`.
//
// TooLarge is set instead of any verdict when the encoded result would pass the ceiling. It says what
// to do, and no field of the response is a claim about the commands then.
//
// RestartRequired is set when the restart verdict differs from the live one for any command, and says
// the difference applies only after the server restarts. BinaryChanged is set when the cg executable
// changed since the server started, which makes every cg_run spawn refuse until a restart.
type checkOutput struct {
	Commands        []checkCommand `json:"commands"`
	Restart         checkRestart   `json:"restart"`
	RestartRequired string         `json:"restart_required,omitempty"`
	BinaryChanged   string         `json:"binary_changed,omitempty"`
	Tests           *checkTests    `json:"tests,omitempty"`
	TooLarge        string         `json:"too_large,omitempty"`
}

// checkCommand is one command's two verdicts. Restart is absent when a restarted server would not
// start, which Differs counts as a difference.
type checkCommand struct {
	Command []string      `json:"command"`
	Live    checkVerdict  `json:"live"`
	Restart *checkVerdict `json:"restart,omitempty"`
	Differs bool          `json:"differs"`
}

// checkVerdict is what the gate decides for one command, with the rules behind it.
//
// Decision is run, refuse, or prompt. A refusal carries the gate's own text. FailClosed marks a
// command that needs approval and is refused because this client cannot be asked. PromptFor says what
// the approval is for, a rule or a sandbox, both when it prompts and when it fails closed.
type checkVerdict struct {
	Decision       string     `json:"decision"`
	Refusal        string     `json:"refusal,omitempty"`
	FailClosed     bool       `json:"fail_closed,omitempty"`
	PromptFor      string     `json:"prompt_for,omitempty"`
	SandboxSkipped string     `json:"sandbox_skipped,omitempty"`
	PinnedInner    []checkPin `json:"pinned_inner,omitempty"`
	NotShown       []string   `json:"not_shown,omitempty"`

	// SessionLayer is set on a live verdict that a session rule is behind. It names the rule's
	// lifetime. The comparison with the restart verdict never reads it.
	SessionLayer string `json:"session_layer,omitempty"`

	approve.VerdictInfo

	Sandbox *approve.SandboxInfo `json:"sandbox,omitempty"`

	isCut bool
}

// checkPin is an inner command's executable that the gate pins for a wrapper, by its offset in the
// chain.
type checkPin struct {
	Offset int    `json:"offset"`
	Path   string `json:"path"`
}

// The states of the restart side. A restart that was not evaluated is neither of the other two: a
// guard stopped the check before it could say what a restarted server would do.
const (
	restartWouldStart    = "would_start"
	restartWouldNotStart = "would_not_start"
	restartNotEvaluated  = "not_evaluated"
)

// checkRestart says what a freshly started server would load. State is one of the three above, and
// Summary says why in one sentence when the server would not start or the check was not evaluated.
// Issues lists each problem with its layer, at most maxCheckIssues of them.
//
// ProjectFile is the project file a fresh server loads, or the file a candidate stands in for.
// RuleFiles lists the global file and every project candidate as they are on disk now.
type checkRestart struct {
	State        string             `json:"state"`
	Summary      string             `json:"summary,omitempty"`
	NotEvaluated *checkNotEvaluated `json:"not_evaluated,omitempty"`
	ProjectFile  string             `json:"project_file,omitempty"`
	Candidate    bool               `json:"candidate,omitempty"`
	RuleFiles    []approve.RuleFile `json:"rule_files,omitempty"`
	Issues       []checkIssue       `json:"issues,omitempty"`
	RulesHelp    string             `json:"rules_help,omitempty"`
}

func (r checkRestart) wouldStart() bool { return r.State == restartWouldStart }

// checkNotEvaluated names the guard that stopped the restart check.
type checkNotEvaluated struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// checkIssue is one reason a restarted server would not start.
type checkIssue struct {
	Layer   string `json:"layer"`
	Message string `json:"message"`
}

// checkTests reports the tests of the project file the restart verdict evaluates. The embedded
// report says how many entries parsed and whether their verdicts were checked, so an empty list of
// results is never read as every test passing.
type checkTests struct {
	File string `json:"file"`

	approve.TestReport
}

// The bounds on the tests one call evaluates. The entries are the gated agent's own text when a
// candidate carries them. Each command costs a lookup of its executable, and the rules are matched
// in memory, so these keep a call's work small and fixed.
const (
	maxCheckTests         = maxPoolCommands
	maxCheckShellCommands = 20
)

// maxCheckText caps each piece of candidate text a response echoes back: a judged test's fields,
// and the patterns and names of the rules and sandboxes behind a verdict. Without it a 1 MiB
// candidate comes back as a response of about the same size. The line stays, so the entry is
// still findable in the candidate.
const maxCheckText = 200

// maxCheckMessage caps the sentences a person reads to fix a rule: a rule's message, a refusal, and
// an issue. They run longer than a name, and a cut one still says what to do.
const maxCheckMessage = 500

// maxCheckVerdictItems caps each list inside one verdict: the matches, the chain, the tied rules,
// and the rest. One rule of a candidate can appear in every list of every command, so an uncapped
// response grows with the rules times the commands.
const maxCheckVerdictItems = 10

// maxCheckResponseBytes is the ceiling on an encoded response, with every character of candidate text
// at its worst, which JSON escapes to six bytes. The worst-case test measures 5.1 MiB, and this is that rounded up.
const maxCheckResponseBytes = 6 << 20

// backstopText caps every string of the response, whatever field holds it. The specific bounds are
// tighter. This one catches a field they miss, and is long enough to leave a sentence that carries a
// cut message and advice after it whole.
const backstopText = 1024

// checkCaps is what the calling client can do. The restart verdict uses the same capabilities as the
// live one, since only the ruleset differs between them.
type checkCaps struct {
	CanPrompt  bool
	MultiRound bool
}

func registerCheck(s *mcpsdk.Server, g *gate, origin runOrigin) {
	mcpsdk.AddTool(s, &mcpsdk.Tool{
		Name:        "cg_check",
		Description: checkDescription(model.RulesHelpCommand(g.invocationName())),
		InputSchema: requiredInputSchema[checkInput](),
	}, func(ctx context.Context, req *mcpsdk.CallToolRequest, in checkInput) (*mcpsdk.CallToolResult, checkOutput, error) {
		out, err := handleCheck(ctx, g, origin, checkCaps{CanPrompt: elicitationAvailable(req), MultiRound: multiRoundAvailable(req)}, in)

		return nil, out, err
	})
}

func checkDescription(rulesHelp string) string {
	return "Check what cg_run decides for commands, without running them or writing any file. Each command gets two verdicts. " +
		"live is what cg_run decides now, from the rules this server loaded at start plus any rule remembered since, session rules included. A live verdict that a session rule is behind carries session_layer. " +
		"restart is what a freshly started server would decide, from the rules files on disk or from the candidate. It holds no session rule. " +
		"Rule edits apply only after the server restarts or the client reconnects, so a command whose verdicts differ needs a restart before the restart verdict holds. " +
		"candidate is the text of a project rules file that is not saved yet. It replaces only the project file in the restart verdict, and the global file and the built-in denies are read as a fresh server reads them. " +
		"A candidate or a file that would not load returns its issues and no restart verdict. The restart verdict compiles sandbox profiles as a fresh server does. " +
		"cwd and env are as for cg_run, and a dangerous env override that the gate refuses is refused in both verdicts. " +
		"Matches from every rules layer show their patterns, the deciding rules and the outranked ones. " +
		"tests holds each entry of the project file's tests: section with its result: pass, fail, or skipped. " +
		"Each entry is judged on that file's own rules, and carries a note when the merged rules decide differently. " +
		"Entries and files that cannot be judged say so, and `evaluated` is then false. A malformed entry is listed as an issue. " +
		"Long lists and text in a response are cut, with a count of what is not shown. " +
		"Run `" + rulesHelp + "` in a shell for the rules reference."
}

// handleCheck decides each command twice, once over the live ruleset and once over a fresh load. It
// never touches the pending-approval store, never prompts, and never writes. The live decision is the
// one cg_run makes, and the restart decision runs the same code over the fresh ruleset.
func handleCheck(ctx context.Context, g *gate, origin runOrigin, caps checkCaps, in checkInput) (checkOutput, error) {
	if g == nil || g.store == nil {
		return checkOutput{}, errors.New("cg_check refused: this server holds no approval rules to check against")
	}

	if err := validateCheckInput(in); err != nil {
		return checkOutput{}, err
	}

	var candidate []byte
	if in.Candidate != nil {
		candidate = []byte(*in.Candidate)
	}

	fresh := approve.LoadFresh(ctx, g.store.LoadOptions(), candidate, in.Candidate != nil)

	out := checkOutput{Commands: make([]checkCommand, len(in.Commands)), Restart: g.restartBlock(fresh)}

	live := g.livePolicy()

	var restart policy
	if fresh.Rules != nil {
		restart = policy{rules: fresh.Rules, projectPath: fresh.ProjectPath, restart: true}
	}

	differing := 0
	fromSession := false

	for i, argv := range in.Commands {
		resolved, _ := model.ResolveCommand(argv, in.Cwd)

		call := approvalCall{
			Tool:        "cg_run",
			Argvs:       [][]string{argv},
			Resolutions: []*model.Resolution{resolved},
			Cwd:         in.Cwd,
			Env:         in.Env,
			CanPrompt:   caps.CanPrompt,
			MultiRound:  caps.MultiRound,
		}

		cmd := checkCommand{Command: argv, Live: g.wholeVerdict(live, call, probeScopeServerStart)}

		switch {
		case fresh.NotEvaluated != nil:
		case fresh.Rules == nil:
			cmd.Differs = true
		default:
			v := g.wholeVerdict(restart, call, probeScopeThisCall)
			cmd.Restart = &v
			cmd.Differs = !cmd.Live.sameAs(v)
		}

		if cmd.Differs {
			differing++

			fromSession = fromSession || cmd.Live.SessionLayer != ""
		}

		// The comparison is done, so the verdicts can be cut. Cutting here keeps one command's
		// verdicts in memory at a time, and a command never reads a cut verdict back.
		cmd.Live.cut()

		if cmd.Restart != nil {
			cmd.Restart.cut()
		}

		out.Commands[i] = cmd
	}

	if differing > 0 && fresh.Rules != nil {
		out.RestartRequired = fmt.Sprintf("The restart verdict differs from the live verdict for %d of %d commands. "+
			"The server loaded its rules at start, so the restart verdict applies only after the server restarts or the client reconnects. Until then cg_run keeps the live verdict.",
			differing, len(in.Commands))

		if fromSession {
			out.RestartRequired += " Some of the differences come from session rules, which a restart drops."
		}
	}

	if origin.Supervisor != nil {
		if err := origin.Supervisor.Verify(); err != nil {
			out.BinaryChanged = "cg_run refuses every spawn until the server restarts: " + err.Error()
		}
	}

	out.Tests = g.testsBlock(ctx, fresh)

	out.bound()

	return capResponse(out, maxCheckResponseBytes, g.lintCommand()), nil
}

func validateCheckInput(in checkInput) error {
	if len(in.Commands) == 0 {
		return errors.New("cg_check refused: commands must hold at least one command")
	}

	if len(in.Commands) > maxPoolCommands {
		return fmt.Errorf("cg_check refused: %d commands is over the limit of %d", len(in.Commands), maxPoolCommands)
	}

	for i, argv := range in.Commands {
		if len(argv) == 0 {
			return fmt.Errorf("cg_check refused: command %d must contain at least one element", i)
		}
	}

	if in.Candidate != nil && len(*in.Candidate) > maxCandidateBytes {
		return fmt.Errorf("cg_check refused: the candidate is %d bytes, over the limit of %d", len(*in.Candidate), maxCandidateBytes)
	}

	return nil
}

// wholeVerdict decides a one-command call over p, as cg_run would, and describes the result. The
// description comes from the decision's own verdict. It is built after the decision and never read
// by it.
//
// The verdict is whole: no list or text is cut. Two verdicts are compared whole, and a cut verdict
// can read as equal to a different one. Only the response boundary cuts, through bound.
func (g *gate) wholeVerdict(p policy, call approvalCall, scope string) checkVerdict {
	d := g.decide(p, call)

	v := checkVerdict{Decision: approve.DecisionRefuse.Word()}

	switch d.Kind {
	case decisionRun:
		v.Decision = approve.DecisionRun.Word()
		v.SandboxSkipped = d.Outcome.skipAt(0)
		v.PinnedInner = pinsOf(d.Outcome.Rewrites)
	case decisionPrompt:
		v.Decision = approve.DecisionPrompt.Word()
	case decisionFailClosed:
		v.FailClosed = true
	}

	if d.Err != nil {
		v.Refusal = refusalText(d.Err)
	}

	if d.Kind == decisionPrompt || d.Kind == decisionFailClosed {
		v.PromptFor = "rule"
		if len(d.Needs) == 0 {
			v.PromptFor = "sandbox"
		}
	}

	if len(d.Verdicts) == 0 {
		return v
	}

	resolved := call.Resolutions[0]
	subject := approve.Subject{Argv: call.Argvs[0], Canonical: resolved.CanonicalArgv(), Resolved: resolved.ResolvedArgv()}

	// Under --blindly-allow the gate ranks the allow tier alone. The explain path would describe the
	// full evaluation, which the gate did not run.
	info, sandbox := p.rules.Report(subject, d.Verdicts[0], call.Env, approve.CommandResolver(call.Cwd), approve.ReportOptions{
		ProbeScope: scope,
		NoMatches:  g.blindlyAllow,
	})
	v.VerdictInfo, v.Sandbox = info, sandbox

	if !p.restart && sessionBehind(d.Verdicts[0]) {
		v.SessionLayer = sessionLayerNote
	}

	return v
}

// sessionLayerNote is the one sentence a live verdict carries when a session rule is behind it.
const sessionLayerNote = "A session rule is behind this verdict. It ends on /clear, on a restart, and on a client reconnect."

// sessionBehind reports whether any rule behind a verdict is a session rule: the deciding rules, and
// the rules of every layer of the chain.
func sessionBehind(v approve.Verdict) bool {
	isSession := func(r *approve.Rule) bool { return r != nil && r.Layer() == approve.SessionLayerLabel }

	if isSession(v.Rule) || slices.ContainsFunc(v.Deciding, isSession) {
		return true
	}

	for _, l := range v.Chain {
		if isSession(l.Rule) || slices.ContainsFunc(l.Candidates, isSession) || slices.ContainsFunc(l.Wrappers, isSession) {
			return true
		}
	}

	return false
}

// pinsOf lists the inner pins of a one-command outcome, in chain order.
func pinsOf(rewrites []map[int]string) []checkPin {
	if len(rewrites) == 0 {
		return nil
	}

	var out []checkPin
	for offset, path := range rewrites[0] {
		out = append(out, checkPin{Offset: offset, Path: path})
	}

	slices.SortFunc(out, func(a, b checkPin) int { return a.Offset - b.Offset })

	return out
}

// sameAs reports whether two verdicts make cg_run act the same way: the decision, what a prompt is
// for, the sandbox and why its profile is skipped, and the pinned inner paths. The deciding rule and
// the refusal text are not compared, since two rules can reach the same outcome.
func (v checkVerdict) sameAs(o checkVerdict) bool {
	return v.Decision == o.Decision && v.FailClosed == o.FailClosed && v.PromptFor == o.PromptFor &&
		sandboxName(v.Sandbox) == sandboxName(o.Sandbox) && v.SandboxSkipped == o.SandboxSkipped &&
		slices.Equal(v.PinnedInner, o.PinnedInner)
}

func sandboxName(info *approve.SandboxInfo) string {
	if info == nil {
		return ""
	}

	return info.Name
}

// restartBlock describes what a fresh load found. A project file outside the project tree has its
// problems counted and not quoted, and the block says how to read them.
func (g *gate) restartBlock(fresh approve.FreshLoad) checkRestart {
	out := checkRestart{
		State:       restartWouldStart,
		ProjectFile: fresh.ProjectPath,
		Candidate:   fresh.Candidate,
		RuleFiles:   fresh.Files,
	}

	for _, issue := range fresh.Issues {
		msg := issue.Message
		if issue.Redacted {
			msg += ". Run `" + g.lintCommand() + "` in a shell to read them"
		}

		out.Issues = append(out.Issues, checkIssue{Layer: issue.Layer, Message: msg})

		if issue.Layer == approve.CandidateLayerLabel {
			out.RulesHelp = "Run `" + g.rulesHelp() + "` for the rules reference."
		}
	}

	out.Issues = capMarked(out.Issues, maxCheckIssues, func(more int) checkIssue {
		return checkIssue{Layer: "truncated", Message: fmt.Sprintf("%d more issues are not shown", more)}
	})

	switch {
	case fresh.NotEvaluated != nil:
		ne := &checkNotEvaluated{Path: fresh.NotEvaluated.Path, Reason: clipTo(fresh.NotEvaluated.Reason, maxCheckMessage)}
		if ne.Path == "" {
			ne.Path = fresh.ProjectPath
		}

		out.State, out.NotEvaluated = restartNotEvaluated, ne
		out.Summary = "The restart verdict was not evaluated: " + clipTo(fresh.NotEvaluated.Error(), maxCheckMessage) + ". It makes no claim about whether a restart would start. Run `" + g.lintCommand() + "` in a shell to check the files."
	case fresh.Rules != nil:
	case fresh.Candidate:
		out.State = restartWouldNotStart
		out.Summary = "The candidate would not load, so there is no restart verdict. cg_run is unchanged until a file is saved and the server restarts."
	default:
		out.State = restartWouldNotStart
		out.Summary = "A restarted server would not start with the rules files on disk, and every cg_run would fail until they are fixed. There is no restart verdict."
	}

	return out
}

// lintCommand names `cg lint` as this server's cg is invoked.
func (g *gate) lintCommand() string {
	if inv := g.invocationName(); inv != "" {
		return inv + " lint"
	}

	return "cg lint"
}

// testsBlock reports the tests section of the project file the restart verdict evaluates, and checks
// each against the file's own rules with the gate's own decision. It reads and probes nothing beyond
// what the restart load did. A project file outside the project tree gets a count of its test
// problems and no text, and no command of its is judged or quoted.
func (g *gate) testsBlock(ctx context.Context, fresh approve.FreshLoad) *checkTests {
	suite, ok := fresh.ProjectTests(approve.TestLimits{
		MaxEntries:       maxCheckTests,
		MaxShellCommands: maxCheckShellCommands,
		Stopped:          func() bool { return ctx.Err() != nil },
	})
	if !ok {
		return nil
	}

	if fresh.OutsideTree && !fresh.Candidate {
		shape := suite.Shape()
		out := &checkTests{File: fresh.ProjectPath, TestReport: approve.TestReport{
			Count:        shape.Count,
			NotEvaluated: "the project rules file resolves outside the project tree, so its tests were not evaluated or quoted. Run `" + g.lintCommand() + "` in a shell to check them",
		}}

		if len(shape.Issues) > 0 {
			out.Issues = []string{fmt.Sprintf("%d problems in the tests section are not quoted, since the project rules file resolves outside the project tree. Run `%s` in a shell to read them", len(shape.Issues), g.lintCommand())}
		}

		return out
	}

	out := &checkTests{File: fresh.ProjectPath, TestReport: suite.Run(NewTestJudge(g.invocation))}

	for i, issue := range out.Issues {
		out.Issues[i] = clipTo(issue, maxCheckMessage)
	}

	out.Issues = capMarked(out.Issues, maxCheckIssues, func(more int) string {
		return fmt.Sprintf("%d more issues are not shown", more)
	})

	return out
}

func clipText(s string) string { return clipTo(s, maxCheckText) }

// clipTo cuts s to at most n bytes on a rune boundary and marks the cut.
func clipTo(s string, n int) string {
	if len(s) <= n {
		return s
	}

	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}

	return s[:n] + "…"
}
