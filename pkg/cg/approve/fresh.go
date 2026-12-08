package approve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ripta/rt/pkg/cg/model"
)

// Labels for the two issue sources that are not a layer file on disk.
const (
	// CandidateLayerLabel names the candidate text a caller supplied in place of the project file.
	CandidateLayerLabel = "candidate"

	// MergedLayerLabel names a finding that only the merge of both layers makes, such as a profile
	// that does not compile.
	MergedLayerLabel = "merged"
)

// FreshIssue is one reason a restarted server would not start. Layer says where it came from: global,
// project, candidate, or merged. Redacted marks an issue that stands for several problems of a
// project file outside the project tree, whose text is never quoted.
type FreshIssue struct {
	Layer    string `json:"layer"`
	Message  string `json:"message"`
	Redacted bool   `json:"-"`
}

// FreshLoad is the outcome of loading the rules as a freshly started server would.
//
// Rules is nil when a restart would fail, and Issues then says why. ProjectPath is the project file
// a fresh server loads, or the file a candidate stands in for. Files lists the global file and every
// project candidate as they are on disk now.
//
// ProjectSource is the bytes of the project layer when they parsed, the candidate's or the file's.
// It is where a caller reads the layer's tests from.
//
// NotEvaluated is set when a guard stopped the load before it could say what a restart does. Rules
// is nil then, and Issues holds only the problems found before the guard tripped. The load claims
// neither that a restart would start nor that it would not.
//
// OutsideTree reports that the project file resolves outside the project tree. A caller must not
// quote that file's text. LoadFresh already withholds its load issues.
type FreshLoad struct {
	Rules         *Ruleset
	GlobalPath    string
	ProjectPath   string
	Files         []RuleFile
	Candidate     bool
	ProjectSource []byte
	OutsideTree   bool
	Issues        []FreshIssue
	NotEvaluated  *NotEvaluatedError

	projectLayer Layer
	projectRoot  string
	env          *tildeEnv
}

// LoadFresh loads the rules from the files on disk the way Load does, and compiles every sandbox
// profile with the real probe. It never touches a live Store, so nothing it reads is adopted.
//
// When hasCandidate is set, the candidate bytes replace the project layer. The global layer and the
// built-in denies are read as a fresh server reads them. Unlike Load, it attempts both layers, so a
// problem in one does not hide a problem in the other. Any issue means a server would not start.
//
// The files and profiles it reads can be named by the caller of a tool. It reads only regular files,
// at most a bound each, compiles at most MaxFreshSandboxes definitions, and stops when ctx ends. A
// guard that trips sets NotEvaluated. Load keeps none of these limits, since a person wrote its files.
func LoadFresh(ctx context.Context, opts LoadOptions, candidate []byte, hasCandidate bool) FreshLoad {
	out := FreshLoad{Candidate: hasCandidate}

	res, err := resolveLayers(opts)
	if err != nil {
		out.Issues = append(out.Issues, FreshIssue{Layer: "locate", Message: err.Error()})

		return out
	}

	out.GlobalPath, out.ProjectPath = res.globalPath, res.projectPath
	out.projectRoot, out.env = res.projectRoot, res.env
	out.OutsideTree = !insideTree(res.projectRoot, res.projectPath)

	backend := newSandboxBackend(opts)
	backend.ctx, backend.maxDefs = ctx, MaxFreshSandboxes
	backend.read = func(path string) ([]byte, error) { return readGuarded(path, sandboxArgMax) }

	if opts.Probe == nil {
		backend.probe = func(profile string, defines []string) model.SandboxProbe {
			return model.ProbeSeatbeltContext(ctx, profile, defines)
		}
	}

	readRules := func(path string) ([]byte, error) { return readGuarded(path, FreshFileLimit) }

	global, globalErr := loadFreshLayer(res.globalPath, res.env, layerGlobal, readRules)

	var project Layer
	var projectErr error

	if hasCandidate {
		project, projectErr = parseFreshLayer(res.projectPath, candidate, res.env, layerProject)
	} else {
		project, projectErr = loadFreshLayer(res.projectPath, res.env, layerProject, readRules)
	}

	out.Files = append([]RuleFile{{Layer: GlobalLayerLabel, Path: res.globalPath, State: presentState(global.Present || globalErr != nil)}}, res.projectFiles...)

	globalGuard, projectGuard := guardOf(globalErr), guardOf(projectErr)
	if globalGuard != nil {
		out.NotEvaluated, globalErr = globalGuard, nil
	}
	if projectGuard != nil {
		out.NotEvaluated, projectErr = projectGuard, nil
	}

	for _, msg := range layerIssues(globalErr) {
		out.Issues = append(out.Issues, FreshIssue{Layer: GlobalLayerLabel, Message: msg})
	}

	layerLabel := ProjectLayerLabel
	if hasCandidate {
		layerLabel = CandidateLayerLabel
	}

	withhold := out.OutsideTree && !hasCandidate

	if projectErr != nil {
		out.Issues = append(out.Issues, projectIssues(layerLabel, res.projectPath, layerIssues(projectErr), withhold)...)
	}

	if projectErr == nil && projectGuard == nil && project.Present {
		out.ProjectSource, out.projectLayer = project.Snapshot, project
	}

	if globalErr != nil || projectErr != nil || out.NotEvaluated != nil {
		return out
	}

	rules, _, err := buildRuleset(global, project, res.projectRoot, res.env, backend, false)
	if guard := guardOf(err); guard != nil {
		out.NotEvaluated = guard

		return out
	}

	if err != nil {
		out.Issues = append(out.Issues, projectIssues(MergedLayerLabel, res.projectPath, IssueMessages(err), withhold)...)

		return out
	}

	out.Rules = rules

	return out
}

