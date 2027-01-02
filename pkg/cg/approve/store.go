package approve

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/ripta/rt/pkg/cg/model"
)

// DefaultProjectFile is the project rules file path, relative to the project
// root, that takes priority when no candidate is configured. It is also the
// write target when no candidate exists on disk.
const DefaultProjectFile = ".cg.yaml"

// DefaultProjectFiles returns the project rules file paths searched, in priority
// order, when LoadOptions.ProjectFiles is empty. The legacy .cg/approve.yaml is
// kept as a fallback so existing checkouts keep working.
func DefaultProjectFiles() []string {
	return []string{
		DefaultProjectFile,
		".cg/approve.yaml",
		".claude/cg.yaml",
	}
}

// LoadOptions parameterizes layer resolution so callers and tests can inject
// paths instead of touching the real home directory or process environment. A
// zero value resolves to the default global and project locations.
type LoadOptions struct {
	// GlobalPath is the user-global rules file. Empty resolves to
	// ~/.config/cg/approve.yaml.
	GlobalPath string
	// ProjectRoot is the directory the project rules file is resolved against.
	// Empty resolves to CLAUDE_PROJECT_DIR, falling back to the current
	// directory.
	ProjectRoot string
	// ProjectFiles lists candidate project rules file paths, relative to
	// ProjectRoot, in preference order. The first path that exists is loaded as
	// the project layer. An empty list resolves to DefaultProjectFiles.
	ProjectFiles []string
	// Home reads the home directory a leading ~ expands to. It is called once per load. Nil
	// resolves to os.UserHomeDir, the lookup that locates the global rules file.
	Home func() (string, error)
	// LookupUser reads a named user's home directory for ~user. It is consulted even when the
	// user is the one running cg. Nil resolves to the system user database.
	LookupUser func(name string) (string, error)
	// Platform names the OS the Seatbelt backend is judged against. Empty resolves to the running
	// OS. A platform with no backend neither reads nor probes any profile.
	Platform string
	// Probe applies a profile to /usr/bin/true and classifies the result, once per sandbox at load.
	// Nil resolves to model.ProbeSeatbelt.
	Probe func(profile string, defines []string) model.SandboxProbe
}

// DefaultGlobalPath returns ~/.config/cg/approve.yaml. The path is built from
// the home directory explicitly rather than os.UserConfigDir so it stays
// ~/.config on macOS.
func DefaultGlobalPath() (string, error) {
	env := newTildeEnv(nil, nil)

	return env.globalPath()
}

// globalPath returns the default global rules file under the home directory the load read.
func (e *tildeEnv) globalPath() (string, error) {
	if e.homeErr != nil {
		return "", e.homeErr
	}

	return filepath.Join(e.home, ".config", "cg", "approve.yaml"), nil
}

// DefaultProjectRoot returns CLAUDE_PROJECT_DIR when set and non-empty,
// otherwise the current working directory.
func DefaultProjectRoot() (string, error) {
	if dir := os.Getenv("CLAUDE_PROJECT_DIR"); dir != "" {
		return dir, nil
	}

	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("resolving working directory: %w", err)
	}

	return cwd, nil
}

// ProjectPath returns the project rules file for a project root. rel is the
// file path relative to root; an empty rel resolves to DefaultProjectFile. An absolute rel names
// that exact file, since joining it onto root would nest it.
func ProjectPath(root, rel string) string {
	if rel == "" {
		rel = DefaultProjectFile
	}
	if filepath.IsAbs(rel) {
		return filepath.Clean(rel)
	}

	return filepath.Join(root, rel)
}

// RuleFileState says what became of one rules file candidate at load.
type RuleFileState string

const (
	// RuleFileLoaded marks the file whose rules the layer holds.
	RuleFileLoaded RuleFileState = "loaded"
	// RuleFileAbsent marks a candidate that did not exist.
	RuleFileAbsent RuleFileState = "absent"
	// RuleFileShadowed marks a project candidate that exists but is ignored, because an earlier
	// candidate loaded.
	RuleFileShadowed RuleFileState = "shadowed"
)

