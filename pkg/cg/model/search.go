package model

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// Kinds and places of a search record. A run's records go command, stdout, stderr. A note's go
// message, tags.
const (
	SearchKindRun  = "run"
	SearchKindNote = "note"

	SearchPlaceCommand = "command"
	SearchPlaceStdout  = "stdout"
	SearchPlaceStderr  = "stderr"
	SearchPlaceMessage = "message"
	SearchPlaceTags    = "tags"
)

const (
	// DefaultSearchLimit is the --limit default, as in cg ls.
	DefaultSearchLimit = 20

	// SearchPreviewWidth is the widest a preview may be, in characters, with its ellipsis.
	SearchPreviewWidth = 100

	searchEllipsis = "…"
)

// ErrInvalidSearch wraps every problem with the query itself: no query, two queries, or a pattern
// that does not compile.
var ErrInvalidSearch = errors.New("invalid search")

// SearchFilterError reports a filter value that could not be used. Field is the snake_case name
// of the filter.
type SearchFilterError struct {
	Field string
	Err   error
}

func (e *SearchFilterError) Error() string {
	return fmt.Sprintf("invalid %s: %v", e.Field, e.Err)
}

func (e *SearchFilterError) Unwrap() error {
	return e.Err
}

// SearchOptions configures a Search. Exactly one of Text or Pattern must be set. The filters are the
// raw strings a caller received, and Search parses them, so the command and the MCP tool agree.
type SearchOptions struct {
	Text            string
	Pattern         string
	CaseInsensitive bool

	Since     string
	Before    string
	SessionID string
	State     string
	ExitCode  string
	Cwd       string
	Pool      string

	// Limit caps the records returned. Zero or negative means unlimited.
	Limit int

	// Now anchors relative --since and --before values. Zero means the wall clock.
	Now time.Time
}

// SearchRecord is one match. A run yields one record for each place it matched, a note one for its
// message and one for its tags.
//
// Count is the number of matching lines for stdout, stderr, and a note's message, with at least 1
// for the message. For a command it is the number of non-overlapping matches in the form that
// matched. For tags it is the number of matching tags.
type SearchRecord struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Place   string `json:"place"`
	Count   int    `json:"count"`
	Preview string `json:"preview"`

	// Pool is the pool a run belongs to. Keys are a note's tags.
	Pool string            `json:"pool,omitempty"`
	Keys map[string]string `json:"keys,omitempty"`

	// source is the unescaped text the preview came from, so a table can escape and cut it again.
	source string
}

// SearchResult is what Search returns. Truncated means the scan stopped at Limit with something
// left unscanned. More records may or may not exist.
type SearchResult struct {
	Records   []SearchRecord `json:"records"`
	Truncated bool           `json:"truncated"`
}

// searchCandidate is a run or a note, with the timestamp the merge orders by.
type searchCandidate struct {
	at   time.Time
	id   string
	row  *RunRow
	note *Note
}

type searchPlan struct {
	core *grepCore
	root string
}

