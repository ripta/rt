package mcp

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// sessionRulesOf lists the tokens of the rules the session layer holds now.
func sessionRulesOf(g *gate) [][]string {
	var out [][]string
	for _, r := range g.sessionView().Rules {
		out = append(out, r.Tokens)
	}

	return out
}

func holdsSessionRule(g *gate, tokens ...string) bool {
	return slices.ContainsFunc(sessionRulesOf(g), func(have []string) bool { return slices.Equal(have, tokens) })
}

func projectBytes(t *testing.T, g *gate) []byte {
	t.Helper()

	raw, err := os.ReadFile(g.store.Project.Path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	return raw
}

// TestSessionRememberRunsAndHoldsTheRule covers an accepted form with the session choice. The
// command runs, the rule joins the session layer, a later call needs no prompt, and the project file
// keeps its bytes. A marker that moves to another session takes the rule away again.
func TestSessionRememberRunsAndHoldsTheRule(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	m := newFakeMarker("A")
	g := sessionGate(t, "version: 1\n", m)
	before := projectBytes(t, g)

	call := testCall(echoHi)
	pending := firstRound(t, g, call)

	if form := formJSON(t, pending, "approval-1"); !strings.Contains(form, `"const":"session"`) {
		t.Fatalf("the form does not offer the session choice:\n%s", form)
	}

	out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
		"approval-1": accept(map[string]any{"remember": rememberForSession}),
	}), nil)

	if err != nil || out.Pending != nil || out.Warning != "" {
		t.Fatalf("retry = %+v, %v; want a clean run", out, err)
	}

	if rules := sessionRulesOf(g); len(rules) != 1 || len(rules[0]) != 2 || rules[0][1] != "hi" {
		t.Errorf("session rules = %v, want the one exact rule for echo hi", rules)
	}

	again, err := decisionOf(t, g, "echo", "hi")
	if err != nil || again.Pending != nil {
		t.Errorf("the second call = %+v, %v; want it to run with no prompt", again, err)
	}

	if after := projectBytes(t, g); !bytes.Equal(after, before) {
		t.Errorf("the project file changed:\n%s\nwas\n%s", after, before)
	}

	m.set("B")

	if _, err := decisionOf(t, g, "echo", "hi"); err == nil {
		t.Errorf("echo ran in another session")
	}
}

// TestSessionChoiceIsOfferedOnlyWithAUsableMarker covers when a form lists the session choice. The
// environment variable alone never enables it, because the layer reads only the marker.
func TestSessionChoiceIsOfferedOnlyWithAUsableMarker(t *testing.T) {
	left := func() *gate {
		m := newFakeMarker("A")
		g := sessionGate(t, "version: 1\n", m)
		g.sessionView()
		m.set("B")
		g.sessionView()
		m.set("A")

		return g
	}

	full := func() *gate {
		g := sessionGate(t, "version: 1\n", newFakeMarker("A"))
		g.session.full = true

		return g
	}

	tests := []struct {
		Name  string
		Gate  func() *gate
		Offer bool
	}{
		{Name: "a well-formed marker", Gate: func() *gate { return sessionGate(t, "version: 1\n", newFakeMarker("A")) }, Offer: true},
		{Name: "no layer", Gate: func() *gate { return newTestGate(t, "version: 1\n", false) }},
		{Name: "a failed read", Gate: func() *gate { return sessionGate(t, "version: 1\n", newFakeMarker("")) }},
		{Name: "a session the marker already left", Gate: left},
		{Name: "a full set of left sessions", Gate: full},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			t.Setenv("CLAUDE_CODE_SESSION_ID", "from-the-environment")

			g := test.Gate()
			pending := firstRound(t, g, testCall(echoHi))

			form := formJSON(t, pending, "approval-1")
			if got := strings.Contains(form, `"const":"session"`); got != test.Offer {
				t.Errorf("session offered = %v, want %v:\n%s", got, test.Offer, form)
			}
			if !strings.Contains(form, `"const":"project"`) || !strings.Contains(form, `"const":"no"`) {
				t.Errorf("the form lacks the no and project choices:\n%s", form)
			}
		})
	}
}

