package approve

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
)

// draft07 is matched exactly by validators, and any other spelling selects a later draft.
const draft07 = "http://json-schema.org/draft-07/schema#"

// mergeKeyPattern matches the merge key where the loader takes one. It is a pattern rather than a
// property so that an editor does not offer it as a completion.
const mergeKeyPattern = "^<<$"

var ruleSectionKeys = map[string]ruleSection{
	"deny":     sectionDeny,
	"allow":    sectionAllow,
	"restrict": sectionRestrict,
}

// RulesSchemaJSON returns a draft-07 JSON Schema of the rules file format, as indented JSON.
//
// The schema follows the loader, so that a file that loads passes it. It is stricter on unknown keys
// in a version 1 file and on malformed tests, neither of which stops a load.
func RulesSchemaJSON() ([]byte, error) {
	schema, err := rulesSchema()
	if err != nil {
		return nil, fmt.Errorf("building the rules schema: %w", err)
	}

	raw, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding the rules schema: %w", err)
	}

	return append(raw, '\n'), nil
}

// rulesSchema builds the schema from the key table. Every subschema is a fresh value and none is a
// $ref, since draft-07 ignores a description that sits beside one.
func rulesSchema() (*jsonschema.Schema, error) {
	root, err := objectSchema(placeRoot, sectionAllow)
	if err != nil {
		return nil, err
	}

	root.Schema = draft07
	root.Title = "cg approval rules"
	root.Type = "object"
	root.Required = []string{"version"}

	gates, err := versionGates()
	if err != nil {
		return nil, err
	}
	root.AllOf = gates

	return root, nil
}

// objectSchema is the closed object holding the table's keys at place, in table order. section
// matters only for a rule, which takes the keys of its sequence.
func objectSchema(place keyPlace, section ruleSection) (*jsonschema.Schema, error) {
	object := &jsonschema.Schema{
		Properties:           map[string]*jsonschema.Schema{},
		AdditionalProperties: refuseAll(),
	}

	for _, key := range formatKeys {
		if key.place != place || (place == placeRule && !slices.Contains(key.sections, section)) {
			continue
		}

		value, err := valueSchema(key, section)
		if err != nil {
			return nil, err
		}
		value.Description = key.desc

		object.Properties[key.name] = value
		object.PropertyOrder = append(object.PropertyOrder, key.name)
	}

	return object, nil
}

// valueSchema is what a key takes. A key the table lists and this does not handle is an error, so a
// new key cannot be left unchecked.
func valueSchema(key formatKey, section ruleSection) (*jsonschema.Schema, error) {
	switch key.place {
	case placeRoot:
		return rootValueSchema(key.name)
	case placeRule:
		return ruleValueSchema(key.name, section)
	case placeSandbox:
		if key.name == "seatbelt" {
			return seatbeltSchema()
		}
	case placeSeatbelt:
		return seatbeltValueSchema(key.name)
	case placeTest:
		return testValueSchema(key.name)
	}

	return nil, unhandledKey(key.name)
}

func unhandledKey(name string) error {
	return fmt.Errorf("key %q has no schema", name)
}

func rootValueSchema(name string) (*jsonschema.Schema, error) {
	if section, ok := ruleSectionKeys[name]; ok {
		return sectionSchema(section)
	}

	switch name {
	case "version":
		// The loader truncates a fraction, so 3.5 is version 3.
		return &jsonschema.Schema{
			Type:             "number",
			Minimum:          jsonschema.Ptr(1.0),
			ExclusiveMaximum: jsonschema.Ptr(float64(guardedVersion + 1)),
		}, nil
	case "mode":
		return &jsonschema.Schema{Enum: []any{string(ModeEnforce), string(ModeAllowAll), string(ModeDenyAll), "", nil}}, nil
	case "sandboxes":
		return sandboxesSchema()
	case "tests":
		entry, err := testEntrySchema()
		if err != nil {
			return nil, err
		}

		return &jsonschema.Schema{Type: "array", Items: entry}, nil
	}

	return nil, unhandledKey(name)
}

// sectionSchema is a deny, allow, or restrict sequence. A null section or entry is one the loader
// drops.
func sectionSchema(section ruleSection) (*jsonschema.Schema, error) {
	rule, err := objectSchema(placeRule, section)
	if err != nil {
		return nil, err
	}

	rule.Types = []string{"object", "null"}
	rule.OneOf = []*jsonschema.Schema{{Type: "null"}}

	// Each branch names its type because required ignores a null, which would then match them all.
	for _, key := range formatKeys {
		if key.isKind && slices.Contains(key.sections, section) {
			rule.OneOf = append(rule.OneOf, &jsonschema.Schema{Type: "object", Required: []string{key.name}})
		}
	}

	rule.DependencySchemas = map[string]*jsonschema.Schema{
		"as_basename": {AnyOf: []*jsonschema.Schema{{Required: []string{"glob"}}, {Required: []string{"regex"}}}},
	}

	if section == sectionAllow {
		dyld := &jsonschema.Schema{Type: "string", Pattern: "^DYLD_"}

		rule.DependencySchemas["sandbox"] = &jsonschema.Schema{
			Not:        &jsonschema.Schema{Required: []string{"wrapper"}},
			Properties: map[string]*jsonschema.Schema{"permit_unsafe_envs": {Items: &jsonschema.Schema{Not: dyld}}},
		}
	}

	return &jsonschema.Schema{Types: []string{"array", "null"}, Items: rule}, nil
}

