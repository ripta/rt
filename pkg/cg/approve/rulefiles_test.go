package approve

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func touch(t *testing.T, root, rel string) {
	t.Helper()

	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// unreadableGlobal writes a global file the process cannot read, and skips when the mode does not
// stop this process, as when it runs as root.
func unreadableGlobal(t *testing.T, content string) string {
	t.Helper()

	path := writeGlobal(t, content)
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

	if _, err := os.ReadFile(path); err == nil {
		t.Skip("a mode-000 file is still readable here")
	}

	return path
}

type resolveTest struct {
	Name  string
	Files []string
	Opts  []string
	Want  []RuleFile
}

var resolveTests = []resolveTest{
	{
		Name: "none exist",
		Want: []RuleFile{
			{Layer: "project", Path: ".cg.yaml", State: RuleFileAbsent},
			{Layer: "project", Path: ".cg/approve.yaml", State: RuleFileAbsent},
			{Layer: "project", Path: ".claude/cg.yaml", State: RuleFileAbsent},
		},
	},
	{
		Name:  "only the first",
		Files: []string{".cg.yaml"},
		Want: []RuleFile{
			{Layer: "project", Path: ".cg.yaml", State: RuleFileLoaded},
			{Layer: "project", Path: ".cg/approve.yaml", State: RuleFileAbsent},
			{Layer: "project", Path: ".claude/cg.yaml", State: RuleFileAbsent},
		},
	},
	{
		Name:  "only the last",
		Files: []string{".claude/cg.yaml"},
		Want: []RuleFile{
			{Layer: "project", Path: ".cg.yaml", State: RuleFileAbsent},
			{Layer: "project", Path: ".cg/approve.yaml", State: RuleFileAbsent},
			{Layer: "project", Path: ".claude/cg.yaml", State: RuleFileLoaded},
		},
	},
	{
		Name:  "first and third",
		Files: []string{".cg.yaml", ".claude/cg.yaml"},
		Want: []RuleFile{
			{Layer: "project", Path: ".cg.yaml", State: RuleFileLoaded},
			{Layer: "project", Path: ".cg/approve.yaml", State: RuleFileAbsent},
			{Layer: "project", Path: ".claude/cg.yaml", State: RuleFileShadowed},
		},
	},
	{
		Name:  "configured order wins over file order",
		Files: []string{"a.yaml", "b.yaml"},
		Opts:  []string{"b.yaml", "a.yaml"},
		Want: []RuleFile{
			{Layer: "project", Path: "b.yaml", State: RuleFileLoaded},
			{Layer: "project", Path: "a.yaml", State: RuleFileShadowed},
		},
	},
	{
		Name:  "a repeated value does not shadow itself",
		Files: []string{"a.yaml"},
		Opts:  []string{"a.yaml", "./a.yaml"},
		Want:  []RuleFile{{Layer: "project", Path: "a.yaml", State: RuleFileLoaded}},
	},
}

func TestResolveLayersReportsEveryCandidate(t *testing.T) {
	t.Parallel()

	for _, test := range resolveTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			for _, f := range test.Files {
				touch(t, root, f)
			}

			res, err := resolveLayers(LoadOptions{GlobalPath: filepath.Join(root, "global.yaml"), ProjectRoot: root, ProjectFiles: test.Opts})
			if err != nil {
				t.Fatal(err)
			}

			want := slices.Clone(test.Want)
			for i := range want {
				want[i].Path = filepath.Join(root, want[i].Path)
			}
			if !slices.Equal(res.projectFiles, want) {
				t.Errorf("candidates = %+v, want %+v", res.projectFiles, want)
			}
		})
	}
}