// TestSessionAnswerOnAFormThatDidNotOfferItAddsNoRule pins that the server records what a form
// offered. A client can send a value the schema never listed, and a marker that appears after the
// form was built does not make the answer valid.
func TestSessionAnswerOnAFormThatDidNotOfferItAddsNoRule(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	m := newFakeMarker("")
	g := sessionGate(t, "version: 1\n", m)

	call := testCall(echoHi)
	pending := firstRound(t, g, call)

	m.set("A")

	out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
		"approval-1": accept(map[string]any{"remember": rememberForSession}),
	}), nil)

	if err != nil || out.Pending != nil {
		t.Fatalf("retry = %+v, %v; want the approved command to run", out, err)
	}
	if !strings.Contains(out.Warning, "did not offer a session choice") {
		t.Errorf("warning = %q, want it to say the choice was not offered", out.Warning)
	}
	if rules := sessionRulesOf(g); len(rules) != 0 {
		t.Errorf("session rules = %v, want none", rules)
	}
}

var rememberAnswerTests = []struct {
	Name        string
	Content     map[string]any
	Offered     bool
	Want        rememberScope
	WantWarning string
}{
	{Name: "absent", Content: map[string]any{}, Want: scopeNo},
	{Name: "no", Content: map[string]any{"remember": "no"}, Want: scopeNo},
	{Name: "project", Content: map[string]any{"remember": "project"}, Want: scopeProject},
	{Name: "project on a form that offered session", Content: map[string]any{"remember": "project"}, Offered: true, Want: scopeProject},
	{Name: "session offered", Content: map[string]any{"remember": "session"}, Offered: true, Want: scopeSession},
	{Name: "session not offered", Content: map[string]any{"remember": "session"}, Want: scopeNo, WantWarning: "did not offer a session choice"},
	{Name: "a boolean true", Content: map[string]any{"remember": true}, Offered: true, Want: scopeNo, WantWarning: `"true"`},
	{Name: "a boolean false", Content: map[string]any{"remember": false}, Offered: true, Want: scopeNo, WantWarning: `"false"`},
	{Name: "yes", Content: map[string]any{"remember": "yes"}, Offered: true, Want: scopeNo, WantWarning: `"yes"`},
	{Name: "a wrong case", Content: map[string]any{"remember": "Session"}, Offered: true, Want: scopeNo, WantWarning: `"Session"`},
	{Name: "an empty string", Content: map[string]any{"remember": ""}, Offered: true, Want: scopeNo, WantWarning: `""`},
	{Name: "a number", Content: map[string]any{"remember": float64(1)}, Offered: true, Want: scopeNo, WantWarning: `"1"`},
	{Name: "a null", Content: map[string]any{"remember": nil}, Offered: true, Want: scopeNo},
}

func TestRememberAnswerReadsTheEnumAndNothingElse(t *testing.T) {
	for _, test := range rememberAnswerTests {
		t.Run(test.Name, func(t *testing.T) {
			got, warning := rememberAnswer(test.Content, test.Offered)
			if got != test.Want {
				t.Errorf("scope = %v, want %v", got, test.Want)
			}
			if test.WantWarning == "" && warning != "" {
				t.Errorf("warning = %q, want none", warning)
			}
			if !strings.Contains(warning, test.WantWarning) {
				t.Errorf("warning = %q, want it to contain %q", warning, test.WantWarning)
			}
		})
	}

	t.Run("a long value is cut", func(t *testing.T) {
		_, warning := rememberAnswer(map[string]any{"remember": strings.Repeat("x", 500)}, true)
		if len(warning) > 300 || !strings.Contains(warning, "…") {
			t.Errorf("warning = %q, want a short one that marks the cut", warning)
		}
	})
}

