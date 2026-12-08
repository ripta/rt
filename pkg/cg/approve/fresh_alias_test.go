package approve

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// aliasBomb is a project file whose aliases add about 5 MB of text and whose own size is about 66 KB.
func aliasBomb() string {
	var b strings.Builder
	b.WriteString("version: 1\nallow:\n  - prefix: [echo]\nname: &n \"" + strings.Repeat("s", 64<<10) + "\"\ntests: [")

	for i := 0; i < 80; i++ {
		b.WriteString("*n, ")
	}

	b.WriteString("*n]\n")

	return b.String()
}

func freshOpts(t *testing.T, root string) LoadOptions {
	t.Helper()

	return LoadOptions{GlobalPath: filepath.Join(t.TempDir(), "no-global.yaml"), ProjectRoot: root}
}

// An alias repeats its target wherever it appears. The fresh load, which a tool of the gated agent
// reaches, will not expand a file whose aliases add more than the limit. A server loads that file, so
// the load says it did not evaluate and never that a restart would fail.
func TestLoadFreshDoesNotEvaluateAliasesPastTheLimit(t *testing.T) {
	root := writeProject(t, aliasBomb())

	fromDisk := LoadFresh(context.Background(), freshOpts(t, root), nil, false)
	fromText := LoadFresh(context.Background(), freshOpts(t, root), []byte(aliasBomb()), true)

	for name, fresh := range map[string]FreshLoad{"file": fromDisk, "candidate": fromText} {
		if fresh.Rules != nil || len(fresh.Issues) != 0 || fresh.NotEvaluated == nil {
			t.Errorf("%s: rules = %v, issues = %+v, not evaluated = %v, want a guard and no issue", name, fresh.Rules != nil, fresh.Issues, fresh.NotEvaluated)

			continue
		}

		if !strings.Contains(fresh.NotEvaluated.Reason, "aliases that add more than") || len(fresh.NotEvaluated.Error()) > 1024 {
			t.Errorf("%s: reason = %q, want a short reason about the aliases", name, fresh.NotEvaluated.Reason)
		}
	}
}

// Anchors that share a rule base are ordinary. The file loads and its rules decide as written.
func TestLoadFreshKeepsOrdinaryAliases(t *testing.T) {
	doc := "version: 1\nallow:\n  - prefix: &p [go, test]\n  - exact: *p\n"

	fresh := LoadFresh(context.Background(), freshOpts(t, writeProject(t, doc)), nil, false)
	if fresh.Rules == nil || len(fresh.Issues) != 0 {
		t.Fatalf("LoadFresh issues = %+v, want a ruleset", fresh.Issues)
	}

	if got := decisionFor(fresh.Rules, "go", "test"); got != DecisionRun {
		t.Errorf("go test = %v, want run", got)
	}

	if got := decisionFor(fresh.Rules, "ls"); got != DecisionPrompt {
		t.Errorf("ls = %v, want prompt", got)
	}
}

// The limit counts what aliases add, so a file just under the read limit that is all small nodes and
// no alias adds nothing and evaluates. A count of every node would refuse it.
func TestLoadFreshAcceptsALargeFileWithNoAlias(t *testing.T) {
	head := "version: 1\nallow:\n  - prefix: [echo]\ntests: ["
	body := strings.Repeat("1,", (FreshFileLimit-len(head)-2)/2)
	doc := head + body + "1]\n"

	if len(doc) > FreshFileLimit || len(doc) < FreshFileLimit-8 {
		t.Fatalf("fixture is %d bytes, want just under %d", len(doc), FreshFileLimit)
	}

	fresh := LoadFresh(context.Background(), freshOpts(t, writeProject(t, doc)), nil, false)
	if fresh.Rules == nil || len(fresh.Issues) != 0 || fresh.NotEvaluated != nil {
		t.Fatalf("LoadFresh issues = %+v, not evaluated = %v, want a ruleset", fresh.Issues, fresh.NotEvaluated)
	}

	if got := decisionFor(fresh.Rules, "echo"); got != DecisionRun {
		t.Errorf("echo = %v, want run", got)
	}
}

// The limit belongs to the fresh load alone. A server's own load and remember read a file a person
// wrote, so a file the fresh load refuses still loads and still takes a remembered rule.
func TestLoadAndRememberKeepAliasesTheFreshLoadRefuses(t *testing.T) {
	for _, strategy := range []WriteStrategy{WriteDirect, WriteOverwrite, WriteReloadMerge} {
		t.Run(fmt.Sprintf("strategy %d", strategy), func(t *testing.T) {
			root := writeProject(t, aliasBomb())

			s, err := Load(freshOpts(t, root))
			if err != nil {
				t.Fatalf("Load: %v", err)
			}

			if got := decisionFor(s.Ruleset(), "echo"); got != DecisionRun {
				t.Errorf("echo = %v, want run", got)
			}

			if err := s.AppendProjectAllowPrefix([]string{"go", "test"}, strategy); err != nil {
				t.Fatalf("remember: %v", err)
			}

			raw, err := os.ReadFile(ProjectPath(root, ""))
			if err != nil {
				t.Fatal(err)
			}

			if !strings.Contains(string(raw), "go") || !strings.Contains(string(raw), "*n") {
				t.Errorf("remembered file lost its rule or its alias")
			}
		})
	}
}
