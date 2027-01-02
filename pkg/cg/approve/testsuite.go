package approve

import (
	"fmt"
	"path/filepath"
	"strings"
)

// The statuses of one test result.
const (
	TestPass    = "pass"
	TestFail    = "fail"
	TestSkipped = "skipped"
)

// TestCall is one command a test judges, with the working directory and env overrides it runs with.
type TestCall struct {
	Argv []string
	Cwd  string
	Env  map[string]string
}

// SandboxBlock says why the gate could not apply the sandbox a rule names.
type SandboxBlock string

const (
	// BlockNone means the sandbox applies, or the rule names none.
	BlockNone SandboxBlock = ""

	// BlockUndefined means the ruleset has no sandbox of that name.
	BlockUndefined SandboxBlock = "undefined"

	// BlockHost means the outcome depends on the machine: a platform with no backend, cg already
	// inside a sandbox, a profile whose probe did not classify as applying, or an executable that did
	// not resolve.
	BlockHost SandboxBlock = "host"
)

// TestJudgement is what the gate decides for one command over one ruleset.
//
// Decision is the ruleset's verdict. A sandbox the gate cannot apply never changes it, so a sandbox
// refusal can never read as the refusal a test expects. Sandbox is the name the deciding rule selects.
// Block and Detail say why that sandbox does not apply, in the gate's own words. Rule is the deciding
// rule, when one decided.
type TestJudgement struct {
	// Lost is set when the only reason for a refusal is that the command would run outside its
	// sandbox. Such a refusal is no verdict of the rules on the command.
	Lost string

	Decision Decision
	Sandbox  string
	Block    SandboxBlock
	Detail   string
	Rule     *Rule
}

// TestJudge decides one command over a ruleset the way the gate does. The gate lives in another
// package, so the caller supplies it. projectPath names the file a refusal points at.
type TestJudge func(rs *Ruleset, projectPath string, call TestCall) TestJudgement

// TestLimits bounds what a suite evaluates. A zero field means no bound. A caller that runs on behalf
// of the gated agent sets both, since the entries are the agent's own text.
type TestLimits struct {
	// MaxEntries is how many entries one run evaluates. The rest are counted and left unevaluated.
	MaxEntries int

	// MaxShellCommands is how many commands one shell entry may expand to. A longer one is skipped.
	MaxShellCommands int

	// Stopped reports that the caller's call ended. A run checks it before each entry and leaves the
	// rest unevaluated.
	Stopped func() bool
}

// TestResult is the outcome of one entry. Reason says why a test failed or was skipped. Note says
// that the merged rules on this machine give a different answer, and never changes the status.
type TestResult struct {
	Line          int      `json:"line"`
	Command       []string `json:"command,omitempty"`
	Shell         string   `json:"shell,omitempty"`
	Expect        string   `json:"expect"`
	Sandbox       string   `json:"sandbox,omitempty"`
	Status        string   `json:"status"`
	Actual        string   `json:"actual,omitempty"`
	ActualSandbox string   `json:"actual_sandbox,omitempty"`
	Reason        string   `json:"reason,omitempty"`
	Note          string   `json:"note,omitempty"`
}

// Label names the test's command the way a person typed it.
func (r TestResult) Label() string {
	if r.Shell != "" {
		return r.Shell
	}

	return strings.Join(r.Command, " ")
}

// TestReport is a suite's findings. Count is the entries that parsed, and Issues lists those that did
// not. Evaluated is false when no verdict was checked, with the reason in NotEvaluated, so an empty
// Results is never read as every test passing. Unevaluated counts the entries a bound left out.
type TestReport struct {
	Count        int          `json:"count"`
	Evaluated    bool         `json:"evaluated"`
	NotEvaluated string       `json:"not_evaluated,omitempty"`
	Passed       int          `json:"passed"`
	Failed       int          `json:"failed"`
	Skipped      int          `json:"skipped"`
	Unevaluated  int          `json:"unevaluated,omitempty"`
	Issues       []string     `json:"issues,omitempty"`
	Results      []TestResult `json:"results,omitempty"`
}

// Clean reports whether nothing in the report needs a person: no malformed entry and no failure.
func (r TestReport) Clean() bool { return len(r.Issues) == 0 && r.Failed == 0 }