func ruleValueSchema(name string, section ruleSection) (*jsonschema.Schema, error) {
	switch name {
	case "exact", "prefix", "wrapper":
		tokens := &jsonschema.Schema{Types: []string{"array", "null"}, Items: scalarOrNull()}

		// An allow rule's first token must not start with '-'. A negative number reads as such a
		// token too.
		if section == sectionAllow {
			first := scalarOrNull()
			first.Pattern = "^([^-]|$)"
			first.Minimum = jsonschema.Ptr(0.0)

			tokens.Items, tokens.ItemsArray, tokens.AdditionalItems = nil, []*jsonschema.Schema{first}, scalarOrNull()
		}

		return tokens, nil
	case "glob", "regex", "message":
		return scalarOrNull(), nil
	case "as_basename":
		// The loader also reads the YAML 1.1 words for a boolean, quoted or not.
		return &jsonschema.Schema{
			Types:   []string{"boolean", "string", "null"},
			Pattern: "^([yYnN]|yes|Yes|YES|on|On|ON|no|No|NO|off|Off|OFF)$",
		}, nil
	case "permit_unsafe_envs":
		return &jsonschema.Schema{Types: []string{"array", "null"}, Items: scalarOrNull()}, nil
	case "sandbox":
		return nonEmptyScalar(), nil
	}

	return nil, unhandledKey(name)
}

func sandboxDefinitionSchema() (*jsonschema.Schema, error) {
	definition, err := objectSchema(placeSandbox, sectionAllow)
	if err != nil {
		return nil, err
	}
	definition.Types = []string{"object", "null"}

	return definition, nil
}

// definitionMapSchema is a mapping of sandbox names to definitions. A merge key inside one is left
// open, since draft-07 cannot nest the shape without a $ref.
func definitionMapSchema() (*jsonschema.Schema, error) {
	definition, err := sandboxDefinitionSchema()
	if err != nil {
		return nil, err
	}

	return &jsonschema.Schema{
		Type:                 "object",
		PropertyNames:        &jsonschema.Schema{MinLength: jsonschema.Ptr(1)},
		PatternProperties:    map[string]*jsonschema.Schema{mergeKeyPattern: {}},
		AdditionalProperties: definition,
	}, nil
}

// mergeValueSchema is what the << key under sandboxes takes: a merged map of definitions, or a list
// of them. A quoted "<<" is an ordinary sandbox name, so one definition passes too.
func mergeValueSchema() (*jsonschema.Schema, error) {
	definition, err := sandboxDefinitionSchema()
	if err != nil {
		return nil, err
	}

	merged, err := definitionMapSchema()
	if err != nil {
		return nil, err
	}

	listed, err := definitionMapSchema()
	if err != nil {
		return nil, err
	}

	return &jsonschema.Schema{AnyOf: []*jsonschema.Schema{definition, merged, {Type: "array", Items: listed}}}, nil
}

func sandboxesSchema() (*jsonschema.Schema, error) {
	sandboxes, err := definitionMapSchema()
	if err != nil {
		return nil, err
	}

	merge, err := mergeValueSchema()
	if err != nil {
		return nil, err
	}

	sandboxes.Type, sandboxes.Types = "", []string{"object", "null"}
	sandboxes.PatternProperties = map[string]*jsonschema.Schema{mergeKeyPattern: merge}

	return sandboxes, nil
}

func seatbeltSchema() (*jsonschema.Schema, error) {
	block, err := objectSchema(placeSeatbelt, sectionAllow)
	if err != nil {
		return nil, err
	}

	block.Types = []string{"object", "null"}
	block.Required = []string{"profile", "already_sandboxed"}

	return block, nil
}

func seatbeltValueSchema(name string) (*jsonschema.Schema, error) {
	switch name {
	case "profile":
		// A null profile gets through the parser, and reads here the same as a blank one.
		profile := scalarOrNull()
		profile.MinLength = jsonschema.Ptr(1)

		return profile, nil
	case "already_sandboxed":
		return &jsonschema.Schema{Enum: []any{string(AlreadyRun), string(AlreadyRefuse), string(AlreadyAsk)}}, nil
	case "proxy":
		// The loader needs a host. An authority that ends in '@' is only a user, and has none.
		return &jsonschema.Schema{Type: "string", Pattern: "^[A-Za-z][A-Za-z0-9+.-]*://[^/?#]*[^/?#@]([/?#]|$)"}, nil
	case "params":
		var reserved []any
		for _, param := range slices.Sorted(maps.Keys(reservedParams)) {
			reserved = append(reserved, param)
		}

		return &jsonschema.Schema{
			Type:                 "object",
			PropertyNames:        &jsonschema.Schema{Pattern: "^[^=]+$", Not: &jsonschema.Schema{Enum: reserved}},
			AdditionalProperties: &jsonschema.Schema{Type: "string"},
		}, nil
	}

	return nil, unhandledKey(name)
}