// guardOf returns the guard an error carries, or nil.
func guardOf(err error) *NotEvaluatedError {
	var guard *NotEvaluatedError
	if errors.As(err, &guard) {
		return guard
	}

	return nil
}

// layerIssues lists the problems of a layer's error. A file that could not be read keeps the path in
// its one message, since nothing else says which file it was.
func layerIssues(err error) []string {
	var readErr *LayerReadError
	if errors.As(err, &readErr) {
		return []string{readErr.Error()}
	}

	return IssueMessages(err)
}

// projectIssues turns messages into issues. A withheld set becomes one issue that counts them, since
// the messages quote the text of a file the caller may not be able to read.
func projectIssues(layer, path string, messages []string, withhold bool) []FreshIssue {
	if !withhold {
		out := make([]FreshIssue, len(messages))
		for i, msg := range messages {
			out[i] = FreshIssue{Layer: layer, Message: msg}
		}

		return out
	}

	return []FreshIssue{{
		Layer:    ProjectLayerLabel,
		Message:  fmt.Sprintf("the project rules file %s resolves outside the project tree, so its %d problems are not quoted", path, len(messages)),
		Redacted: true,
	}}
}

func presentState(present bool) RuleFileState {
	if present {
		return RuleFileLoaded
	}

	return RuleFileAbsent
}

// insideTree reports whether path, with its symlinks resolved, sits under root. A path that does not
// exist is judged by its deepest ancestor that does, so a file that is merely absent never reads as
// outside a root that has a symlinked component.
func insideTree(root, path string) bool {
	rel, err := filepath.Rel(realPath(root), resolveDeepest(path))

	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// resolveDeepest resolves symlinks in the longest existing prefix of path and appends the rest.
func resolveDeepest(path string) string {
	rest := ""

	for p := filepath.Clean(path); ; p = filepath.Dir(p) {
		if resolved, err := filepath.EvalSymlinks(p); err == nil {
			return filepath.Join(resolved, rest)
		}

		if filepath.Dir(p) == p {
			return path
		}

		rest = filepath.Join(filepath.Base(p), rest)
	}
}

// MaxAliasExpansion bounds the text that a document's aliases add beyond its own size, on a fresh
// load. An alias repeats its target wherever it appears, so a megabyte value aliased two hundred
// times is two hundred megabytes of text for every message that quotes it. yaml.v3 limits the ratio
// of aliases to nodes and lets this through.
//
// The fresh load serves a caller that does not write the file it reads. A server's own load and
// `cg lint` read files a person wrote, which may use aliases as they like, and are not held to it.
// A document with no alias adds nothing, so a large file can never trip it.
const MaxAliasExpansion = 4 << 20

// aliasNodeWeight is what each node of an expanded alias counts besides its text, so an alias of a
// large collection of short values counts too.
const aliasNodeWeight = 16

// loadFreshLayer is loadLayer with the alias bound applied to the bytes it reads.
func loadFreshLayer(path string, env *tildeEnv, which ruleLayer, read func(string) ([]byte, error)) (Layer, error) {
	raw, err := read(path)
	if err != nil {
		if os.IsNotExist(err) {
			return Layer{Path: path, Present: false}, nil
		}

		return Layer{}, &LayerReadError{Path: path, Err: err}
	}

	return parseFreshLayer(path, raw, env, which)
}

// parseFreshLayer is parseLayer with the alias bound applied first, so the messages an expanded
// value would multiply are never built. A document over the bound trips a guard like the size of a
// file does. A server loads such a document, so the load says it did not evaluate it.
func parseFreshLayer(path string, raw []byte, env *tildeEnv, which ruleLayer) (Layer, error) {
	var node yaml.Node
	if err := yaml.Unmarshal(raw, &node); err == nil && aliasExpansion(&node) > MaxAliasExpansion {
		return Layer{}, &NotEvaluatedError{Path: path, Reason: fmt.Sprintf("has aliases that add more than %d bytes of text, so it was not parsed", MaxAliasExpansion)}
	}

	return parseLayer(path, raw, env, which)
}

// aliasExpansion is the text a document's aliases add, stopping once it passes MaxAliasExpansion. It
// weighs each node once, so a nest of aliases is counted without being walked.
func aliasExpansion(root *yaml.Node) int {
	weights := map[*yaml.Node]int{}

	var weigh func(n *yaml.Node) int
	weigh = func(n *yaml.Node) int {
		if known, ok := weights[n]; ok {
			return known
		}

		total := len(n.Value) + aliasNodeWeight
		if n.Kind == yaml.AliasNode && n.Alias != nil {
			total += weigh(n.Alias)
		}

		for _, child := range n.Content {
			if total > MaxAliasExpansion {
				break
			}

			total += weigh(child)
		}

		weights[n] = total

		return total
	}

	added := 0

	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.AliasNode {
			if n.Alias != nil {
				added += weigh(n.Alias)
			}

			return
		}

		for _, child := range n.Content {
			if added > MaxAliasExpansion {
				return
			}

			walk(child)
		}
	}

	walk(root)

	return added
}
