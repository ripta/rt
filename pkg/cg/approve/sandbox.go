package approve

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/ripta/rt/pkg/cg/model"
)

// AlreadySandboxed says what a sandboxed run does when cg itself runs inside a sandbox, which
// Seatbelt cannot nest.
type AlreadySandboxed string

const (
	// AlreadyRun runs the command under the outer sandbox only, without the profile.
	AlreadyRun AlreadySandboxed = "run"

	// AlreadyRefuse refuses the run.
	AlreadyRefuse AlreadySandboxed = "refuse"

	// AlreadyAsk prompts whether to run without the profile.
	AlreadyAsk AlreadySandboxed = "ask"
)

// SandboxDef is one named sandbox as a rules file writes it: one block per backend.
type SandboxDef struct {
	Seatbelt *SeatbeltDef `yaml:"seatbelt,omitempty"`
}

// SeatbeltDef is the Seatbelt block. Profile and AlreadySandboxed are required. Proxy is the URL a
// profile that allows only loopback traffic needs its commands to use. Params are extra string
// parameters passed to the profile with -D.
type SeatbeltDef struct {
	Profile          string            `yaml:"profile"`
	AlreadySandboxed AlreadySandboxed  `yaml:"already_sandboxed"`
	Proxy            string            `yaml:"proxy,omitempty"`
	Params           map[string]string `yaml:"params,omitempty"`
}

// Sandbox is a merged sandbox definition, frozen at load.
//
// File is the rules file whose definition won the merge. Declared lists the backends the definition
// has a block for. Seatbelt is set only when this platform has the backend and the definition has a
// block for it. It is nil otherwise, and a run under such a sandbox is refused.
type Sandbox struct {
	Name     string
	File     string
	Declared []string
	Seatbelt *Seatbelt
}

// Seatbelt is a Seatbelt block with everything a run needs resolved at load.
//
// Profile is the expanded path. Text is the file's bytes at load, which every run applies instead of
// the file on disk. Defines holds the -D parameters, each KEY=VALUE, with HOME and PROJECT_PATH first
// and symlinks resolved. Class and ProbeStderr are the load probe's classification.
type Seatbelt struct {
	Profile          string
	Text             string
	Defines          []string
	AlreadySandboxed AlreadySandboxed
	Proxy            string
	Class            model.SandboxClass
	ProbeStderr      string
}

// Spec builds the supervisor-side description of running command under the sandbox. resolved is the
// command's own resolution. It returns false when this platform cannot apply the sandbox.
func (sb *Sandbox) Spec(command []string, resolved *model.Resolution) (*model.SandboxSpec, bool) {
	if sb == nil || sb.Seatbelt == nil || resolved == nil {
		return nil, false
	}

	return &model.SandboxSpec{
		Name:      sb.Name,
		Command:   command,
		Resolved:  resolved.Resolved,
		Canonical: resolved.Canonical,
		Profile:   sb.Seatbelt.Text,
		Defines:   slices.Clone(sb.Seatbelt.Defines),
		Class:     sb.Seatbelt.Class,
	}, true
}

// Sandbox returns the frozen definition of a sandbox by name.
func (rs *Ruleset) Sandbox(name string) (*Sandbox, bool) {
	sb, ok := rs.Sandboxes[name]

	return sb, ok
}

// SandboxNames lists the defined sandbox names in order.
func (rs *Ruleset) SandboxNames() []string {
	names := make([]string, 0, len(rs.Sandboxes))
	for name := range rs.Sandboxes {
		names = append(names, name)
	}
	sort.Strings(names)

	return names
}

// reservedParams are the parameters cg sets itself.
var reservedParams = map[string]bool{"HOME": true, "PROJECT_PATH": true}

const (
	// sandboxArgMax is the macOS limit on the bytes of arguments and environment together. The frozen
	// profile text travels in argv, so it counts against it.
	sandboxArgMax = 1 << 20

	// sandboxArgMargin is what cg leaves for the environment and the command's own arguments. It is a
	// fixed reserve, since neither is known at load.
	sandboxArgMargin = 256 << 10
)

