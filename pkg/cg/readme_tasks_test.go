package cg

import (
	"strings"
	"testing"

	"github.com/ripta/rt"
)

type readmeTaskDocTest struct {
	Name   string
	Where  string
	Phrase string
}

// The README is the user's only documentation of task-backed approvals, and the limits of what was
// measured are part of it. This pins one phrase per documented point over whitespace-normalized
// text, so deleting a point fails. It does not check that the surrounding prose is true.
var readmeTaskDocTests = []readmeTaskDocTest{
	{Name: "when a task is offered", Where: "rules", Phrase: "cg answers with a task only when all of these hold"},
	{Name: "the key budget in the offer", Where: "rules", Phrase: "The first round needs at most 16 input keys."},
	{Name: "store cap", Where: "rules", Phrase: "The task store, which holds 64 tasks, has room."},
	{Name: "other calls stay synchronous", Where: "rules", Phrase: "Every other call keeps the synchronous flow, which has no deadline."},
	{Name: "command has not run", Where: "rules", Phrase: "The command has not run when the task is created."},
	{Name: "timed-out wait resumes with cg_wait", Where: "rules", Phrase: "Resume it with `cg_wait` on that id."},
	{Name: "wait false", Where: "rules", Phrase: "With `wait=false`, the task completes with the run id once the run starts."},
	{Name: "deadline", Where: "rules", Phrase: "A waiting task expires 5 minutes after the later of its creation and the last `tasks/update` cg received."},
	{Name: "any task's update extends it", Where: "rules", Phrase: "An update for any task counts, even a late one, or one for an id cg does not know."},
	{Name: "an update never revives", Where: "rules", Phrase: "An update never revives a task whose deadline has passed."},
	{Name: "expiry refusal", Where: "rules", Phrase: "It is the refusal with reason `unanswered`, and nothing runs."},
	{Name: "form states its expiry", Where: "rules", Phrase: "Every task-backed form states when it expires, on the last line of its message."},
	{Name: "80 column cut", Where: "rules", Phrase: "Claude Code cuts a form's header line after 73 characters"},
	{Name: "notice not visible beside two commands", Where: "rules", Phrase: "A form with two or more commands does not show it at 80 columns."},
	{Name: "wider terminal not measured", Where: "rules", Phrase: "No terminal wider than 80 columns was."},
	{Name: "no pool form measured", Where: "rules", Phrase: "No pool form was measured"},
	{Name: "a form on screen is not polled", Where: "rules", Phrase: "It sent no `tasks/get` while a form was on screen."},
	{Name: "the task expires while the form stays up", Where: "rules", Phrase: "The task still expires on cg's clock at its deadline. Claude Code does not see that, so the form stays on screen."},
	{Name: "a late answer is ignored", Where: "rules", Phrase: "An answer to it reaches cg after the deadline. cg ignores it."},
	{Name: "other build date is named", Where: "rules", Phrase: "in a build whose version was not recorded"},
	{Name: "16-key lifetime cap", Where: "rules", Phrase: "at most 16 input keys per task over the task's whole life"},
	{Name: "later round skips what does not fit", Where: "rules", Phrase: "The forms that do not fit are skipped with the remember warning. The commands run."},
	{Name: "decline ends the task at once", Where: "rules", Phrase: "A decline or a dismissal of a command's form ends the task at once, without waiting for the other forms."},
	{Name: "decline reasons", Where: "rules", Phrase: "It is `sandbox_declined` when only a sandbox prompt was."},
	{Name: "decline reasons when the round is stale", Where: "rules", Phrase: "When the round is stale, or the rules now refuse a command, the refusal carries that reason instead, such as `stale` or `deny`."},
	{Name: "declined divergence", Where: "rules", Phrase: "A declined `divergence` form does not end the task."},
	{Name: "elicitation hook", Where: "rules", Phrase: "A user's `Elicitation` hook runs for a task's question in a terminal."},
	{Name: "cancel before the run", Where: "rules", Phrase: "A `tasks/cancel` that arrives before the approved run starts cancels the task. Nothing runs."},
	{Name: "cancel after the run", Where: "rules", Phrase: "After the run starts, cg acknowledges the cancel. The run goes on."},
	{Name: "the run is found with cg_list", Where: "rules", Phrase: "Find the run with `cg_list`."},
	{Name: "restart answers from the run record", Where: "rules", Phrase: "It answers `tasks/get` from the run record, or the pool manifest, that carries the task id."},
	{Name: "restart loses the warning", Where: "rules", Phrase: "The remember warning of the gate is the one thing that a restart loses."},
	{Name: "a task waiting at the restart is safe to call again", Where: "rules", Phrase: "A task that was still waiting at the restart has no run. Its id is unknown. Nothing ran. Calling the tool again is safe."},
	{Name: "a pruned run needs a look first", Where: "rules", Phrase: "The model must look in `cg_list`, by command and start time, before it calls again. A second call can run the command twice."},
	{Name: "the cap drops finished tasks", Where: "rules", Phrase: "Fetched ones go first. Unfetched ones where nothing ran go next, and unfetched ones that carry a run result go last."},
	{Name: "waiting tasks are never dropped", Where: "rules", Phrase: "A waiting or working task is never dropped."},
	{Name: "a dropped run is answered from its record", Where: "rules", Phrase: "a `tasks/get` for its id is answered from the run record, as after a restart"},
	{Name: "an accept moves the task to working", Where: "rules", Phrase: "An accept moves the task to working. A working task completes when the run finishes or its wait times out."},
	{Name: "a refusal ends the task at once", Where: "rules", Phrase: "A decline, a dismissal, or a refusal ends the task at once. An expiry ends it at the deadline."},
	{Name: "probe tasks share the cap", Where: "rules", Phrase: "A `cg_task_test` task counts toward the same cap."},
	{Name: "what a cancel tells the model was not captured", Where: "rules", Phrase: "What Claude Code tells the model after a cancel was not captured"},
	{Name: "a one-shot run lists no extension", Where: "rules", Phrase: "A one-shot `claude -p` run lists none."},
	{Name: "stream-json lists it only with the variable", Where: "rules", Phrase: "A stream-json run and an Agent SDK session list none unless `CLAUDE_AUTO_BACKGROUND_TASKS=1` is set."},
	{Name: "sdk switch", Where: "rules", Phrase: "`MCP_SDK_GENERATION=v1` runs the v2 runtime in compatibility mode."},
	{Name: "sdk switch cost", Where: "rules", Phrase: "Token requests can go to a non-local `http://` endpoint"},
	{Name: "negotiation switch", Where: "rules", Phrase: "`MCP_PROTOCOL_NEGOTIATION=legacy` stops Claude Code from asking any server about revision 2026-07-28."},
	{Name: "negotiation switch cost", Where: "rules", Phrase: "Other servers then lose MCP tasks and notification streams."},
	{Name: "background variables are not a switch", Where: "rules", Phrase: "are not a way off tasks. They make Claude wait for the call."},
	{Name: "background variables limit", Where: "rules", Phrase: "A value of 0 was not measured."},
	{Name: "surfaces that cannot answer", Where: "rules", Phrase: "Claude Code then cancels a task that asks a question"},
	{Name: "no field tells surfaces apart", Where: "rules", Phrase: "No request field tells these surfaces from the terminal"},
	{Name: "measured surface switch", Where: "rules", Phrase: "Leaving `CLAUDE_AUTO_BACKGROUND_TASKS` unset is the switch that was measured."},
	{Name: "vs code and desktop not measured", Where: "rules", Phrase: "VS Code and the desktop app were not measured."},
	{Name: "other things not measured", Where: "rules", Phrase: "what Claude Code tells the model after a cancel, a live pool form, a live expiry, the real mod's `tool.call` hook, and the two off-task switches outside a terminal"},
	{Name: "reason code does not bump version", Where: "rules", Phrase: "A reason code added to the list does not bump it either."},
	{Name: "unanswered is listed", Where: "rules", Phrase: "`unanswered` means the user did not answer an approval task by its deadline, and nothing ran."},
	{Name: "unanswered never invites a retry", Where: "rules", Phrase: "Unlike `stale`, it never invites a retry."},
	{Name: "stale is split by path", Where: "rules", Phrase: "On the synchronous flow, when one prompt is unanswered and another was declined, the refusal is `stale`"},
	{Name: "a task declines instead", Where: "rules", Phrase: "In a task that case is `declined`."},
	{Name: "declined names the unanswered", Where: "rules", Phrase: "the text names the commands left unanswered"},
	{Name: "task refusal and tool.call hook", Where: "rules", Phrase: "it may not reach a `tool.call` hook"},
	{Name: "stand-in hook is stamped", Where: "rules", Phrase: "Under Claude Code 2.1.354, observed on 2026-12-21, a stand-in `tool.call` hook saw only"},
	{Name: "real mod not run", Where: "rules", Phrase: "The real mod was not run."},
	{Name: "second round ends on expiry", Where: "rules", Phrase: "or until a decline, an expiry, or a cancel ends it"},
	{Name: "probes are described", Where: "readme", Phrase: "`cg_task_test` answers a call with a task that asks forms"},
	{Name: "a single run records the cap it applied", Where: "readme", Phrase: "A single run records the cap it applied. A pool records its own, and 0 means the call asked for no excerpts."},
	{Name: "run record fields", Where: "readme", Phrase: "The record carries `task_id`, `task_tool`, `wait_until`, `wait_timeout_ms`, `excerpt_bytes`, and `excerpt_from`."},
	{Name: "pool carries the fields in its manifest", Where: "readme", Phrase: "A pool carries them in its manifest, and its member runs carry none."},
}