// TestUnrecognizedRememberAnswerSavesNothing runs each answer through the gate. A form from a client
// that still sends the old checkbox must never widen what is saved.
func TestUnrecognizedRememberAnswerSavesNothing(t *testing.T) {
	for _, test := range rememberAnswerTests {
		if test.Want != scopeNo {
			continue
		}

		t.Run(test.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			marker := ""
			if test.Offered {
				marker = "A"
			}

			g := sessionGate(t, "version: 1\n", newFakeMarker(marker))
			before := projectBytes(t, g)

			call := testCall(echoHi)
			pending := firstRound(t, g, call)

			out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{"approval-1": accept(test.Content)}), nil)
			if err != nil || out.Pending != nil {
				t.Fatalf("retry = %+v, %v; want the approved command to run", out, err)
			}
			if test.WantWarning == "" && out.Warning != "" {
				t.Errorf("warning = %q, want none", out.Warning)
			}
			if !strings.Contains(out.Warning, test.WantWarning) {
				t.Errorf("warning = %q, want it to contain %q", out.Warning, test.WantWarning)
			}

			if rules := sessionRulesOf(g); len(rules) != 0 {
				t.Errorf("session rules = %v, want none", rules)
			}
			if after := projectBytes(t, g); !bytes.Equal(after, before) {
				t.Errorf("the project file changed:\n%s", after)
			}
		})
	}
}

// TestOnlyRememberAnswerReadsTheRememberField guards against a second reader that treats the enum as
// a boolean. The field is read by name from the form's content in one function.
func TestOnlyRememberAnswerReadsTheRememberField(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	fset := token.NewFileSet()

	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}

		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}

		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil || fn.Name.Name == "rememberAnswer" {
				continue
			}

			ast.Inspect(fn.Body, func(n ast.Node) bool {
				index, ok := n.(*ast.IndexExpr)
				if !ok {
					return true
				}

				if lit, ok := index.Index.(*ast.BasicLit); ok && lit.Value == `"remember"` {
					t.Errorf("%s: %s indexes the remember field", fset.Position(lit.Pos()), fn.Name.Name)
				}

				return true
			})
		}
	}
}

// TestSessionRememberTokenChecksMatchTheProjectRemember pins that the two remembers refuse the same
// tokens for the same reasons. The session layer writes no file, so a looser check would let a
// credential into cg_info.
func TestSessionRememberTokenChecksMatchTheProjectRemember(t *testing.T) {
	tests := []struct {
		Name     string
		Kind     approve.RuleKind
		Tokens   []string
		Sentinel error
	}{
		{Name: "a credential in an exact rule", Kind: approve.KindExact, Tokens: []string{"echo", secretToken}, Sentinel: approve.ErrCredentialToken},
		{Name: "a credential in a prefix rule", Kind: approve.KindPrefix, Tokens: []string{"echo", secretHeader}, Sentinel: approve.ErrCredentialToken},
		{Name: "a dash-first token", Kind: approve.KindPrefix, Tokens: []string{"-n", "x"}, Sentinel: approve.ErrDashFirstToken},
		{Name: "a dash-first exact rule", Kind: approve.KindExact, Tokens: []string{"--version"}, Sentinel: approve.ErrDashFirstToken},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			g := sessionGate(t, "version: 1\n", newFakeMarker("A"))
			rule := rememberRule{Scope: scopeProject, Kind: test.Kind, Tokens: test.Tokens}

			if err := g.writeRemembered(rule, approve.WriteDirect); !errors.Is(err, test.Sentinel) {
				t.Errorf("project remember: err = %v, want %v", err, test.Sentinel)
			}

			if _, err := g.store.SessionAllow(test.Kind, test.Tokens); !errors.Is(err, test.Sentinel) {
				t.Errorf("session constructor: err = %v, want %v", err, test.Sentinel)
			}

			rule.Scope = scopeSession

			warnings := g.rememberSession(g.sessionView().Epoch, []rememberRule{rule})
			if len(warnings) != 1 || !strings.Contains(warnings[0], "skipping remember") {
				t.Errorf("warnings = %v, want one skip", warnings)
			}
			for _, w := range warnings {
				if strings.Contains(w, secretToken) || strings.Contains(w, secretHeader) {
					t.Errorf("a warning echoes the credential: %q", w)
				}
			}

			if rules := sessionRulesOf(g); len(rules) != 0 {
				t.Errorf("session rules = %v, want none", rules)
			}
		})
	}
}