func TestResolveLayersFollowsClaudeProjectDir(t *testing.T) {
	root := t.TempDir()
	touch(t, root, ".claude/cg.yaml")
	t.Setenv("CLAUDE_PROJECT_DIR", root)

	res, err := resolveLayers(LoadOptions{GlobalPath: filepath.Join(root, "global.yaml")})
	if err != nil {
		t.Fatal(err)
	}

	if want := filepath.Join(root, ".claude/cg.yaml"); res.projectPath != want || res.projectRoot != root {
		t.Errorf("project = %s under %s, want %s under %s", res.projectPath, res.projectRoot, want, root)
	}
}

func TestLoadAndDiagnoseResolveTheSameFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	touch(t, root, ".cg/approve.yaml")
	touch(t, root, ".claude/cg.yaml")

	opts := LoadOptions{GlobalPath: filepath.Join(root, "global.yaml"), ProjectRoot: root}

	store, err := Load(opts)
	if err != nil {
		t.Fatal(err)
	}

	_, project, err := Diagnose(opts)
	if err != nil {
		t.Fatal(err)
	}

	if store.Project.Path != project.Path {
		t.Errorf("Load chose %s, Diagnose chose %s", store.Project.Path, project.Path)
	}
	want, ok := shadowedFileWarning(store.RuleFiles()[1:])
	if !ok {
		t.Fatal("the store lists no shadowed file, want the legacy file shadowed")
	}

	var got []string
	for _, w := range project.Warnings {
		if w.Kind == WarnShadowedProjectFile {
			got = append(got, w.Message)
		}
	}

	if !slices.Equal(got, []string{want.Message}) {
		t.Errorf("Diagnose warns %q, the store's files give %q", got, want.Message)
	}
}

