package approvecmd

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ripta/rt"
	"github.com/ripta/rt/pkg/cg/approve"
)

var updateGolden = flag.Bool("update", false, "rewrite the committed schema file")

// committedSchemaPath is where the repository keeps a copy of the schema, relative to its root.
// Users' rules files point at it by URL, so a move has to leave a copy at the old path.
const committedSchemaPath = "schemas/cg-rules.schema.json"

// printedSchema runs `cg schema` and returns both of its streams.
func printedSchema(t *testing.T) (stdout, stderr bytes.Buffer) {
	t.Helper()

	c := NewSchemaCommand()
	c.SetArgs([]string{})
	c.SetOut(&stdout)
	c.SetErr(&stderr)

	if err := c.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	return stdout, stderr
}

// Catches output other than the schema itself reaching stdout, which an editor would fail to parse.
func TestSchemaCommandPrintsSchema(t *testing.T) {
	t.Parallel()

	want, err := approve.RulesSchemaJSON()
	if err != nil {
		t.Fatalf("RulesSchemaJSON: %v", err)
	}

	stdout, stderr := printedSchema(t)

	if !bytes.Equal(stdout.Bytes(), want) {
		t.Errorf("stdout = %q, want the schema", stdout.String())
	}
	if stderr.Len() > 0 {
		t.Errorf("stderr = %q, want nothing", stderr.String())
	}
}

// Catches a change to the schema that leaves the committed copy behind, and a move of that copy.
func TestCommittedSchema(t *testing.T) {
	t.Parallel()

	stdout, _ := printedSchema(t)
	path := filepath.Join("..", "..", "..", filepath.FromSlash(committedSchemaPath))

	if *updateGolden {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, stdout.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}

		return
	}

	const update = "make update-schema"

	committed, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v\nwrite it with: %s", err, update)
	}
	if !bytes.Equal(committed, stdout.Bytes()) {
		t.Errorf("%s differs from the output of cg schema\nrewrite it with: %s", committedSchemaPath, update)
	}
}

// Catches documentation that sends editors to another path than the committed one.
func TestReadmeNamesCommittedSchema(t *testing.T) {
	t.Parallel()

	url := "https://raw.githubusercontent.com/ripta/rt/main/" + committedSchemaPath
	if !strings.Contains(rt.README, url) {
		t.Errorf("the README lacks %s", url)
	}
}
