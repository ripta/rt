package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

func mustCheck(t *testing.T, g *gate, caps checkCaps, in checkInput) checkOutput {
	t.Helper()

	out, err := handleCheck(context.Background(), g, runOrigin{}, caps, in)
	if err != nil {
		t.Fatalf("handleCheck: %v", err)
	}

	return out
}

func strPtr(s string) *string { return &s }

func rootOf(g *gate) string { return filepath.Dir(g.store.Project.Path) }

func rewriteProject(t *testing.T, g *gate, content string) {
	t.Helper()

	if err := os.WriteFile(g.store.Project.Path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func marshalled(t *testing.T, v any) string {
	t.Helper()

	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}

	return string(data)
}

func TestCheckReturnsLiveAndRestartVerdicts(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)

	out := mustCheck(t, g, checkCaps{CanPrompt: true}, checkInput{Commands: [][]string{{"echo", "hi"}, {"ls"}}})

	if len(out.Commands) != 2 || !out.Restart.wouldStart() {
		t.Fatalf("output = %+v, want two commands and a restart that starts", out)
	}

	for i, want := range []string{"run", "prompt"} {
		cmd := out.Commands[i]
		if cmd.Live.Decision != want || cmd.Restart == nil || cmd.Restart.Decision != want || cmd.Differs {
			t.Errorf("command %d = live %s restart %+v differs %v, want %s in both", i, cmd.Live.Decision, cmd.Restart, cmd.Differs, want)
		}
	}
}

func TestCheckReportsDriftAfterAnEdit(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)
	rewriteProject(t, g, "version: 1\nallow:\n  - prefix: [echo]\n  - prefix: [ls]\n")

	out := mustCheck(t, g, checkCaps{CanPrompt: true}, checkInput{Commands: [][]string{{"ls"}, {"echo"}}})

	ls, echo := out.Commands[0], out.Commands[1]
	if ls.Live.Decision != "prompt" || ls.Restart.Decision != "run" || !ls.Differs {
		t.Errorf("ls = live %s restart %s differs %v, want the edit to show only after a restart", ls.Live.Decision, ls.Restart.Decision, ls.Differs)
	}
	if echo.Differs {
		t.Error("echo differs, want an unchanged command to agree")
	}

	for _, want := range []string{"1 of 2", "restarts", "cg_run keeps the live verdict"} {
		if !strings.Contains(out.RestartRequired, want) {
			t.Errorf("restart_required = %q, want it to contain %q", out.RestartRequired, want)
		}
	}
}