// TestSuite is the tests section of one rules file, ready to run. Every verdict comes from the
// file's own rules and the built-in denies. The merged rules, when the suite has them, only add a note.
type TestSuite struct {
	Limits TestLimits

	entries []TestEntry
	issues  []error

	// notEvaluated is why no verdict can be checked, such as a file whose own rules do not build.
	notEvaluated string

	own, merged *Ruleset
	layer       ruleLayer
	projectPath string
	root        string
	env         *tildeEnv

	// unchecked holds the sandboxes the file defines whose profile was not read, so a test that
	// needs one is skipped with that reason and not as undefined.
	unchecked map[string]bool
}

// newTestSuite parses the tests section of a file's bytes. It reports false when the file has none.
func newTestSuite(raw []byte, which ruleLayer, projectPath, root string, env *tildeEnv) (TestSuite, bool) {
	entries, errs := ParseTests(raw)
	if len(entries) == 0 && len(errs) == 0 {
		return TestSuite{}, false
	}

	return TestSuite{entries: entries, issues: errs, layer: which, projectPath: projectPath, root: root, env: env}, true
}

// DiagnoseTests builds the suite for one layer of a lint run. It reports false when the layer has no
// tests section, or when the file did not parse or could not be read, since there is nothing to run.
//
// The layer is judged on its own file plus the built-in denies, under its own mode. merged is the
// ruleset of both layers, which only supplies the note when its verdict differs. It is nil when the
// merged pass could not run or ran on one layer alone.
func DiagnoseTests(d LayerDiagnosis, m MergedDiagnosis) (TestSuite, bool) {
	if d.Err != nil || d.ReadErr != nil || !d.Present || d.layer.Snapshot == nil {
		return TestSuite{}, false
	}

	suite, ok := newTestSuite(d.layer.Snapshot, d.kind, d.Path, d.root, d.tilde)
	if !ok {
		return TestSuite{}, false
	}

	suite.merged = m.rules

	rs, err := ownRuleset(d.layer, d.kind, d.root, d.tilde, d.backend)
	if err != nil {
		suite.notEvaluated = "the file's own rules do not build: " + strings.Join(IssueMessages(err), "; ")

		return suite, true
	}

	suite.own = rs

	return suite, true
}

// ProjectTests builds the suite for the project file a fresh load evaluates. It reports false when
// the load holds no project source, or the source has no tests section.
//
// It never reads or probes a profile. A sandbox the fresh load froze for the project file is
// available to its tests, and a sandbox the file defines that the load did not freeze is reported as
// unchecked. A load that a guard stopped yields a suite that judges nothing, since the guard says the
// call may not read more. It still counts the entries and reports the malformed ones.
func (f FreshLoad) ProjectTests(limits TestLimits) (TestSuite, bool) {
	if f.ProjectSource == nil {
		return TestSuite{}, false
	}

	suite, ok := newTestSuite(f.ProjectSource, layerProject, f.ProjectPath, f.projectRoot, f.env)
	if !ok {
		return TestSuite{}, false
	}

	suite.Limits = limits
	suite.merged = f.Rules

	if f.NotEvaluated != nil {
		suite.notEvaluated = "the restart check was not evaluated, so no test was judged: " + f.NotEvaluated.Error()

		return suite, true
	}

	own := assembleRules(Layer{}, f.projectLayer, f.projectRoot, f.env)
	own.Sandboxes = map[string]*Sandbox{}
	suite.unchecked = map[string]bool{}

	if f.projectLayer.Doc != nil {
		for name := range f.projectLayer.Doc.Sandboxes {
			if sb, ok := f.Rules.sandboxOf(name, f.ProjectPath); ok {
				own.Sandboxes[name] = sb
			} else {
				suite.unchecked[name] = true
			}
		}
	}

	suite.own = own

	return suite, true
}

// sandboxOf returns the frozen sandbox a name selects when its definition came from file. A nil
// ruleset has none.
func (rs *Ruleset) sandboxOf(name, file string) (*Sandbox, bool) {
	if rs == nil {
		return nil, false
	}

	sb, ok := rs.Sandboxes[name]
	if !ok || sb.File != file {
		return nil, false
	}

	return sb, true
}

// ownRuleset builds the ruleset of one file plus the built-in denies, under the file's own mode. The
// other layer is absent, so a rule that names a sandbox only the other file defines still builds. The
// gate refuses that name when it judges the command, and a test reads that as skipped. A ruleset built
// this way judges a test and never gates a run.
func ownRuleset(layer Layer, which ruleLayer, root string, env *tildeEnv, backend sandboxBackend) (*Ruleset, error) {
	global, project := Layer{}, layer
	if which == layerGlobal {
		global, project = layer, Layer{}
	}

	rs, _, err := buildRuleset(global, project, root, env, backend, true)

	return rs, err
}