// TestSessionCredentialAsksAgainOnAMultiRoundClient follows a session remember of a credential-shaped
// rule through the second round. The note says why a session rule is refused, and the form keeps the
// choice.
func TestSessionCredentialAsksAgainOnAMultiRoundClient(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	g := sessionGate(t, "version: 1\n", newFakeMarker("A"))
	argv := []string{"echo", "hi", secretToken}

	call := multiRound(testCall(argv))
	pending := firstRound(t, g, call)

	second, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
		"approval-1": accept(map[string]any{"remember": rememberForSession}),
	}), nil)

	if err != nil || second.Pending == nil {
		t.Fatalf("retry = %+v, %v; want a second round", second, err)
	}

	form := formJSON(t, second.Pending, "approval-1")
	for _, want := range []string{"cg_info lists session rules with their tokens", `"default":"session"`, `"const":"session"`} {
		if !strings.Contains(form, want) {
			t.Errorf("the second round lacks %q:\n%s", want, form)
		}
	}
	if strings.Contains(form, "may be committed") {
		t.Errorf("the second round gives the project file's reason:\n%s", form)
	}
	if desc := ruleDescriptionOf(t, second.Pending, "approval-1"); strings.Contains(desc, secretToken) {
		t.Errorf("the rule description echoes the token: %s", desc)
	}

	if rules := sessionRulesOf(g); len(rules) != 0 {
		t.Errorf("session rules = %v, want none before round 2 resolves", rules)
	}

	final, err := g.checkOffering(retryCall(call, second.Pending, mcpsdk.InputResponseMap{
		"approval-1": accept(map[string]any{"remember": rememberNo}),
	}), nil)

	if err != nil || final.Pending != nil {
		t.Fatalf("round 2 = %+v, %v; want a run", final, err)
	}
}

func TestSessionCredentialWarnsOnAnOldClient(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	g := sessionGate(t, "version: 1\n", newFakeMarker("A"))
	call := testCall([]string{"echo", "hi", secretToken})
	pending := firstRound(t, g, call)

	out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
		"approval-1": accept(map[string]any{"remember": rememberForSession}),
	}), nil)

	if err != nil || out.Pending != nil {
		t.Fatalf("retry = %+v, %v; want a run", out, err)
	}

	for _, want := range []string{"skipping remember", "credential at token 3", "cg_info lists session rules"} {
		if !strings.Contains(out.Warning, want) {
			t.Errorf("warning lacks %q: %q", want, out.Warning)
		}
	}
	if strings.Contains(out.Warning, secretToken) {
		t.Errorf("warning echoes the token: %q", out.Warning)
	}
	if rules := sessionRulesOf(g); len(rules) != 0 {
		t.Errorf("session rules = %v, want none", rules)
	}
}

var divergenceAnswers = []struct {
	Name   string
	Answer *mcpsdk.ElicitResult
}{
	{Name: "reload and merge", Answer: accept(map[string]any{"choice": divergeReloadMerge})},
	{Name: "overwrite", Answer: accept(map[string]any{"choice": divergeOverwrite})},
	{Name: "skip", Answer: accept(map[string]any{"choice": divergeSkip})},
	{Name: "decline", Answer: decline()},
	{Name: "missing"},
}