func TestCheckCandidateReplacesOnlyTheProjectLayer(t *testing.T) {
	root := t.TempDir()
	global := filepath.Join(root, "global.yaml")

	if err := os.WriteFile(global, []byte("version: 1\nallow:\n  - prefix: [date]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".cg.yaml"), []byte("version: 1\nallow:\n  - prefix: [echo]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := approve.Load(approve.LoadOptions{GlobalPath: global, ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	g := &gate{store: store}
	out := mustCheck(t, g, checkCaps{CanPrompt: true}, checkInput{
		Commands:  [][]string{{"ls"}, {"date"}, {"echo"}, {"sh", "-c", "x"}},
		Candidate: strPtr("version: 1\nallow:\n  - prefix: [ls]\n"),
	})

	want := map[string]string{"ls": "run", "date": "run", "echo": "prompt", "sh": "refuse"}
	for _, cmd := range out.Commands {
		if got := cmd.Restart.Decision; got != want[cmd.Command[0]] {
			t.Errorf("%s restart = %s, want %s", cmd.Command[0], got, want[cmd.Command[0]])
		}
	}

	if !out.Restart.Candidate || out.Restart.ProjectFile != filepath.Join(root, ".cg.yaml") {
		t.Errorf("restart = %+v, want the candidate named as standing in for .cg.yaml", out.Restart)
	}
}

func TestCheckListsEveryRuleOfATieAndNamesTheSandbox(t *testing.T) {
	f := newSandboxFixture(t)
	f.Probe = fakeProbe(model.SandboxApplies, "")
	f.write("p.sb", "(version 1)\n", 0o644)

	g := f.load("version: 2\nsandboxes:\n  a:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n  b:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n"+
		"allow:\n  - prefix: [echo]\n    sandbox: a\n  - regex: '^echo( |$)'\n    as_basename: true\n    sandbox: b\n  - prefix: [ls]\n    sandbox: a\n", false)

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo", "x"}, {"ls"}}})

	tie := out.Commands[0].Live
	if tie.Decision != "refuse" || len(tie.Deciding) != 2 || !strings.Contains(tie.Refusal, "equally specific") {
		t.Errorf("tie = %s deciding %d %q, want a refusal naming both rules", tie.Decision, len(tie.Deciding), tie.Refusal)
	}

	sandboxed := out.Commands[1].Live
	if sandboxed.Decision != "run" || sandboxName(sandboxed.Sandbox) != "a" || !sandboxed.Sandbox.Applicable {
		t.Errorf("ls = %s with sandbox %+v, want a run that names sandbox a", sandboxed.Decision, sandboxed.Sandbox)
	}
}

func TestCheckInvalidCandidateReturnsLintIssuesAndNoVerdicts(t *testing.T) {
	const bad = "version: 1\nallow:\n  - prefix: [ls]\n    message: nope\n  - regex: '('\n"

	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)
	g.invocation = "rt cg"

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(bad)})

	rewriteProject(t, g, bad)

	_, project, err := approve.Diagnose(g.store.LoadOptions())
	if err != nil {
		t.Fatal(err)
	}

	want := approve.IssueMessages(project.Err)

	var got []string
	for _, issue := range out.Restart.Issues {
		got = append(got, issue.Message)
	}

	if !slices.Equal(got, want) || !strings.Contains(got[0], "line 3") {
		t.Errorf("issues = %q, want cg lint's %q with line numbers", got, want)
	}

	if out.Restart.wouldStart() || out.Commands[0].Restart != nil || out.Commands[0].Live.Decision != "run" {
		t.Errorf("output = %+v, want no restart verdict and an intact live one", out)
	}

	if !strings.Contains(out.Restart.RulesHelp, "`rt cg help rules`") {
		t.Errorf("rules_help = %q, want the invocation's pointer", out.Restart.RulesHelp)
	}

	if strings.Count(marshalled(t, out), "help rules") != 1 {
		t.Errorf("the rules pointer must appear once: %s", marshalled(t, out))
	}
}

// TestCheckIsReadOnly pins what the tool must never do: take part in the approval flow, write a
// file, or swap the live rules. The prompting client and the unmatched command are what would start
// a round if the tool went through the gate's own check.
func TestCheckIsReadOnly(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)

	before := snapshotTree(t, rootOf(g))
	live := g.store.Ruleset()

	out := mustCheck(t, g, checkCaps{CanPrompt: true, MultiRound: true}, checkInput{
		Commands:  [][]string{{"unmatched-program"}, {"echo"}},
		Candidate: strPtr("version: 1\nallow:\n  - prefix: [unmatched-program]\n"),
	})

	if out.Commands[0].Live.Decision != "prompt" || out.Commands[0].Restart.Decision != "run" {
		t.Fatalf("command = %+v, want live prompt and restart run", out.Commands[0])
	}

	if g.pendingApps != nil {
		t.Error("cg_check created a pending approval store")
	}
	if g.store.Ruleset() != live {
		t.Error("cg_check swapped the live ruleset")
	}
	if after := snapshotTree(t, rootOf(g)); !slices.Equal(before, after) {
		t.Errorf("the project tree changed: before %q, after %q", before, after)
	}
}