// The layer labels, wherever a layer is reported. They are the labels the explain output prints
// for a rule's layer, and ruleLayer.String reads them from here.
const (
	GlobalLayerLabel  = "global"
	ProjectLayerLabel = "project"
	SessionLayerLabel = "session"
	BuiltinLayerLabel = "builtin"
)

// RuleFile is one rules file candidate and what became of it. Layer is a layer label.
//
// It is part of the versioned `cg rule` JSON. A rename of a JSON tag, a state string, or a layer
// label is a breaking change.
type RuleFile struct {
	Layer string        `json:"layer"`
	Path  string        `json:"path"`
	State RuleFileState `json:"state"`
}

// resolution is where every load finds each layer, so the server, `cg lint`, and `cg_check` resolve
// the project file alike.
type resolution struct {
	env         *tildeEnv
	globalPath  string
	projectRoot string
	projectPath string

	// projectFiles lists every project candidate in preference order, with the state it had when
	// resolved.
	projectFiles []RuleFile
}

// resolveLayers locates the global file, the project root, and the project file.
//
// The first project candidate that exists wins, and later ones that exist are shadowed. A path is
// skipped only when it is genuinely absent, so an unreadable file is still chosen and surfaces its
// error at load. When none exist, the first listed path is the write target, so a remembered rule
// lands at the operator's preferred location. An empty list resolves to DefaultProjectFiles.
//
// A value that starts with ~ is expanded, and one that is absolute after expansion names that
// exact file. Every value is expanded first, so an unresolvable one fails even when an earlier
// candidate exists. Values that name the same file count once.
func resolveLayers(opts LoadOptions) (*resolution, error) {
	env := newTildeEnv(opts.Home, opts.LookupUser)
	res := &resolution{env: env, globalPath: opts.GlobalPath, projectRoot: opts.ProjectRoot}

	if res.globalPath == "" {
		p, err := env.globalPath()
		if err != nil {
			return nil, err
		}
		res.globalPath = p
	}

	if res.projectRoot == "" {
		root, err := DefaultProjectRoot()
		if err != nil {
			return nil, err
		}
		res.projectRoot = root
	}

	rels := opts.ProjectFiles
	if len(rels) == 0 {
		rels = DefaultProjectFiles()
	}

	var paths []string
	for _, rel := range rels {
		p, err := env.projectFile(res.projectRoot, rel)
		if err != nil {
			return nil, err
		}

		if !slices.Contains(paths, p) {
			paths = append(paths, p)
		}
	}

	res.projectPath = paths[0]
	chosen := false

	for _, p := range paths {
		file := RuleFile{Layer: ProjectLayerLabel, Path: p, State: RuleFileAbsent}

		if _, err := os.Stat(p); err == nil || !os.IsNotExist(err) {
			file.State = RuleFileShadowed

			if !chosen {
				chosen = true
				file.State = RuleFileLoaded
				res.projectPath = p
			}
		}

		res.projectFiles = append(res.projectFiles, file)
	}

	return res, nil
}

// Load reads the global and project layers, merges them into a frozen ruleset,
// and returns the store. A missing layer file is not an error; it is treated as
// an empty layer. A present file that fails to parse or validate fails the load.
func Load(opts LoadOptions) (*Store, error) {
	res, err := resolveLayers(opts)
	if err != nil {
		return nil, err
	}

	global, err := loadLayer(res.globalPath, res.env, layerGlobal, os.ReadFile)
	if err != nil {
		return nil, err
	}

	project, err := loadLayer(res.projectPath, res.env, layerProject, os.ReadFile)
	if err != nil {
		return nil, err
	}

	rules, _, err := buildRuleset(global, project, res.projectRoot, res.env, newSandboxBackend(opts), false)
	if err != nil {
		return nil, err
	}

	// Keep the resolved root and global path, so a later change to the working directory cannot move them.
	opts.ProjectRoot, opts.GlobalPath = res.projectRoot, res.globalPath

	s := &Store{Global: global, Project: project, projectRoot: res.projectRoot, tilde: res.env, projectFiles: res.projectFiles, opts: opts}
	s.rules.Store(rules)

	return s, nil
}