// TestDivergenceAnswerNeverAffectsASessionRemember covers a round whose only remember is a session
// one. The divergence form is built before the scope is known, so it appears. No answer to it
// changes the rule, adds a warning, or touches the file the user edited.
func TestDivergenceAnswerNeverAffectsASessionRemember(t *testing.T) {
	for _, test := range divergenceAnswers {
		t.Run(test.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			g := sessionGate(t, baseRules, newFakeMarker("A"))
			writeProject(t, filepath.Dir(g.store.Project.Path), editRules)

			call := testCall(echoHi)
			pending := firstRound(t, g, call)

			if _, ok := pending.InputRequests[divergenceID]; !ok {
				t.Fatalf("the round shows no divergence form")
			}

			answers := mcpsdk.InputResponseMap{"approval-1": accept(map[string]any{"remember": rememberForSession, "rule": "[echo, hi]"})}
			if test.Answer != nil {
				answers[divergenceID] = test.Answer
			}

			out, err := g.checkOffering(retryCall(call, pending, answers), nil)
			if err != nil || out.Pending != nil || out.Warning != "" {
				t.Fatalf("retry = %+v, %v; want a clean run", out, err)
			}

			if !holdsSessionRule(g, "echo", "hi") {
				t.Errorf("session rules = %v, want the rule held", sessionRulesOf(g))
			}
			if got := string(projectBytes(t, g)); got != editRules {
				t.Errorf("the project file = %q, want the user's edit untouched", got)
			}
		})
	}
}

func TestDivergenceMessageNamesOnlyProjectRemembers(t *testing.T) {
	got := divergenceMessage([]byte("a\n"), []byte("b\n"), "/p/.cg.yaml")

	if !strings.Contains(got, "approvals above set to save to the project file") {
		t.Errorf("message = %q, want it to name the project remembers", got)
	}
	if strings.Contains(got, "checked") || strings.Contains(got, "session") {
		t.Errorf("message = %q, want no mention of a checkbox or the session", got)
	}
}

// TestCarriedRoundKeepsEachRulesScope settles one form in round 1 and fails the other. The second
// round asks only the failed form, with the choice it failed with selected. Each rule is kept where
// its own form said.
func TestCarriedRoundKeepsEachRulesScope(t *testing.T) {
	tests := []struct {
		Name        string
		First       string
		Second      string
		WantDefault string
	}{
		{Name: "a valid project rule and a failed session edit", First: rememberProject, Second: rememberForSession, WantDefault: `"default":"session"`},
		{Name: "a valid session rule and a failed project edit", First: rememberForSession, Second: rememberProject, WantDefault: `"default":"project"`},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			g := sessionGate(t, "version: 1\n", newFakeMarker("A"))
			call := multiRound(testCall(echoHi, []string{"printf", "x"}))
			pending := firstRound(t, g, call)

			second, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
				"approval-1": accept(map[string]any{"remember": test.First, "rule": "[echo]"}),
				"approval-2": accept(map[string]any{"remember": test.Second, "rule": "[printf, y]"}),
			}), nil)

			if err != nil || second.Pending == nil {
				t.Fatalf("round 1 = %+v, %v; want a second round", second, err)
			}
			if len(second.Pending.InputRequests) != 1 {
				t.Fatalf("round 2 forms = %d, want only the failed one", len(second.Pending.InputRequests))
			}

			form := formJSON(t, second.Pending, "approval-2")
			if !strings.Contains(form, test.WantDefault) || !strings.Contains(form, `"const":"session"`) {
				t.Errorf("round 2 form lacks %q and the session choice:\n%s", test.WantDefault, form)
			}

			if rules := sessionRulesOf(g); len(rules) != 0 {
				t.Errorf("session rules = %v, want none before round 2 resolves", rules)
			}

			// The form is answered again with the choice it carried.
			final, err := g.checkOffering(retryCall(call, second.Pending, mcpsdk.InputResponseMap{
				"approval-2": accept(map[string]any{"remember": test.Second, "rule": "[printf, x]"}),
			}), nil)

			if err != nil || final.Pending != nil || final.Warning != "" {
				t.Fatalf("round 2 = %+v, %v; want a clean run", final, err)
			}

			file := string(projectBytes(t, g))
			if test.Second == rememberProject {
				if !strings.Contains(file, "printf, x]") || strings.Contains(file, "prefix: [echo]") {
					t.Errorf("project file = %q, want only the printf rule", file)
				}
				if !holdsSessionRule(g, "echo") {
					t.Errorf("session rules = %v, want echo", sessionRulesOf(g))
				}
			} else {
				if !strings.Contains(file, "prefix: [echo]") || strings.Contains(file, "printf") {
					t.Errorf("project file = %q, want only the echo rule", file)
				}
				if !holdsSessionRule(g, "printf", "x") {
					t.Errorf("session rules = %v, want printf x", sessionRulesOf(g))
				}
			}

			for _, argv := range [][]string{echoHi, {"printf", "x"}} {
				if again, err := decisionOf(t, g, argv...); err != nil || again.Pending != nil {
					t.Errorf("%v prompts again: %+v, %v", argv, again, err)
				}
			}
		})
	}
}

