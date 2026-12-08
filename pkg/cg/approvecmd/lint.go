package approvecmd

import (
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// lintOptions holds the flags for `cg lint`.
type lintOptions struct {
	ProjectConfig []string
	Output        string
}

// lintResult is the `cg lint --output json` payload.
type lintResult struct {
	Global  lintLayerResult  `json:"global"`
	Project lintLayerResult  `json:"project"`
	Merged  lintMergedResult `json:"merged"`
}

// lintLayerResult is one layer's lint outcome: whether the file exists, and
// every problem found in it, flattened out of the layer's joined error. ReadError is set apart from
// Issues when the file exists but could not be read, since the file itself was never checked.
type lintLayerResult struct {
	Path      string   `json:"path"`
	Present   bool     `json:"present"`
	ReadError string   `json:"read_error,omitempty"`
	Issues    []string `json:"issues,omitempty"`
	Warnings  []string `json:"warnings,omitempty"`
}

// lintMergedResult is the outcome of the pass over the merged ruleset. The pass is
// skipped, with the reason in Note, when it cannot run. When one layer could not be read, the pass
// checks the other layer alone and CheckedAlone names it. Unchecked lists what that pass could not
// verify without the unreadable file, such as a sandbox name it may define.
type lintMergedResult struct {
	Skipped      bool     `json:"skipped,omitempty"`
	CheckedAlone string   `json:"checked_alone,omitempty"`
	Issues       []string `json:"issues,omitempty"`
	Unchecked    []string `json:"unchecked,omitempty"`
	Note         string   `json:"note,omitempty"`
	Warnings     []string `json:"warnings,omitempty"`
}

// NewLintCommand returns the `cg lint` subcommand. It validates the global and
// project approval rules files without evaluating any command against them,
// reporting every problem in each file rather than stopping at the first.
func NewLintCommand() *cobra.Command {
	opts := &lintOptions{}
	c := &cobra.Command{
		Use:   "lint [flags]",
		Short: "Validate the cg_run approval rules files",
		Long: "Validate the global and project approval rules files for syntax and schema\n" +
			"errors, without evaluating any command against them.\n\n" +
			"Exit codes: 0 both files are valid (or absent), 1 one or more files have\n" +
			"errors or cannot be read, 2 the invocation itself was invalid (bad flags, or\n" +
			"the rules files could not be located).\n\n" +
			"Warnings are reported apart from errors and do not change the exit code. One\n" +
			"warns when more than one project file exists, since only the first one loads.\n\n" +
			"A second pass checks the merged rules for problems that span both files, and is\n" +
			"skipped when either file has errors. When one file cannot be read, as in a\n" +
			"shell that may not read ~/.config, the pass checks the other file alone and\n" +
			"lists what it could not verify.\n\n" +
			"To lint a candidate project file before saving it, pipe it in and pass\n" +
			"--project-config /dev/stdin.\n\n" +
			"The rules reference is the `rules` help topic of cg.",

		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: opts.run,
	}

	c.Flags().StringSliceVar(&opts.ProjectConfig, "project-config", nil,
		"project-specific approval rules files, tried in order (first existing wins; default "+strings.Join(approve.DefaultProjectFiles(), ", ")+"). A relative value joins the project root. An absolute value, or one starting with ~, names that exact file")
	c.Flags().StringVarP(&opts.Output, "output", "o", "text", "output format: text or json")

	return c
}

func (opts *lintOptions) run(cmd *cobra.Command, _ []string) error {
	switch opts.Output {
	case "text", "json":
	default:
		fmt.Fprintf(cmd.ErrOrStderr(), "unsupported --output value: %q (supported: text, json)\n", opts.Output)
		return &model.ExitError{Code: 2}
	}

	global, project, err := approve.Diagnose(approve.LoadOptions{ProjectFiles: opts.ProjectConfig})
	if err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "locating approval rules: %v\n", err)
		return &model.ExitError{Code: 2}
	}

	res := lintResult{
		Global:  lintLayerResultFrom(global),
		Project: lintLayerResultFrom(project),
		Merged:  lintMergedResultFrom(global, project),
	}

	if opts.Output == "json" {
		if err := writeJSON(cmd.OutOrStdout(), res); err != nil {
			return err
		}
	} else {
		writeLintText(cmd.OutOrStdout(), approve.GlobalLayerLabel, res.Global)
		writeLintText(cmd.OutOrStdout(), approve.ProjectLayerLabel, res.Project)
		writeLintMergedText(cmd.OutOrStdout(), res.Merged)
		if res.hasIssues() {
			fmt.Fprintf(cmd.OutOrStdout(), "run `%s` for the rules reference\n", rulesHelpCommand(cmd))
		}
	}

	if res.hasIssues() {
		return &model.ExitError{Code: 1}
	}

	return nil
}

