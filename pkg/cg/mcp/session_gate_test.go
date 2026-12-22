package mcp

import (
	"os"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// sessionGate builds a gate whose session layer reads the scripted marker.
func sessionGate(t *testing.T, project string, m *fakeMarker) *gate {
	t.Helper()

	g := newTestGate(t, project, false)
	g.session = newSessionLayer(m.read)

	return g
}

func rememberFor(t *testing.T, g *gate, kind approve.RuleKind, tokens ...string) {
	t.Helper()

	if warnings := g.rememberSession(g.sessionView().Epoch, []rememberRule{{Scope: scopeSession, Kind: kind, Tokens: tokens}}); len(warnings) > 0 {
		t.Fatalf("rememberSession %v: %v", tokens, warnings)
	}
}

func decisionOf(t *testing.T, g *gate, argv ...string) (gateOutcome, error) {
	t.Helper()

	call := testCall(argv)
	call.CanPrompt = false

	return g.checkOffering(call, nil)
}

func TestSessionRuleRunsAndStopsInAnotherSession(t *testing.T) {
	m := newFakeMarker("A")
	g := sessionGate(t, "", m)

	if _, err := decisionOf(t, g, "echo", "hi"); err == nil {
		t.Fatalf("echo ran with no rule")
	}

	rememberFor(t, g, approve.KindPrefix, "echo")

	if _, err := decisionOf(t, g, "echo", "hi"); err != nil {
		t.Fatalf("echo in the session that remembered it: %v", err)
	}

	m.set("B")

	if _, err := decisionOf(t, g, "echo", "hi"); err == nil {
		t.Errorf("echo ran in a later session")
	}

	m.set("A")

	if _, err := decisionOf(t, g, "echo", "hi"); err == nil {
		t.Errorf("echo ran after the marker moved back to the old session")
	}
}

func TestDenyRefusesWhateverSessionRuleMatches(t *testing.T) {
	g := sessionGate(t, "version: 1\ndeny:\n  - prefix: [echo]\n    message: no echo\n", newFakeMarker("A"))

	rememberFor(t, g, approve.KindExact, "echo", "hi")

	_, err := decisionOf(t, g, "echo", "hi")
	if err == nil || !strings.Contains(err.Error(), "no echo") {
		t.Errorf("err = %v, want the deny's refusal", err)
	}
}

func TestRememberOrderNeverChangesTheVerdict(t *testing.T) {
	tokens := [][]string{{"echo"}, {"echo", "hi"}, {"date"}}

	var views []string

	for _, order := range [][]int{{0, 1, 2}, {2, 1, 0}, {1, 2, 0}} {
		g := sessionGate(t, "", newFakeMarker("A"))
		for _, i := range order {
			rememberFor(t, g, approve.KindPrefix, tokens[i]...)
		}

		call := testCall([]string{"echo", "hi"})
		v := g.wholeVerdict(g.livePolicy(), call, probeScopeServerStart)

		info := marshalled(t, g.sessionInfo())
		views = append(views, marshalled(t, v)+info)
	}

	for _, got := range views[1:] {
		if got != views[0] {
			t.Errorf("verdict depends on the order the rules were remembered in:\n%s\nvs\n%s", got, views[0])
		}
	}
}

func TestSessionRuleTouchesNoFile(t *testing.T) {
	root := t.TempDir()
	g := newTestGateAt(t, root, "version: 1\nallow:\n  - prefix: [date]\n", false)
	g.session = newSessionLayer(newFakeMarker("A").read)

	before, err := os.ReadFile(g.store.Project.Path)
	if err != nil {
		t.Fatal(err)
	}

	snapshot := g.store.Ruleset()
	listing := dirNames(t, root)
	rules := marshalled(t, g.store.ListRules())

	rememberFor(t, g, approve.KindPrefix, "echo")

	if _, err := decisionOf(t, g, "echo", "hi"); err != nil {
		t.Fatal(err)
	}

	after, err := os.ReadFile(g.store.Project.Path)
	if err != nil || string(after) != string(before) {
		t.Errorf("project file changed: %v\n%s", err, after)
	}
	if !slices.Equal(dirNames(t, root), listing) {
		t.Errorf("directory listing changed: %v, was %v", dirNames(t, root), listing)
	}
	if g.store.Ruleset() != snapshot {
		t.Errorf("the store's snapshot changed")
	}
	if got := marshalled(t, g.store.ListRules()); got != rules {
		t.Errorf("rule listing changed:\n%s\nwas\n%s", got, rules)
	}
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}

	return out
}