// Shape reports what the suite holds without judging any command: how many entries parsed, and the
// problems of those that did not.
func (s TestSuite) Shape() TestReport {
	report := TestReport{Count: len(s.entries)}

	for _, err := range s.issues {
		report.Issues = append(report.Issues, IssueMessages(err)...)
	}

	return report
}

// Run judges every entry with judge and reports the outcomes.
func (s TestSuite) Run(judge TestJudge) TestReport {
	report := s.Shape()

	if s.notEvaluated != "" {
		report.NotEvaluated = s.notEvaluated

		return report
	}

	report.Evaluated = true

	entries := s.entries
	if max := s.Limits.MaxEntries; max > 0 && len(entries) > max {
		report.Unevaluated = len(entries) - max
		entries = entries[:max]
	}

	for i, entry := range entries {
		if s.Limits.Stopped != nil && s.Limits.Stopped() {
			report.Unevaluated += len(entries) - i

			break
		}

		result := s.runEntry(judge, entry)

		switch result.Status {
		case TestPass:
			report.Passed++
		case TestFail:
			report.Failed++
		default:
			report.Skipped++
		}

		report.Results = append(report.Results, result)
	}

	return report
}

// runEntry judges one entry.
//
// A command's own verdict is checked in this order. The ruleset decision must be the expected word.
// For a run, the sandbox the rule selects must be the one the test names, and none when it names none.
// Only then does a sandbox that cannot apply here make the test skipped, since a mismatch is a
// failure on any machine.
func (s TestSuite) runEntry(judge TestJudge, e TestEntry) TestResult {
	res := TestResult{Line: e.Line, Command: e.Command, Shell: e.Shell, Expect: e.Expect, Sandbox: e.Sandbox}
	argvs := e.argvs()

	if max := s.Limits.MaxShellCommands; max > 0 && len(argvs) > max {
		res.Status = TestSkipped
		res.Reason = fmt.Sprintf("the shell string runs %d commands, over the %d one check evaluates", len(argvs), max)

		return res
	}

	cwd, err := s.cwdFor(e)
	if err != nil {
		res.Status, res.Reason = TestFail, err.Error()

		return res
	}

	own := s.judgeAll(judge, s.own, argvs, cwd, e.Env)

	if len(argvs) > 1 {
		got := aggregateJudgements(own)

		res.Actual = got.Word()
		res.Status = TestPass

		switch {
		case got.Word() != e.Expect:
			res.Status, res.Reason = TestFail, fmt.Sprintf("expected %s, got %s", e.Expect, got.Word())
		case got == DecisionRefuse && lostOnly(own) != "":
			res.Status, res.Reason = TestFail, lostOnly(own)
		case got == DecisionRun:
			// A run that the gate would refuse for a sandbox is no pass. A refusal or a prompt is
			// decided by a rule whatever a sandbox does, so only a run needs the check.
			for i, j := range own {
				if j.Block != BlockNone {
					res.Status, res.Reason = TestSkipped, fmt.Sprintf("`%s`: %s", CutText(strings.Join(argvs[i], " ")), s.blockReason(j))

					break
				}
			}
		}

		res.Note = s.note(judge, argvs, cwd, e.Env, own)

		return res
	}

	j := own[0]

	res.Actual, res.ActualSandbox = j.Decision.Word(), actualSandbox(j)
	res.Note = s.note(judge, argvs, cwd, e.Env, own)

	switch {
	case j.Decision.Word() != e.Expect:
		res.Status, res.Reason = TestFail, fmt.Sprintf("expected %s, got %s", e.Expect, describeJudgement(j))
	case e.Expect == ExpectRefuse && j.Lost != "":
		res.Status, res.Reason = TestFail, j.Lost
	case e.Expect == ExpectRun && j.Sandbox != e.Sandbox:
		res.Status, res.Reason = TestFail, fmt.Sprintf("expected %s, got %s", describeExpectation(e), describeJudgement(j))
	case e.Expect == ExpectRun && j.Block != BlockNone && e.Sandbox != "":
		res.Status, res.Reason = TestSkipped, s.blockReason(j)
	default:
		res.Status = TestPass
	}

	return res
}

func (s TestSuite) judgeAll(judge TestJudge, rs *Ruleset, argvs [][]string, cwd string, env map[string]string) []TestJudgement {
	out := make([]TestJudgement, len(argvs))
	for i, argv := range argvs {
		out[i] = judge(rs, s.projectPath, TestCall{Argv: argv, Cwd: cwd, Env: env})
	}

	return out
}

