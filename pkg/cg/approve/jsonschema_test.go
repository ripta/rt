package approve

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"gopkg.in/yaml.v3"
)

// jsonValue converts a YAML node to the value an editor would hand a JSON Schema validator. A plain
// decode does not serve: it turns a date into a time, allows keys that are not strings, and refuses
// the duplicate keys the loader accepts inside tests.
func jsonValue(t *testing.T, n *yaml.Node) any {
	t.Helper()

	switch n.Kind {
	case yaml.DocumentNode:
		return jsonValue(t, n.Content[0])
	case yaml.AliasNode:
		return jsonValue(t, n.Alias)
	case yaml.MappingNode:
		object := map[string]any{}

		for i := 0; i+1 < len(n.Content); i += 2 {
			key := resolveAlias(n.Content[i]).Value
			if _, ok := object[key]; !ok {
				object[key] = jsonValue(t, n.Content[i+1])
			}
		}

		return object
	case yaml.SequenceNode:
		array := []any{}
		for _, item := range n.Content {
			array = append(array, jsonValue(t, item))
		}

		return array
	}

	switch n.ShortTag() {
	case "!!null":
		return nil
	case "!!bool", "!!int", "!!float":
		var v any
		if err := n.Decode(&v); err != nil {
			t.Fatalf("decoding %q: %v", n.Value, err)
		}

		// JSON has no infinity or NaN, and the validator reads an infinite float as zero.
		if f, ok := v.(float64); ok {
			switch {
			case math.IsNaN(f):
				return n.Value
			case math.IsInf(f, 0):
				return math.Copysign(math.MaxFloat64, f)
			}
		}

		return v
	}

	return n.Value
}

// jsonDocuments converts every document of a YAML stream. An empty stream is one null document.
func jsonDocuments(t *testing.T, raw []byte) []any {
	t.Helper()

	var docs []any

	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var node yaml.Node

		err := decoder.Decode(&node)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("reading YAML: %v", err)
		}

		docs = append(docs, jsonValue(t, &node))
	}

	if len(docs) == 0 {
		return []any{nil}
	}

	return docs
}

func resolveSchema(t *testing.T, raw []byte) *jsonschema.Resolved {
	t.Helper()

	var schema jsonschema.Schema
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("decoding the schema: %v", err)
	}

	resolved, err := schema.Resolve(nil)
	if err != nil {
		t.Fatalf("resolving the schema: %v", err)
	}

	return resolved
}

// rulesValidator resolves the schema from its printed bytes, so the tests judge what a user gets.
func rulesValidator(t *testing.T) *jsonschema.Resolved {
	t.Helper()

	raw, err := RulesSchemaJSON()
	if err != nil {
		t.Fatalf("RulesSchemaJSON: %v", err)
	}

	return resolveSchema(t, raw)
}

// validateRules validates every document of a rules file, and returns the first failure.
func validateRules(t *testing.T, schema *jsonschema.Resolved, raw []byte) error {
	t.Helper()

	for _, doc := range jsonDocuments(t, raw) {
		if err := schema.Validate(doc); err != nil {
			return err
		}
	}

	return nil
}

func loadSchemaCase(t *testing.T, test schemaCase) error {
	t.Helper()

	switch test.Loader {
	case loadParse:
		_, _, err := ParseDocument([]byte(test.YAML))

		return err
	case loadGlobal:
		_, err := parseLayer("approve.yaml", []byte(test.YAML), newTildeEnv(nil, nil), layerGlobal)

		return err
	}

	f := newSandboxFixture(t)
	f.write("go.sb", sandboxProfileText)
	f.write("broken.sb", "(broken")
	f.write("big.sb", strings.Repeat(";", sandboxArgMax))
	f.Compile = func(profile string) bool { return profile == "(broken" }

	_, err := f.load("", test.YAML)

	return err
}