// LoadOptions returns the options the store was loaded with, with the project root and the global
// path resolved. A fresh load with them is what a restarted server would do.
func (s *Store) LoadOptions() LoadOptions { return s.opts }

// RuleFiles lists the rules files the server holds: the global file, then each project candidate in
// preference order. It reads no disk. A file that appeared or changed since load keeps the state it
// had at load, except that a project file a remember created reads as loaded.
func (s *Store) RuleFiles() []RuleFile {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := []RuleFile{{Layer: GlobalLayerLabel, Path: s.Global.Path, State: presentState(s.Global.Present)}}

	for _, file := range s.projectFiles {
		if file.Path == s.Project.Path {
			file.State = presentState(s.Project.Present)
		}

		out = append(out, file)
	}

	return out
}

// LayerDiagnosis is one layer's lint result: whether the file is present, and
// its parse/validation error, nil when the layer is clean or absent. ReadErr holds the error of a
// file that exists but could not be read, which is not a finding about the file.
//
// Warnings holds the findings about this file: its single rules, the unknown keys of a version 1
// file, and for the project layer any shadowed file. A layer that failed to parse reports no
// findings about its rules, but still reports its unknown keys.
type LayerDiagnosis struct {
	Path     string
	Present  bool
	Err      error
	ReadErr  error
	Warnings []Warning

	layer   Layer
	kind    ruleLayer
	root    string
	tilde   *tildeEnv
	backend sandboxBackend
}

// LayerReadError is a rules file that exists but could not be read.
type LayerReadError struct {
	Path string
	Err  error
}

func (e *LayerReadError) Error() string { return fmt.Sprintf("reading %s: %v", e.Path, e.Err) }

func (e *LayerReadError) Unwrap() error { return e.Err }

// layerError is a parse or validation failure of one layer file. It reads as "path: problems", and
// IssueMessages drops the path, which a caller shows as the layer's header.
type layerError struct {
	Path string
	Err  error
}

func (e *layerError) Error() string { return e.Path + ": " + e.Err.Error() }

func (e *layerError) Unwrap() error { return e.Err }

// Diagnose validates the global and project layers independently for `cg
// lint`, so a broken layer does not prevent reporting problems in the other.
// Unlike Load, it never returns early on a layer error: both layers are
// always attempted. The outer error return is reserved for the operational
// failures Load also surfaces before it can even locate the layer files, such
// as a home directory or working directory lookup failure.
func Diagnose(opts LoadOptions) (global, project LayerDiagnosis, err error) {
	res, err := resolveLayers(opts)
	if err != nil {
		return LayerDiagnosis{}, LayerDiagnosis{}, err
	}

	backend := newSandboxBackend(opts)
	backend.probe = memoizeProbe(backend.probe)

	return diagnoseLayer(res.globalPath, res, layerGlobal, backend, nil),
		diagnoseLayer(res.projectPath, res, layerProject, backend, res.projectFiles),
		nil
}

// diagnoseLayer loads one layer and keeps its error apart from the file's other findings.
//
// loadLayer returns a zero-value Layer on a read or parse error, path and Present included, since
// Load only needs the error and never reads those fields in that case. The diagnosis needs both
// regardless: the resolved path stands in for the possibly-empty one on the returned Layer, and a
// non-nil error implies the file was found, since the only path that reports it absent,
// os.IsNotExist, returns a nil error.
func diagnoseLayer(path string, res *resolution, which ruleLayer, backend sandboxBackend, files []RuleFile) LayerDiagnosis {
	// The unknown-key check needs the bytes even when the layer fails to load, and a path such as
	// /dev/stdin cannot be read twice.
	var raw []byte
	layer, err := loadLayer(path, res.env, which, func(path string) ([]byte, error) {
		data, err := os.ReadFile(path)
		if err == nil {
			raw = data
		}

		return data, err
	})

	d := LayerDiagnosis{
		Path:     path,
		Present:  layer.Present || err != nil,
		Warnings: append(documentWarnings(layer.Doc), unknownKeyWarnings(raw)...),
		layer:    layer,
		kind:     which,
		root:     res.projectRoot,
		tilde:    res.env,
		backend:  backend,
	}

	var readErr *LayerReadError
	if errors.As(err, &readErr) {
		d.ReadErr = err
	} else {
		d.Err = err
	}

	if warning, ok := shadowedFileWarning(files); ok {
		d.Warnings = append(d.Warnings, warning)
	}

	return d
}