// sandboxBackend is the Seatbelt backend selection and its probe, injected so a test can run on any
// platform and outside a sandbox. A zero backend resolves to the running OS and the real probe.
//
// A fresh load sets the rest. read replaces the profile reader, ctx stops the load when a call ends,
// and maxDefs caps the definitions it compiles. A zero value means no guard.
type sandboxBackend struct {
	platform string
	probe    func(profile string, defines []string) model.SandboxProbe

	read    func(path string) ([]byte, error)
	ctx     context.Context
	maxDefs int
}

func (b sandboxBackend) readProfile(path string) ([]byte, error) {
	if b.read != nil {
		return b.read(path)
	}

	return os.ReadFile(path)
}

// memoizeProbe wraps a probe so one profile text with one set of defines is probed once. A lint run
// builds each layer's sandboxes twice, once for the merged pass and once for the layer's own tests,
// and a probe costs a sandbox-exec.
func memoizeProbe(probe func(profile string, defines []string) model.SandboxProbe) func(profile string, defines []string) model.SandboxProbe {
	var mu sync.Mutex

	seen := map[string]model.SandboxProbe{}

	return func(profile string, defines []string) model.SandboxProbe {
		key := strings.Join(append([]string{profile}, defines...), "\x00")

		mu.Lock()
		defer mu.Unlock()

		if got, ok := seen[key]; ok {
			return got
		}

		got := probe(profile, defines)
		seen[key] = got

		return got
	}
}

func newSandboxBackend(opts LoadOptions) sandboxBackend {
	b := sandboxBackend{platform: opts.Platform, probe: opts.Probe}
	if b.platform == "" {
		b.platform = runtime.GOOS
	}
	if b.probe == nil {
		b.probe = model.ProbeSeatbelt
	}

	return b
}

// hasSeatbelt reports whether this platform has the Seatbelt backend.
func (b sandboxBackend) hasSeatbelt() bool { return b.platform == "darwin" }

// resolveAlias returns the node an alias stands for, and any other node as it is. An anchor cannot
// name another alias, so one step is enough.
func resolveAlias(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.AliasNode {
		return n.Alias
	}

	return n
}

// isMergeKey reports whether the decoder reads a mapping key as a merge.
func isMergeKey(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Value == "<<" && (n.Tag == "" || n.Tag == "!" || n.ShortTag() == "!!merge")
}

// sandboxEntry is one definition under the sandboxes section. key is the node that names it, and
// name is what that node stands for. def and block are the definition and its seatbelt block, either
// of which may be nil or something other than a mapping.
type sandboxEntry struct {
	key        *yaml.Node
	name       string
	def, block *yaml.Node
}

// walkMapping calls visit with each key and value of a mapping, and of every mapping that it merges
// in. A merge key itself is not visited. A mapping already in seen is skipped, which ends a cycle.
func walkMapping(m *yaml.Node, seen map[*yaml.Node]bool, visit func(key, value *yaml.Node)) {
	m = resolveAlias(m)
	if m == nil || m.Kind != yaml.MappingNode || seen[m] {
		return
	}
	seen[m] = true

	for i := 0; i+1 < len(m.Content); i += 2 {
		key, value := m.Content[i], m.Content[i+1]

		switch {
		case !isMergeKey(key):
			visit(key, value)
		case value.Kind == yaml.SequenceNode:
			for _, source := range value.Content {
				walkMapping(source, seen, visit)
			}
		default:
			walkMapping(value, seen, visit)
		}
	}
}

// sandboxEntries lists every definition the sandboxes section reaches, following aliases and merges.
//
// That includes a definition another one overrides. The decoder's precedence between a name written
// out and a merged one depends on the type each name resolves to, so no definition is left out on the
// strength of its name.
//
// Each mapping is expanded once, so a file that repeats a reference costs no extra work.
func sandboxEntries(section *yaml.Node) []sandboxEntry {
	section = resolveAlias(section)
	if section == nil || section.Kind != yaml.MappingNode {
		return nil
	}

	var entries []sandboxEntry

	walkMapping(section, map[*yaml.Node]bool{}, func(key, value *yaml.Node) {
		def := resolveAlias(value)
		entries = append(entries, sandboxEntry{key: key, name: resolveAlias(key).Value, def: def, block: resolveAlias(findMapValue(def, "seatbelt"))})
	})

	// A merge key is also checked as if it named a sandbox, which refuses a merge of an inline
	// mapping that holds anything but a definition's own keys.
	for i := 0; i+1 < len(section.Content); i += 2 {
		if key, value := section.Content[i], section.Content[i+1]; isMergeKey(key) {
			entries = append(entries, sandboxEntry{key: key, name: key.Value, def: value, block: findMapValue(value, "seatbelt")})
		}
	}

	return entries
}

