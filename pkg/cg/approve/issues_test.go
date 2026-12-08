package approve

import (
	"strings"
	"testing"
)

// A rule problem that wraps a sentinel, such as a message on an allow rule, must keep the line it
// was found on. Flattening a layer's error once dropped the prefix with the wrapper it descended past.
func TestIssueMessagesKeepLineNumbers(t *testing.T) {
	_, project, err := Diagnose(LoadOptions{
		GlobalPath:   t.TempDir() + "/none.yaml",
		ProjectRoot:  writeProject(t, "version: 1\nallow:\n  - prefix: [ls]\n    message: nope\n  - prefix: [ls]\n    permit_unsafe_envs: [A]\n    glob: x\n"),
		ProjectFiles: nil,
	})
	if err != nil {
		t.Fatal(err)
	}

	got := IssueMessages(project.Err)
	if len(got) != 2 {
		t.Fatalf("issues = %q, want two", got)
	}

	for i, want := range []string{"line 3: message is not valid on an allow rule", "line 5: rule has more than one rule-kind key"} {
		if !strings.HasPrefix(got[i], want) {
			t.Errorf("issue %d = %q, want it to start with %q", i, got[i], want)
		}
	}
}

// The path prefix of the layer header is not repeated in each issue.
func TestIssueMessagesDropTheLayerPath(t *testing.T) {
	root := writeProject(t, "version: 7\n")

	_, project, err := Diagnose(LoadOptions{GlobalPath: root + "/none.yaml", ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}

	got := IssueMessages(project.Err)
	if len(got) != 1 || got[0] != ErrUnknownVersion.Error() {
		t.Errorf("issues = %q, want the bare version error", got)
	}
}