func snapshotTree(t *testing.T, root string) []string {
	t.Helper()

	var out []string

	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		entry := path + "|" + info.ModTime().String()
		if !info.IsDir() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}

			entry += "|" + string(data)
		}

		out = append(out, entry)

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func TestCheckDescriptionTellsRestartAndPointsAtRulesHelp(t *testing.T) {
	for _, invocation := range []string{"", "rt cg"} {
		g := &gate{blindlyAllow: true, invocation: invocation}
		cs := connectGate(t, g, "", nil)

		res, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}

		var desc string
		for _, tool := range res.Tools {
			if tool.Name == "cg_check" {
				desc = tool.Description
			}
		}

		want := model.RulesHelpCommand(invocation)
		for _, part := range []string{"only after the server restarts", "`" + want + "`", "writing any file", "without running them"} {
			if !strings.Contains(desc, part) {
				t.Errorf("invocation %q: description lacks %q: %s", invocation, part, desc)
			}
		}
	}
}

func TestCheckEnvRefusedInBothVerdicts(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo", "hi"}}, Env: map[string]string{"LD_PRELOAD": "evil.so"}})

	cmd := out.Commands[0]
	for label, v := range map[string]*checkVerdict{"live": &cmd.Live, "restart": cmd.Restart} {
		if v.Decision != "refuse" || !strings.Contains(v.Refusal, "LD_PRELOAD") || !slices.Equal(v.BadEnvs, []string{"LD_PRELOAD"}) {
			t.Errorf("%s = %s %q bad_envs %v, want the env refused", label, v.Decision, v.Refusal, v.BadEnvs)
		}
	}
}

// Outranked matches come from the explain path, and a global rule shows its pattern as in cg check.
func TestCheckShowsOutrankedMatchesFromEveryLayer(t *testing.T) {
	root := t.TempDir()
	global := filepath.Join(root, "global.yaml")

	if err := os.WriteFile(global, []byte("version: 1\nallow:\n  - prefix: [echo]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".cg.yaml"), []byte("version: 1\nallow:\n  - exact: [echo, hi]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := approve.Load(approve.LoadOptions{GlobalPath: global, ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	out := mustCheck(t, &gate{store: store}, checkCaps{}, checkInput{Commands: [][]string{{"echo", "hi"}}})

	for label, v := range map[string]*checkVerdict{"live": &out.Commands[0].Live, "restart": out.Commands[0].Restart} {
		if len(v.Matches) != 2 {
			t.Fatalf("%s matches = %+v, want two", label, v.Matches)
		}

		deciding, outranked := v.Matches[0], v.Matches[1]
		if !deciding.Deciding || deciding.Layer != "project" || outranked.Deciding || outranked.Layer != "global" {
			t.Errorf("%s matches = %+v, want the project exact deciding and the global prefix outranked", label, v.Matches)
		}
		if outranked.Rule == nil || !strings.Contains(outranked.Rule.Pattern, "echo") {
			t.Errorf("%s outranked rule = %+v, want its pattern shown", label, outranked.Rule)
		}
	}
}

func TestCheckBrokenFileOnDiskWouldNotStart(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)
	rewriteProject(t, g, "version: 1\nallow:\n  - prefix: []\n    glob: x\n")

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}})

	if out.Restart.wouldStart() || len(out.Restart.Issues) == 0 || !strings.Contains(out.Restart.Summary, "would not start") {
		t.Fatalf("restart = %+v, want a start failure with its issues", out.Restart)
	}
	if out.Restart.Issues[0].Layer != "project" || !strings.Contains(out.Restart.Issues[0].Message, "line 3") {
		t.Errorf("issues = %+v, want the project file's, with a line", out.Restart.Issues)
	}
	if cmd := out.Commands[0]; cmd.Restart != nil || !cmd.Differs || cmd.Live.Decision != "run" {
		t.Errorf("command = %+v, want the live verdict and no restart verdict", cmd)
	}
	if out.RestartRequired != "" {
		t.Errorf("restart_required = %q, want the start failure to speak instead", out.RestartRequired)
	}
}

