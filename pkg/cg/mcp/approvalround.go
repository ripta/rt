package mcp

import (
	"bytes"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// divergenceID is the input request id of the trailing divergence form. It sorts after every
// approval id, which matters because a client shows the forms in the key order of the JSON
// object, and Go marshals map keys sorted.
const divergenceID = "divergence"

// approvalID names the input request for form i of n. The index is zero-padded to the width of n
// so that lexical order is form order. Without the padding, "approval-10" would show before
// "approval-2".
func approvalID(i, n int) string {
	return fmt.Sprintf("approval-%0*d", len(strconv.Itoa(n)), i+1)
}

// approvalForm is one approval prompt: the commands it lists, all of which share a suggested rule.
// Inner reports that the rule covers the inner command of a wrapper for at least one of them.
type approvalForm struct {
	Suggestion approve.Suggestion
	Commands   []int
	Inner      bool
}

// promptTarget is the command a prompt asks about. That is the typed command, or the inner
// command a wrapper rule peeled out of it when the wrapper rule is allowed and the inner one
// is not.
type promptTarget struct {
	Offset     int
	Argv       []string
	Resolution *model.Resolution
}

// promptTargetOf finds the command a prompting verdict asks about. The last layer of the chain
// is the one without a rule.
func promptTargetOf(call approvalCall, i int, v approve.Verdict) promptTarget {
	if n := len(v.Chain); n > 0 && v.Chain[n-1].Offset > 0 {
		last := v.Chain[n-1]

		return promptTarget{Offset: last.Offset, Argv: last.Argv, Resolution: last.Resolution}
	}

	return promptTarget{Argv: call.Argvs[i], Resolution: call.Resolutions[i]}
}

// planForms groups the commands that need a prompt by their suggested rule. Groups come in the
// order their first command appears, commands keep call order inside a group, and a group longer
// than maxFormCommands splits into consecutive forms under the same rule.
//
// Whether the program heads a wrapper rule is part of the key. Two spellings of one path can differ
// in that, since a wrapper rule may name one spelling. A form then never mixes a command whose
// remembered rule must stay exact with one whose rule need not, so the box is shown or omitted for
// the whole form.
func planForms(rs *approve.Ruleset, needs []int, targets map[int]promptTarget) []approvalForm {
	var groups []approvalForm
	index := make(map[string]int)

	for _, i := range needs {
		target := targets[i]
		suggestion := rs.Suggest(target.Argv, target.Resolution)
		key := fmt.Sprintf("%t\x00%s", suggestion.HeadsWrapper, strings.Join(suggestion.Tokens, "\x00"))

		at, ok := index[key]
		if !ok {
			at = len(groups)
			index[key] = at
			groups = append(groups, approvalForm{Suggestion: suggestion})
		}

		groups[at].Commands = append(groups[at].Commands, i)
		groups[at].Inner = groups[at].Inner || target.Offset > 0
	}

	var forms []approvalForm
	for _, group := range groups {
		for chunk := range slices.Chunk(group.Commands, maxFormCommands) {
			forms = append(forms, approvalForm{Suggestion: group.Suggestion, Commands: chunk, Inner: group.Inner})
		}
	}

	return forms
}

// approvalRound is one round of approval forms, with what the user was shown. It is not stored until
// the caller says where it lives: the pending store, which hands the client a nonce, or a task.
type approvalRound struct {
	Entry pendingEntry
	Forms mcpsdk.InputRequestMap
}

// buildRound builds the first round of a call that needs approval. It makes one approval form per
// suggested rule among the commands that need a prompt, plus one trailing form when the project rules
// file has changed on disk since it was loaded. Nothing runs and nothing is written until the answers
// arrive.
//
// A command whose sandbox cannot nest under cg's outer sandbox, and says already_sandboxed: ask,
// gets a sandbox form after the rule forms. It has no rule and no remember. A round with only such
// forms shows no divergence form.
//
// A project file that cannot be read is treated as unchanged. The retry reads it again, and a
// remember that cannot read it either is skipped with a warning.
func (g *gate) buildRound(call approvalCall, needs, asks []int, verdicts []approve.Verdict, plans []sandboxPlan) approvalRound {
	commands := make([]pendingCommand, len(call.Argvs))
	for i := range call.Argvs {
		commands[i].Resolution = call.Resolutions[i]

		for _, layer := range verdicts[i].Chain {
			if layer.Offset > 0 {
				commands[i].Chain = append(commands[i].Chain, pendingLayer{Offset: layer.Offset, Resolution: layer.Resolution})
			}
		}
	}

	targets := make(map[int]promptTarget, len(needs))
	for _, i := range needs {
		targets[i] = promptTargetOf(call, i, verdicts[i])
	}

	// The divergence form exists to make a remember safe. A round with no rule form offers no
	// remember, so it asks nothing about the file.
	var changed, unreadable bool
	var current []byte
	if len(needs) > 0 {
		var err error
		changed, current, err = g.store.CheckProjectDivergence()
		if unreadable = err != nil; unreadable {
			changed, current = false, nil
		}
	}

	// One read of the marker serves the epoch the round carries and the choice the forms offer.
	view := g.sessionView()

	plan := planForms(g.store.Ruleset(), needs, targets)
	nested := planNestedForms(asks, plans)
	total := len(plan) + len(nested)

	forms := make(mcpsdk.InputRequestMap, total+1)
	for pos, form := range plan {
		id := approvalID(pos, total)

		argvs := make([][]string, len(form.Commands))
		formTargets := make([]approve.EditTarget, len(form.Commands))
		for j, i := range form.Commands {
			argvs[j] = call.Argvs[i]
			formTargets[j] = approve.EditTarget{Argv: targets[i].Argv, Resolution: targets[i].Resolution}
			commands[i].Prompted = true
			commands[i].Suggestion = form.Suggestion
			commands[i].PromptOffset = targets[i].Offset
			commands[i].Form = id
		}

		forms[id] = &mcpsdk.ElicitParams{
			Message: approvalMessage(argvs, call.Cwd, pos+1, total),
			RequestedSchema: approvalSchema(formSpec{
				Suggestion: form.Suggestion,
				Inner:      form.Inner,
				Note:       g.prefillNote(form.Suggestion, formTargets),
				Path:       g.store.Project.Path,
				Session:    view.Session != "",
			}),
		}
	}

	maps.Copy(forms, nestedRequests(call, nested, commands, len(plan), total))

	if changed {
		forms[divergenceID] = &mcpsdk.ElicitParams{
			Message:         divergenceMessage(g.store.Project.Snapshot, current, g.store.Project.Path),
			RequestedSchema: divergenceSchema(),
		}
	}

	entry := pendingEntry{
		Tool:               call.Tool,
		Argvs:              call.Argvs,
		Cwd:                call.Cwd,
		Env:                call.Env,
		Args:               call.Args,
		Commands:           commands,
		DivergenceSnapshot: current,
		Diverged:           changed,
		Unreadable:         unreadable,
		SessionEpoch:       view.Epoch,
		SessionOffered:     view.Session != "",
	}

	return approvalRound{Entry: entry, Forms: forms}
}

// stash stores a round under a fresh nonce and returns it as the input-required result a client
// answers with a retry.
func (g *gate) stash(call approvalCall, round approvalRound) (gateOutcome, error) {
	nonce, err := g.pending().add(round.Entry)
	if err != nil {
		return gateOutcome{}, refuse(reasonInternal, call, fmt.Errorf("%s refused: %w", call.Tool, err))
	}

	return gateOutcome{Pending: &mcpsdk.CallToolResult{InputRequests: round.Forms, RequestState: nonce}}, nil
}

// answer applies the client's answers to a retry. needs holds the commands the live ruleset
// still wants approved. Every other command was allowed by a rule and needs no answer.
//
// A stale round is refused whole before any answer is read, and nothing is persisted. A command
// that was not prompted, or that now resolves to a different executable, means the user answered
// against a state that no longer holds. They are prompted again on the next call.
//
// Past that check, each form is read once through the ids the pending entry recorded. A decline,
// cancel, or missing answer on a form with commands that still need a prompt refuses the call, but
// only after every accepted form's remember has been persisted, so a user who approved one form
// with a remember chosen does not lose that rule to a problem with another. The first answer error
// is the one reported. Refusal always comes before any spawn.
//
// A remember is saved only when the edit matches every command in its form. An edit that does not
// match, or that is not a rule at all, is a failed edit. On a client that takes more than one
// round, failed edits on accepted forms ask again in a second round, and nothing is persisted or
// run until that round resolves. Otherwise the commands run and the failed remembers are skipped
// with a warning. A decline or an answer error beside a failed edit refuses without asking again.
//
// A form whose commands are all allowed now gates nothing. Its answer is read only for the
// remember, and a problem with it becomes a warning instead of a refusal.
func (g *gate) answer(call approvalCall, entry *pendingEntry, needs, asks []int, verdicts []approve.Verdict, plans []sandboxPlan) (gateOutcome, error) {
	if err := g.staleChecks(call, entry, needs, asks, verdicts, plans); err != nil {
		return gateOutcome{}, err
	}

	ans, formIDs := g.readForms(call, entry, needs, asks, false)

	return g.conclude(call, entry, formIDs, ans)
}

// staleChecks refuses a round that no longer describes the call, before any answer is read. A command
// that now needs a prompt must have been prompted, still resolve to the executable the form showed,
// and still be prompted about the same part of the command. A later round also needs every approval
// the earlier rounds carried.
func (g *gate) staleChecks(call approvalCall, entry *pendingEntry, needs, asks []int, verdicts []approve.Verdict, plans []sandboxPlan) error {
	resolve := approve.CommandResolver(call.Cwd)

	for _, i := range needs {
		cmd := entry.Commands[i]
		if !cmd.Prompted {
			return refuse(reasonStale, call, &pendingRefusal{msg: fmt.Sprintf("%s refused: the rules changed and this command was not part of the approval that was requested; %s", call.Tool, pendingAdvice)}, i)
		}
		if resolutionChanged(cmd.Resolution, call.Resolutions[i]) {
			return refuse(reasonStale, call, &pendingRefusal{msg: fmt.Sprintf("%s refused: the command now resolves to a different executable than the one that was shown; %s", call.Tool, pendingAdvice)}, i)
		}
		if promptTargetOf(call, i, verdicts[i]).Offset != cmd.PromptOffset {
			return refuse(reasonStale, call, &pendingRefusal{msg: fmt.Sprintf("%s refused: the rules changed and the prompt is now about a different part of this command than the one that was shown; %s", call.Tool, pendingAdvice)}, i)
		}

		for _, layer := range cmd.Chain {
			inner := call.Argvs[i][layer.Offset:]
			if resolutionChanged(layer.Resolution, resolve(inner)) {
				return refuse(reasonStale, call, &pendingRefusal{msg: fmt.Sprintf("%s refused: the inner command `%s` now resolves to a different executable than the one that was shown; %s", call.Tool, visibleArgs(inner), pendingAdvice)}, i)
			}
		}
	}

	for _, i := range asks {
		if refusal := staleNested(call, entry, i, plans[i], resolve); refusal != nil {
			return refuse(reasonStale, call, refusal, i)
		}
	}

	if entry.Carry == nil {
		return nil
	}

	for _, i := range asks {
		if !slices.Contains(entry.Carry.Approved, i) {
			return refuse(reasonStale, call, &pendingRefusal{msg: fmt.Sprintf("%s refused: running `%s` without its sandbox was not approved in the earlier round and the rules changed since; %s", call.Tool, visibleArgs(call.Argvs[i]), pendingAdvice)}, i)
		}
	}

	for _, i := range needs {
		if _, again := entry.Carry.Failed[entry.Commands[i].Form]; again || slices.Contains(entry.Carry.Approved, i) {
			continue
		}

		return refuse(reasonStale, call, &pendingRefusal{msg: fmt.Sprintf("%s refused: the command `%s` was not approved in the earlier round and the rules changed since; %s", call.Tool, visibleArgs(call.Argvs[i]), pendingAdvice)}, i)
	}

	return nil
}

// roundAnswers is what one round's answers say. Declined and dismissed hold commands whose prompt was
// refused or closed. Unanswered holds commands whose prompt has no answer, and answerErr is the first
// problem with an answer that was expected.
type roundAnswers struct {
	declined       []int
	dismissed      []int
	nestedDeclined []declinedAsk
	unanswered     []int
	answerErr      error

	rules          []rememberRule
	notes          []string
	failed         []failedEdit
	approved       []int
	approvedNested []int
}

// refusing reports whether an answer refuses the call.
func (a roundAnswers) refusing() bool {
	return a.answerErr != nil || len(a.declined) > 0 || len(a.dismissed) > 0 || len(a.nestedDeclined) > 0
}

// readForms reads each form once, through the ids the pending entry recorded. It writes nothing.
//
// With partial set, a form with no answer only lists its commands as unanswered. That is how a task
// reads a round some of whose keys are still outstanding. Without it, a missing answer is an error,
// since a retry carries every answer it will ever carry.
func (g *gate) readForms(call approvalCall, entry *pendingEntry, needs, asks []int, partial bool) (roundAnswers, []string) {
	var ans roundAnswers

	needed := make([]bool, len(call.Argvs))
	for _, i := range needs {
		needed[i] = true
	}

	if entry.Carry != nil {
		ans.rules = entry.Carry.Rules
		ans.notes = entry.Carry.Notes
		ans.approved = slices.Clone(entry.Carry.Approved)
	}

	formIDs, members := entryForms(entry)
	for _, id := range formIDs {
		if entry.Carry != nil {
			if _, again := entry.Carry.Failed[id]; !again {
				continue
			}
		}

		asking := slices.DeleteFunc(slices.Clone(members[id]), func(i int) bool { return !needed[i] })
		suggestion := entry.Commands[members[id][0]].Suggestion
		targets := entry.formTargets(call, members[id])

		res, err := elicitAnswer(call.Responses, id)
		if len(asking) == 0 {
			if err != nil || res.Action != actionAccept {
				continue
			}

			scope, warning := rememberAnswer(res.Content, entry.SessionOffered)
			if warning != "" {
				ans.notes = append(ans.notes, warning)
			}
			if scope == scopeNo {
				continue
			}

			kind, tokens, failure := g.readRemember(res.Content, scope, suggestion.Tokens, targets)
			if failure != nil {
				ans.notes = append(ans.notes, skippedEdit(g.editNote(failure, targets)))
				continue
			}

			ans.rules = addRememberRule(ans.rules, scope, kind, tokens, false)
			continue
		}

		if err != nil {
			if ans.answerErr == nil && !partial {
				ans.answerErr = err
			}
			ans.unanswered = append(ans.unanswered, asking...)
			continue
		}

		// A declined or cancelled prompt refuses its commands this once and persists nothing.
		// Elicitation only returns form content on accept, so the remember choice cannot ride
		// along with a decline to record a deny rule. We deliberately do not add an in-form
		// "always accept / always decline" enum to work around that: the prompt already carries
		// Accept and Decline buttons, and duplicating that choice inside the form is clunky.
		if res.Action == actionCancel {
			ans.dismissed = append(ans.dismissed, asking...)
			continue
		}
		if res.Action != actionAccept {
			ans.declined = append(ans.declined, asking...)
			continue
		}

		scope, warning := rememberAnswer(res.Content, entry.SessionOffered)
		if warning != "" {
			ans.notes = append(ans.notes, warning)
		}
		if scope == scopeNo {
			ans.approved = append(ans.approved, asking...)
			continue
		}

		kind, tokens, failure := g.readRemember(res.Content, scope, suggestion.Tokens, targets)
		if failure != nil {
			ans.failed = append(ans.failed, failedEdit{ID: id, Asking: asking, Targets: targets, Scope: scope, Failure: failure})
			continue
		}

		ans.approved = append(ans.approved, asking...)
		ans.rules = addRememberRule(ans.rules, scope, kind, tokens, true)
	}

	approvedNested, nestedDeclined, nestedUnanswered, nestedErr := readNested(call, entry, asks, partial)
	if ans.answerErr == nil {
		ans.answerErr = nestedErr
	}

	ans.unanswered = append(ans.unanswered, nestedUnanswered...)
	ans.approved = append(ans.approved, approvedNested...)
	ans.approvedNested = approvedNested
	ans.nestedDeclined = nestedDeclined

	return ans, formIDs
}

// conclude turns what the forms said into an outcome. It asks a second round when remember edits
// failed and the client takes one, writes the remembers, and refuses for a decline or a bad answer.
// The refusals still carry the remember warning, and the commands still unanswered when a task ended
// the round at a decline.
func (g *gate) conclude(call approvalCall, entry *pendingEntry, formIDs []string, ans roundAnswers) (gateOutcome, error) {
	var again, skipped []failedEdit
	var offered bool
	if len(ans.failed) > 0 && !ans.refusing() && call.MultiRound {
		again, skipped, offered = g.splitFailed(call, entry, ans.failed)
	} else {
		skipped = ans.failed
	}

	if len(again) > 0 {
		round := g.askAgain(call, entry, formIDs, again, skipped, ans.rules, ans.notes, ans.approved, offered)

		return gateOutcome{Again: &round}, nil
	}

	notes := ans.notes
	for _, f := range skipped {
		notes = append(notes, skippedEdit(g.editNote(f.Failure, f.Targets)))
	}

	// The refusals below still carry the remember warning. The rules from the accepted forms were
	// already written or skipped, and the user would otherwise never learn which.
	notes = append(notes, g.commitRemembered(call, entry, ans.rules)...)

	warning := strings.Join(notes, "; ")
	if ans.answerErr != nil {
		if warning != "" {
			return gateOutcome{}, refuse(reasonStale, call, fmt.Errorf("%s refused: %w\n%s", call.Tool, ans.answerErr, warning), ans.unanswered...)
		}

		return gateOutcome{}, refuse(reasonStale, call, fmt.Errorf("%s refused: %w", call.Tool, ans.answerErr), ans.unanswered...)
	}
	if ans.refusing() {
		var refusals []string

		pool := len(call.Argvs) > 1
		left := sortedArgvs(call, ans.unanswered)

		if len(ans.declined) > 0 {
			refusals = append(refusals, declinedError(call.Tool, sortedArgvs(call, ans.declined), pool, left, warning).Error())
			warning, left = "", nil
		}
		if len(ans.dismissed) > 0 {
			refusals = append(refusals, dismissedError(call.Tool, sortedArgvs(call, ans.dismissed), pool, left, warning).Error())
			warning, left = "", nil
		}

		var nestedIdx []int
		if len(ans.nestedDeclined) > 0 {
			slices.SortFunc(ans.nestedDeclined, func(a, b declinedAsk) int { return a.Index - b.Index })

			nestedErr := nestedDeclinedError(call.Tool, ans.nestedDeclined, len(call.Argvs) > 1).Error()
			if len(left) > 0 {
				nestedErr += "\n" + leftUnansweredText(left)
			}
			if warning != "" {
				nestedErr += "\n" + warning
			}

			refusals = append(refusals, nestedErr)

			for _, d := range ans.nestedDeclined {
				nestedIdx = append(nestedIdx, d.Index)
			}
		}

		// A dismissed prompt keeps the declined code: the trailer's contract defines declined as
		// declined or cancelled, so only the text tells the two apart.
		err := errors.New(strings.Join(refusals, "\n"))
		if plain := append(slices.Clone(ans.declined), ans.dismissed...); len(plain) > 0 {
			return gateOutcome{}, refuse(reasonDeclined, call, err, plain...)
		}

		return gateOutcome{}, refuse(reasonSandboxDeclined, call, err, nestedIdx...)
	}

	return gateOutcome{Warning: warning, NestedApproved: ans.approvedNested}, nil
}

// refuseOnDecline reads a round some of whose answers are still outstanding. When a form that gates a
// command was declined or dismissed, it returns the refusal, after the remembers the accepted
// forms asked for are written. A decline never waits for the other forms. The refusal names the
// commands that were not answered. Otherwise it returns nil and nothing is written.
//
// The rules and the commands are judged as they stand now, so a round that no longer describes the
// call refuses as stale, as a retry's would.
func (g *gate) refuseOnDecline(call approvalCall, entry *pendingEntry) error {
	d := g.decide(g.livePolicy(), call)
	if d.Kind == decisionRefuse || d.Kind == decisionFailClosed {
		return d.Err
	}

	if err := g.staleChecks(call, entry, d.Needs, d.Asks, d.Verdicts, d.Plans); err != nil {
		return err
	}

	ans, formIDs := g.readForms(call, entry, d.Needs, d.Asks, true)
	if !ans.refusing() {
		return nil
	}

	call.MultiRound = false

	_, err := g.conclude(call, entry, formIDs, ans)

	return err
}

// settledRound is what a round holds when its deadline passes or the client cancels it. Answered and
// Unanswered name the commands, in command order. UnansweredIdx holds the indexes of the commands that
// were not answered, or of every command when none is left unanswered. Warning is the remember
// diagnostic.
type settledRound struct {
	Answered      [][]string
	Unanswered    [][]string
	UnansweredIdx []int
	Warning       string
}

// settleUnanswered ends a round nobody finished answering. The remembers the user already accepted are
// written, as a decline writes them. A remember that cannot be written says so in the warning.
//
// A round that no longer describes the call, because the rules changed or an executable resolves
// elsewhere, writes nothing and says so. The caller still ends the task as unanswered. A stale code
// would invite the retry that an expired approval must not.
func (g *gate) settleUnanswered(call approvalCall, entry *pendingEntry) settledRound {
	needs, asks := promptedCommands(entry)
	stale := false

	d := g.decide(g.livePolicy(), call)
	switch d.Kind {
	case decisionRefuse, decisionFailClosed:
		stale = true
	default:
		needs, asks = d.Needs, d.Asks
		stale = g.staleChecks(call, entry, d.Needs, d.Asks, d.Verdicts, d.Plans) != nil
		if stale {
			needs, asks = promptedCommands(entry)
		}
	}

	ans, _ := g.readForms(call, entry, needs, asks, true)

	notes := slices.Clone(ans.notes)
	for _, f := range ans.failed {
		notes = append(notes, skippedEdit(g.editNote(f.Failure, f.Targets)))
	}

	if stale {
		if len(ans.rules) > 0 {
			notes = append(notes, "skipping remember: the rules changed since the approval was requested, so the accepted rules were not saved")
		}
	} else {
		notes = append(notes, g.commitRemembered(call, entry, ans.rules)...)
	}

	unanswered := uniqueSorted(ans.unanswered)
	idx := unanswered

	if len(idx) == 0 {
		idx = nil
	}

	return settledRound{
		Answered:      sortedArgvs(call, uniqueSorted(ans.approved)),
		Unanswered:    sortedArgvs(call, unanswered),
		UnansweredIdx: idx,
		Warning:       strings.Join(notes, "; "),
	}
}

// promptedCommands lists the commands a round asked about, by rule form and by sandbox form. It is the
// reading of a round when the live rules cannot say which commands still need a prompt.
func promptedCommands(entry *pendingEntry) (needs, asks []int) {
	for i, cmd := range entry.Commands {
		if cmd.Prompted {
			needs = append(needs, i)
		}
		if cmd.NestedForm != "" {
			asks = append(asks, i)
		}
	}

	return needs, asks
}

// failedEdit is a form whose remember the gate could not save as submitted.
type failedEdit struct {
	ID      string
	Asking  []int
	Targets []approve.EditTarget
	Scope   rememberScope
	Failure *editFailure
}

// splitFailed decides which failed edits a second round asks about. A project edit is asked again
// only when the round's remembers would be written, because asking about one that the file's state
// will skip anyway wastes the user's answer. A session edit is asked again only while the session is
// still offered, which is when a usable marker names a session and no signal bumped the epoch since
// the first round. The rest are skipped with a warning.
//
// A call with a key limit asks at most that many forms again, in form order. The rest are skipped
// with a warning.
//
// Both answers come from one read of the marker, so the form and the later accept agree on it.
func (g *gate) splitFailed(call approvalCall, entry *pendingEntry, failed []failedEdit) (again, skipped []failedEdit, offered bool) {
	var writable *bool

	view := g.sessionView()
	stillOffered := view.Session != "" && view.Epoch == entry.SessionEpoch

	for _, f := range failed {
		ask := false

		switch f.Scope {
		case scopeProject:
			if writable == nil {
				ok := g.planWrite(entry, call.Responses).Skip == nil
				writable = &ok
			}

			ask = *writable
		case scopeSession:
			ask = stillOffered
		}

		if ask && call.KeyLimit > 0 && len(again) >= call.KeyLimit {
			ask = false
		}

		if ask {
			again = append(again, f)
		} else {
			skipped = append(skipped, f)
		}
	}

	return again, skipped, stillOffered
}

// askAgain builds the second round for a retry whose remember edits failed. It shows only the failed
// forms, each at the position it had in the first round, and carries everything the first round
// settled in the new entry. The caller stores the round, since the old entry was spent.
//
// Nothing runs and nothing is written. The commands spawn, and every remember lands in one commit,
// after the last round resolves. A form asked again shows the choice it failed with, and lists the
// session choice only while offered says the session is still usable.
//
// The divergence answer is resolved now and carried, because a form asked again can switch to a
// project remember and the later round has no divergence form.
func (g *gate) askAgain(call approvalCall, entry *pendingEntry, formIDs []string, failed, skipped []failedEdit, rules []rememberRule, notes []string, approved []int, offered bool) approvalRound {
	// A skipped form was accepted. Only its remember failed, so its commands stay approved.
	approved = slices.Clone(approved)

	for _, f := range skipped {
		notes = append(notes, skippedEdit(g.editNote(f.Failure, f.Targets)))
		approved = append(approved, f.Asking...)
	}

	carry := &carriedRound{
		Rules:    rules,
		Notes:    notes,
		Approved: approved,
		Failed:   make(map[string]askAgain, len(failed)),
	}

	switch {
	case entry.Carry != nil:
		carry.Divergence = entry.Carry.Divergence
	case entry.Diverged:
		strategy, warning := divergenceStrategy(call.Responses)
		carry.Divergence = &divergenceOutcome{Strategy: strategy, Warning: warning}
	}

	nestedIDs, _ := entryNestedForms(entry)
	total := len(formIDs) + len(nestedIDs)

	forms := make(mcpsdk.InputRequestMap, len(failed))
	for _, f := range failed {
		again := askAgain{Scope: f.Scope, ExtraArgs: f.Failure.ExtraArgs, Note: g.editNote(f.Failure, f.Targets)}
		if f.Failure.Tokens != nil {
			again.Prefill = f.Failure.Tokens
			again.Note += " The field holds the edit that failed."
		} else {
			again.Note += " The field holds the original command."
		}

		carry.Failed[f.ID] = again

		argvs := make([][]string, len(f.Asking))
		for j, i := range f.Asking {
			argvs[j] = call.Argvs[i]
		}

		inner := slices.ContainsFunc(f.Asking, func(i int) bool { return entry.Commands[i].PromptOffset > 0 })
		suggestion := entry.Commands[f.Asking[0]].Suggestion

		forms[f.ID] = &mcpsdk.ElicitParams{
			Message: askAgainMessage(argvs, call.Cwd, slices.Index(formIDs, f.ID)+1, total),
			RequestedSchema: approvalSchema(formSpec{
				Suggestion: suggestion,
				Prefill:    again.Prefill,
				ExtraArgs:  again.ExtraArgs,
				Inner:      inner,
				Note:       again.Note,
				Path:       g.store.Project.Path,
				Session:    offered,
				Remember:   f.Scope,

				NoteNamesCredential: f.Failure.Reason == editCredential,
			}),
		}
	}

	next := *entry
	next.Carry = carry
	next.SessionOffered = offered

	return approvalRound{Entry: next, Forms: forms}
}

// skippedEdit words the warning for a failed edit that is not asked about again.
func skippedEdit(note string) string {
	return "skipping remember: " + note
}

// entryForms lists the approval form ids of a pending entry in form order, with the commands each
// one covered. Ids are zero-padded, so sorting them lexically sorts them numerically.
func entryForms(entry *pendingEntry) ([]string, map[string][]int) {
	members := make(map[string][]int)
	for i, cmd := range entry.Commands {
		if cmd.Form != "" {
			members[cmd.Form] = append(members[cmd.Form], i)
		}
	}

	ids := slices.Sorted(maps.Keys(members))

	return ids, members
}

// rememberRule is a rule a user asked to save, of the kind inferred from the edit.
//
// Retryable reports whether any form that asked for it still held a command needing a prompt.
// Calling the tool again offers such a rule afresh. For any other rule the commands no longer
// prompt, so a new call would never offer it.
type rememberRule struct {
	Scope     rememberScope
	Kind      approve.RuleKind
	Tokens    []string
	Retryable bool
}

// addRememberRule adds a rule once. Several forms of one group carry the same rule, and saving it
// twice would only duplicate the entry. An exact and a prefix rule over the same tokens are two
// rules, since they allow different things. The same tokens kept for the session and for the
// project are two rules as well, since they end at different times.
func addRememberRule(rules []rememberRule, scope rememberScope, kind approve.RuleKind, tokens []string, retryable bool) []rememberRule {
	for i := range rules {
		if rules[i].Scope == scope && rules[i].Kind == kind && slices.Equal(rules[i].Tokens, tokens) {
			rules[i].Retryable = rules[i].Retryable || retryable

			return rules
		}
	}

	return append(rules, rememberRule{Scope: scope, Kind: kind, Tokens: tokens, Retryable: retryable})
}

// commitRemembered keeps the rules remembered in one round, each where its scope says. It returns
// the diagnostics the caller surfaces in the tool result.
//
// Only the rules that save to the project file reach the file checks and the divergence answer. The
// session rules go to the session layer in one call, so the marker is read once for the round.
func (g *gate) commitRemembered(call approvalCall, entry *pendingEntry, rules []rememberRule) []string {
	var project, session []rememberRule
	for _, r := range rules {
		if r.Scope == scopeSession {
			session = append(session, r)
		} else {
			project = append(project, r)
		}
	}

	var notes []string

	if persisted := g.persistRemembered(call, entry, project); persisted != "" {
		notes = append(notes, persisted)
	}

	if len(session) > 0 {
		notes = append(notes, g.rememberSession(entry.SessionEpoch, session)...)
	}

	return notes
}

// persistRemembered writes the rules remembered in one round with a single divergence answer.
// Persistence is best-effort: the commands were approved, so a write failure or a skipped
// divergence still lets the run proceed. It returns a diagnostic the caller surfaces in the tool
// result, or empty on success, rather than writing to the server's stderr, which an MCP host
// would bleed onto the screen.
func (g *gate) persistRemembered(call approvalCall, entry *pendingEntry, rules []rememberRule) string {
	if len(rules) == 0 {
		return ""
	}

	plan := g.planWrite(entry, call.Responses)
	if plan.Skip != nil {
		return plan.Skip(rules)
	}

	var failures []string
	for _, rule := range rules {
		if err := g.writeRemembered(rule, plan.Strategy); err != nil {
			failures = append(failures, rememberFailure(g.store.Project.Path, rule, err))
		}
	}

	return strings.Join(failures, "; ")
}

// writePlan is how a round's remembers would be written. Skip is nil when they can be, and
// otherwise words the skip for a set of rules.
type writePlan struct {
	Strategy approve.WriteStrategy
	Skip     func(rules []rememberRule) string
}

// planWrite decides whether the round's remembers can be written, and how.
//
// The file on disk must still be what the first round saw. Otherwise the user's choice describes
// a file that no longer exists, and an unreviewed change is never adopted.
//
// When the first round showed no divergence form, the file need only match the store's live
// snapshot. A rule that cg itself wrote between the two calls moves that snapshot, and skipping
// for it would drop a remember the user asked for. A round that showed a diff keeps the stricter
// check, since the user's choice describes that diff.
//
// The divergence answer comes from the responses, or from the entry when an earlier round already
// read it. A later round has no divergence form of its own.
func (g *gate) planWrite(entry *pendingEntry, responses mcpsdk.InputResponseMap) writePlan {
	path := g.store.Project.Path
	skip := func(reason string) writePlan {
		return writePlan{Skip: func(rules []rememberRule) string { return skippedRemember(path, rules, reason) }}
	}

	if entry.Unreadable {
		return skip("could not be read when the approval was requested")
	}

	changed, current, err := g.store.CheckProjectDivergence()
	if err != nil {
		message := fmt.Sprintf("skipping remember: %v", err)

		return writePlan{Skip: func([]rememberRule) string { return message }}
	}

	stale := changed
	if entry.Diverged {
		stale = !changed || !bytes.Equal(current, entry.DivergenceSnapshot)
	}
	if stale {
		return skip("changed on disk since the approval was requested")
	}

	strategy := approve.WriteDirect
	if entry.Diverged {
		var out divergenceOutcome
		if entry.Carry != nil && entry.Carry.Divergence != nil {
			out = *entry.Carry.Divergence
		} else {
			out.Strategy, out.Warning = divergenceStrategy(responses)
		}

		if out.Strategy < 0 {
			return writePlan{Skip: func([]rememberRule) string { return out.Warning }}
		}

		strategy = out.Strategy
	}

	return writePlan{Strategy: strategy}
}

// writeRemembered saves one remembered rule with the writer for its kind. Remember never creates
// a wrapper rule. A wrapper rule says that a program re-executes its arguments, which only the
// user can know.
func (g *gate) writeRemembered(rule rememberRule, strategy approve.WriteStrategy) error {
	switch rule.Kind {
	case approve.KindExact:
		return g.store.AppendProjectAllowExact(rule.Tokens, strategy)
	case approve.KindPrefix:
		return g.store.AppendProjectAllowPrefix(rule.Tokens, strategy)
	}

	return fmt.Errorf("cannot remember a %s rule", rule.Kind)
}

// skippedRemember words a skip that applies to every rule of the round. reason finishes the
// sentence that begins with the project file's path.
func skippedRemember(path string, rules []rememberRule, reason string) string {
	var out []string
	if slices.ContainsFunc(rules, func(r rememberRule) bool { return r.Retryable }) {
		out = append(out, fmt.Sprintf("skipping remember: %s %s; %s", path, reason, pendingAdvice))
	}

	for _, rule := range rules {
		if !rule.Retryable {
			out = append(out, unsavedRule(path, rule, reason))
		}
	}

	return strings.Join(out, "; ")
}

// unsavedRule words a skipped rule whose commands no longer prompt. It names the rule and the
// file and leaves out the advice to call again, because a new call would not offer the rule.
func unsavedRule(path string, rule rememberRule, reason string) string {
	return fmt.Sprintf("skipping remember: rule %s was not saved because %s %s", renderFlowSeq(approve.RedactCredentials(rule.Tokens)), path, reason)
}

// rememberFailure words a failed rule write. A file that changed between the divergence check and
// the write reads like the other skipped remembers.
func rememberFailure(path string, rule rememberRule, err error) string {
	if errors.Is(err, approve.ErrProjectChanged) {
		return skippedRemember(path, []rememberRule{rule}, "changed on disk since the approval was requested")
	}

	if errors.Is(err, approve.ErrLockTimeout) {
		return skippedRemember(path, []rememberRule{rule}, "is locked by another cg process that is still writing it")
	}

	return fmt.Sprintf("remember write failed: %v", err)
}

// divergenceStrategy reads the trailing form's answer. It returns a negative strategy to skip
// persistence. A skip the user chose carries no warning. A missing answer does, since it means
// the client dropped the form.
func divergenceStrategy(responses mcpsdk.InputResponseMap) (approve.WriteStrategy, string) {
	res, err := elicitAnswer(responses, divergenceID)
	if err != nil {
		return -1, "skipping remember: the client did not answer the divergence prompt"
	}
	if res.Action != actionAccept {
		return -1, ""
	}

	switch choice(res.Content, "choice") {
	case divergeReloadMerge:
		return approve.WriteReloadMerge, ""
	case divergeOverwrite:
		return approve.WriteOverwrite, ""
	default:
		return -1, ""
	}
}

// pendingAdvice is the next step for any refusal that spent its pending entry.
const pendingAdvice = "call the tool again to be prompted afresh"

// pendingRefusal is a refusal that leads with its reason and still matches ErrPendingApproval.
type pendingRefusal struct{ msg string }

func (e *pendingRefusal) Error() string { return e.msg }

func (e *pendingRefusal) Is(target error) bool { return target == ErrPendingApproval }

// elicitAnswer reads the elicitation result for one input request id. A missing or mistyped
// answer means the client did not answer what was asked, and the entry is already spent, so the
// error says to call again.
func elicitAnswer(responses mcpsdk.InputResponseMap, id string) (*mcpsdk.ElicitResult, error) {
	resp, ok := responses[id]
	if !ok {
		return nil, fmt.Errorf("%w: no answer for input request %q", ErrPendingApproval, id)
	}

	res, ok := resp.(*mcpsdk.ElicitResult)
	if !ok || res == nil {
		return nil, fmt.Errorf("%w: input request %q was answered with %T, want an elicitation result", ErrPendingApproval, id, resp)
	}

	return res, nil
}

// resolutionChanged reports whether two resolutions name different executables. The user approved
// the executable that was resolved when the form was built, so a changed one needs a fresh
// prompt.
func resolutionChanged(a, b *model.Resolution) bool {
	if a == nil || b == nil {
		return a != b
	}

	return a.Resolved != b.Resolved || a.Canonical != b.Canonical
}

// sortedArgvs returns the commands at idx in command order.
func sortedArgvs(call approvalCall, idx []int) [][]string {
	sorted := slices.Clone(idx)
	slices.Sort(sorted)

	argvs := make([][]string, len(sorted))
	for j, i := range sorted {
		argvs[j] = call.Argvs[i]
	}

	return argvs
}

// deadlineClock is the layout of a deadline in a refusal: the local time with its zone.
const deadlineClock = "15:04 MST"

// unansweredError refuses a task whose approval nobody answered by its deadline. It says when, says
// nothing ran, and names the commands that were and were not answered when the call asked about more
// than one. It never advises calling the tool again, since the person is away and a second call would
// only stack another prompt for them.
//
// A later round says the earlier rounds were answered, and that only the prompts asked again were
// not. The text is the same for a pool and a single command apart from what did not run.
//
// The warning is the remember diagnostic for the forms that were answered.
func unansweredError(tool string, deadline time.Time, answered, unanswered [][]string, pool, later bool, warning string) error {
	var b strings.Builder

	switch {
	case pool && later:
		fmt.Fprintf(&b, "%s refused: the first round of approval prompts was answered, but the prompts asked again after a remember failed were not answered by %s, so no command ran", tool, deadline.Format(deadlineClock))
	case later:
		fmt.Fprintf(&b, "%s refused: the approval prompt was answered, but the prompt asked again after its remember failed was not answered by %s, so the command did not run", tool, deadline.Format(deadlineClock))
	case pool:
		fmt.Fprintf(&b, "%s refused: not every approval prompt was answered by %s, so no command ran", tool, deadline.Format(deadlineClock))
	default:
		fmt.Fprintf(&b, "%s refused: the approval prompt was not answered by %s, so the command did not run", tool, deadline.Format(deadlineClock))
	}

	if pool && len(answered) > 0 {
		b.WriteString("\nAnswered:")
		for _, argv := range answered {
			fmt.Fprintf(&b, "\n  %s", model.EscapeArgs(argv))
		}
	}

	if pool && len(unanswered) > 0 {
		b.WriteString("\nNot answered:")
		for _, argv := range unanswered {
			fmt.Fprintf(&b, "\n  %s", model.EscapeArgs(argv))
		}
	}

	if warning != "" {
		fmt.Fprintf(&b, "\n%s", warning)
	}

	b.WriteString("\nAsk the user before calling the tool again.")

	return errors.New(b.String())
}

// leftUnansweredText lists the commands whose prompts still had no answer when a task ended at a
// decline. Nothing ran for them either, and the person can ask for them again.
func leftUnansweredText(left [][]string) string {
	var b strings.Builder
	b.WriteString("These commands were not answered, so they did not run either:")

	for _, argv := range left {
		fmt.Fprintf(&b, "\n  %s", model.EscapeArgs(argv))
	}

	return b.String()
}

// dismissedError refuses the call for every command whose prompt was dismissed without an answer,
// listed in command order. It gives no retry advice: a prompt nobody answered may mean the user is
// away, and an automatic retry would only raise the same prompt again.
func dismissedError(tool string, dismissed [][]string, pool bool, left [][]string, warning string) error {
	var b strings.Builder
	if len(dismissed) == 1 {
		fmt.Fprintf(&b, "%s refused: the approval prompt was dismissed without an answer, so the command did not run", tool)
	} else {
		fmt.Fprintf(&b, "%s refused: the approval prompts were dismissed without an answer, so %d commands did not run", tool, len(dismissed))
	}

	if pool {
		for _, argv := range dismissed {
			fmt.Fprintf(&b, "\n  %s", model.EscapeArgs(argv))
		}
	}

	if len(left) > 0 {
		fmt.Fprintf(&b, "\n%s", leftUnansweredText(left))
	}

	if warning != "" {
		fmt.Fprintf(&b, "\n%s", warning)
	}

	return errors.New(b.String())
}

// declinedError refuses the call for every declined command, listed in command order. The warning
// is the remember diagnostic from the accepted forms. A refusal has no result to carry it, so it
// rides in the error text.
//
// A pool is a call with more than one distinct command. It always names what was declined, so the
// user can tell which form refused. A lone command is the one that was asked about.
func declinedError(tool string, declined [][]string, pool bool, left [][]string, warning string) error {
	var b strings.Builder
	if len(declined) == 1 {
		fmt.Fprintf(&b, "%s refused: command was declined at the approval prompt", tool)
	} else {
		fmt.Fprintf(&b, "%s refused: %d commands were declined at the approval prompt", tool, len(declined))
	}

	if pool {
		for _, argv := range declined {
			fmt.Fprintf(&b, "\n  %s", model.EscapeArgs(argv))
		}
	}

	if len(left) > 0 {
		fmt.Fprintf(&b, "\n%s", leftUnansweredText(left))
	}

	if warning != "" {
		fmt.Fprintf(&b, "\n%s", warning)
	}

	return errors.New(b.String())
}

// uniqueSorted returns the indexes in order, each once.
func uniqueSorted(idx []int) []int {
	out := slices.Clone(idx)
	slices.Sort(out)

	return slices.Compact(out)
}