// hasIssues reports whether any layer or the merged pass found an error. A file that could not be
// read counts, since nothing in it was checked.
func (r lintResult) hasIssues() bool {
	return len(r.Global.Issues) > 0 || len(r.Project.Issues) > 0 || len(r.Merged.Issues) > 0 ||
		r.Global.ReadError != "" || r.Project.ReadError != ""
}

// lintLayerResultFrom flattens a layer's diagnosis into its JSON/text shape.
func lintLayerResultFrom(d approve.LayerDiagnosis) lintLayerResult {
	return lintLayerResult{
		Path:      d.Path,
		Present:   d.Present,
		ReadError: strings.Join(unwrapIssues(d.ReadErr), "; "),
		Issues:    unwrapIssues(d.Err),
		Warnings:  approve.WarningMessages(d.Warnings),
	}
}

// lintMergedResultFrom runs the merged pass over both layers.
func lintMergedResultFrom(global, project approve.LayerDiagnosis) lintMergedResult {
	merged := approve.DiagnoseMerged(global, project)
	if merged.Skipped {
		return lintMergedResult{Skipped: true, Note: "skipped: " + merged.SkipReason}
	}

	res := lintMergedResult{
		CheckedAlone: merged.CheckedAlone,
		Issues:       unwrapIssues(merged.Issues),
		Unchecked:    merged.Unchecked,
		Warnings:     approve.WarningMessages(merged.Warnings),
	}

	if merged.CheckedAlone != "" {
		res.Note = "checked the " + merged.CheckedAlone + " layer alone, since the other layer could not be read"
	}

	return res
}

// writeLintMergedText renders the merged pass: its findings, or why it was skipped.
func writeLintMergedText(w io.Writer, r lintMergedResult) {
	if r.Skipped {
		fmt.Fprintf(w, "merged: %s\n", r.Note)
		return
	}

	if len(r.Issues) == 0 && len(r.Unchecked) == 0 && len(r.Warnings) == 0 && r.CheckedAlone == "" {
		fmt.Fprintln(w, "merged: (ok)")
		return
	}

	fmt.Fprintln(w, "merged:")

	if r.Note != "" {
		fmt.Fprintf(w, "  note: %s\n", r.Note)
	}
	for _, issue := range r.Issues {
		fmt.Fprintf(w, "  error: %s\n", issue)
	}
	for _, item := range r.Unchecked {
		fmt.Fprintf(w, "  unchecked: %s\n", item)
	}
	for _, warning := range r.Warnings {
		fmt.Fprintf(w, "  warning: %s\n", warning)
	}
}

// writeLintText renders one layer's lint result as a short human-readable
// report.
func writeLintText(w io.Writer, label string, r lintLayerResult) {
	switch {
	case r.ReadError != "" || len(r.Issues) > 0 || len(r.Warnings) > 0:
		fmt.Fprintf(w, "%s: %s\n", label, r.Path)
		if r.ReadError != "" {
			fmt.Fprintf(w, "  unreadable: %s\n", r.ReadError)
		}
		for _, issue := range r.Issues {
			fmt.Fprintf(w, "  - %s\n", issue)
		}
		for _, warning := range r.Warnings {
			fmt.Fprintf(w, "  warning: %s\n", warning)
		}
	case !r.Present:
		fmt.Fprintf(w, "%s: %s (absent)\n", label, r.Path)
	default:
		fmt.Fprintf(w, "%s: %s (ok)\n", label, r.Path)
	}
}

// unwrapIssues flattens a layer's error into its individual messages. loadLayer
// wraps a read error, or ParseDocument's joined validation errors, in a single
// "path: %w"; unwrapIssues descends past that wrapper so each returned string
// is one problem, without repeating the path the caller already displays as
// the layer header.
func unwrapIssues(err error) []string {
	if err == nil {
		return nil
	}
	if u, ok := err.(interface{ Unwrap() []error }); ok {
		var out []string
		for _, e := range u.Unwrap() {
			out = append(out, unwrapIssues(e)...)
		}
		return out
	}
	if u, ok := err.(interface{ Unwrap() error }); ok {
		return unwrapIssues(u.Unwrap())
	}

	return []string{err.Error()}
}

// rulesHelpCommand names the help topic the way this binary is invoked: `cg help rules`
// standalone, `rt cg help rules` under the multicall binary.
func rulesHelpCommand(cmd *cobra.Command) string {
	return model.RulesHelpCommand(model.CommandInvocation(cmd))
}
