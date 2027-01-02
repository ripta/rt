package approvecmd

import (
	"fmt"

	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/approve"
)

// NewSchemaCommand returns the `cg schema` subcommand. It prints the JSON Schema of the approval
// rules files, and reads none of them.
func NewSchemaCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "schema",
		Short: "Print the JSON Schema of the approval rules files",
		Long: "Print a JSON Schema, draft-07, of the global and project approval rules files.\n" +
			"An editor that reads it can complete keys, show their descriptions, and mark\n" +
			"mistakes.\n\n" +
			"A schema cannot state every rule. Run `cg lint` to check a file in full.\n" +
			"The rules reference is the `rules` help topic of cg.",
		Args: cobra.NoArgs,
		RunE: runSchema,

		SilenceErrors: true,
		SilenceUsage:  true,
	}
}

func runSchema(cmd *cobra.Command, _ []string) error {
	raw, err := approve.RulesSchemaJSON()
	if err != nil {
		return err
	}

	if _, err := cmd.OutOrStdout().Write(raw); err != nil {
		return fmt.Errorf("writing the schema: %w", err)
	}

	return nil
}