// validateSandboxes validates the sandboxes map of a version 2 document, collecting every problem.
// Names and params keys are data. Nothing here reads a profile.
//
// Every check reads the node. The typed document holds one definition per name, which need not be the
// one a node belongs to.
func validateSandboxes(root *yaml.Node) []error {
	var errs []error

	checked := map[*yaml.Node]bool{}

	for _, entry := range sandboxEntries(findMapValue(root, "sandboxes")) {
		if entry.name == "" {
			errs = append(errs, fmt.Errorf("line %d: a sandbox name must not be empty", entry.key.Line))
		}

		name := quoteName(entry.name)

		// A definition another one overrides is never typed, so its shape is checked here. The merge
		// key's own entry holds the raw merge value, which the decoder has already judged.
		if !isMergeKey(entry.key) {
			switch {
			case !isMappingOrNull(entry.def):
				errs = append(errs, fmt.Errorf("line %d: sandbox %s must be a mapping", entry.key.Line, name))
			case !isMappingOrNull(entry.block):
				errs = append(errs, fmt.Errorf("line %d: sandbox %s: seatbelt must be a mapping", entry.key.Line, name))
			}
		}

		if entry.block == nil || entry.block.Kind != yaml.MappingNode {
			continue
		}

		// The decoder drops an entry with a null name, so its block would be ignored in silence.
		if resolveAlias(entry.key).ShortTag() == "!!null" {
			errs = append(errs, fmt.Errorf("line %d: a sandbox name must not be null", entry.key.Line))
		}

		if checked[entry.block] {
			continue
		}
		checked[entry.block] = true

		errs = append(errs, validateSeatbelt(name, entry.block)...)
	}

	return errs
}

// isMappingOrNull reports whether a node is absent, null, or a mapping.
func isMappingOrNull(n *yaml.Node) bool {
	return n == nil || n.Kind == yaml.MappingNode || n.ShortTag() == "!!null"
}

// validateSeatbelt checks one seatbelt block against its node, so an absent key can be told from an
// empty one and a params value from its YAML type. name is the sandbox's name as quoteName gives it.
func validateSeatbelt(name string, block *yaml.Node) []error {
	var errs []error

	if v := findMapValue(block, "profile"); v == nil || v.Kind != yaml.ScalarNode || v.Value == "" {
		errs = append(errs, fmt.Errorf("line %d: sandbox %s: seatbelt needs a profile path", block.Line, name))
	}

	if v := findMapValue(block, "already_sandboxed"); v == nil {
		errs = append(errs, fmt.Errorf("line %d: sandbox %s: seatbelt needs already_sandboxed, one of run, refuse, or ask", block.Line, name))
	} else {
		var mode AlreadySandboxed
		if err := v.Decode(&mode); err != nil || !validAlreadySandboxed(mode) {
			errs = append(errs, fmt.Errorf("line %d: sandbox %s: already_sandboxed %s is not one of run, refuse, or ask", v.Line, name, quoteName(resolveAlias(v).Value)))
		}
	}

	if v := findMapValue(block, "proxy"); v != nil {
		if err := validateProxy(v.Value); err != nil {
			errs = append(errs, fmt.Errorf("line %d: sandbox %s: %w", v.Line, name, err))
		}
	}

	if params := findMapValue(block, "params"); params != nil {
		errs = append(errs, validateParams(name, params)...)
	}

	return errs
}

func validAlreadySandboxed(v AlreadySandboxed) bool {
	switch v {
	case AlreadyRun, AlreadyRefuse, AlreadyAsk:
		return true
	}

	return false
}

func validateProxy(value string) error {
	u, err := url.Parse(value)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return fmt.Errorf("proxy %q is not a URL with a scheme and host, such as http://localhost:3128", value)
	}

	return nil
}