// lostOnly returns the reason when every refusal among js is one that only keeps a command in its
// sandbox, and "" otherwise.
func lostOnly(js []TestJudgement) string {
	var lost string

	for _, j := range js {
		if j.Decision != DecisionRefuse {
			continue
		}
		if j.Lost == "" {
			return ""
		}
		lost = j.Lost
	}

	return lost
}

func aggregateJudgements(js []TestJudgement) Decision {
	decisions := make([]Decision, len(js))
	for i, j := range js {
		decisions[i] = j.Decision
	}

	return AggregateDecisions(decisions)
}

// actualSandbox is the sandbox a run reports. A refusal or a prompt runs nothing.
func actualSandbox(j TestJudgement) string {
	if j.Decision != DecisionRun {
		return ""
	}

	return j.Sandbox
}

func describeJudgement(j TestJudgement) string {
	if j.Decision != DecisionRun {
		return j.Decision.Word()
	}

	return describeRun(j.Sandbox)
}

func describeExpectation(e TestEntry) string {
	if e.Expect != ExpectRun {
		return e.Expect
	}

	return describeRun(e.Sandbox)
}

func describeRun(sandbox string) string {
	if sandbox == "" {
		return "run with no sandbox"
	}

	return fmt.Sprintf("run under sandbox %s", quoteName(sandbox))
}

// blockReason words why a test whose sandbox name matches cannot be settled on this machine.
func (s TestSuite) blockReason(j TestJudgement) string {
	if j.Block != BlockUndefined {
		return j.Detail
	}

	if s.unchecked[j.Sandbox] {
		return fmt.Sprintf("the profile of sandbox %s was not checked, since the rules would not load", quoteName(j.Sandbox))
	}

	return fmt.Sprintf("sandbox %s is defined only in the other rules file", quoteName(j.Sandbox))
}

// cwdFor resolves a test's working directory. An omitted one is the project root, so a test gives
// the same answer from any directory. A relative one joins the project root, and a leading ~ expands.
func (s TestSuite) cwdFor(e TestEntry) (string, error) {
	cwd := e.Cwd
	if cwd == "" {
		return s.root, nil
	}

	if isTilde(cwd) && s.env != nil {
		expanded, err := s.env.expand(cwd)
		if err != nil {
			return "", fmt.Errorf("cwd %s: %w", quoteText(cwd), err)
		}

		cwd = expanded
	}

	if filepath.IsAbs(cwd) {
		return filepath.Clean(cwd), nil
	}

	return filepath.Join(s.root, cwd), nil
}

// note says when the merged rules on this machine decide differently from the file alone. It never
// changes a test's status. It is empty when there are no merged rules to compare.
func (s TestSuite) note(judge TestJudge, argvs [][]string, cwd string, env map[string]string, own []TestJudgement) string {
	if s.merged == nil {
		return ""
	}

	merged := s.judgeAll(judge, s.merged, argvs, cwd, env)

	if len(argvs) > 1 {
		got, was := aggregateJudgements(merged), aggregateJudgements(own)
		if got == was {
			return ""
		}

		first := 0
		for i := range merged {
			if merged[i].Decision != own[i].Decision {
				first = i

				break
			}
		}

		return fmt.Sprintf("the merged rules on this machine give %s, not %s: %s", got.Word(), was.Word(), s.cause(merged[first]))
	}

	m, o := merged[0], own[0]

	if m.Decision == o.Decision && actualSandbox(m) == actualSandbox(o) {
		return ""
	}

	return fmt.Sprintf("the merged rules on this machine give %s, not %s: %s", describeJudgement(m), describeJudgement(o), s.cause(m))
}

// cause names why the merged rules differ, from structure alone.
func (s TestSuite) cause(merged TestJudgement) string {
	other := ProjectLayerLabel
	if s.layer == layerProject {
		other = GlobalLayerLabel
	}

	switch {
	case s.merged.Mode != s.own.Mode:
		return fmt.Sprintf("the %s file sets mode %s", other, s.merged.Mode)
	case merged.Rule != nil && merged.Rule.layer != s.layer && merged.Rule.layer != layerBuiltin:
		return fmt.Sprintf("a rule in the %s file decides: %s", other, labelRule(merged.Rule))
	}

	return fmt.Sprintf("the %s file's rules or sandboxes change the result", other)
}
