package model

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
)

const (
	searchOutputTable = "table"
	searchOutputJSON  = "json"
)

const searchLong = `Find the runs and notes that hold a string. One call searches every run's captured stdout and
stderr, every run's command line, and every note's message and tags. Supply exactly one of --text (fixed
string) or --pattern (RE2 regex). Runs in flight are searched as cg grep searches them. Use cg grep with a
run ID to see every match in one run.

The result has one record for each place that matched, never the matching lines. A record names the run
or note, the place it matched, a count, and a preview. The preview is the first match, on one line, cut
to 100 characters with an ellipsis. A run yields up to three records, in the order command, stdout,
stderr. A note yields up to two, in the order message, tags. Records from one run or note stay together.

What the count counts:

  stdout, stderr   the lines that match, as cg grep counts them
  command          the non-overlapping matches in the form that matched
  message          the lines of the message that match, and at least 1
  tags             the tags that match

A command matches in two forms. The first is the text cg ls shows, with each argument shell-quoted. The
second is the arguments joined by single spaces. When both match, the cg ls form supplies the count and the
preview. A note's message matches when cg note grep would match it. A tag matches as its value alone, or as
the key=value text that a note's output shows.

Records are ordered newest first, merged across runs and notes. A run is ordered by its start time, or by
its directory's modification time when no start time was recorded. A note is ordered by its creation time.
Search has no default time bound, so a search with no --since reads every run and note.

--limit counts records, not runs. One run can take up to three slots, and one note up to two. Search stops
reading when it has that many records. truncated means the scan stopped at --limit with something left
unscanned, so more records may or may not exist. When --limit cuts in the middle of a run's records, the
last run is partial. 0 or a negative --limit means unlimited.

The filters are the ones cg ls has, and they test each pool member's own fields. An unset --pool means any.
A pool has no record of its own, and each member's records carry the pool ID. A note has no session, state,
exit code, working directory, or pool, so a narrowing --session-id, --state, --exit-code, --cwd, or --pool
returns no notes. --pool none counts as narrowing. --since, --before, and --limit apply to notes.

A stream that is gone, because its run was pruned mid-scan, and a stream that is not a regular file, such as
a symlink, are skipped. Any other failure to open or read a stream ends the search with an error.`

// searchOptions holds flags for the `cg search` subcommand.
type searchOptions struct {
	Text            string
	Pattern         string
	CaseInsensitive bool
	Since           string
	Before          string
	SessionID       string
	State           string
	ExitCode        string
	Cwd             string
	Pool            string
	Limit           int
	Output          string
}

// NewSearchCommand returns the `cg search` subcommand. It finds the runs and notes that hold a string.
func NewSearchCommand() *cobra.Command {
	opts := &searchOptions{}
	c := &cobra.Command{
		Use:           "search",
		Short:         "Find the runs and notes that hold a string",
		Long:          searchLong,
		Args:          cobra.NoArgs,
		SilenceErrors: true,
		SilenceUsage:  true,
		RunE:          opts.run,
	}

	c.Flags().StringVar(&opts.Text, "text", "", "fixed-string substring to match (mutually exclusive with --pattern)")
	c.Flags().StringVar(&opts.Pattern, "pattern", "", "RE2 regular expression to match (mutually exclusive with --text)")
	c.Flags().BoolVarP(&opts.CaseInsensitive, "ignore-case", "i", false, "fold case when matching")
	c.Flags().StringVar(&opts.Since, "since", "", "only search runs started, and notes created, at or after TIME: a duration ago (e.g. 4h, 7d), an RFC3339 timestamp, or a YYYY-MM-DD date")
	c.Flags().StringVar(&opts.Before, "before", "", "only search runs started, and notes created, strictly before TIME, same grammar as --since")
	c.Flags().StringVar(&opts.SessionID, "session-id", "", "only search runs tagged with this cg mcp `session-id`; returns no notes")
	c.Flags().StringVar(&opts.State, "state", RunStateAll, "state filter: all|finished|running|failed|abandoned|unknown; anything but all returns no notes")
	c.Flags().StringVar(&opts.ExitCode, "exit-code", "", "filter finished runs by exit code: N (equals), !=N, >=N, >N, <N, or <=N; returns no notes")
	c.Flags().StringVar(&opts.Cwd, "cwd", "", "only search runs whose recorded working directory matches `DIR`; returns no notes")
	c.Flags().StringVar(&opts.Pool, "pool", "", "set to a `pool-id` to search that pool's members, none for standalone runs only, or any (the default) for every run; a pool ID or none returns no notes")
	c.Flags().IntVarP(&opts.Limit, "limit", "n", DefaultSearchLimit, "maximum number of records to return; 0 or negative means unlimited")
	c.Flags().StringVarP(&opts.Output, "output", "o", searchOutputTable, "output format: table or json")

	return c
}