// MergedDiagnosis is what the pass over both layers found.
//
// The pass is skipped, with the reason in SkipReason, when it cannot run. When exactly one layer
// could not be read, the pass runs on the other layer alone and CheckedAlone names it. The pass then
// builds that file plus the built-in denies under its own mode. A rule naming a sandbox that the
// readable file does not define may name one the unreadable file defines, so it is in Unchecked and
// not in Issues.
type MergedDiagnosis struct {
	Skipped      bool
	SkipReason   string
	CheckedAlone string
	Issues       error
	Unchecked    []string
	Warnings     []Warning

	// rules is the merged ruleset when both layers were checked together. It is nil when the pass
	// was skipped, failed, or ran on one layer alone.
	rules *Ruleset
}

// DiagnoseMerged reports what only the merge can find: a rule naming a sandbox that neither file
// defines, a profile that is missing, a profile that does not compile, and findings that span both
// layers, such as a prefix allow that covers a wrapper rule in the other layer. It runs the same
// checks as the server's load. Findings about single rules belong to each layer's own Warnings.
func DiagnoseMerged(global, project LayerDiagnosis) MergedDiagnosis {
	if global.Err != nil || project.Err != nil {
		return MergedDiagnosis{Skipped: true, SkipReason: "a layer failed to parse"}
	}

	lone := ""

	switch {
	case global.ReadErr != nil && project.ReadErr != nil:
		return MergedDiagnosis{Skipped: true, SkipReason: "neither layer could be read"}
	case global.ReadErr != nil:
		global.layer = Layer{Path: global.Path}
		lone = ProjectLayerLabel
	case project.ReadErr != nil:
		project.layer = Layer{Path: project.Path}
		lone = GlobalLayerLabel
	}

	rs, unchecked, err := buildRuleset(global.layer, project.layer, project.root, project.tilde, project.backend, lone != "")
	if err != nil {
		return MergedDiagnosis{CheckedAlone: lone, Issues: err}
	}

	out := MergedDiagnosis{CheckedAlone: lone, Warnings: rs.coverageWarnings()}
	if lone == "" {
		out.rules = rs
	}

	for _, err := range unchecked {
		out.Unchecked = append(out.Unchecked, err.Error())
	}

	return out
}

// loadLayer reads and parses one layer file. A missing file yields a layer with
// Present=false; a read failure comes back as a LayerReadError, and any other error is a parse or
// validation error that carries the path. read fetches the file, so a caller can bound the read.
func loadLayer(path string, env *tildeEnv, which ruleLayer, read func(string) ([]byte, error)) (Layer, error) {
	raw, err := read(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Layer{Path: path, Present: false}, nil
		}
		return Layer{}, &LayerReadError{Path: path, Err: err}
	}

	return parseLayer(path, raw, env, which)
}

// parseLayer parses and validates the bytes of one layer file. The error carries the path.
func parseLayer(path string, raw []byte, env *tildeEnv, which ruleLayer) (Layer, error) {
	node, doc, err := parseDocument(raw, env)
	if err != nil {
		return Layer{}, &layerError{Path: path, Err: err}
	}

	if which == layerGlobal {
		if err := errors.Join(checkGlobalProfiles(doc)...); err != nil {
			return Layer{}, &layerError{Path: path, Err: err}
		}
	}

	return Layer{
		Path:     path,
		Node:     node,
		Doc:      doc,
		Snapshot: raw,
		Present:  true,
	}, nil
}