func TestCheckReadsTheFilesAgainAfterEveryCall(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)

	rewriteProject(t, g, "version: 1\n")
	if got := mustCheck(t, g, checkCaps{CanPrompt: true}, checkInput{Commands: [][]string{{"echo"}}}).Commands[0].Restart.Decision; got != "prompt" {
		t.Fatalf("first restart = %s, want prompt from the emptied file", got)
	}

	rewriteProject(t, g, "version: 1\nallow:\n  - prefix: [echo]\n")
	if got := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}}).Commands[0].Restart.Decision; got != "run" {
		t.Errorf("second restart = %s, want run from the restored file, never a snapshot", got)
	}
}

func TestCheckReportsAChangedBinary(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	exe := filepath.Join(t.TempDir(), "cg")
	if err := os.WriteFile(exe, []byte("one"), 0o755); err != nil {
		t.Fatal(err)
	}

	id, err := model.NewExecIdentity(exe)
	if err != nil {
		t.Fatal(err)
	}

	origin := runOrigin{Supervisor: id}
	in := checkInput{Commands: [][]string{{"echo"}}}

	out, err := handleCheck(context.Background(), g, origin, checkCaps{}, in)
	if err != nil || out.BinaryChanged != "" {
		t.Fatalf("unchanged: err = %v, binary_changed = %q, want none", err, out.BinaryChanged)
	}

	if err := os.WriteFile(exe, []byte("two"), 0o755); err != nil {
		t.Fatal(err)
	}

	out, err = handleCheck(context.Background(), g, origin, checkCaps{}, in)
	if err != nil || !strings.Contains(out.BinaryChanged, "cg_run refuses every spawn until the server restarts") {
		t.Errorf("changed: err = %v, binary_changed = %q, want the refusal said", err, out.BinaryChanged)
	}
}

// profileFixture is a gate over a sandbox whose probe fails to compile a profile that begins with
// an open parenthesis and nothing else.
func profileFixture(t *testing.T) (*sandboxFixture, *gate) {
	t.Helper()

	f := newSandboxFixture(t)
	f.Probe = func(profile string, _ []string) model.SandboxProbe {
		if strings.HasPrefix(profile, "(broken") {
			return model.SandboxProbe{CompileFailed: true, Class: model.SandboxUnknown, Stderr: "profile: syntax error"}
		}

		return model.SandboxProbe{Class: model.SandboxApplies}
	}
	f.write("p.sb", "(version 1)\n", 0o644)

	return f, f.load("version: 2\nsandboxes:\n  go:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\nallow:\n  - prefix: [echo]\n    sandbox: go\n", false)
}

func TestCheckCompilesProfilesAsAFreshServerDoes(t *testing.T) {
	f, g := profileFixture(t)

	f.write("p.sb", "(broken", 0o644)

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}})

	if out.Restart.wouldStart() || len(out.Restart.Issues) != 1 || !strings.Contains(out.Restart.Issues[0].Message, "does not compile: profile: syntax error") {
		t.Errorf("restart = %+v, want the compile failure reported", out.Restart)
	}
	if out.Commands[0].Live.Decision != "run" {
		t.Errorf("live = %s, want the loaded profile to keep applying", out.Commands[0].Live.Decision)
	}
}

func TestCheckDeletedProfileWouldNotStart(t *testing.T) {
	f, g := profileFixture(t)

	if err := os.Remove(filepath.Join(f.Root, "p.sb")); err != nil {
		t.Fatal(err)
	}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}})

	if out.Restart.wouldStart() || !strings.Contains(out.Restart.Summary, "would not start") || !strings.Contains(marshalled(t, out.Restart.Issues), "reading profile") {
		t.Errorf("restart = %+v, want a restarted server to fail on the missing profile", out.Restart)
	}
}