func TestStoreRuleFilesListsLayersWithoutReadingDisk(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	touch(t, root, ".cg.yaml")
	touch(t, root, ".claude/cg.yaml")

	global := filepath.Join(root, "global.yaml")

	store, err := Load(LoadOptions{GlobalPath: global, ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	touch(t, root, ".cg/approve.yaml")
	if err := os.WriteFile(global, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	want := []RuleFile{
		{Layer: GlobalLayerLabel, Path: global, State: RuleFileAbsent},
		{Layer: ProjectLayerLabel, Path: filepath.Join(root, ".cg.yaml"), State: RuleFileLoaded},
		{Layer: ProjectLayerLabel, Path: filepath.Join(root, ".cg/approve.yaml"), State: RuleFileAbsent},
		{Layer: ProjectLayerLabel, Path: filepath.Join(root, ".claude/cg.yaml"), State: RuleFileShadowed},
	}
	if got := store.RuleFiles(); !slices.Equal(got, want) {
		t.Errorf("RuleFiles = %+v, want %+v", got, want)
	}
}

func TestRuleFileLabelsAreTheExplainLabels(t *testing.T) {
	t.Parallel()

	if got := layerGlobal.String() + " " + layerProject.String() + " " + layerBuiltin.String(); got != "global project builtin" {
		t.Errorf("explain labels = %q, want global, project, and builtin", got)
	}
}

func TestRememberedProjectFileReadsAsLoaded(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	store, err := Load(LoadOptions{GlobalPath: filepath.Join(root, "global.yaml"), ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	if got := store.RuleFiles()[1].State; got != RuleFileAbsent {
		t.Fatalf("project state before remember = %s, want absent", got)
	}

	store.mu.Lock()
	store.Project.Present = true
	store.mu.Unlock()

	if got := store.RuleFiles()[1].State; got != RuleFileLoaded {
		t.Errorf("project state after remember = %s, want loaded", got)
	}
}

func TestDiagnoseWarnsOfShadowedProjectFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	touch(t, root, ".cg.yaml")
	touch(t, root, ".claude/cg.yaml")

	_, project, err := Diagnose(LoadOptions{GlobalPath: filepath.Join(root, "global.yaml"), ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	if len(project.Warnings) != 1 || project.Warnings[0].Kind != WarnShadowedProjectFile {
		t.Fatalf("warnings = %+v, want one shadowed-file warning", project.Warnings)
	}

	for _, want := range []string{filepath.Join(root, ".cg.yaml") + " loads", filepath.Join(root, ".claude/cg.yaml") + " is ignored"} {
		if !strings.Contains(project.Warnings[0].Message, want) {
			t.Errorf("message %q missing %q", project.Warnings[0].Message, want)
		}
	}
}

func TestShadowedWarningNeverReachesLiveWarnings(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	touch(t, root, ".cg.yaml")
	touch(t, root, ".claude/cg.yaml")

	store, err := Load(LoadOptions{GlobalPath: filepath.Join(root, "global.yaml"), ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	for _, w := range store.Warnings() {
		if w.Kind == WarnShadowedProjectFile {
			t.Errorf("live warnings carry %q, want the report on lint and cg_info only", w.Message)
		}
	}
}

// cg check, cg_info, and cg rule add print these two lists.
func TestUnknownKeyWarningNeverReachesLiveWarnings(t *testing.T) {
	t.Parallel()

	root := writeProject(t, "version: 1\nallow:\n  - {prefix: [make], mesage: x}\n")

	store, err := Load(LoadOptions{GlobalPath: filepath.Join(root, "global.yaml"), ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	got := store.Warnings()
	got = append(got, store.RuleWarnings(ProjectLayerLabel, SectionAllow, NewRule(KindPrefix, []string{"make"}, ""))...)

	for _, w := range got {
		if w.Kind == WarnUnknownKey {
			t.Errorf("live warnings carry %q, want the report on lint only", w.Message)
		}
	}
}

func TestDiagnoseKeepsAReadErrorApartFromAParseError(t *testing.T) {
	t.Parallel()

	path := unreadableGlobal(t, "version: 1\n")
	root := t.TempDir()
	touch(t, root, ".cg.yaml")

	global, _, err := Diagnose(LoadOptions{GlobalPath: path, ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	var readErr *LayerReadError
	if !errors.As(global.ReadErr, &readErr) || global.Err != nil || !global.Present {
		t.Errorf("global = read %v, err %v, present %v, want a read error only", global.ReadErr, global.Err, global.Present)
	}

	_, err = Load(LoadOptions{GlobalPath: path, ProjectRoot: root})
	if err == nil || !strings.Contains(err.Error(), "reading "+path) {
		t.Errorf("Load error = %v, want the same read failure", err)
	}

	broken, _, err := Diagnose(LoadOptions{GlobalPath: writeGlobal(t, "version: 1\nmode: loose\n"), ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if broken.Err == nil || broken.ReadErr != nil {
		t.Errorf("broken global = err %v, read %v, want a parse error only", broken.Err, broken.ReadErr)
	}
}

func TestDiagnoseMergedChecksTheReadableLayerAlone(t *testing.T) {
	f := newSandboxFixture(t)

	f.write("go.sb", sandboxProfileText)
	f.write(".cg.yaml", goSandboxYAML)
	f.Global = unreadableGlobal(t, "version: 1\n")

	global, project, err := Diagnose(f.options())
	if err != nil {
		t.Fatal(err)
	}

	got := DiagnoseMerged(global, project)
	if got.Skipped || got.CheckedAlone != ProjectLayerLabel || got.Issues != nil || len(got.Unchecked) != 0 {
		t.Errorf("merged = %+v, want the project layer checked alone with no findings", got)
	}
	if len(f.Probes) != 1 {
		t.Errorf("probes = %d, want the project's profile probed once", len(f.Probes))
	}
}

func TestDiagnoseMergedReportsTheReadableLayersOwnProfileProblems(t *testing.T) {
	f := newSandboxFixture(t)
	f.write(".cg.yaml", goSandboxYAML)
	f.Global = unreadableGlobal(t, "version: 1\n")

	global, project, err := Diagnose(f.options())
	if err != nil {
		t.Fatal(err)
	}

	if got := DiagnoseMerged(global, project); got.Issues == nil || !strings.Contains(got.Issues.Error(), "reading profile") {
		t.Errorf("issues = %v, want the missing profile", got.Issues)
	}

	f.write("go.sb", sandboxProfileText)
	f.Compile = func(string) bool { return true }

	if got := DiagnoseMerged(global, project); got.Issues == nil || !strings.Contains(got.Issues.Error(), "does not compile") {
		t.Errorf("issues = %v, want the compile failure", got.Issues)
	}
}

func TestDiagnoseMergedReportsUndefinedSandboxAsUncheckedWhenTheOtherFileIsUnreadable(t *testing.T) {
	t.Parallel()

	f := newSandboxFixture(t)
	f.write(".cg.yaml", "version: 2\nallow:\n  - prefix: [go, test]\n    sandbox: go\n")
	f.Global = unreadableGlobal(t, "version: 1\n")

	global, project, err := Diagnose(f.options())
	if err != nil {
		t.Fatal(err)
	}

	got := DiagnoseMerged(global, project)
	if got.Issues != nil {
		t.Errorf("issues = %v, want none: the unreadable file may define the sandbox", got.Issues)
	}
	if len(got.Unchecked) != 1 || !strings.Contains(got.Unchecked[0], `sandbox "go"`) || strings.Contains(got.Unchecked[0], "neither") {
		t.Errorf("unchecked = %q, want one entry that names the sandbox and not 'undefined'", got.Unchecked)
	}
}

func TestDiagnoseMergedStillReportsUndefinedSandboxWhenBothAreReadable(t *testing.T) {
	t.Parallel()

	f := newSandboxFixture(t)
	f.write(".cg.yaml", "version: 2\nallow:\n  - prefix: [go, test]\n    sandbox: go\n")
	f.write(f.Global, "version: 1\n")

	global, project, err := Diagnose(f.options())
	if err != nil {
		t.Fatal(err)
	}

	got := DiagnoseMerged(global, project)
	if got.Issues == nil || !strings.Contains(got.Issues.Error(), "neither the project nor the global") || len(got.Unchecked) != 0 {
		t.Errorf("merged = %+v, want the undefined sandbox as an issue", got)
	}
}

func TestDiagnoseMergedMirrorsWhenTheProjectIsUnreadable(t *testing.T) {
	t.Parallel()

	f := newSandboxFixture(t)
	f.write(f.Global, "version: 2\nallow:\n  - prefix: [go, test]\n    sandbox: go\n")
	path := f.write(".cg.yaml", "version: 1\n")

	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

	if _, err := os.ReadFile(path); err == nil {
		t.Skip("a mode-000 file is still readable here")
	}

	global, project, err := Diagnose(f.options())
	if err != nil {
		t.Fatal(err)
	}

	got := DiagnoseMerged(global, project)
	if got.CheckedAlone != GlobalLayerLabel || got.Issues != nil || len(got.Unchecked) != 1 {
		t.Errorf("merged = %+v, want the global layer alone with one unchecked sandbox", got)
	}
}

func TestDiagnoseMergedSkipsWhenNeitherLayerCanBeChecked(t *testing.T) {
	t.Parallel()

	global := LayerDiagnosis{ReadErr: &LayerReadError{Path: "g", Err: os.ErrPermission}}
	project := LayerDiagnosis{ReadErr: &LayerReadError{Path: "p", Err: os.ErrPermission}}

	if got := DiagnoseMerged(global, project); !got.Skipped || got.SkipReason == "" {
		t.Errorf("merged = %+v, want a skip with a reason", got)
	}

	project = LayerDiagnosis{Err: errors.New("bad")}
	global = LayerDiagnosis{ReadErr: &LayerReadError{Path: "g", Err: os.ErrPermission}}

	if got := DiagnoseMerged(global, project); !got.Skipped {
		t.Errorf("merged = %+v, want a skip when the readable layer failed to parse", got)
	}
}
