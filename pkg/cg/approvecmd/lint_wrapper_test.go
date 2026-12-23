package approvecmd

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/ripta/rt/pkg/cg/approve"
)

type lintWrapperTest struct {
	name string
	yaml string
	// want is literal text of the issue, so that two empty lists cannot agree.
	want []string
}

var lintWrapperTests = []lintWrapperTest{
	{
		name: "a rejected shape",
		yaml: "version: 3\nallow:\n  - wrapper: [direnv, exec]\n",
		want: []string{"line 3:", "The accepted shape is [direnv, exec, DIR]"},
	},
	{
		name: "a guarded program below version 3",
		yaml: "version: 2\nallow:\n  - wrapper: [direnv, exec, /foo]\n",
		want: []string{"line 3:", "needs version: 3"},
	},
}

// TestLintReportsARejectedWrapperRule holds `cg lint` to the loader's text.
//
// It catches a rejection that lint drops or rewords. That message is all a user has to fix the file
// from, since the server does not start.
func TestLintReportsARejectedWrapperRule(t *testing.T) {
	for _, test := range lintWrapperTests {
		t.Run(test.name, func(t *testing.T) {
			_, _, loadErr := approve.ParseDocument([]byte(test.yaml))
			issues := approve.IssueMessages(loadErr)
			if len(issues) != 1 {
				t.Fatalf("loader issues = %q, want one", issues)
			}
			for _, want := range test.want {
				if !strings.Contains(issues[0], want) {
					t.Fatalf("loader issue %q lacks %q", issues[0], want)
				}
			}

			text, err := runLint(t, t.TempDir(), test.yaml)
			if code := exitCode(t, err); code != 1 {
				t.Fatalf("exit code = %d, want 1", code)
			}
			if !strings.Contains(text, "  - "+issues[0]+"\n") {
				t.Errorf("text output %q lacks the loader's issue %q", text, issues[0])
			}

			out, err := runLint(t, t.TempDir(), test.yaml, "-o", "json")
			if code := exitCode(t, err); code != 1 {
				t.Fatalf("exit code under -o json = %d, want 1", code)
			}
			var res lintResult
			if err := json.Unmarshal([]byte(out), &res); err != nil {
				t.Fatalf("unmarshal %q: %v", out, err)
			}
			if !slices.Equal(res.Project.Issues, issues) {
				t.Errorf("project issues = %q, want %q", res.Project.Issues, issues)
			}
		})
	}
}