func (opts *searchOptions) run(cmd *cobra.Command, args []string) error {
	switch opts.Output {
	case searchOutputTable, searchOutputJSON:
	default:
		fmt.Fprintf(cmd.ErrOrStderr(), "invalid --output %q: want table|json\n", opts.Output)
		return &ExitError{Code: 2}
	}

	res, err := Search(cmd.Context(), SearchOptions{
		Text:            opts.Text,
		Pattern:         opts.Pattern,
		CaseInsensitive: opts.CaseInsensitive,
		Since:           opts.Since,
		Before:          opts.Before,
		SessionID:       opts.SessionID,
		State:           opts.State,
		ExitCode:        opts.ExitCode,
		Cwd:             opts.Cwd,
		Pool:            opts.Pool,
		Limit:           opts.Limit,
	})

	var filterErr *SearchFilterError
	if errors.As(err, &filterErr) {
		fmt.Fprintf(cmd.ErrOrStderr(), "invalid --%s: %v\n", strings.ReplaceAll(filterErr.Field, "_", "-"), filterErr.Err)
		return &ExitError{Code: 2}
	}
	if errors.Is(err, ErrInvalidSearch) {
		fmt.Fprintln(cmd.ErrOrStderr(), err)
		return &ExitError{Code: 2}
	}
	if err != nil {
		return err
	}

	if opts.Output == searchOutputJSON {
		if err := writeJSON(cmd.OutOrStdout(), res); err != nil {
			return err
		}
	} else if err := writeSearchTable(cmd.OutOrStdout(), res.Records); err != nil {
		return err
	}

	if res.Truncated && opts.Output == searchOutputTable {
		fmt.Fprintf(cmd.ErrOrStderr(), "cg search: stopped at --limit %d; more records may exist. Raise --limit, or pass 0 for no limit.\n", opts.Limit)
	}
	return nil
}

// writeSearchTable renders records as a table. A run's row carries its pool, if any, in the DETAIL
// column, and a note's carries its tags. Every cell drawn from stored data is escaped, so captured
// output cannot write escape sequences to the terminal.
func writeSearchTable(w io.Writer, records []SearchRecord) error {
	tw := tabwriter.NewWriter(w, 0, 0, 3, ' ', 0)
	fmt.Fprintln(tw, "KIND\tID\tPLACE\tCOUNT\tDETAIL\tPREVIEW")

	for _, r := range records {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\t%s\n",
			escapeControlChars(r.Kind),
			escapeControlChars(r.ID),
			escapeControlChars(r.Place),
			r.Count,
			searchDetail(r),
			escapeAndCap(r.source),
		)
	}

	return tw.Flush()
}

func searchDetail(r SearchRecord) string {
	var detail string

	switch {
	case r.Kind == SearchKindRun && r.Pool != "":
		detail = "pool=" + r.Pool
	case r.Kind == SearchKindNote && len(r.Keys) > 0:
		detail = strings.Join(noteKeyPairs(r.Keys), " ")
	}

	if detail == "" {
		return "-"
	}
	return escapeControlChars(detail)
}
