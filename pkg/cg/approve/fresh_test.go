package approve

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/ripta/rt/pkg/cg/model"
)

func decisionFor(rs *Ruleset, argv ...string) Decision {
	return rs.Evaluate(Subject{Argv: argv}, nil, CommandResolver("")).Decision
}

// A restart verdict must come from the disk and never from what the store parsed at load. A test
// that edits the file after load fails if LoadFresh reused the store's snapshot or ruleset.
func TestLoadFreshReadsTheDiskAndLeavesTheStoreAlone(t *testing.T) {
	f := newSandboxFixture(t)
	store := f.mustLoad("", "version: 1\nallow:\n  - prefix: [echo]\n")
	live := store.Ruleset()

	f.write(".cg.yaml", "version: 1\nallow:\n  - prefix: [ls]\n")

	fresh := LoadFresh(context.Background(), store.LoadOptions(), nil, false)
	if fresh.Rules == nil {
		t.Fatalf("LoadFresh issues = %+v, want a ruleset", fresh.Issues)
	}

	if got := decisionFor(fresh.Rules, "ls"); got != DecisionRun {
		t.Errorf("fresh ls = %v, want run from the edited file", got)
	}
	if got := decisionFor(fresh.Rules, "echo"); got != DecisionPrompt {
		t.Errorf("fresh echo = %v, want prompt since the edit dropped it", got)
	}

	if store.Ruleset() != live || decisionFor(store.Ruleset(), "echo") != DecisionRun || decisionFor(store.Ruleset(), "ls") != DecisionPrompt {
		t.Error("the live ruleset changed after LoadFresh")
	}
}

// The candidate stands in for the project layer alone. The global file and the built-in denies stay.
func TestLoadFreshCandidateReplacesOnlyTheProjectLayer(t *testing.T) {
	f := newSandboxFixture(t)
	f.write(f.Global, "version: 1\nallow:\n  - prefix: [date]\n")
	store := f.mustLoad("", "version: 1\nallow:\n  - prefix: [echo]\n")

	fresh := LoadFresh(context.Background(), store.LoadOptions(), []byte("version: 1\nallow:\n  - prefix: [ls]\n"), true)
	if fresh.Rules == nil {
		t.Fatalf("LoadFresh issues = %+v", fresh.Issues)
	}

	for argv, want := range map[string]Decision{"ls": DecisionRun, "date": DecisionRun, "echo": DecisionPrompt, "sh": DecisionRefuse} {
		if got := decisionFor(fresh.Rules, argv); got != want {
			t.Errorf("fresh %s = %v, want %v", argv, got, want)
		}
	}

	if !fresh.Candidate || fresh.ProjectPath != filepath.Join(f.Root, ".cg.yaml") {
		t.Errorf("candidate = %v, project path = %q, want the candidate standing in for .cg.yaml", fresh.Candidate, fresh.ProjectPath)
	}
}

// A file that appears after load changes which candidate a restarted server picks. The fresh load
// must resolve the project file again, as Load does.
func TestLoadFreshResolvesAFileCreatedAfterLoad(t *testing.T) {
	f := newSandboxFixture(t)
	f.write(".claude/cg.yaml", "version: 1\nallow:\n  - prefix: [echo]\n")

	store := f.mustLoad("", "")
	if store.Project.Path != filepath.Join(f.Root, ".claude/cg.yaml") {
		t.Fatalf("loaded %s, want the only existing candidate", store.Project.Path)
	}

	f.write(".cg.yaml", "version: 1\nallow:\n  - prefix: [ls]\n")

	fresh := LoadFresh(context.Background(), store.LoadOptions(), nil, false)
	if fresh.ProjectPath != filepath.Join(f.Root, ".cg.yaml") {
		t.Errorf("fresh project path = %s, want the first candidate that now exists", fresh.ProjectPath)
	}
	if decisionFor(fresh.Rules, "ls") != DecisionRun || decisionFor(fresh.Rules, "echo") != DecisionPrompt {
		t.Error("fresh rules did not come from the new first candidate")
	}

	states := map[string]RuleFileState{}
	for _, file := range fresh.Files {
		states[file.Path] = file.State
	}
	if states[filepath.Join(f.Root, ".claude/cg.yaml")] != RuleFileShadowed {
		t.Errorf("states = %v, want the older file shadowed", states)
	}
}