// validateParams checks a params mapping. SBPL tests a parameter for being set, not for its value,
// so a YAML boolean, number, or null would silently set it. Requiring a string makes that an error.
func validateParams(name string, params *yaml.Node) []error {
	if params.Kind != yaml.MappingNode {
		return []error{fmt.Errorf("line %d: sandbox %s: params must be a mapping of strings", params.Line, name)}
	}

	var errs []error

	for i := 0; i+1 < len(params.Content); i += 2 {
		key, value := params.Content[i], params.Content[i+1]

		// The decoder drops an entry with a null key, so its value would be ignored in silence.
		if written := resolveAlias(key); written.ShortTag() == "!!null" {
			errs = append(errs, fmt.Errorf("line %d: sandbox %s: params key %s is null, and a parameter needs a name", key.Line, name, quoteName(written.Value)))
			continue
		}

		// A key is judged both as written and as the parameter the decoder takes from it. The two
		// differ for an alias and for a !!binary scalar. A key that does not decode is judged as
		// written, and the typed decode refuses it.
		var decoded string
		if err := key.Decode(&decoded); err != nil {
			decoded = key.Value
		}

		for _, param := range slices.Compact([]string{key.Value, decoded}) {
			switch {
			case param == "" || strings.Contains(param, "="):
				errs = append(errs, fmt.Errorf("line %d: sandbox %s: params key %s must be a non-empty name without '='", key.Line, name, quoteName(param)))
			case reservedParams[param]:
				errs = append(errs, fmt.Errorf("line %d: sandbox %s: params key %s is set by cg and cannot be overridden", key.Line, name, quoteName(param)))
			}
		}

		if value.Kind != yaml.ScalarNode || value.ShortTag() != "!!str" {
			errs = append(errs, fmt.Errorf("line %d: sandbox %s: params value for %s must be a YAML string. SBPL treats any set parameter as true, so quote the value, as in \"1\"", value.Line, name, quoteName(key.Value)))
		}
	}

	return errs
}

// checkGlobalProfiles rejects a relative profile path in the global file. A relative path there would
// point into whichever project is open, so a cloned repository could supply the profile.
func checkGlobalProfiles(doc *Document) []error {
	var errs []error

	for _, name := range sortedKeys(doc.Sandboxes) {
		block := doc.Sandboxes[name].Seatbelt
		if block == nil || block.Profile == "" {
			continue
		}

		if !isTilde(block.Profile) && !filepath.IsAbs(block.Profile) {
			errs = append(errs, fmt.Errorf("sandbox %q: relative profile path %q in the global rules file; use a path starting with ~/ or an absolute path", name, block.Profile))
		}
	}

	return errs
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	return keys
}

// strictKeys reports every key a version 2 document does not know, with its line. A typo such as
// `sanbox: go` would otherwise fail open. Names under sandboxes and keys under params are data.
//
// The tests key is known and its value is never read here. A malformed test must not stop a server
// from starting, so only the tools that check tests parse it.
func strictKeys(root *yaml.Node) []error {
	if root == nil {
		return nil
	}

	var errs []error

	check := func(m *yaml.Node, where string, known func(string) bool) {
		for i := 0; m != nil && m.Kind == yaml.MappingNode && i+1 < len(m.Content); i += 2 {
			key := m.Content[i]

			// The key checks go by the text of a key node, which for an alias is the anchor's name.
			switch {
			case key.Kind == yaml.AliasNode && key.Alias.Value != key.Value:
				errs = append(errs, fmt.Errorf("line %d: key *%s in %s stands for %s, so write the key out", key.Line, key.Value, where, quoteName(key.Alias.Value)))
			case !known(key.Value):
				errs = append(errs, fmt.Errorf("line %d: unknown key %q in %s", key.Line, key.Value, where))
			}
		}
	}

	check(root, "the rules file", isKeyOf(placeRoot))

	isRuleKey := isKeyOf(placeRule)

	for _, section := range ruleSectionNames {
		seq := findMapValue(root, section.key)
		for i := 0; seq != nil && seq.Kind == yaml.SequenceNode && i < len(seq.Content); i++ {
			check(seq.Content[i], section.noun, isRuleKey)
		}
	}

	// A definition or block that several names share is checked once, under the first of them.
	checked := map[*yaml.Node]bool{}
	checkedBlocks := map[*yaml.Node]bool{}

	for _, entry := range sandboxEntries(findMapValue(root, "sandboxes")) {
		if !checked[entry.def] {
			checked[entry.def] = true
			check(entry.def, "sandbox "+quoteName(entry.name), isKeyOf(placeSandbox))
		}

		if !checkedBlocks[entry.block] {
			checkedBlocks[entry.block] = true
			check(entry.block, "the seatbelt block of sandbox "+quoteName(entry.name), isKeyOf(placeSeatbelt))
		}
	}

	return errs
}