// TestDivergenceSkipAsksAgainOnlyAboutSessionEdits pins that a skipped divergence form stops a second
// round for a project edit, which would be skipped anyway, and never for a session edit.
func TestDivergenceSkipAsksAgainOnlyAboutSessionEdits(t *testing.T) {
	skip := accept(map[string]any{"choice": divergeSkip})

	tests := []struct {
		Name      string
		Scope     string
		WantAsked bool
	}{
		{Name: "a failed session edit", Scope: rememberForSession, WantAsked: true},
		{Name: "a failed project edit", Scope: rememberProject},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			g := sessionGate(t, baseRules, newFakeMarker("A"))
			writeProject(t, filepath.Dir(g.store.Project.Path), editRules)

			call := multiRound(testCall(echoHi))
			pending := firstRound(t, g, call)

			out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
				"approval-1": accept(map[string]any{"remember": test.Scope, "rule": "[echo, bye]"}),
				divergenceID: skip,
			}), nil)

			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			if (out.Pending != nil) != test.WantAsked {
				t.Fatalf("asked again = %v, want %v (warning %q)", out.Pending != nil, test.WantAsked, out.Warning)
			}
			if !test.WantAsked && !strings.Contains(out.Warning, "does not match") {
				t.Errorf("warning = %q, want the failed edit noted", out.Warning)
			}
			if test.WantAsked {
				// The skip carries into the round with no divergence form, so a session edit that
				// switches to project is skipped, not written over the user's edit.
				final, err := g.checkOffering(retryCall(call, out.Pending, mcpsdk.InputResponseMap{
					"approval-1": accept(map[string]any{"remember": rememberProject, "rule": "[echo, hi]"}),
				}), nil)

				if err != nil || final.Pending != nil {
					t.Fatalf("round 2 = %+v, %v; want a run", final, err)
				}
			}

			if got := string(projectBytes(t, g)); got != editRules {
				t.Errorf("the project file = %q, want the user's edit untouched", got)
			}
		})
	}
}

// TestSessionFormAskedAgainEndsWhenTheSessionEnds covers a session edit that fails while the marker
// moves to another session before the retry. The form is not asked again, because the answer could
// never be remembered, and the note says why the edit was skipped.
func TestSessionFormAskedAgainEndsWhenTheSessionEnds(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	m := newFakeMarker("A")
	g := sessionGate(t, "version: 1\n", m)

	call := multiRound(testCall(echoHi))
	pending := firstRound(t, g, call)

	m.set("B")

	out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
		"approval-1": accept(map[string]any{"remember": rememberForSession, "rule": "[echo, bye]"}),
	}), nil)

	if err != nil || out.Pending != nil {
		t.Fatalf("retry = %+v, %v; want a run with no second round", out, err)
	}
	if !strings.Contains(out.Warning, "skipping remember") {
		t.Errorf("warning = %q, want the failed edit noted", out.Warning)
	}
}