func TestCheckRestartVerdictCarriesNoProbeStderr(t *testing.T) {
	for _, class := range []model.SandboxClass{model.SandboxNested, model.SandboxUnknown} {
		n := newNestedFixture(t, class, "refuse", false)

		out := mustCheck(t, n.Gate, checkCaps{}, checkInput{Commands: [][]string{n.command()}})
		cmd := out.Commands[0]

		if !strings.Contains(cmd.Live.Refusal, nestedStderr) {
			t.Errorf("%s: live refusal = %q, want cg_run's own text with the probe's stderr", class, cmd.Live.Refusal)
		}
		if strings.Contains(marshalled(t, cmd.Restart), nestedStderr) || strings.Contains(marshalled(t, cmd.Live.Sandbox), nestedStderr) {
			t.Errorf("%s: a verdict carries the probe's stderr: %s", class, marshalled(t, cmd))
		}
		if cmd.Restart.Decision != "refuse" || cmd.Differs {
			t.Errorf("%s: restart = %s differs %v, want the same refusal without the stderr", class, cmd.Restart.Decision, cmd.Differs)
		}
	}
}

func TestCheckOutsideTreeProjectFileQuotesNothing(t *testing.T) {
	const secret = "TOP-SECRET-OUTSIDE-TEXT"

	root := t.TempDir()
	outside := filepath.Join(t.TempDir(), "elsewhere.yaml")

	if err := os.WriteFile(outside, []byte("version: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, ".cg.yaml")); err != nil {
		t.Fatal(err)
	}

	store, err := approve.Load(approve.LoadOptions{GlobalPath: filepath.Join(root, "none.yaml"), ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	g := &gate{store: store, invocation: "rt cg"}

	t.Run("load issues", func(t *testing.T) {
		write := func(content string) {
			if err := os.WriteFile(outside, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		write("version: 1\nallow:\n  - prefix: [ls]\n    message: " + secret + "\n")

		out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}})

		if out.Restart.wouldStart() || strings.Contains(marshalled(t, out), secret) {
			t.Fatalf("output = %s, want a failed start that quotes none of the file", marshalled(t, out))
		}
		if msg := out.Restart.Issues[0].Message; !strings.Contains(msg, "outside the project tree") || !strings.Contains(msg, "`rt cg lint`") {
			t.Errorf("issue = %q, want the cause and how to read the problems", msg)
		}
	})

	t.Run("test issues", func(t *testing.T) {
		if err := os.WriteFile(outside, []byte("version: 1\ntests:\n  - command: [ls]\n    expect: "+secret+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}})

		if !out.Restart.wouldStart() || out.Tests == nil || len(out.Tests.Issues) != 1 || strings.Contains(marshalled(t, out.Tests), secret) {
			t.Errorf("tests = %s, want a count of the problems and none of their text", marshalled(t, out.Tests))
		}
	})
}

func TestCheckReportsOnlyTheEvaluatedProjectFilesTests(t *testing.T) {
	root := t.TempDir()
	global := filepath.Join(root, "global.yaml")

	if err := os.WriteFile(global, []byte("version: 1\ntests:\n  - command: [ls]\n    expect: bogus\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".cg.yaml"), []byte("version: 1\ntests:\n  - command: [ls]\n    expect: prompt\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := approve.Load(approve.LoadOptions{GlobalPath: global, ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	g := &gate{store: store}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}})
	if out.Tests == nil || out.Tests.Count != 1 || len(out.Tests.Issues) != 0 || !out.Tests.Evaluated || out.Tests.Passed != 1 || out.Tests.File != filepath.Join(root, ".cg.yaml") {
		t.Errorf("tests = %+v, want the project file's one entry, with the global file's problem unreported", out.Tests)
	}

	out = mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"ls"}}, Candidate: strPtr("version: 1\n")})
	if out.Tests != nil {
		t.Errorf("tests = %+v, want none for a candidate with no tests, whatever the global file holds", out.Tests)
	}
}

