package mcp

import (
	"errors"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ripta/rt/pkg/cg/approve"
)

// fakeMarker is a marker reader a test scripts. Each read takes the next queued id first, and reads
// the standing id once the queue is empty. An empty id is a read that fails.
type fakeMarker struct {
	mu    sync.Mutex
	id    string
	queue []string
	reads int
}

func newFakeMarker(id string) *fakeMarker { return &fakeMarker{id: id} }

func (f *fakeMarker) set(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.id = id
}

func (f *fakeMarker) then(ids ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.queue = append(f.queue, ids...)
}

func (f *fakeMarker) read() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reads++

	id := f.id
	if len(f.queue) > 0 {
		id, f.queue = f.queue[0], f.queue[1:]
	}

	if id == "" {
		return "", errors.New("no marker")
	}

	return id, nil
}

func prefixRule(t *testing.T, tokens ...string) sessionRule {
	t.Helper()

	g := newTestGate(t, "", false)

	rule, err := g.store.SessionAllow(approve.KindPrefix, tokens)
	if err != nil {
		t.Fatalf("SessionAllow: %v", err)
	}

	return sessionRule{Kind: approve.KindPrefix, Tokens: tokens, Rule: rule}
}

func ruleTokens(v sessionView) [][]string {
	var out [][]string
	for _, r := range v.Rules {
		out = append(out, r.Tokens)
	}

	return out
}

func TestSessionRuleAppliesOnlyInItsSession(t *testing.T) {
	t.Parallel()

	m := newFakeMarker("A")
	l := newSessionLayer(m.read)

	if _, err := l.remember(0, prefixRule(t, "make")); err != nil {
		t.Fatalf("remember: %v", err)
	}
	if got := l.observe(); got.Session != "A" || len(got.Rules) != 1 {
		t.Fatalf("in session A: %+v, want one rule", got)
	}

	m.set("B")

	if got := l.observe(); got.Session != "B" || len(got.Rules) != 0 {
		t.Errorf("in session B: %+v, want no rule", got)
	}
}

// A read that sees the same session ID again keeps the rules. A compaction keeps the Claude Code
// session, so the README says a session rule survives it.
func TestSameSessionReadKeepsRules(t *testing.T) {
	t.Parallel()

	l := newSessionLayer(newFakeMarker("A").read)

	if _, err := l.remember(0, prefixRule(t, "make")); err != nil {
		t.Fatalf("remember: %v", err)
	}

	first := l.observe()
	for range 3 {
		if got := l.observe(); got.Session != "A" || len(got.Rules) != 1 || got.Epoch != first.Epoch {
			t.Fatalf("a re-read of session A: %+v, want one rule and epoch %d", got, first.Epoch)
		}
	}
}

func TestUnusableMarkerDropsTheLayer(t *testing.T) {
	t.Parallel()

	m := newFakeMarker("A")
	l := newSessionLayer(m.read)

	if _, err := l.remember(0, prefixRule(t, "make")); err != nil {
		t.Fatal(err)
	}

	m.set("")

	got := l.observe()
	if got.Session != "" || got.Reason != reasonNoMarker || len(got.Rules) != 0 {
		t.Fatalf("with no marker: %+v, want an unusable layer", got)
	}
	if _, err := l.remember(0, prefixRule(t, "nice")); !errors.Is(err, errNoSession) {
		t.Errorf("remember with no marker: err = %v, want errNoSession", err)
	}

	m.set("A")

	if got := l.observe(); got.Session != "A" || len(got.Rules) != 0 {
		t.Errorf("marker back in A: %+v, want a usable layer with no rule", got)
	}
	if _, err := l.remember(0, prefixRule(t, "nice")); err != nil {
		t.Errorf("a failed read is not a left session, but remember = %v", err)
	}
}

func TestZeroValueLayersHaveNoSession(t *testing.T) {
	t.Parallel()

	for name, l := range map[string]*sessionLayer{"nil": nil, "zero": {}} {
		if got := l.observe(); got.Session != "" || got.Reason == "" || len(got.Rules) != 0 {
			t.Errorf("%s layer: %+v, want unusable with a reason", name, got)
		}
		if _, err := l.remember(0, prefixRule(t, "make")); !errors.Is(err, errNoSession) {
			t.Errorf("%s layer: remember = %v, want errNoSession", name, err)
		}

		l.clear()
	}

	g := newTestGate(t, "", false)
	if got := g.livePolicy().rules; got != g.store.Ruleset() {
		t.Errorf("a gate with no session layer composed a new ruleset")
	}
	if g.sessionView().Session != "" {
		t.Errorf("a gate with no session layer offers the session choice")
	}
}

func TestClearDropsEveryRule(t *testing.T) {
	t.Parallel()

	l := newSessionLayer(newFakeMarker("A").read)

	if _, err := l.remember(0, prefixRule(t, "make"), prefixRule(t, "nice")); err != nil {
		t.Fatal(err)
	}

	before := l.observe().Epoch
	l.clear()

	got := l.observe()
	if len(got.Rules) != 0 || got.Epoch != before+1 {
		t.Errorf("after clear: %d rules, epoch %d; want none, epoch %d", len(got.Rules), got.Epoch, before+1)
	}
}

