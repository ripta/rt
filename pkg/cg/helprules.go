package cg

import (
	"github.com/spf13/cobra"

	"github.com/ripta/rt"
	"github.com/ripta/rt/pkg/cg/readmesection"
)

const (
	rulesBeginMarker = "<!-- cg-rules:begin -->"
	rulesEndMarker   = "<!-- cg-rules:end -->"
)

// rulesSection returns the part of doc between the rules markers, trimmed. A missing marker, an
// end before its begin, or an empty section is an error, so the help topic never prints nothing.
func rulesSection(doc string) (string, error) {
	return readmesection.Between(doc, rulesBeginMarker, rulesEndMarker, "rules")
}

// newRulesHelpCommand returns the `rules` help topic. It has no run function and no
// subcommands, so cobra lists it under additional help topics and `cg help rules` prints its
// long text. The text is the README's marked section, compiled into the binary, so it needs no
// file or network access at run time.
func newRulesHelpCommand() *cobra.Command {
	long, err := rulesSection(rt.README)
	if err != nil {
		long = "The rules reference is unavailable in this build: " + err.Error()
	}

	return &cobra.Command{
		Use:   "rules",
		Short: "How to write cg approval rules",
		Long:  long,
	}
}
