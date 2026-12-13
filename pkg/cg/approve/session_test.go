package approve

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// sessionRankTests run through runRankEval, so each also proves that no order of the lists changes
// what a verdict reports.
var sessionRankTests = []rankEvalTest{
	{
		name:         "a project allow decides over an equal session allow",
		allow:        []ruleSpec{px("make").in(layerSession), px("make")},
		argv:         []string{"make"},
		want:         DecisionRun,
		wantRule:     `prefix [make]`,
		wantDeciding: []string{`prefix [make]`},
	},
	{
		name:         "a global allow decides over an equal session allow",
		allow:        []ruleSpec{px("make").in(layerSession), px("make").in(layerGlobal)},
		argv:         []string{"make"},
		want:         DecisionRun,
		wantDeciding: []string{`prefix [make]`},
	},
	{
		name:  "a broad session allow never decides over a narrower file rule",
		allow: []ruleSpec{px("make").in(layerSession), px("make", "test").permits("PATH").in(layerGlobal)},
		argv:  []string{"make", "test"},
		env:   map[string]string{"PATH": "/x"},
		want:  DecisionRun,

		wantRule:     `prefix [make, test]`,
		wantDeciding: []string{`prefix [make, test]`},
	},
	{
		name:         "a narrower session allow decides over a broader file rule",
		allow:        []ruleSpec{px("make", "test").permits("PATH").in(layerSession), px("make")},
		argv:         []string{"make", "test"},
		env:          map[string]string{"PATH": "/x"},
		want:         DecisionRun,
		wantRule:     `prefix [make, test]`,
		wantDeciding: []string{`prefix [make, test]`},
	},
	{
		name:           "a project deny refuses whatever session allow matches",
		deny:           []ruleSpec{px("rm").msg("no")},
		allow:          []ruleSpec{ex("rm", "-rf", "x").in(layerSession)},
		argv:           []string{"rm", "-rf", "x"},
		want:           DecisionRefuse,
		wantRule:       `prefix [rm]`,
		wantRestricted: false,
	},
	{
		name:     "a global deny refuses whatever session allow matches",
		deny:     []ruleSpec{px("rm").msg("no").in(layerGlobal)},
		allow:    []ruleSpec{ex("rm", "-rf", "x").in(layerSession)},
		argv:     []string{"rm", "-rf", "x"},
		want:     DecisionRefuse,
		wantRule: `prefix [rm]`,
	},
	{
		name:     "a builtin deny refuses whatever session allow matches",
		deny:     []ruleSpec{px("sh").in(layerBuiltin)},
		allow:    []ruleSpec{ex("sh", "-c", "x").in(layerSession)},
		argv:     []string{"sh", "-c", "x"},
		want:     DecisionRefuse,
		wantRule: `prefix [sh]`,
	},
	{
		name:      "a deny on an inner layer refuses whatever session allow matches the whole call",
		deny:      []ruleSpec{px("rm").msg("no")},
		allow:     []ruleSpec{wr("nice"), ex("nice", "rm", "x").in(layerSession)},
		argv:      []string{"nice", "rm", "x"},
		want:      DecisionRefuse,
		wantRule:  `prefix [rm]`,
		wantChain: 2,
	},
	{
		name:         "a session rule for an inner command matches after a wrapper is peeled",
		allow:        []ruleSpec{wr("nice", "-n", "19"), ex("make", "test").in(layerSession)},
		argv:         []string{"nice", "-n", "19", "make", "test"},
		want:         DecisionRun,
		wantRule:     `exact [make, test]`,
		wantDeciding: []string{`exact [make, test]`},
		wantChain:    2,
	},
	{
		name: "a chain with a session member loses to an equal project ordinary allow",
		allow: []ruleSpec{
			px("nice", "make").permits("PATH"),
			wr("nice").permits("PATH"),
			px("make").in(layerSession),
		},
		argv:         []string{"nice", "make"},
		env:          map[string]string{"PATH": "/x"},
		want:         DecisionRun,
		wantRule:     `prefix [nice, make]`,
		wantDeciding: []string{`prefix [nice, make]`},
	},
	{
		name: "an all-project chain outranks an equal session ordinary allow",
		allow: []ruleSpec{
			px("nice", "make").permits("PATH").in(layerSession),
			wr("nice").permits("PATH"),
			px("make"),
		},
		argv:         []string{"nice", "make"},
		env:          map[string]string{"PATH": "/x"},
		want:         DecisionRefuse,
		wantBadEnvs:  []string{"PATH"},
		wantRule:     `prefix [make]`,
		wantDeciding: []string{`prefix [make]`},
		wantChain:    2,
	},
	{
		name: "a chain whose wrapper is a session rule takes the session layer",
		allow: []ruleSpec{
			px("nice", "make").permits("PATH"),
			wr("nice").permits("PATH").in(layerSession),
			px("make"),
		},
		argv:         []string{"nice", "make"},
		env:          map[string]string{"PATH": "/x"},
		want:         DecisionRun,
		wantRule:     `prefix [nice, make]`,
		wantDeciding: []string{`prefix [nice, make]`},
	},
	{
		name:           "any session allow carves a command out of a restrict rule, as a project remember does",
		allow:          []ruleSpec{px("make", "test").in(layerSession)},
		restrict:       []ruleSpec{px("make").msg("no")},
		argv:           []string{"make", "test"},
		want:           DecisionRun,
		wantRestricted: false,
	},
}