// buildRuleset merges the two layers into the frozen ruleset the matcher
// evaluates. The project mode overrides the global mode; deny, allow, and
// restrict entries from both layers are unioned. Deny is evaluated before allow,
// which gives deny precedence across layers, so the built-in default-deny set
// cannot be re-allowed.
//
// Each tier lists project rules, then global rules, then the built-in deny set.
// Each rule records the layer it came from, which is the last step of the specificity
// ranking. The list order never changes a decision or the rule a verdict names.
// Restrict stays a tier below allow, so any allow from either layer carves out of any
// restrict from either layer.
//
// With lenient set, a rule that names a sandbox no loaded file defines comes back in unchecked
// instead of failing the build. The caller lenient-builds only to check a layer whose partner could
// not be read, or to judge a file's own tests, so the other file may define the sandbox.
//
// A lenient ruleset must never gate a run, and no path that serves a live verdict may pass true. An
// undefined sandbox must fail a real load. A lenient ruleset still refuses the undefined name when
// the gate judges a command, so a rule naming it never reads as a pass under that name.
func buildRuleset(global, project Layer, projectRoot string, env *tildeEnv, backend sandboxBackend, lenient bool) (rs *Ruleset, unchecked []error, err error) {
	rs = assembleRules(global, project, projectRoot, env)

	sandboxes, unchecked, err := freezeSandboxes(global, project, projectRoot, env, backend, lenient)
	if err != nil {
		return nil, nil, err
	}
	rs.Sandboxes = sandboxes

	return rs, unchecked, nil
}

// assembleRules merges the layers' mode and rules, and leaves the sandboxes for the caller to freeze.
func assembleRules(global, project Layer, projectRoot string, env *tildeEnv) *Ruleset {
	rs := &Ruleset{Mode: ModeEnforce, checkoutAlias: newCheckoutAlias(projectRoot), projectRoot: projectRoot, tilde: env}

	if global.Doc != nil && global.Doc.Mode != "" {
		rs.Mode = global.Doc.Mode
	}
	if project.Doc != nil && project.Doc.Mode != "" {
		rs.Mode = project.Doc.Mode
	}

	if project.Doc != nil {
		rs.Deny = appendLayer(rs.Deny, project.Doc.Deny, layerProject)
		rs.Allow = appendLayer(rs.Allow, project.Doc.Allow, layerProject)
		rs.Restrict = appendLayer(rs.Restrict, project.Doc.Restrict, layerProject)
	}
	if global.Doc != nil {
		rs.Deny = appendLayer(rs.Deny, global.Doc.Deny, layerGlobal)
		rs.Allow = appendLayer(rs.Allow, global.Doc.Allow, layerGlobal)
		rs.Restrict = appendLayer(rs.Restrict, global.Doc.Restrict, layerGlobal)
	}
	rs.Deny = appendLayer(rs.Deny, builtinDenyRules(), layerBuiltin)

	for i := range rs.Deny {
		compileMatch(&rs.Deny[i], projectRoot)
	}
	for i := range rs.Allow {
		compileMatch(&rs.Allow[i], projectRoot)
	}
	for i := range rs.Restrict {
		compileMatch(&rs.Restrict[i], projectRoot)
	}

	return rs
}

// mergedRules assembles the ruleset of the store's current layers, for a caller that reads provenance the
// frozen ruleset has lost. The caller holds s.mu.
func (s *Store) mergedRules() *Ruleset {
	return assembleRules(s.Global, s.Project, s.projectRoot, s.tilde)
}

// appendLayer appends src to dst and marks each appended rule with the layer it came from.
func appendLayer(dst, src []Rule, layer ruleLayer) []Rule {
	start := len(dst)
	dst = append(dst, src...)

	for i := start; i < len(dst); i++ {
		dst[i].layer = layer
	}

	return dst
}