// Catches a difference between the schema, the loader, and the tests parser that the verdict of the
// case does not declare. It cannot show how an editor reads a file.
func TestRulesSchemaAgainstLoader(t *testing.T) {
	t.Parallel()

	schema := rulesValidator(t)

	for _, test := range schemaCases() {
		t.Run(test.Name, func(t *testing.T) {
			t.Parallel()

			if declared := test.Verdict == lintOnly || test.Verdict == stricter; declared != (test.Rule != "") {
				t.Errorf("Rule = %q, and only a lint-only or stricter case names one", test.Rule)
			}

			loadErr := loadSchemaCase(t, test)
			_, testErrs := ParseTests([]byte(test.YAML))
			schemaErr := validateRules(t, schema, []byte(test.YAML))

			if test.Err != nil && !errors.Is(loadErr, test.Err) {
				t.Errorf("load error = %v, want %v", loadErr, test.Err)
			}

			switch test.Verdict {
			case passes, stricter:
				if loadErr != nil || len(testErrs) > 0 {
					t.Errorf("load error = %v, tests errors = %v, want neither", loadErr, testErrs)
				}
			case rejected:
				if loadErr == nil {
					t.Error("load error = nil, want one")
				}
			case rejectedTest:
				if loadErr != nil || len(testErrs) == 0 {
					t.Errorf("load error = %v, tests errors = %v, want only a tests error", loadErr, testErrs)
				}
			case lintOnly:
				if loadErr == nil && len(testErrs) == 0 {
					t.Error("load and tests errors are both empty, so the case is not lint-only")
				}
			}

			wantSchemaErr := test.Verdict == rejected || test.Verdict == rejectedTest || test.Verdict == stricter
			if (schemaErr != nil) != wantSchemaErr {
				t.Errorf("schema error = %v, want an error: %v", schemaErr, wantSchemaErr)
			}
		})
	}
}

// Catches a version bound in the schema that differs from the loader's.
func TestRulesSchemaVersions(t *testing.T) {
	t.Parallel()

	schema := rulesValidator(t)

	versions := []string{"-1", "0.5", "0.999", "1.5", `"1"`, "~", ".inf", ".nan"}
	for n := 0; n <= latestVersion+2; n++ {
		versions = append(versions, fmt.Sprint(n), fmt.Sprintf("%d.0", n), fmt.Sprintf("%d.99", n))
	}

	for _, version := range versions {
		raw := []byte("version: " + version + "\n")

		_, _, loadErr := ParseDocument(raw)
		schemaErr := validateRules(t, schema, raw)

		if (loadErr == nil) != (schemaErr == nil) {
			t.Errorf("version %s: load error = %v, schema error = %v", version, loadErr, schemaErr)
		}
	}
}

// errorsNoFileCauses lists the exported errors that loading a rules file never returns.
var errorsNoFileCauses = map[string]string{
	"ErrBuiltinRule":     "cg rule returns it for an edit to a compiled-in rule",
	"ErrRuleNotFound":    "cg rule returns it when it removes a rule that is absent",
	"ErrRuleConflict":    "cg rule returns it when it adds a rule that differs from one present",
	"ErrCredentialToken": "only remembering a rule returns it",
	"ErrLockTimeout":     "only writing a rules file returns it",
	"ErrInvalidRule":     "only adding a rule returns it",
	"ErrOutsideGitRepo":  "only locating a worktree returns it",
	"ErrProjectChanged":  "only writing a rules file returns it",
	"ErrEmptyToken":      "only adding a rule returns it, and the loader takes an empty token",
}

// exportedErrors lists the names of the package's exported error variables.
func exportedErrors(t *testing.T) []string {
	t.Helper()

	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	var names []string

	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}

		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatalf("parsing %s: %v", file, err)
		}

		for _, decl := range parsed.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}

			for _, spec := range gen.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}

				for _, name := range value.Names {
					if name.IsExported() && strings.HasPrefix(name.Name, "Err") {
						names = append(names, name.Name)
					}
				}
			}
		}
	}

	return names
}

// loaderErrors names each exported error the cases expect, by the variable that holds it.
var loaderErrors = map[string]error{
	"ErrUnknownVersion":     ErrUnknownVersion,
	"ErrUnknownMode":        ErrUnknownMode,
	"ErrNoRuleKind":         ErrNoRuleKind,
	"ErrMultipleRuleKinds":  ErrMultipleRuleKinds,
	"ErrMessageOnAllow":     ErrMessageOnAllow,
	"ErrPermitNotOnAllow":   ErrPermitNotOnAllow,
	"ErrAsBasenameOnTokens": ErrAsBasenameOnTokens,
	"ErrWrapperNotOnAllow":  ErrWrapperNotOnAllow,
	"ErrDashFirstToken":     ErrDashFirstToken,
	"ErrBinaryTag":          ErrBinaryTag,
	"ErrSandboxNeedsV2":     ErrSandboxNeedsV2,
	"ErrSandboxNotOnPlain":  ErrSandboxNotOnPlain,
	"ErrSandboxEmptyName":   ErrSandboxEmptyName,
	"ErrSandboxWithDYLD":    ErrSandboxWithDYLD,
	"ErrWrapperRejected":    ErrWrapperRejected,
	"ErrWrapperNeedsV3":     ErrWrapperNeedsV3,
}