// Search finds the runs and notes that hold a string, newest first. A run orders by its StartedAt,
// falling back to its directory's mtime, which is what --since tests. A note orders by CreatedAt.
//
// A run's captured stdout and stderr, its command line, and a note's message and tags are searched.
// A narrowing session, state, exit code, cwd, or pool excludes notes, since a note has none of
// those. Search stops reading when ctx is cancelled.
func Search(ctx context.Context, opts SearchOptions) (SearchResult, error) {
	if (opts.Text == "") == (opts.Pattern == "") {
		return SearchResult{}, fmt.Errorf("%w: exactly one of text or pattern must be set", ErrInvalidSearch)
	}

	core, err := newGrepCore(opts.Text, opts.Pattern, opts.CaseInsensitive)
	if err != nil {
		return SearchResult{}, fmt.Errorf("%w: %w", ErrInvalidSearch, err)
	}

	filter, err := opts.runFilter()
	if err != nil {
		return SearchResult{}, err
	}

	var cands []searchCandidate

	rows, err := ListRunRows(filter)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case errors.Is(err, ErrUnknownPool):
		return SearchResult{}, &SearchFilterError{Field: "pool", Err: err}
	case err != nil:
		return SearchResult{}, err
	}

	for i := range rows {
		if rows[i].IsPool() {
			continue
		}

		at, _ := rows[i].FilterStartTime()
		cands = append(cands, searchCandidate{at: at, id: rows[i].ID(), row: &rows[i]})
	}

	if opts.includesNotes() {
		notes, err := readNotes()
		if err != nil {
			return SearchResult{}, err
		}

		for i := range notes {
			if !filter.Time.Match(notes[i].CreatedAt) {
				continue
			}

			cands = append(cands, searchCandidate{at: notes[i].CreatedAt, id: notes[i].ID, note: &notes[i]})
		}
	}

	sort.Slice(cands, func(i, j int) bool {
		if !cands[i].at.Equal(cands[j].at) {
			return cands[i].at.After(cands[j].at)
		}
		return cands[i].id > cands[j].id
	})

	plan := searchPlan{core: core, root: CaptureRoot()}
	res := SearchResult{Records: []SearchRecord{}}

	for _, c := range cands {
		for _, place := range c.places() {
			if err := ctx.Err(); err != nil {
				return SearchResult{}, err
			}

			if opts.Limit > 0 && len(res.Records) >= opts.Limit {
				res.Truncated = true
				return res, nil
			}

			rec, ok, err := plan.scan(ctx, c, place)
			if err != nil {
				return SearchResult{}, err
			}
			if ok {
				res.Records = append(res.Records, rec)
			}
		}
	}

	return res, nil
}

// includesNotes reports whether notes can pass the filters. A note has no session, state, exit code,
// cwd, or pool, so a filter on any of them excludes every note. An unset pool and any narrow nothing.
func (o SearchOptions) includesNotes() bool {
	switch {
	case o.SessionID != "", o.ExitCode != "", o.Cwd != "":
		return false
	case o.State != "" && o.State != RunStateAll:
		return false
	case o.Pool != "" && o.Pool != RunPoolAny:
		return false
	}
	return true
}

// runFilter parses the filters into a RunFilter. An unset pool means any, since search has no pool
// summary row to collapse members behind.
func (o SearchOptions) runFilter() (RunFilter, error) {
	filter := RunFilter{Pool: o.Pool, State: o.State, SessionID: o.SessionID}
	if filter.Pool == "" {
		filter.Pool = RunPoolAny
	}

	if filter.Pool != RunPoolNone && filter.Pool != RunPoolAny && !IsValidRunID(filter.Pool) {
		return RunFilter{}, &SearchFilterError{Field: "pool", Err: fmt.Errorf("%q: want a pool ID, none, or any", o.Pool)}
	}

	switch filter.State {
	case "", RunStateAll, RunStateFinished, RunStateRunning, RunStateFailed, RunStateAbandoned, RunStateUnknown:
	default:
		return RunFilter{}, &SearchFilterError{Field: "state", Err: fmt.Errorf("%q: want all|finished|running|failed|abandoned|unknown", o.State)}
	}

	if o.Cwd != "" {
		f, err := NewCwdFilter(o.Cwd)
		if err != nil {
			return RunFilter{}, &SearchFilterError{Field: "cwd", Err: err}
		}
		filter.Cwd = &f
	}

	if o.ExitCode != "" {
		f, err := ParseExitCodeFilter(o.ExitCode)
		if err != nil {
			return RunFilter{}, &SearchFilterError{Field: "exit_code", Err: err}
		}
		filter.ExitCode = &f
	}

	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}

	var since, before *time.Time
	if o.Since != "" {
		t, err := ParseFilterTime(o.Since, now)
		if err != nil {
			return RunFilter{}, &SearchFilterError{Field: "since", Err: err}
		}
		since = &t
	}
	if o.Before != "" {
		t, err := ParseFilterTime(o.Before, now)
		if err != nil {
			return RunFilter{}, &SearchFilterError{Field: "before", Err: err}
		}
		before = &t
	}

	tr, err := NewTimeRangeFilter(since, before)
	if err != nil {
		return RunFilter{}, &SearchFilterError{Field: "since", Err: err}
	}
	filter.Time = tr

	return filter, nil
}