func TestReadmeTaskDocs(t *testing.T) {
	readme := strings.Join(strings.Fields(rt.README), " ")

	const begin, end = "<!-- cg-rules:begin -->", "<!-- cg-rules:end -->"

	_, rest, ok := strings.Cut(readme, begin)
	if !ok {
		t.Fatalf("README has no %s", begin)
	}
	rules, _, ok := strings.Cut(rest, end)
	if !ok {
		t.Fatalf("README has no %s", end)
	}

	for _, test := range readmeTaskDocTests {
		t.Run(test.Name, func(t *testing.T) {
			text := readme
			if test.Where == "rules" {
				text = rules
			}

			if !strings.Contains(text, test.Phrase) {
				t.Errorf("README %s lacks %q", test.Where, test.Phrase)
			}
		})
	}
}

// The background variables only make Claude wait. Naming them as a way off tasks would send a user
// to a setting that keeps the form open with no deadline, so no sentence may pair them with the two
// switches that do keep a call off tasks.
func TestReadmeNeverNamesBackgroundVariablesAsOffSwitches(t *testing.T) {
	readme := strings.Join(strings.Fields(rt.README), " ")

	offSwitches := []string{"MCP_SDK_GENERATION", "MCP_PROTOCOL_NEGOTIATION"}

	for _, name := range []string{"CLAUDE_CODE_DISABLE_MCP_TASK_BACKGROUND", "CLAUDE_CODE_MCP_AUTO_BACKGROUND_MS"} {
		for _, sentence := range strings.Split(readme, ". ") {
			if !strings.Contains(sentence, name) {
				continue
			}

			for _, off := range offSwitches {
				if strings.Contains(sentence, off) {
					t.Errorf("a sentence names %s beside %s: %q", name, off, sentence)
				}
			}
		}
	}
}