func TestRememberAfterClearLeavesNoRule(t *testing.T) {
	t.Parallel()

	l := newSessionLayer(newFakeMarker("A").read)

	formEpoch := l.observe().Epoch

	l.clear()

	if _, err := l.remember(formEpoch, prefixRule(t, "make")); !errors.Is(err, errSessionGone) {
		t.Fatalf("remember from an old form: err = %v, want errSessionGone", err)
	}
	if got := l.observe(); len(got.Rules) != 0 {
		t.Errorf("rules after a refused remember = %v", ruleTokens(got))
	}

	if _, err := l.remember(l.observe().Epoch, prefixRule(t, "make")); err != nil {
		t.Errorf("a form built after the signal must work: %v", err)
	}
}

func TestRememberAfterTheMarkerMovesLeavesNoRule(t *testing.T) {
	t.Parallel()

	m := newFakeMarker("A")
	l := newSessionLayer(m.read)

	formEpoch := l.observe().Epoch

	m.set("B")
	l.observe()

	if _, err := l.remember(formEpoch, prefixRule(t, "make")); !errors.Is(err, errSessionGone) {
		t.Fatalf("remember from a form built in session A, with the marker now naming B: err = %v, want errSessionGone", err)
	}
	if got := l.observe(); len(got.Rules) != 0 {
		t.Errorf("rules in session B = %v, want none", ruleTokens(got))
	}
}

func TestLeftSessionNeverReturns(t *testing.T) {
	t.Parallel()

	m := newFakeMarker("A")
	l := newSessionLayer(m.read)

	if _, err := l.remember(0, prefixRule(t, "make")); err != nil {
		t.Fatal(err)
	}

	m.set("B")
	l.observe()
	m.set("A")

	got := l.observe()
	if got.Session != "" || got.Reason != reasonLeftSession || len(got.Rules) != 0 {
		t.Fatalf("back in A: %+v, want an unusable layer that says the session was left", got)
	}
	if _, err := l.remember(got.Epoch, prefixRule(t, "make")); !errors.Is(err, errNoSession) {
		t.Errorf("remember in a left session: err = %v, want errNoSession", err)
	}

	m.set("B")

	if got := l.observe(); got.Session != "" {
		t.Errorf("B was left when the marker moved back to A, but the layer is usable: %+v", got)
	}
}

func TestNewLayerStartsEmptyWithAMarkerPresent(t *testing.T) {
	t.Parallel()

	m := newFakeMarker("A")
	first := newSessionLayer(m.read)

	if _, err := first.remember(0, prefixRule(t, "make")); err != nil {
		t.Fatal(err)
	}

	second := newSessionLayer(m.read)
	if got := second.observe(); got.Session != "A" || len(got.Rules) != 0 {
		t.Errorf("a new server in the same session: %+v, want no rule", got)
	}
}

func TestSessionLeftSetIsBounded(t *testing.T) {
	t.Parallel()

	var n int

	l := newSessionLayer(func() (string, error) {
		n++

		return "S" + strconv.Itoa(n), nil
	})

	for range maxLeftSessions + 5 {
		l.observe()
	}

	if got := l.observe(); got.Session != "" || got.Reason != reasonLeftFull {
		t.Errorf("past the bound: %+v, want an unusable layer", got)
	}
	if len(l.left) > maxLeftSessions {
		t.Errorf("left set = %d, want at most %d", len(l.left), maxLeftSessions)
	}
}

func TestRememberDeduplicates(t *testing.T) {
	t.Parallel()

	l := newSessionLayer(newFakeMarker("A").read)

	for range 3 {
		if _, err := l.remember(0, prefixRule(t, "make")); err != nil {
			t.Fatal(err)
		}
	}

	if got := l.observe(); len(got.Rules) != 1 {
		t.Errorf("rules = %v, want one", ruleTokens(got))
	}
}

func TestSessionLayerIsRaceFree(t *testing.T) {
	t.Parallel()

	l := newSessionLayer(newFakeMarker("A").read)
	rule := prefixRule(t, "make")

	var wg sync.WaitGroup

	for range 4 {
		wg.Add(3)

		go func() {
			defer wg.Done()
			l.clear()
		}()
		go func() {
			defer wg.Done()
			l.observe()
		}()
		go func() {
			defer wg.Done()
			_, _ = l.remember(l.observe().Epoch, rule)
		}()
	}

	wg.Wait()
}

// TestSessionLayerOwnsNoIO keeps the layer a pure holder. Its reads of the marker come through an
// injected reader, so a test never touches a real marker and a signal handler never blocks on a file.
func TestSessionLayerOwnsNoIO(t *testing.T) {
	t.Parallel()

	file, err := parser.ParseFile(token.NewFileSet(), "sessionlayer.go", nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}

	for _, imp := range file.Imports {
		switch imp.Path.Value {
		case `"os"`, `"io"`, `"os/signal"`, `"github.com/ripta/rt/pkg/cg/session"`:
			t.Errorf("sessionlayer.go imports %s", imp.Path.Value)
		}
	}
}

// TestServerInstallsTheHandlerBeforeServing pins the order in runServer, since the rule is about when
// the handler exists and no in-process test can serve a call through the real entry point.
func TestServerInstallsTheHandlerBeforeServing(t *testing.T) {
	t.Parallel()

	raw, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}

	src := string(raw)
	install := strings.Index(src, "startSessionLayer(sessionDeps{")
	serve := strings.Index(src, "s.Run(")

	if install < 0 || serve < 0 || install > serve {
		t.Errorf("startSessionLayer at %d, s.Run at %d; the handler must be installed first", install, serve)
	}
}