// A restart compiles each winning sandbox profile with the probe, as a fresh server does. A profile
// edited since load into one that does not compile must surface here.
func TestLoadFreshProbesProfilesAndReportsErrors(t *testing.T) {
	f := newSandboxFixture(t)
	f.write("go.sb", sandboxProfileText)
	store := f.mustLoad("", goSandboxYAML)

	f.Probes = nil

	if fresh := LoadFresh(context.Background(), f.options(), nil, false); fresh.Rules == nil || len(f.Probes) != 1 {
		t.Fatalf("issues = %+v, probes = %d, want one probe of the winning sandbox", fresh.Issues, len(f.Probes))
	}

	f.write("go.sb", "(broken")
	f.Compile = func(text string) bool { return strings.HasPrefix(text, "(broken") }

	fresh := LoadFresh(context.Background(), store.LoadOptions(), nil, false)
	if fresh.Rules != nil || len(fresh.Issues) != 1 {
		t.Fatalf("issues = %+v, want one compile issue and no ruleset", fresh.Issues)
	}
	if issue := fresh.Issues[0]; issue.Layer != MergedLayerLabel || !strings.Contains(issue.Message, "does not compile") {
		t.Errorf("issue = %+v, want a merged compile failure", issue)
	}
}

func TestLoadFreshReportsADeletedProfile(t *testing.T) {
	f := newSandboxFixture(t)
	f.write("go.sb", sandboxProfileText)
	f.mustLoad("", goSandboxYAML)

	if err := os.Remove(filepath.Join(f.Root, "go.sb")); err != nil {
		t.Fatal(err)
	}

	fresh := LoadFresh(context.Background(), f.options(), nil, false)
	if fresh.Rules != nil || len(fresh.Issues) == 0 || !strings.Contains(fresh.Issues[0].Message, "reading profile") {
		t.Errorf("fresh = %+v, want a reading-profile issue and no ruleset", fresh)
	}
}

// The issues of a candidate are the issues cg lint reports for the same bytes, with the same lines.
func TestLoadFreshCandidateIssuesMatchLint(t *testing.T) {
	f := newSandboxFixture(t)

	const bad = "version: 1\nallow:\n  - prefix: [ls]\n    message: nope\n  - regex: '('\n"

	f.write(".cg.yaml", bad)

	_, project, err := Diagnose(f.options())
	if err != nil {
		t.Fatal(err)
	}
	want := IssueMessages(project.Err)

	if len(want) == 0 {
		t.Fatal("the bad file produced no lint issues")
	}

	fresh := LoadFresh(context.Background(), f.options(), []byte(bad), true)
	if fresh.Rules != nil {
		t.Fatal("an invalid candidate produced a ruleset")
	}

	var got []string
	for _, issue := range fresh.Issues {
		if issue.Layer != CandidateLayerLabel {
			t.Errorf("issue layer = %q, want candidate", issue.Layer)
		}
		got = append(got, issue.Message)
	}

	if !slices.Equal(got, want) {
		t.Errorf("issues = %q, want lint's %q", got, want)
	}
	if !strings.Contains(strings.Join(got, "\n"), "line ") {
		t.Errorf("issues = %q, want line numbers", got)
	}
}

// Both layers are attempted, so an unreadable global file does not hide a problem in the candidate.
func TestLoadFreshAttemptsBothLayers(t *testing.T) {
	f := newSandboxFixture(t)

	opts := f.options()
	opts.GlobalPath = unreadableGlobal(t, "version: 1\n")

	fresh := LoadFresh(context.Background(), opts, []byte("version: 3\n"), true)
	if fresh.Rules != nil {
		t.Fatal("got a ruleset from two broken layers")
	}

	layers := map[string]bool{}
	for _, issue := range fresh.Issues {
		layers[issue.Layer] = true
	}
	if !layers[GlobalLayerLabel] || !layers[CandidateLayerLabel] {
		t.Errorf("issues = %+v, want one from the global file and one from the candidate", fresh.Issues)
	}
}