func TestCheckMalformedTestsNeverChangeTheRestartVerdict(t *testing.T) {
	const rules = "version: 2\nallow:\n  - prefix: [echo]\n"
	const bad = "tests:\n  - command: [echo]\n    expect: allow\n"

	g := newTestGate(t, "version: 1\n", false)
	in := checkInput{Commands: [][]string{{"echo"}, {"ls"}}}

	clean := mustCheck(t, g, checkCaps{}, checkInput{Commands: in.Commands, Candidate: strPtr(rules)})

	for name, withBad := range map[string]checkInput{
		"candidate": {Commands: in.Commands, Candidate: strPtr(rules + bad)},
		"on disk":   in,
	} {
		if name == "on disk" {
			rewriteProject(t, g, rules+bad)
		}

		out := mustCheck(t, g, checkCaps{}, withBad)

		if !out.Restart.wouldStart() || out.Tests == nil || !out.Tests.Evaluated || len(out.Tests.Issues) != 1 || !strings.Contains(out.Tests.Issues[0], `expect "allow"`) {
			t.Fatalf("%s: restart %+v tests %+v, want the test issue and a restart that starts", name, out.Restart, out.Tests)
		}

		for i, cmd := range out.Commands {
			if cmd.Restart.Decision != clean.Commands[i].Restart.Decision {
				t.Errorf("%s: %v restart = %s, want %s as without the bad test", name, cmd.Command, cmd.Restart.Decision, clean.Commands[i].Restart.Decision)
			}
		}
	}
}

func TestCheckBounds(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	padded := func(n int) *string {
		text := "version: 1\n"
		text += strings.Repeat("#", n-len(text)-1) + "\n"

		return &text
	}

	tooMany := make([][]string, maxPoolCommands+1)
	for i := range tooMany {
		tooMany[i] = []string{"echo"}
	}

	tests := []struct {
		Name    string
		In      checkInput
		WantErr string
	}{
		{Name: "no commands", In: checkInput{}, WantErr: "at least one command"},
		{Name: "an empty command", In: checkInput{Commands: [][]string{{"echo"}, {}}}, WantErr: "command 1 must contain"},
		{Name: "one command too many", In: checkInput{Commands: tooMany}, WantErr: "over the limit of 100"},
		{Name: "a candidate one byte over", In: checkInput{Commands: [][]string{{"echo"}}, Candidate: padded(maxCandidateBytes + 1)}, WantErr: "over the limit"},
		{Name: "a candidate at the limit", In: checkInput{Commands: [][]string{{"echo"}}, Candidate: padded(maxCandidateBytes)}},
		{Name: "commands at the limit", In: checkInput{Commands: tooMany[:maxPoolCommands]}},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			_, err := handleCheck(context.Background(), g, runOrigin{}, checkCaps{}, test.In)

			switch {
			case test.WantErr == "" && err != nil:
				t.Errorf("handleCheck = %v, want it accepted", err)
			case test.WantErr != "" && (err == nil || !strings.Contains(err.Error(), test.WantErr)):
				t.Errorf("handleCheck = %v, want an error containing %q", err, test.WantErr)
			}
		})
	}
}

func TestCheckRefusesAServerWithNoRules(t *testing.T) {
	if _, err := handleCheck(context.Background(), &gate{blindlyAllow: true}, runOrigin{}, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}}); err == nil {
		t.Error("handleCheck with no store = nil, want an error")
	}
}

// TestCheckOverMCP runs the tool through a client, which checks the schema the SDK derives for the
// input and the output as a client sees them.
func TestCheckOverMCP(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)
	cs := connectGate(t, g, "", nil)

	res, err := cs.CallTool(context.Background(), &mcpsdk.CallToolParams{
		Name: "cg_check",
		Arguments: map[string]any{
			"commands":  [][]string{{"echo", "hi"}, {"ls"}},
			"candidate": "version: 1\nallow:\n  - prefix: [ls]\n",
		},
	})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("result = %+v, want success", res.Content)
	}

	raw, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}

	var out checkOutput
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decoding %s: %v", raw, err)
	}

	if len(out.Commands) != 2 || out.Commands[1].Live.Decision != "refuse" || out.Commands[1].Restart.Decision != "run" || !out.Commands[1].Differs {
		t.Errorf("output = %s, want ls to be refused live for a client that cannot prompt and run after a restart", raw)
	}

}