// places lists, in record order, the places to scan for c. A run that failed to start has a command
// and no output.
func (c searchCandidate) places() []string {
	if c.note != nil {
		places := []string{SearchPlaceMessage}
		if len(c.note.Keys) > 0 {
			places = append(places, SearchPlaceTags)
		}
		return places
	}

	var places []string
	if len(c.row.Command()) > 0 {
		places = append(places, SearchPlaceCommand)
	}
	if c.row.Debug() == nil {
		places = append(places, SearchPlaceStdout, SearchPlaceStderr)
	}
	return places
}

// scan searches one place of one candidate. ok is false when nothing matched.
func (p searchPlan) scan(ctx context.Context, c searchCandidate, place string) (SearchRecord, bool, error) {
	switch place {
	case SearchPlaceCommand:
		rec, ok := p.scanCommand(c)
		return rec, ok, nil
	case SearchPlaceStdout, SearchPlaceStderr:
		return p.scanOutput(ctx, c, place)
	case SearchPlaceMessage:
		rec, ok := p.scanMessage(c.note)
		return rec, ok, nil
	default:
		rec, ok := p.scanTags(c.note)
		return rec, ok, nil
	}
}

// scanCommand matches the command in the form `cg ls` shows, then in the arguments joined by single
// spaces. The first form that matches supplies the count and the preview.
func (p searchPlan) scanCommand(c searchCandidate) (SearchRecord, bool) {
	cmd := c.row.Command()

	forms := []struct {
		matched string
		source  string
	}{
		{matched: formatLsCommand(cmd), source: EscapeArgs(cmd)},
		{matched: strings.Join(cmd, " "), source: strings.Join(cmd, " ")},
	}

	for _, f := range forms {
		if !p.core.match([]byte(f.matched)) {
			continue
		}

		return p.runRecord(c, SearchPlaceCommand, p.core.count([]byte(f.matched)), f.source, escapeAndCap(f.source)), true
	}
	return SearchRecord{}, false
}

// scanOutput counts the matching lines of one captured stream. Two open failures are skipped: a
// stream that is gone, since a run can be pruned mid-scan, and one that is not a regular file, since
// a single planted symlink or FIFO must not fail a search across every run. Any other open or read
// error is returned, so a permission or I/O failure never reads as "no match".
func (p searchPlan) scanOutput(ctx context.Context, c searchCandidate, stream string) (SearchRecord, bool, error) {
	f, err := OpenRunFile(filepath.Join(p.root, c.row.ID(), stream))
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, ErrNotRegularFile) {
		return SearchRecord{}, false, nil
	}
	if err != nil {
		return SearchRecord{}, false, fmt.Errorf("opening %s of %s: %w", stream, c.row.ID(), err)
	}
	defer f.Close()

	var (
		count int
		first []byte
	)

	err = scanLines(f, func(lineNo int64, line []byte) (bool, error) {
		if lineNo%1024 == 0 {
			if err := ctx.Err(); err != nil {
				return true, err
			}
		}

		if p.core.match(line) {
			if count == 0 {
				first = append([]byte(nil), line...)
			}
			count++
		}
		return false, nil
	})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return SearchRecord{}, false, ctxErr
		}
		return SearchRecord{}, false, fmt.Errorf("reading %s of %s: %w", stream, c.row.ID(), err)
	}
	if count == 0 {
		return SearchRecord{}, false, nil
	}

	source := string(first)
	return p.runRecord(c, stream, count, source, capRunes(strings.ToValidUTF8(source, "\uFFFD"))), true, nil
}

