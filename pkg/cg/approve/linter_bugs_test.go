package approve

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestDirenvDiffIsRefused catches a caller that sets any variable of the inner command through
// direnv's own diff, which gets around the whole dangerous set.
func TestDirenvDiffIsRefused(t *testing.T) {
	t.Parallel()

	s, err := Load(LoadOptions{
		GlobalPath:  filepath.Join(t.TempDir(), "absent.yaml"),
		ProjectRoot: writeProject(t, "version: 1\nallow:\n  - prefix: [direnv]\n"),
	})
	if err != nil {
		t.Fatalf("Load() error: %v", err)
	}

	argv := []string{"direnv", "exec", ".", "make", "test"}
	got := s.Ruleset().Evaluate(identitySubject(argv), map[string]string{"DIRENV_DIFF": "x"}, nil)

	if got.Decision != DecisionRefuse || !slices.Equal(got.BadEnvs, []string{"DIRENV_DIFF"}) {
		t.Errorf("decision = %v, bad envs = %v, want DIRENV_DIFF refused", got.Decision, got.BadEnvs)
	}
}

// TestPodmanExecNeverRunsASandboxedInnerCommand catches a peel that would hold only the podman
// client in the inner rule's sandbox while the command runs in the container.
func TestPodmanExecNeverRunsASandboxedInnerCommand(t *testing.T) {
	t.Parallel()

	sandboxed := prefixRule("make")
	sandboxed.Sandbox = "go"

	rs := buildWrapperRuleset(wrapperTest{allow: []Rule{wrapperRule("podman", "exec", "web"), sandboxed}}, false)

	argv := []string{"podman", "exec", "web", "make", "test"}
	if got := rs.Evaluate(identitySubject(argv), nil, nil); got.Decision == DecisionRun {
		t.Errorf("decision = %v under sandbox %q, want anything but a run", got.Decision, got.Sandbox())
	}
}

// TestDirenvRejectionNeverDeniesReExecution catches a reason that is false for direnv exec, which
// does run its arguments as a command.
func TestDirenvRejectionNeverDeniesReExecution(t *testing.T) {
	t.Parallel()

	s, err := Load(LoadOptions{
		GlobalPath:  filepath.Join(t.TempDir(), "absent.yaml"),
		ProjectRoot: writeProject(t, "version: 1\nallow:\n  - wrapper: [direnv, exec, /tmp/proj]\n"),
	})

	var said []string
	if err != nil {
		said = append(said, err.Error())
	} else {
		said = WarningMessages(s.Warnings())
	}

	for _, message := range said {
		if strings.Contains(message, "does not re-execute") {
			t.Errorf("message gives a false reason: %s", message)
		}
	}
}
