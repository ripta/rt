package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestGateNeverExplains guards ADR-06 structurally. The explain call lists the rules the ranking put
// below the deciding set. If any non-test file of this package called it, an outranked rule would be
// one field access from the gate.
//
// The guard cannot see a call made from another package. The report builder in package approve calls
// the explain path on behalf of cg_check, which is such a call, so the guard confines who may call that
// builder to check.go and keeps its output types out of the gate's own files.
func TestGateNeverExplains(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}

	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}

		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("reading %s: %v", file, err)
		}

		if strings.Contains(string(src), ".Explain(") {
			t.Errorf("%s calls Explain, which the gate must never do", file)
		}

		if file == "check.go" {
			continue
		}

		for _, banned := range []string{".Report(", "VerdictInfo", "LayerMatches"} {
			if strings.Contains(string(src), banned) {
				t.Errorf("%s uses %s, which only cg_check's file may do", file, banned)
			}
		}
	}
}