func TestSessionLayerRanking(t *testing.T) {
	t.Parallel()

	for _, tt := range sessionRankTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			runRankEval(t, tt)
		})
	}
}

func TestSessionLayerOrder(t *testing.T) {
	t.Parallel()

	order := []ruleLayer{layerProject, layerGlobal, layerSession, layerBuiltin, layerUnset}
	for i, a := range order {
		for j, b := range order {
			if got := moreSpecificLayer(a, b); got != (i < j) {
				t.Errorf("moreSpecificLayer(%v, %v) = %v, want %v", a, b, got, i < j)
			}
		}
	}

	if got := leastSpecificLayer(layerProject, layerSession); got != layerSession {
		t.Errorf("least specific of project and session = %v, want session", got)
	}
	if got := leastSpecificLayer(layerUnset, layerBuiltin); got != layerUnset {
		t.Errorf("least specific of unset and builtin = %v, want unset", got)
	}
	if got := layerUnset.String(); got != "unset" {
		t.Errorf("unset label = %q", got)
	}
	if got := layerSession.String(); got != SessionLayerLabel {
		t.Errorf("session label = %q", got)
	}
}

func TestUnsetLayerNeverWinsATie(t *testing.T) {
	t.Parallel()

	file := rank{count: 1, layer: layerBuiltin}
	lost := rank{count: 1}

	if lost.outranks(file) || !file.outranks(lost) {
		t.Errorf("an unset layer must rank below every layer")
	}
}

func TestSessionRulesShowTheSessionLayerInExplain(t *testing.T) {
	t.Parallel()

	base := &Ruleset{Mode: ModeEnforce, Allow: buildRules(t, []ruleSpec{px("make", "test").in(layerGlobal)}, identity(1))}
	extra := buildRules(t, []ruleSpec{px("make")}, identity(1))
	rs := base.WithSessionAllows(extra)

	layers := rs.Explain(identitySubject([]string{"make", "test"}), nil, stubResolver(defaultPaths, new([]string)))
	if len(layers) != 1 {
		t.Fatalf("layers = %d, want 1", len(layers))
	}

	var got []string
	for _, m := range layers[0].Matches {
		got = append(got, m.Layer)
	}

	if want := []string{"global", "session"}; !slices.Equal(got, want) {
		t.Errorf("layers of the matches = %v, want %v", got, want)
	}
}

func TestWithSessionAllowsStampsTheSessionLayer(t *testing.T) {
	t.Parallel()

	base := &Ruleset{Mode: ModeEnforce, Allow: buildRules(t, []ruleSpec{px("go")}, identity(1))}
	extra := buildRules(t, []ruleSpec{px("make").in(layerProject), px("nice")}, identity(2))

	rs := base.WithSessionAllows(extra)
	if len(rs.Allow) != 3 || rs.Allow[0].layer != layerProject {
		t.Fatalf("allow = %d rules, first layer %v", len(rs.Allow), rs.Allow[0].layer)
	}
	for _, r := range rs.Allow[1:] {
		if r.layer != layerSession {
			t.Errorf("%s has layer %v, want session", describeRule(&r), r.layer)
		}
	}
	for _, r := range extra {
		if r.layer == layerSession {
			t.Errorf("the caller's rule %s was changed", describeRule(&r))
		}
	}
}

func TestWithSessionAllowsLeavesTheSnapshotAlone(t *testing.T) {
	t.Parallel()

	allow := buildRules(t, []ruleSpec{px("go")}, identity(1))
	allow = append(make([]Rule, 0, 8), allow...)
	base := &Ruleset{Mode: ModeEnforce, Allow: allow}

	first := base.WithSessionAllows(buildRules(t, []ruleSpec{px("make")}, identity(1)))
	second := base.WithSessionAllows(buildRules(t, []ruleSpec{px("nice")}, identity(1)))

	if len(base.Allow) != 1 || len(first.Allow) != 2 || len(second.Allow) != 2 {
		t.Fatalf("lengths = %d, %d, %d", len(base.Allow), len(first.Allow), len(second.Allow))
	}
	if describeRule(&first.Allow[1]) != "prefix [make]" || describeRule(&second.Allow[1]) != "prefix [nice]" {
		t.Errorf("one composition overwrote the other: %s, %s", describeRule(&first.Allow[1]), describeRule(&second.Allow[1]))
	}
	if base.WithSessionAllows(nil) != base {
		t.Errorf("an empty session layer must return the snapshot itself")
	}
}

