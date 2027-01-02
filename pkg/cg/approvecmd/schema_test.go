package approvecmd

import (
	"bytes"
	"testing"

	"github.com/ripta/rt/pkg/cg/approve"
)

// Catches output other than the schema itself reaching stdout, which an editor would fail to parse.
func TestSchemaCommandPrintsSchema(t *testing.T) {
	t.Parallel()

	want, err := approve.RulesSchemaJSON()
	if err != nil {
		t.Fatalf("RulesSchemaJSON: %v", err)
	}

	var stdout, stderr bytes.Buffer

	c := NewSchemaCommand()
	c.SetArgs([]string{})
	c.SetOut(&stdout)
	c.SetErr(&stderr)

	if err := c.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}

	if !bytes.Equal(stdout.Bytes(), want) {
		t.Errorf("stdout = %q, want the schema", stdout.String())
	}
	if stderr.Len() > 0 {
		t.Errorf("stderr = %q, want nothing", stderr.String())
	}
}