// sandboxSource is a sandbox definition and the file it came from.
type sandboxSource struct {
	def  SandboxDef
	file string
	// global is set when the definition came from the global file.
	global bool
}

// freezeSandboxes merges the two layers' definitions, project winning, and freezes the winners. It
// checks that every rule's sandbox is defined in one of the files. Only a winning definition is read
// or probed.
//
// With lenient set, an undefined name is returned in unchecked and does not fail the freeze. The
// name may be defined in a file that could not be read.
func freezeSandboxes(global, project Layer, projectRoot string, env *tildeEnv, backend sandboxBackend, lenient bool) (frozen map[string]*Sandbox, unchecked []error, err error) {
	sources := sandboxSources(global, project)

	if backend.maxDefs > 0 && len(sources) > backend.maxDefs {
		return nil, nil, &NotEvaluatedError{Reason: fmt.Sprintf("the rules define %d sandboxes, over the %d a restart check compiles, so none was compiled", len(sources), backend.maxDefs)}
	}

	errs := undefinedSandboxes(sources, project, global)
	if lenient {
		unchecked, errs = unverifiableSandboxes(errs), nil
	}

	frozen = make(map[string]*Sandbox, len(sources))

	for _, name := range sortedKeys(sources) {
		if backend.ctx != nil && backend.ctx.Err() != nil {
			return nil, nil, &NotEvaluatedError{Reason: "was stopped because the call ended, so the sandboxes were not all compiled"}
		}

		sb, err := freezeSandbox(name, sources[name], projectRoot, env, backend)
		if err != nil {
			errs = append(errs, err)
			continue
		}

		frozen[name] = sb
	}

	if len(errs) > 0 {
		return nil, nil, errors.Join(errs...)
	}

	return frozen, unchecked, nil
}

// undefinedSandboxes reports each allow rule, in either layer, that names a sandbox no definition in
// sources provides.
func undefinedSandboxes(sources map[string]sandboxSource, layers ...Layer) []error {
	var errs []error

	for _, layer := range layers {
		if layer.Doc == nil {
			continue
		}

		for i := range layer.Doc.Allow {
			rule := &layer.Doc.Allow[i]
			if _, ok := sources[rule.Sandbox]; rule.Sandbox != "" && !ok {
				errs = append(errs, &undefinedSandboxError{file: layer.Path, rule: describeRule(rule), name: rule.Sandbox})
			}
		}
	}

	return errs
}

// undefinedSandboxError is a rule that names a sandbox no loaded file defines.
type undefinedSandboxError struct {
	file, rule, name string
}

func (e *undefinedSandboxError) Error() string {
	return fmt.Sprintf("%s: %s names sandbox %q, which neither the project nor the global rules file defines", e.file, e.rule, e.name)
}

// unverifiable rewords the finding for a build that could not read one of the files.
func (e *undefinedSandboxError) unverifiable() error {
	return fmt.Errorf("%s: %s names sandbox %q, which this file does not define. The other rules file could not be read, so it is not checked",
		e.file, e.rule, e.name)
}

// unverifiableSandboxes rewords each undefined-sandbox error as an unchecked one.
func unverifiableSandboxes(errs []error) []error {
	out := make([]error, 0, len(errs))

	for _, err := range errs {
		var undefined *undefinedSandboxError
		if errors.As(err, &undefined) {
			out = append(out, undefined.unverifiable())
		}
	}

	return out
}