// Catches a new loader error that no case puts in front of the schema.
func TestRulesSchemaCasesCoverLoaderErrors(t *testing.T) {
	t.Parallel()

	cases := schemaCases()

	for _, name := range exportedErrors(t) {
		if _, ok := errorsNoFileCauses[name]; ok {
			continue
		}

		sentinel, ok := loaderErrors[name]
		if !ok || !slices.ContainsFunc(cases, func(c schemaCase) bool { return c.Err == sentinel }) {
			t.Errorf("%s has no case, and no note of why no file causes it", name)
		}
	}
}

// schemaAt follows object keys through the decoded schema.
func schemaAt(t *testing.T, node any, path ...string) map[string]any {
	t.Helper()

	for _, step := range path {
		object, ok := node.(map[string]any)
		if !ok {
			t.Fatalf("no object above %q in %v", step, path)
		}
		node = object[step]
	}

	object, ok := node.(map[string]any)
	if !ok {
		t.Fatalf("no object at %v", path)
	}

	return object
}

func refuseRefs(t *testing.T, node any) {
	t.Helper()

	switch v := node.(type) {
	case map[string]any:
		for key, child := range v {
			if key == "$ref" {
				t.Errorf("the schema holds a $ref to %v, which hides any description beside it", child)
			}
			refuseRefs(t, child)
		}
	case []any:
		for _, child := range v {
			refuseRefs(t, child)
		}
	}
}

// keyPaths lists where the properties of a key's place sit in the schema.
func keyPaths(key formatKey) [][]string {
	switch key.place {
	case placeRoot:
		return [][]string{{"properties"}}
	case placeRule:
		var paths [][]string
		for _, section := range ruleSectionNames {
			if slices.Contains(key.sections, section.section) {
				paths = append(paths, []string{"properties", section.key, "items", "properties"})
			}
		}

		return paths
	case placeSandbox:
		return [][]string{{"properties", "sandboxes", "additionalProperties", "properties"}}
	case placeSeatbelt:
		return [][]string{{"properties", "sandboxes", "additionalProperties", "properties", "seatbelt", "properties"}}
	}

	return [][]string{{"properties", "tests", "items", "properties"}}
}

// Catches a description that an editor would not show for its key.
func TestRulesSchemaDescriptions(t *testing.T) {
	t.Parallel()

	raw, err := RulesSchemaJSON()
	if err != nil {
		t.Fatalf("RulesSchemaJSON: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decoding the schema: %v", err)
	}

	refuseRefs(t, decoded)

	for _, key := range formatKeys {
		for _, path := range keyPaths(key) {
			property := schemaAt(t, decoded, append(slices.Clone(path), key.name)...)
			if property["description"] != key.desc {
				t.Errorf("%v.%s description = %v, want %q", path, key.name, property["description"], key.desc)
			}
		}
	}
}

// Catches a schema that is not valid draft-07, which the validator does not check on its own.
//
// testdata/draft-07.schema.json is the meta-schema published at
// http://json-schema.org/draft-07/schema, copied from jsonschema/meta-schemas/draft7/schema.json in
// the github.com/google/jsonschema-go module.
func TestRulesSchemaIsValidDraft07(t *testing.T) {
	t.Parallel()

	metaRaw, err := os.ReadFile(filepath.Join("testdata", "draft-07.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	meta := resolveSchema(t, metaRaw)

	raw, err := RulesSchemaJSON()
	if err != nil {
		t.Fatalf("RulesSchemaJSON: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decoding the schema: %v", err)
	}

	if decoded["$schema"] != draft07 {
		t.Errorf("$schema = %v, want %q", decoded["$schema"], draft07)
	}
	if err := meta.Validate(decoded); err != nil {
		t.Errorf("the schema is not valid draft-07: %v", err)
	}

	// The control shows that the meta-schema can fail, deep in a schema too.
	control := map[string]any{"properties": map[string]any{"a": map[string]any{"type": "strin"}}}
	if err := meta.Validate(control); err == nil {
		t.Error("the meta-schema accepts an unknown type")
	}
}

// Catches output that follows map order, which would change the committed copy from run to run.
func TestRulesSchemaJSONIsStable(t *testing.T) {
	t.Parallel()

	first, err := RulesSchemaJSON()
	if err != nil {
		t.Fatalf("RulesSchemaJSON: %v", err)
	}

	for range 20 {
		again, err := RulesSchemaJSON()
		if err != nil {
			t.Fatalf("RulesSchemaJSON: %v", err)
		}
		if !bytes.Equal(first, again) {
			t.Fatal("two builds of the schema differ")
		}
	}

	if !bytes.HasSuffix(first, []byte("}\n")) {
		t.Error("the schema does not end with a newline")
	}
}