func TestSessionRuleMatchesAnInnerCommandAfterAPeel(t *testing.T) {
	w := newWrapperEnv(t)
	g := sessionGate(t, w.rules(), newFakeMarker("A"))

	rememberFor(t, g, approve.KindPrefix, "tool")

	out, err := g.checkOffering(testCall([]string{"wrap", "tool", "x"}), nil)
	if err != nil || out.Pending != nil {
		t.Fatalf("check = %+v, %v; want the call to run", out, err)
	}
}

func TestCheckLiveIncludesSessionLayerAndRestartDoesNot(t *testing.T) {
	g := sessionGate(t, "", newFakeMarker("A"))

	rememberFor(t, g, approve.KindPrefix, "echo")

	out := mustCheck(t, g, checkCaps{CanPrompt: true}, checkInput{Commands: [][]string{{"echo", "hi"}}})
	cmd := out.Commands[0]

	if cmd.Live.Decision != "run" || cmd.Live.SessionLayer == "" {
		t.Errorf("live = %s, session_layer %q; want run with the session layer named", cmd.Live.Decision, cmd.Live.SessionLayer)
	}
	if cmd.Restart == nil || cmd.Restart.Decision != "prompt" || cmd.Restart.SessionLayer != "" {
		t.Errorf("restart = %+v, want prompt with no session layer", cmd.Restart)
	}
	if !cmd.Differs || !strings.Contains(out.RestartRequired, "session rules") {
		t.Errorf("differs = %v, restart_required = %q", cmd.Differs, out.RestartRequired)
	}
}

func TestCheckTestsIgnoreSessionLayer(t *testing.T) {
	g := sessionGate(t, "version: 1\ntests:\n  - command: [echo, hi]\n    expect: prompt\n", newFakeMarker("A"))

	rememberFor(t, g, approve.KindPrefix, "echo")

	out := mustCheck(t, g, checkCaps{CanPrompt: true}, checkInput{Commands: [][]string{{"date"}}})
	if out.Tests == nil || out.Tests.Passed != 1 || out.Tests.Failed != 0 {
		t.Errorf("tests = %+v, want the entry to pass as it does with no session rule", out.Tests)
	}
}

func TestInfoListsSessionRules(t *testing.T) {
	g := sessionGate(t, "", newFakeMarker("A"))

	rememberFor(t, g, approve.KindPrefix, "make", "test")
	rememberFor(t, g, approve.KindExact, "echo", "hi")

	got := g.sessionInfo()
	if got.Layer != "session" || got.State != sessionStateAvailable || got.HookCommand != "" {
		t.Fatalf("info = %+v", got)
	}

	want := []infoSessionRule{{Kind: "exact", Tokens: []string{"echo", "hi"}}, {Kind: "prefix", Tokens: []string{"make", "test"}}}
	if len(got.Rules) != 2 || got.Rules[0].Kind != want[0].Kind || !slices.Equal(got.Rules[1].Tokens, want[1].Tokens) {
		t.Errorf("rules = %+v, want %+v", got.Rules, want)
	}
}

func TestInfoSessionLayerUnavailableNamesHookCommand(t *testing.T) {
	for _, tt := range []struct {
		invocation string
		want       string
	}{{"", "cg session hook"}, {"rt cg", "rt cg session hook"}} {
		g := sessionGate(t, "", newFakeMarker(""))
		g.invocation = tt.invocation

		got := g.sessionInfo()
		if got.State != sessionStateUnavailable || got.HookCommand != tt.want || got.Reason == "" {
			t.Errorf("invocation %q: info = %+v, want unavailable naming %q", tt.invocation, got, tt.want)
		}
	}

	if got := (&gate{}).sessionInfo(); got.State != sessionStateUnavailable || got.HookCommand != "cg session hook" {
		t.Errorf("a gate with no layer: %+v", got)
	}
}

func TestDroppedSessionRuleMidCallIsStale(t *testing.T) {
	m := newFakeMarker("A")
	g := sessionGate(t, "", m)

	rememberFor(t, g, approve.KindPrefix, "date")

	call := testCall([]string{"echo", "hi"}, []string{"date"})

	first, err := g.checkOffering(call, nil)
	if err != nil || first.Pending == nil {
		t.Fatalf("first call = %+v, %v; want a form for echo", first, err)
	}

	var id string
	for k := range first.Pending.InputRequests {
		id = k
	}

	// The retry reads the marker twice: once to decide, once to judge again after the answers.
	m.then("A", "B")

	_, err = g.checkOffering(retryCall(call, first.Pending, mcpsdk.InputResponseMap{id: accept(map[string]any{"remember": rememberNo})}), nil)
	if err == nil || !strings.Contains(err.Error(), "date") || !strings.Contains(err.Error(), "no longer allowed") {
		t.Fatalf("retry error = %v, want date refused as stale", err)
	}
	if strings.Contains(err.Error(), "echo") {
		t.Errorf("the command the form approved is blamed: %v", err)
	}
}