// TestSessionRememberReadsTheMarkerOnceAtAccept pins that a round's session rules go in with one
// read, and that read decides the session. A marker that moved between the form and the accept holds
// no rule, and the approved command still runs.
func TestSessionRememberReadsTheMarkerOnceAtAccept(t *testing.T) {
	t.Run("one read for two rules", func(t *testing.T) {
		m := newFakeMarker("A")
		g := sessionGate(t, "version: 1\n", m)
		epoch := g.sessionView().Epoch

		before := m.reads

		warnings := g.rememberSession(epoch, []rememberRule{
			{Scope: scopeSession, Kind: approve.KindExact, Tokens: []string{"echo", "hi"}},
			{Scope: scopeSession, Kind: approve.KindPrefix, Tokens: []string{"printf"}},
		})
		if len(warnings) != 0 {
			t.Fatalf("warnings = %v", warnings)
		}

		if got := m.reads - before; got != 1 {
			t.Errorf("marker reads = %d, want 1", got)
		}
		if got := g.sessionView().Session; got != "A" {
			t.Errorf("session = %q, want A", got)
		}
	})

	t.Run("a marker that moved holds nothing", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir())

		m := newFakeMarker("A")
		g := sessionGate(t, "version: 1\n", m)

		call := testCall(echoHi)
		pending := firstRound(t, g, call)

		m.set("B")

		out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
			"approval-1": accept(map[string]any{"remember": rememberForSession, "rule": "[echo, hi]"}),
		}), nil)

		if err != nil || out.Pending != nil {
			t.Fatalf("retry = %+v, %v; want the approved command to run once", out, err)
		}
		if !strings.Contains(out.Warning, errSessionGone.Error()) || !strings.Contains(out.Warning, "[echo, hi]") {
			t.Errorf("warning = %q, want it to name the rule and say the session ended", out.Warning)
		}
		if rules := sessionRulesOf(g); len(rules) != 0 {
			t.Errorf("session rules = %v, want none", rules)
		}
	})
}

// TestRememberedPathSpellingsMatchTheNextCallUnderSessionScope covers a path-headed rule and a ~ rule.
// Both are compiled by the store as a project remember compiles them, so the rule matches the next
// call without a prompt.
func TestRememberedPathSpellingsMatchTheNextCallUnderSessionScope(t *testing.T) {
	t.Run("a path-headed rule", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir())

		g := sessionGate(t, "version: 1\n", newFakeMarker("A"))
		call := testCall(echoHi)
		pending := firstRound(t, g, call)

		path := call.Resolutions[0].RulePath()
		if path == "" {
			t.Skip("echo has no canonical path here")
		}

		out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
			"approval-1": accept(map[string]any{"remember": rememberForSession, "rule": "[" + path + ", hi]"}),
		}), nil)

		if err != nil || out.Pending != nil || out.Warning != "" {
			t.Fatalf("retry = %+v, %v; want a clean run", out, err)
		}

		if again, err := decisionOf(t, g, "echo", "hi"); err != nil || again.Pending != nil {
			t.Errorf("the next call = %+v, %v; want no prompt", again, err)
		}
	})

	t.Run("a ~ rule", func(t *testing.T) {
		t.Setenv("TMPDIR", t.TempDir())

		g, _, program := homeProgramGate(t)
		g.session = newSessionLayer(newFakeMarker("A").read)

		call := testCall([]string{program, "hi"})
		pending := firstRound(t, g, call)

		out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
			"approval-1": accept(map[string]any{"remember": rememberForSession, "rule": "[~/bin/echo, hi]"}),
		}), nil)

		if err != nil || out.Pending != nil || out.Warning != "" {
			t.Fatalf("retry = %+v, %v; want a clean run", out, err)
		}

		if again, err := decisionOf(t, g, program, "hi"); err != nil || again.Pending != nil {
			t.Errorf("the next call = %+v, %v; want no prompt", again, err)
		}
	})
}

// TestSessionRememberOfARelativeRuleMatchesTheNextCall covers a project-relative spelling. The store
// expands it against the project root, as a project remember does.
func TestSessionRememberOfARelativeRuleMatchesTheNextCall(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	real, err := exec.LookPath("echo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(root, "bin", "echo")); err != nil {
		t.Fatal(err)
	}

	g := newTestGateAt(t, root, "version: 1\n", false)
	g.session = newSessionLayer(newFakeMarker("A").read)

	program := filepath.Join(root, "bin", "echo")
	call := testCall([]string{program, "hi"})
	pending := firstRound(t, g, call)

	out, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
		"approval-1": accept(map[string]any{"remember": rememberForSession, "rule": "[bin/echo, hi]"}),
	}), nil)

	if err != nil || out.Pending != nil || out.Warning != "" {
		t.Fatalf("retry = %+v, %v; want a clean run", out, err)
	}

	if again, err := decisionOf(t, g, program, "hi"); err != nil || again.Pending != nil {
		t.Errorf("the next call = %+v, %v; want no prompt", again, err)
	}
}

