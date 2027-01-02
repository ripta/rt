package mcp

import (
	"errors"
	"fmt"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// NewTestJudge returns the judge that decides a rules file's tests. It runs the gate's own decision
// over the ruleset it is given, so a test and cg_run cannot disagree.
//
// The judge holds no server. It builds a gate with no store, no pending approvals, and no
// --blindly-allow, and a client that can prompt, so a command no rule matches reads as a prompt and
// never as a fail-closed refusal. It never reads the live ruleset. invocation names the help topic
// in refusals, as for the server.
func NewTestJudge(invocation string) approve.TestJudge {
	g := &gate{invocation: invocation}

	return func(rs *approve.Ruleset, projectPath string, call approve.TestCall) approve.TestJudgement {
		resolved, _ := model.ResolveCommand(call.Argv, call.Cwd)

		d := g.decide(policy{rules: rs, projectPath: projectPath, restart: true}, approvalCall{
			Tool:        "cg_run",
			Argvs:       [][]string{call.Argv},
			Resolutions: []*model.Resolution{resolved},
			Cwd:         call.Cwd,
			Env:         call.Env,
			CanPrompt:   true,
			MultiRound:  true,
		})

		v := d.Verdicts[len(d.Verdicts)-1]
		out := approve.TestJudgement{Decision: v.Decision, Sandbox: v.Sandbox(), Rule: v.Rule}

		if loss := v.SandboxLoss; loss != nil {
			out.Lost = fmt.Sprintf("the refusal only keeps the command from running outside sandbox %q, so it is not "+
				"the refusal a test expects", approve.CutText(loss.Sandbox))
		}

		var refusal *sandboxRefusal
		if errors.As(d.Err, &refusal) {
			out.Block, out.Detail = refusal.kind, refusal.msg
		}

		if plan := d.Plans[len(d.Plans)-1]; plan.Sandbox != nil && (plan.Skip != "" || plan.Ask) {
			out.Block, out.Detail = approve.BlockHost, fmt.Sprintf("cg is inside an outer sandbox, so the profile of sandbox %q does not apply here", approve.CutText(plan.Sandbox.Name))
		}

		return out
	}
}