const outsideSecret = "TOP-SECRET-OUTSIDE-TEXT"

// A project file that resolves outside the project tree is text the agent may not be allowed to read.
// Its load issues must count the problems without quoting a byte of it.
func TestLoadFreshOutsideTreeQuotesNothing(t *testing.T) {
	bad := "version: 1\nallow:\n  - prefix: [ls]\n    " + outsideSecret + ": true\n  - glob: '" + outsideSecret + "'\n    message: " + outsideSecret + "\n"

	t.Run("a symlink out of the tree", func(t *testing.T) {
		f := newSandboxFixture(t)
		outside := f.write(filepath.Join(t.TempDir(), "elsewhere.yaml"), bad)

		if err := os.Symlink(outside, filepath.Join(f.Root, ".cg.yaml")); err != nil {
			t.Fatal(err)
		}

		assertWithheld(t, LoadFresh(context.Background(), f.options(), nil, false))
	})

	t.Run("an absolute project config", func(t *testing.T) {
		f := newSandboxFixture(t)
		outside := f.write(filepath.Join(t.TempDir(), "elsewhere.yaml"), bad)

		opts := f.options()
		opts.ProjectFiles = []string{outside}

		assertWithheld(t, LoadFresh(context.Background(), opts, nil, false))
	})

	t.Run("a candidate is the caller's own text", func(t *testing.T) {
		f := newSandboxFixture(t)
		outside := f.write(filepath.Join(t.TempDir(), "elsewhere.yaml"), "version: 1\n")

		opts := f.options()
		opts.ProjectFiles = []string{outside}

		fresh := LoadFresh(context.Background(), opts, []byte(bad), true)
		if len(fresh.Issues) == 0 || fresh.Issues[0].Redacted || !strings.Contains(fresh.Issues[0].Message, "line ") {
			t.Errorf("issues = %+v, want the candidate's own issues quoted", fresh.Issues)
		}
	})
}

func assertWithheld(t *testing.T, fresh FreshLoad) {
	t.Helper()

	if fresh.Rules != nil || len(fresh.Issues) != 1 || !fresh.Issues[0].Redacted || !fresh.OutsideTree {
		t.Fatalf("fresh = %+v, want one withheld issue", fresh)
	}

	if msg := fresh.Issues[0].Message; strings.Contains(msg, outsideSecret) || strings.Contains(msg, "message") || strings.Contains(msg, "line ") {
		t.Errorf("issue %q quotes the file", msg)
	}
}

// A profile outside the tree is read through the file's own rules, so a merged problem withholds too.
func TestLoadFreshOutsideTreeWithholdsMergedIssues(t *testing.T) {
	f := newSandboxFixture(t)
	outside := f.write(filepath.Join(t.TempDir(), "elsewhere.yaml"), goSandboxYAML)

	opts := f.options()
	opts.ProjectFiles = []string{outside}

	fresh := LoadFresh(context.Background(), opts, nil, false)
	if fresh.Rules != nil || len(fresh.Issues) != 1 || !fresh.Issues[0].Redacted {
		t.Errorf("fresh = %+v, want the missing profile withheld", fresh)
	}
}

// The probe's own process is the one that loads, never a live store, so a counting probe sees every
// definition once per call.
func TestLoadFreshUsesTheOptionsProbe(t *testing.T) {
	f := newSandboxFixture(t)
	f.write("go.sb", sandboxProfileText)
	f.Class = model.SandboxNested
	f.Stderr = "nested"

	fresh := LoadFresh(context.Background(), optionsWith(f, goSandboxYAML), nil, false)
	if fresh.Rules == nil {
		t.Fatalf("issues = %+v", fresh.Issues)
	}

	sb, _ := fresh.Rules.Sandbox("go")
	if sb.Seatbelt.Class != model.SandboxNested {
		t.Errorf("class = %s, want the probe's", sb.Seatbelt.Class)
	}
}

func optionsWith(f *sandboxFixture, project string) LoadOptions {
	f.write(".cg.yaml", project)

	return f.options()
}