func TestNoBuiltRulesetHoldsAnUnsetLayer(t *testing.T) {
	t.Parallel()

	root := writeProject(t, "version: 1\ndeny:\n  - prefix: [rm]\nallow:\n  - prefix: [make]\nrestrict:\n  - prefix: [curl]\n")
	global := filepath.Join(t.TempDir(), "global.yaml")
	if err := os.WriteFile(global, []byte("version: 1\nallow:\n  - prefix: [go]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := Load(LoadOptions{GlobalPath: global, ProjectRoot: root})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := s.AppendProjectAllowPrefix([]string{"nice"}, WriteDirect); err != nil {
		t.Fatalf("AppendProjectAllowPrefix: %v", err)
	}

	session, err := s.SessionAllow(KindPrefix, []string{"git"})
	if err != nil {
		t.Fatalf("SessionAllow: %v", err)
	}

	rulesets := map[string]*Ruleset{
		"loaded and appended": s.Ruleset(),
		"composed":            s.Ruleset().WithSessionAllows([]Rule{session}),
	}

	for name, rs := range rulesets {
		for _, list := range [][]Rule{rs.Deny, rs.Allow, rs.Restrict} {
			for _, r := range list {
				if r.layer == layerUnset {
					t.Errorf("%s: %s has no layer", name, describeRule(&r))
				}
			}
		}
	}
}

func TestSessionAllowBuildsAnInMemoryRule(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	s := loadProject(t, root)
	before := s.Ruleset()

	rule, err := s.SessionAllow(KindPrefix, []string{"make", "test"})
	if err != nil {
		t.Fatalf("SessionAllow: %v", err)
	}
	if rule.layer != layerSession || rule.Layer() != SessionLayerLabel {
		t.Errorf("layer = %v, want session", rule.layer)
	}

	if s.Ruleset() != before {
		t.Errorf("a session rule changed the store's snapshot")
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Errorf("project directory = %v, %v; a session rule must write no file", entries, err)
	}

	rs := before.WithSessionAllows([]Rule{rule})
	if got := rs.Match(identitySubject([]string{"make", "test", "-v"})); got.Decision != DecisionRun {
		t.Errorf("match = %v, want run", got.Decision)
	}
	if got := before.Match(identitySubject([]string{"make", "test"})); got.Decision != DecisionPrompt {
		t.Errorf("the snapshot itself matched: %v", got.Decision)
	}
}

func TestSessionAllowRefusesWhatProjectRememberRefuses(t *testing.T) {
	t.Parallel()

	s := loadProject(t, t.TempDir())

	if _, err := s.SessionAllow(KindExact, []string{"gh", "auth", ghToken}); !errors.Is(err, ErrCredentialToken) {
		t.Errorf("credential: err = %v, want ErrCredentialToken", err)
	}
	if _, err := s.SessionAllow(KindPrefix, []string{"-rf", "x"}); !errors.Is(err, ErrDashFirstToken) {
		t.Errorf("dash-first: err = %v, want ErrDashFirstToken", err)
	}
	if _, err := s.SessionAllow(KindPrefix, []string{"~ghost/bin/foo"}); err == nil || !strings.Contains(err.Error(), "refusing to remember") {
		t.Errorf("inert ~user: err = %v", err)
	}
	if _, err := s.SessionAllow(KindPrefix, nil); err == nil {
		t.Errorf("an empty rule must be refused")
	}
	if _, err := s.SessionAllow(KindWrapper, []string{"nice"}); err == nil {
		t.Errorf("a wrapper rule must be refused")
	}
}

func TestSessionRuleSurvivesNoReloadMerge(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	s := loadProject(t, root)

	rule, err := s.SessionAllow(KindPrefix, []string{"make"})
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Ruleset().WithSessionAllows([]Rule{rule})

	if err := s.AppendProjectAllowPrefix([]string{"nice"}, WriteDirect); err != nil {
		t.Fatalf("AppendProjectAllowPrefix: %v", err)
	}

	raw, err := os.ReadFile(ProjectPath(root, ""))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "make") {
		t.Errorf("a session rule reached the project file:\n%s", raw)
	}
}