func TestFormApprovedCommandRunsAfterTheSessionEnds(t *testing.T) {
	m := newFakeMarker("A")
	g := sessionGate(t, "", m)

	call := testCall([]string{"echo", "hi"})

	first, err := g.checkOffering(call, nil)
	if err != nil || first.Pending == nil {
		t.Fatalf("first call = %+v, %v", first, err)
	}

	var id string
	for k := range first.Pending.InputRequests {
		id = k
	}

	m.then("A", "B")

	out, err := g.checkOffering(retryCall(call, first.Pending, mcpsdk.InputResponseMap{id: accept(map[string]any{"remember": rememberNo})}), nil)
	if err != nil || out.Pending != nil {
		t.Errorf("retry = %+v, %v; want the approved command to run", out, err)
	}
}

func TestRequestStampsTheSessionEpoch(t *testing.T) {
	g := sessionGate(t, "", newFakeMarker("A"))

	g.session.clear()
	g.session.clear()

	first, err := g.checkOffering(testCall([]string{"echo", "hi"}), nil)
	if err != nil || first.Pending == nil {
		t.Fatalf("first call = %+v, %v", first, err)
	}

	entry, err := g.pending().take(first.Pending.RequestState, "cg_run", [][]string{{"echo", "hi"}}, "", nil, nil)
	if err != nil {
		t.Fatalf("take: %v", err)
	}

	if entry.SessionEpoch != 2 {
		t.Errorf("SessionEpoch = %d, want 2", entry.SessionEpoch)
	}

	g.session.clear()

	if warnings := g.rememberSession(entry.SessionEpoch, []rememberRule{{Scope: scopeSession, Kind: approve.KindPrefix, Tokens: []string{"echo"}}}); len(warnings) == 0 {
		t.Errorf("a remember from a form built before a signal was accepted")
	}
}

func TestSessionRuleNeverUnsandboxes(t *testing.T) {
	f := newSandboxFixture(t)
	f.Probe = fakeProbe(model.SandboxApplies, "")
	f.write("p.sb", "(version 1)\n", 0o644)

	echo, _ := model.ResolveCommand([]string{"echo"}, "")
	path := echo.CanonicalArgv()[0]

	head := "version: 2\nsandboxes:\n  go:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n"

	t.Run("a full tie runs under the file rule's sandbox", func(t *testing.T) {
		g := f.load(head+"allow:\n  - prefix: [echo]\n    sandbox: go\n", false)
		g.session = newSessionLayer(newFakeMarker("A").read)

		rememberFor(t, g, approve.KindPrefix, "echo")

		out, err := decisionOf(t, g, "echo", "x")
		if err != nil || out.sandboxAt(0) == nil || out.sandboxAt(0).Name != "go" {
			t.Errorf("out = %+v, %v; want sandbox go", out, err)
		}
	})

	t.Run("an incomparable tie refuses and names both rules", func(t *testing.T) {
		g := f.load(head+"allow:\n  - prefix: ["+path+"]\n    sandbox: go\n", false)
		g.session = newSessionLayer(newFakeMarker("A").read)

		rememberFor(t, g, approve.KindExact, "echo")

		_, err := decisionOf(t, g, "echo")
		if err == nil || !strings.Contains(err.Error(), "disagree") {
			t.Errorf("err = %v, want a tie refusal", err)
		}
	})
}

func TestSessionChainTieKeepsTheSandbox(t *testing.T) {
	w := newWrapperEnv(t)

	f := newSandboxFixture(t)
	f.Probe = fakeProbe(model.SandboxApplies, "")
	f.write("p.sb", "(version 1)\n", 0o644)

	rules := "version: 2\nsandboxes:\n  go:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n" +
		"allow:\n  - wrapper: [" + w.Wrap + "]\n  - prefix: [" + w.Wrap + ", tool]\n    sandbox: go\n"

	g := f.load(rules, false)
	g.session = newSessionLayer(newFakeMarker("A").read)

	rememberFor(t, g, approve.KindPrefix, "tool")

	out, err := g.checkOffering(testCall([]string{"wrap", "tool", "x"}), nil)
	if err != nil || out.Pending != nil || out.sandboxAt(0) == nil || out.sandboxAt(0).Name != "go" {
		t.Errorf("out = %+v, %v; want to run under sandbox go", out, err)
	}
}
