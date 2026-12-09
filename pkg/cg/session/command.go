package session

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/readmesection"
)

const (
	hookBeginMarker = "<!-- cg-session-hook:begin -->"
	hookEndMarker   = "<!-- cg-session-hook:end -->"
)

// HookSection returns the part of doc between the hook markers, trimmed. A missing marker, an end
// before its begin, or an empty section is an error, so the command never prints nothing.
func HookSection(doc string) (string, error) {
	return readmesection.Between(doc, hookBeginMarker, hookEndMarker, "hook")
}

type startOptions struct {
	deps StartDeps
}

type hookOptions struct {
	readme string
}

// NewCommand returns `cg session`. The README text is the source of the entry that `cg session hook`
// prints, so the documentation and the command cannot drift.
func NewCommand(readme string) *cobra.Command {
	return newCommand(readme, SystemStartDeps())
}

func newCommand(readme string, deps StartDeps) *cobra.Command {
	c := &cobra.Command{
		Use:   "session",
		Short: "Tie cg mcp servers to the Claude Code session",
		Long: "Commands for Claude Code's SessionStart hook. `cg session hook` prints the hook entry to add\n" +
			"to Claude Code's settings. `cg session start` is the command that entry runs.",

		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: func(cmd *cobra.Command, args []string) error { return cmd.Help() },
	}

	c.AddCommand(newStartCommand(&startOptions{deps: deps}))
	c.AddCommand(newHookCommand(&hookOptions{readme: readme}))

	return c
}

func newStartCommand(opts *startOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "start",
		Short: "Record the Claude Code session (run by the SessionStart hook)",
		Long: "Read a SessionStart payload on stdin and record its session for the Claude Code process that\n" +
			"ran this command. On a `/clear` it also signals every `cg mcp` server under that process.\n" +
			"It prints nothing, because Claude Code adds a SessionStart hook's stdout to the conversation.",

		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: func(cmd *cobra.Command, args []string) error {
			return Start(cmd.InOrStdin(), opts.deps)
		},
	}
}

func newHookCommand(opts *hookOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "hook",
		Short: "Print the SessionStart hook entry to add to Claude Code's settings",
		Long: "Print the hook entry that makes Claude Code run `cg session start`, and the settings array it\n" +
			"belongs in. cg edits no settings file.",

		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,

		RunE: func(cmd *cobra.Command, args []string) error {
			section, err := HookSection(opts.readme)
			if err != nil {
				return fmt.Errorf("the hook entry is unavailable in this build: %w", err)
			}

			_, err = fmt.Fprintln(cmd.OutOrStdout(), section)
			return err
		},
	}
}