func testEntrySchema() (*jsonschema.Schema, error) {
	entry, err := objectSchema(placeTest, sectionAllow)
	if err != nil {
		return nil, err
	}

	entry.Type = "object"
	entry.Required = []string{"expect"}
	entry.OneOf = []*jsonschema.Schema{{Required: []string{"command"}}, {Required: []string{"shell"}}}

	return entry, nil
}

func testValueSchema(name string) (*jsonschema.Schema, error) {
	switch name {
	case "command":
		// The parser drops a null argument, so a list needs one argument that is not null.
		argument := scalarOrNull()
		argument.MinLength = jsonschema.Ptr(1)

		return &jsonschema.Schema{Type: "array", Items: argument, Contains: &jsonschema.Schema{Types: scalarTypes()}}, nil
	case "shell":
		// The parser reads a '~' or 'null' here by its text. Both look like a blank value in JSON, so
		// null passes. The same holds for cwd and sandbox. The length limit is in bytes, and no
		// string has more characters than bytes.
		shell := scalarOrNull()
		shell.MinLength = jsonschema.Ptr(1)
		shell.MaxLength = jsonschema.Ptr(MaxShellTestBytes)

		return shell, nil
	case "cwd", "sandbox":
		value := scalarOrNull()
		value.MinLength = jsonschema.Ptr(1)

		return value, nil
	case "env":
		return &jsonschema.Schema{
			Type:                 "object",
			PatternProperties:    map[string]*jsonschema.Schema{mergeKeyPattern: {}},
			AdditionalProperties: scalarOrNull(),
		}, nil
	case "expect":
		return &jsonschema.Schema{Enum: []any{ExpectRun, ExpectRefuse, ExpectPrompt}}, nil
	}

	return nil, unhandledKey(name)
}

// versionGates forbids each key in a file that declares a version older than the key needs. Gating
// from the root keeps one copy of each rule schema and of its descriptions.
//
// A gate reaches the root and the rules. A key under sandboxes is covered by the gate on sandboxes,
// so one that needs a later version than that is an error here.
func versionGates() ([]*jsonschema.Schema, error) {
	sandboxesVersion := 0
	for _, key := range formatKeys {
		if key.place == placeRoot && key.name == "sandboxes" {
			sandboxesVersion = key.minVersion
		}
	}

	for _, key := range formatKeys {
		if (key.place == placeSandbox || key.place == placeSeatbelt) && key.minVersion > sandboxesVersion {
			return nil, fmt.Errorf("key %q needs version %d, which no gate covers", key.name, key.minVersion)
		}
	}

	var gates []*jsonschema.Schema

	for version := 2; version <= guardedVersion; version++ {
		gated := map[string]*jsonschema.Schema{}
		ruleKeys := map[string]map[string]*jsonschema.Schema{}

		for _, key := range formatKeys {
			if key.minVersion != version {
				continue
			}

			switch key.place {
			case placeRoot:
				gated[key.name] = refuseAll()
			case placeRule:
				for name, section := range ruleSectionKeys {
					if !slices.Contains(key.sections, section) {
						continue
					}
					if ruleKeys[name] == nil {
						ruleKeys[name] = map[string]*jsonschema.Schema{}
					}
					ruleKeys[name][key.name] = refuseAll()
				}
			}
		}

		for name, keys := range ruleKeys {
			gated[name] = &jsonschema.Schema{Items: &jsonschema.Schema{Properties: keys}}
		}

		if len(gated) == 0 {
			continue
		}

		older := &jsonschema.Schema{Type: "number", ExclusiveMaximum: jsonschema.Ptr(float64(version))}

		gates = append(gates, &jsonschema.Schema{
			If:   &jsonschema.Schema{Required: []string{"version"}, Properties: map[string]*jsonschema.Schema{"version": older}},
			Then: &jsonschema.Schema{Properties: gated},
		})
	}

	return gates, nil
}

// refuseAll is the schema nothing passes, which encodes as false.
func refuseAll() *jsonschema.Schema {
	return &jsonschema.Schema{Not: &jsonschema.Schema{}}
}

// scalarTypes lists the types of a scalar the loader reads as its text. A YAML number or boolean is
// as good as a string there.
func scalarTypes() []string {
	return []string{"string", "number", "boolean"}
}

func scalarOrNull() *jsonschema.Schema {
	return &jsonschema.Schema{Types: append(scalarTypes(), "null")}
}

func nonEmptyScalar() *jsonschema.Schema {
	return &jsonschema.Schema{Types: scalarTypes(), MinLength: jsonschema.Ptr(1)}
}
