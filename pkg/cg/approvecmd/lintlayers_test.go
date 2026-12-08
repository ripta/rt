package approvecmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// unreadableGlobalHome returns a home directory whose global rules file this process cannot read.
// It skips when the mode does not stop the process, as when it runs as root.
func unreadableGlobalHome(t *testing.T) string {
	t.Helper()

	home := t.TempDir()
	path := filepath.Join(home, ".config", "cg", "approve.yaml")

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("version: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o600) })

	if _, err := os.ReadFile(path); err == nil {
		t.Skip("a mode-000 file is still readable here")
	}

	return home
}

func writeFile(t *testing.T, root, rel, content string) {
	t.Helper()

	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLintChecksTheReadableLayerWhenTheGlobalFileIsUnreadable(t *testing.T) {
	home := unreadableGlobalHome(t)
	root := t.TempDir()

	out, err := runLintAt(t, home, root, "version: 1\nallow:\n  - prefix: [git, status]\n")
	if got := exitCode(t, err); got != 1 {
		t.Fatalf("exit code = %d, want 1 while a layer is unreadable; out = %q", got, out)
	}

	for _, want := range []string{"global: ", "  unreadable: ", "project: " + filepath.Join(root, ".cg.yaml") + " (ok)", "checked the project layer alone"} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q missing %q", out, want)
		}
	}
}

func TestLintReportsAnUndefinedSandboxAsUncheckedWhenTheGlobalFileIsUnreadable(t *testing.T) {
	home := unreadableGlobalHome(t)

	out, err := runLintAt(t, home, t.TempDir(), "version: 2\nallow:\n  - prefix: [go, test]\n    sandbox: go\n")
	if got := exitCode(t, err); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}

	if !strings.Contains(out, `unchecked: `) || !strings.Contains(out, `sandbox "go"`) {
		t.Errorf("output %q, want an unchecked line that names the sandbox", out)
	}
	if strings.Contains(out, "neither the project nor the global") {
		t.Errorf("output %q calls the sandbox undefined, but the global file may define it", out)
	}
}

func TestLintKeepsTheUnreadableLayerInItsOwnJSONField(t *testing.T) {
	home := unreadableGlobalHome(t)

	out, err := runLintAt(t, home, t.TempDir(), "version: 2\nallow:\n  - prefix: [go, test]\n    sandbox: go\n", "-o", "json")
	if got := exitCode(t, err); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}

	var res lintResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decoding %q: %v", out, err)
	}

	if res.Global.ReadError == "" || !res.Global.Present {
		t.Errorf("global = %+v, want the read error in read_error", res.Global)
	}
	if len(res.Global.Issues) != 0 || len(res.Project.Issues) != 0 || len(res.Merged.Issues) != 0 {
		t.Errorf("issues = %v %v %v, want none: the read error is not a finding about a file", res.Global.Issues, res.Project.Issues, res.Merged.Issues)
	}
	if res.Merged.CheckedAlone != "project" || len(res.Merged.Unchecked) != 1 || res.Merged.Skipped {
		t.Errorf("merged = %+v, want the project layer checked alone with one unchecked entry", res.Merged)
	}
}

func TestLintChecksTheReadableLayersProfilesWhenTheGlobalFileIsUnreadable(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("profiles are read only where Seatbelt exists")
	}

	home := unreadableGlobalHome(t)

	out, _ := runLintAt(t, home, t.TempDir(),
		"version: 2\nsandboxes:\n  go:\n    seatbelt:\n      profile: go.sb\n      already_sandboxed: refuse\nallow:\n  - prefix: [go, test]\n    sandbox: go\n")

	if !strings.Contains(out, "reading profile") {
		t.Errorf("output %q, want the missing profile found with the global file unreadable", out)
	}
}

func TestLintWarnsWhenMoreThanOneProjectFileExists(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".cg.yaml", "version: 1\n")
	writeFile(t, root, ".cg/approve.yaml", "version: 1\n")
	writeFile(t, root, ".claude/cg.yaml", "version: 1\n")

	out, err := runLint(t, root, "")
	if got := exitCode(t, err); got != 0 {
		t.Fatalf("exit code = %d, want 0: a shadowed file is a warning", got)
	}

	for _, want := range []string{
		"warning: more than one project rules file exists",
		filepath.Join(root, ".cg.yaml") + " loads",
		filepath.Join(root, ".cg/approve.yaml") + ", " + filepath.Join(root, ".claude/cg.yaml") + " are ignored",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q missing %q", out, want)
		}
	}
}

func TestLintWarnsOfShadowedFilesBesideAProjectParseError(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".cg.yaml", "version: 1\nmode: loose\n")
	writeFile(t, root, ".claude/cg.yaml", "version: 1\n")

	out, err := runLint(t, root, "")
	if got := exitCode(t, err); got != 1 {
		t.Fatalf("exit code = %d, want 1", got)
	}
	if !strings.Contains(out, "is ignored") {
		t.Errorf("output %q, want the shadow warning even when the loaded file is broken", out)
	}
}

func TestLintNamesTheFirstConfiguredFileAsLoaded(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, "a.yaml", "version: 1\n")
	writeFile(t, root, "b.yaml", "version: 1\n")

	out, err := runLint(t, root, "", "--project-config", "b.yaml,a.yaml", "-o", "json")
	if got := exitCode(t, err); got != 0 {
		t.Fatalf("exit code = %d, want 0", got)
	}

	var res lintResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}

	if len(res.Project.Warnings) != 1 || !strings.Contains(res.Project.Warnings[0], filepath.Join(root, "b.yaml")+" loads") {
		t.Errorf("project warnings = %q, want b.yaml named as the loaded file", res.Project.Warnings)
	}
}

func TestLintGivesOneFileNoShadowWarning(t *testing.T) {
	root := t.TempDir()
	writeFile(t, root, ".claude/cg.yaml", "version: 1\n")

	out, _ := runLint(t, root, "")
	if strings.Contains(out, "more than one") {
		t.Errorf("output %q warns of shadowing with a single file", out)
	}
}