func TestCheckReportsRestartNotEvaluatedWhenAFileIsNotRegular(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)

	if err := os.Remove(g.store.Project.Path); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(g.store.Project.Path, 0o600); err != nil {
		t.Skipf("no FIFO here: %v", err)
	}

	type result struct {
		out checkOutput
		err error
	}

	done := make(chan result, 1)
	go func() {
		out, err := handleCheck(context.Background(), g, runOrigin{}, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}})
		done <- result{out, err}
	}()

	var res result

	select {
	case res = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("cg_check did not return: a read blocked")
	}

	if res.err != nil {
		t.Fatal(res.err)
	}

	r := res.out.Restart
	if r.State != restartNotEvaluated || r.NotEvaluated == nil || r.NotEvaluated.Path != g.store.Project.Path || r.wouldStart() {
		t.Fatalf("restart = %+v, want a restart that was not evaluated, naming the file", r)
	}
	if !strings.Contains(r.Summary, "not evaluated") || !strings.Contains(r.Summary, "`cg lint`") || strings.Contains(r.Summary, "would not start") {
		t.Errorf("summary = %q, want it to say not evaluated and to point at lint, without claiming a failed start", r.Summary)
	}

	cmd := res.out.Commands[0]
	if cmd.Restart != nil || cmd.Differs || res.out.RestartRequired != "" || cmd.Live.Decision != "run" {
		t.Errorf("command = %+v, want only the live verdict and no claim of a difference", cmd)
	}
}

func TestCheckReportsRestartNotEvaluatedWhenTheCallEnds(t *testing.T) {
	_, g := profileFixture(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := handleCheck(ctx, g, runOrigin{}, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}})
	if err != nil {
		t.Fatal(err)
	}

	if out.Restart.State != restartNotEvaluated || out.Commands[0].Restart != nil {
		t.Errorf("restart = %+v, want not evaluated once the call ended", out.Restart)
	}
}

func TestCheckReportsRestartNotEvaluatedForTooManySandboxes(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	var b strings.Builder
	b.WriteString("version: 2\nsandboxes:\n")

	for i := 0; i <= approve.MaxFreshSandboxes; i++ {
		fmt.Fprintf(&b, "  s%d:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n", i)
	}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(b.String())})

	if out.Restart.State != restartNotEvaluated || !strings.Contains(out.Restart.NotEvaluated.Reason, "sandboxes") {
		t.Errorf("restart = %+v, want not evaluated for the sandbox cap", out.Restart)
	}
}

// A candidate of bad lines can hold tens of thousands of problems. A 1 MiB candidate of two-line bad
// rules produced 33,824 issues, about 2.6 MB of text, before the lists were capped.
func TestCheckIssueListsAreBounded(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	var rules, tests strings.Builder
	rules.WriteString("version: 1\nallow:\n")
	tests.WriteString("version: 1\ntests:\n")

	for i := 0; i < 3*maxCheckIssues; i++ {
		rules.WriteString("  - prefix: [a]\n    message: x\n")
		tests.WriteString("  - command: [a]\n    expect: bogus\n")
	}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(rules.String())})

	issues := out.Restart.Issues
	if len(issues) != maxCheckIssues+1 || !strings.HasPrefix(issues[maxCheckIssues].Message, fmt.Sprintf("%d more issues", 2*maxCheckIssues)) {
		t.Errorf("restart issues = %d, last %+v, want %d and a count withheld", len(issues), issues[len(issues)-1], maxCheckIssues)
	}

	out = mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(tests.String())})

	list := out.Tests.Issues
	if len(list) != maxCheckIssues+1 || !strings.HasPrefix(list[maxCheckIssues], fmt.Sprintf("%d more issues", 2*maxCheckIssues)) {
		t.Errorf("test issues = %d, want %d and a count withheld", len(list), maxCheckIssues+1)
	}
}