func (p searchPlan) runRecord(c searchCandidate, place string, count int, source, preview string) SearchRecord {
	return SearchRecord{
		Kind:    SearchKindRun,
		ID:      c.row.ID(),
		Place:   place,
		Count:   count,
		Preview: preview,
		Pool:    c.row.MemberOf(),
		source:  source,
	}
}

// scanMessage matches a note's whole message, as `cg note grep` does. The count is the number of
// matching lines, and at least 1. The preview is the first matching line. A pattern that spans
// lines can match the message and no single line, and the preview is then the line where the first
// match starts.
func (p searchPlan) scanMessage(n *Note) (SearchRecord, bool) {
	msg := []byte(n.Message)
	if !p.core.match(msg) {
		return SearchRecord{}, false
	}

	lines := strings.Split(n.Message, "\n")

	count := 0
	first := -1
	for i, line := range lines {
		if p.core.match([]byte(line)) {
			if first < 0 {
				first = i
			}
			count++
		}
	}

	if first < 0 {
		first = max(p.core.firstLine(msg), 0)
	}
	count = max(count, 1)

	source := lines[min(first, len(lines)-1)]
	return p.noteRecord(n, SearchPlaceMessage, count, source, capRunes(strings.ToValidUTF8(source, "\uFFFD"))), true
}

// scanTags matches each tag as its value alone and as the key=value text a note's output shows. A
// tag that matches in both forms counts once. The preview is the first matching tag in key order.
func (p searchPlan) scanTags(n *Note) (SearchRecord, bool) {
	keys := make([]string, 0, len(n.Keys))
	for k := range n.Keys {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	count := 0
	first := ""
	for _, k := range keys {
		pair := k + "=" + n.Keys[k]
		if !p.core.match([]byte(n.Keys[k])) && !p.core.match([]byte(pair)) {
			continue
		}

		if count == 0 {
			first = pair
		}
		count++
	}
	if count == 0 {
		return SearchRecord{}, false
	}

	return p.noteRecord(n, SearchPlaceTags, count, first, capRunes(strings.ToValidUTF8(first, "\uFFFD"))), true
}

func (p searchPlan) noteRecord(n *Note, place string, count int, source, preview string) SearchRecord {
	return SearchRecord{
		Kind:    SearchKindNote,
		ID:      n.ID,
		Place:   place,
		Count:   count,
		Preview: preview,
		Keys:    n.Keys,
		source:  source,
	}
}

// capRunes cuts s to SearchPreviewWidth characters, ending in an ellipsis when it cuts.
func capRunes(s string) string {
	if utf8.RuneCountInString(s) <= SearchPreviewWidth {
		return s
	}

	runes := []rune(s)
	return string(runes[:SearchPreviewWidth-1]) + searchEllipsis
}

// escapeAndCap escapes s for a terminal, then cuts it to SearchPreviewWidth characters. It cuts
// between escapes, never inside one, and the ellipsis counts toward the width.
func escapeAndCap(s string) string {
	units := make([]string, 0, SearchPreviewWidth+1)
	width := 0

	for i := 0; i < len(s); {
		_, size := utf8.DecodeRuneInString(s[i:])

		unit := escapeControlChars(s[i : i+size])
		units = append(units, unit)

		width += utf8.RuneCountInString(unit)
		i += size

		if width > SearchPreviewWidth {
			break
		}
	}

	if width <= SearchPreviewWidth {
		return strings.Join(units, "")
	}

	var b strings.Builder
	used := 0
	for _, u := range units {
		w := utf8.RuneCountInString(u)
		if used+w > SearchPreviewWidth-1 {
			break
		}

		b.WriteString(u)
		used += w
	}

	b.WriteString(searchEllipsis)
	return b.String()
}
