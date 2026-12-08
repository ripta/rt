package approve

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lenientCall is a call of buildRuleset that a non-test file may make.
type lenientCall struct {
	File string
	Call string
}

// lenientCalls lists every call of buildRuleset outside a test, and says what each passes for
// lenient. A ruleset built leniently may judge a file's tests and may check a lone layer, and it must
// never gate a run. Load and the fresh load pass false, so an undefined sandbox fails them.
var lenientCalls = []lenientCall{
	{File: "store.go", Call: "buildRuleset(global, project, res.projectRoot, res.env, newSandboxBackend(opts), false)"},
	{File: "store.go", Call: "buildRuleset(global.layer, project.layer, project.root, project.tilde, project.backend, lone != \"\")"},
	{File: "fresh.go", Call: "buildRuleset(global, project, res.projectRoot, res.env, backend, false)"},
	{File: "testsuite.go", Call: "buildRuleset(global, project, root, env, backend, true)"},
}

// TestLenientBuildsNeverServeAVerdict holds the rule on buildRuleset's lenient flag structurally. A new
// call that passes true, or a use of the own-file builders outside the test suite, fails here and has
// to be justified by adding it to the list above.
func TestLenientBuildsNeverServeAVerdict(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	seen := map[string]bool{}

	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}

		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		for _, line := range strings.Split(string(src), "\n") {
			line = strings.TrimSpace(line)

			if strings.HasPrefix(line, "//") {
				continue
			}

			if strings.Contains(line, "ownRuleset(") && file != "testsuite.go" {
				t.Errorf("%s uses ownRuleset, which only the test suite may do", file)
			}

			if strings.Contains(line, "assembleRules(") && file != "store.go" && file != "testsuite.go" {
				t.Errorf("%s uses assembleRules, which only the store and the test suite may do", file)
			}

			if !strings.Contains(line, "buildRuleset(") || strings.HasPrefix(line, "func buildRuleset(") {
				continue
			}

			allowed := false

			for _, call := range lenientCalls {
				if call.File == file && strings.Contains(line, call.Call) {
					allowed, seen[call.Call] = true, true
				}
			}

			if !allowed {
				t.Errorf("%s calls buildRuleset in a way no entry of lenientCalls allows: %s", file, line)
			}
		}
	}

	for _, call := range lenientCalls {
		if !seen[call.Call] {
			t.Errorf("lenientCalls names %s in %s, which no file calls any more", call.Call, call.File)
		}
	}
}