// sandboxSources merges the layers' definitions, project winning.
func sandboxSources(global, project Layer) map[string]sandboxSource {
	sources := make(map[string]sandboxSource)

	if global.Doc != nil {
		for name, def := range global.Doc.Sandboxes {
			sources[name] = sandboxSource{def: def, file: global.Path, global: true}
		}
	}
	if project.Doc != nil {
		for name, def := range project.Doc.Sandboxes {
			sources[name] = sandboxSource{def: def, file: project.Path}
		}
	}

	return sources
}

// freezeSandbox reads, checks, and probes one sandbox's profile. The error names the sandbox and the
// file that defines it.
func freezeSandbox(name string, src sandboxSource, projectRoot string, env *tildeEnv, backend sandboxBackend) (*Sandbox, error) {
	sb := &Sandbox{Name: name, File: src.file}

	block := src.def.Seatbelt
	if block == nil {
		return sb, nil
	}

	sb.Declared = append(sb.Declared, "seatbelt")

	if !backend.hasSeatbelt() {
		return sb, nil
	}

	fail := func(format string, args ...any) (*Sandbox, error) {
		return nil, fmt.Errorf("%s: sandbox %q: %s", src.file, name, fmt.Sprintf(format, args...))
	}

	path, err := profilePath(env, projectRoot, block.Profile, src.global)
	if err != nil {
		return fail("%v", err)
	}

	raw, err := backend.readProfile(path)
	if err != nil {
		var guard *NotEvaluatedError
		if errors.As(err, &guard) {
			return nil, err
		}

		return fail("reading profile: %v", err)
	}

	defines, err := seatbeltDefines(env, projectRoot, block.Params)
	if err != nil {
		return fail("%v", err)
	}

	if size := argBytes(string(raw), defines); size > sandboxArgMax-sandboxArgMargin {
		return fail("profile %s with its parameters needs %d bytes of argument space, over the %d bytes cg allows. "+
			"Move part of the profile into a file it imports", path, size, sandboxArgMax-sandboxArgMargin)
	}

	probe := backend.probe(string(raw), defines)
	if probe.CompileFailed {
		return fail("profile %s does not compile: %s", path, probe.Stderr)
	}

	sb.Seatbelt = &Seatbelt{
		Profile:          path,
		Text:             string(raw),
		Defines:          defines,
		AlreadySandboxed: block.AlreadySandboxed,
		Proxy:            block.Proxy,
		Class:            probe.Class,
		ProbeStderr:      probe.Stderr,
	}

	return sb, nil
}

// profilePath expands a profile path. A relative path resolves against the project root in the
// project file. The global file rejects it, which checkGlobalProfiles reports at parse time.
func profilePath(env *tildeEnv, projectRoot, value string, global bool) (string, error) {
	path, err := env.expand(value)
	if err != nil {
		return "", fmt.Errorf("profile path: %w", err)
	}

	switch {
	case filepath.IsAbs(path):
		return filepath.Clean(path), nil
	case global:
		return "", fmt.Errorf("relative profile path %q in the global rules file; use a path starting with ~/ or an absolute path", value)
	}

	return filepath.Join(projectRoot, path), nil
}

// seatbeltDefines builds the -D parameters. HOME and PROJECT_PATH come first, with symlinks
// resolved so a profile's path filters match the real paths. The block's own params follow, sorted.
func seatbeltDefines(env *tildeEnv, projectRoot string, params map[string]string) ([]string, error) {
	if env == nil || env.homeErr != nil {
		err := errors.New("no home directory is configured")
		if env != nil {
			err = env.homeErr
		}

		return nil, fmt.Errorf("the profile needs HOME: %w", err)
	}

	root, err := filepath.Abs(projectRoot)
	if err != nil {
		return nil, fmt.Errorf("resolving the project root: %w", err)
	}

	defines := []string{"HOME=" + realPath(env.home), "PROJECT_PATH=" + realPath(root)}
	for _, key := range sortedKeys(params) {
		defines = append(defines, key+"="+params[key])
	}

	return defines, nil
}

// realPath resolves symlinks, and keeps the path as given when it cannot be resolved.
func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}

	return path
}

// argBytes counts the bytes the profile text and its parameters take in argv.
func argBytes(text string, defines []string) int {
	n := len(text) + len("-p") + 2
	for _, define := range defines {
		n += len("-D") + len(define) + 2
	}

	return n
}