// TestTieRefusalNamesBothRulesWithTheirLayers covers a session rule and a file rule that rank alike
// and disagree. The tie differs on a sandbox in one case and on a permit in the other. Either way the
// refusal names every rule with its layer, so the user can tell which one to change.
func TestTieRefusalNamesBothRulesWithTheirLayers(t *testing.T) {
	f := newSandboxFixture(t)
	f.Probe = fakeProbe(model.SandboxApplies, "")
	f.write("p.sb", "(version 1)\n", 0o644)

	call := testCall([]string{"echo", "x"})
	path := call.Resolutions[0].CanonicalArgv()[0]

	head := "version: 2\nsandboxes:\n  go:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n"

	t.Run("a sandbox", func(t *testing.T) {
		g := f.load(head+"allow:\n  - prefix: ["+path+"]\n    sandbox: go\n", false)
		g.session = newSessionLayer(newFakeMarker("A").read)

		rememberFor(t, g, approve.KindExact, "echo")

		_, err := decisionOf(t, g, "echo")
		if err == nil || !strings.Contains(err.Error(), "disagree") {
			t.Fatalf("err = %v, want a tie refusal", err)
		}

		for _, want := range []string{"the allow rule exact [echo] (session)", "the allow rule prefix [" + path + "] (project)"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to name %q", err, want)
			}
		}
	})

	t.Run("a permit", func(t *testing.T) {
		g := f.load("version: 1\nallow:\n  - prefix: ["+path+"]\n    permit_unsafe_envs: [PYTHONPATH]\n", false)
		g.session = newSessionLayer(newFakeMarker("A").read)

		rememberFor(t, g, approve.KindExact, "echo")

		call := testCall([]string{"echo"})
		call.CanPrompt = false
		call.Env = map[string]string{"PYTHONPATH": "/x"}

		_, err := g.checkOffering(call, nil)
		if err == nil || !strings.Contains(err.Error(), "PYTHONPATH") {
			t.Fatalf("err = %v, want an env refusal", err)
		}

		for _, want := range []string{"the allow rule exact [echo] (session)", "the allow rule prefix [" + path + "] (project)", "(session) lacks a permit"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("err = %v, want it to name %q", err, want)
			}
		}
		if strings.Contains(err.Error(), "prefix ["+path+"] (project) lack") {
			t.Errorf("err = %v, want the project rule not blamed for the missing permit", err)
		}
	})
}

// TestApprovalEndToEndSessionRemember drives the session choice through a real client at both
// protocols. The first call's form lists the choice, the accepted rule goes live with no second form,
// and the project file is never created.
func TestApprovalEndToEndSessionRemember(t *testing.T) {
	for _, version := range approvalProtocols {
		t.Run(version, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			g := sessionGate(t, "", newFakeMarker("A"))
			script := &editScript{answers: []*mcpsdk.ElicitResult{accept(map[string]any{"remember": rememberForSession})}}
			cs := connectGate(t, g, version, script.handle)

			_, refusal, err := callGated(t, cs, "cg_run", map[string]any{"command": []string{"echo", "hi"}})
			if err != nil || refusal != "" {
				t.Fatalf("first call: err=%v refusal=%q", err, refusal)
			}
			if len(script.schemas) != 1 || !strings.Contains(script.schemas[0], `"const":"session"`) {
				t.Fatalf("form schemas = %v, want one that offers session", script.schemas)
			}

			_, refusal, err = callGated(t, cs, "cg_run", map[string]any{"command": []string{"echo", "hi"}})
			if err != nil || refusal != "" {
				t.Fatalf("second call: err=%v refusal=%q", err, refusal)
			}
			if len(script.shown) != 1 {
				t.Errorf("forms shown = %d, want the session rule live with no second form", len(script.shown))
			}

			if _, err := os.Stat(g.store.Project.Path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the project file exists: %v", err)
			}
		})
	}
}
