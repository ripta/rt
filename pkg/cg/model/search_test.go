package model

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var searchBase = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type searchRunSeed struct {
	ID      string
	Command []string
	At      time.Time
	Stdout  string
	Stderr  string
	Exit    int
	Cwd     string
	Session string
	Pool    string
}

// seedSearchRun writes a finished run with the given output.
func seedSearchRun(t *testing.T, s searchRunSeed) {
	t.Helper()

	dir := seedRunDir(t, s.ID, &Meta{
		RunInfo:  RunInfo{ID: s.ID, Command: s.Command, StartedAt: s.At, Cwd: s.Cwd, SessionID: s.Session, Pool: s.Pool},
		ExitCode: s.Exit,
	})
	if err := os.WriteFile(filepath.Join(dir, "stdout"), []byte(s.Stdout), 0o644); err != nil {
		t.Fatalf("writing stdout: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stderr"), []byte(s.Stderr), 0o644); err != nil {
		t.Fatalf("writing stderr: %v", err)
	}
}

func runSearch(t *testing.T, opts SearchOptions) SearchResult {
	t.Helper()

	res, err := Search(context.Background(), opts)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	return res
}

// searchSummary renders records as kind:id:place:count, the fields an ordering or count test pins.
func searchSummary(res SearchResult) []string {
	out := make([]string, 0, len(res.Records))
	for _, r := range res.Records {
		out = append(out, fmt.Sprintf("%s:%s:%s:%d", r.Kind, r.ID, r.Place, r.Count))
	}
	return out
}

func assertSummary(t *testing.T, res SearchResult, want ...string) {
	t.Helper()

	got := searchSummary(res)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("records = %v, want %v", got, want)
	}
}

func TestSearchRunPlaces(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{
		ID: "AAAAAA", Command: []string{"sh", "-c", "go test ./..."}, At: searchBase,
		Stdout: "ok pkg\nFAIL go test\nFAIL go test again\n", Stderr: "go test: boom\n",
	})

	res := runSearch(t, SearchOptions{Text: "go test"})

	assertSummary(t, res, "run:AAAAAA:command:1", "run:AAAAAA:stdout:2", "run:AAAAAA:stderr:1")
	if got := res.Records[1].Preview; got != "FAIL go test" {
		t.Errorf("stdout preview = %q, want the first matching line", got)
	}
	if res.Truncated {
		t.Errorf("Truncated = true, want false")
	}
}

type searchCommandTest struct {
	Name    string
	Command []string
	Text    string
	Pattern string
	Want    int
	Preview string
}

var searchCommandTests = []searchCommandTest{
	{Name: "words span arguments", Command: []string{"go", "test", "./..."}, Text: "go test", Want: 1, Preview: "go test ./..."},
	{Name: "pasted from cg ls with quotes", Command: []string{"sh", "-c", "go test ./..."}, Text: "sh -c 'go test ./...'", Want: 1, Preview: "sh -c 'go test ./...'"},
	{Name: "plain join of a quoted argument", Command: []string{"echo", "hello world"}, Text: "echo hello world", Want: 1, Preview: "echo hello world"},
	{Name: "backslash as cg ls shows it", Command: []string{"echo", `a\b`}, Text: `a\\b`, Want: 1, Preview: `echo 'a\\b'`},
	{Name: "newline shown as cg ls shows it", Command: []string{"echo", "a\nb"}, Text: `a\nb`, Want: 1, Preview: `echo 'a\nb'`},
	{Name: "ls form preferred and counted when both match", Command: []string{"echo", "x", "x"}, Text: "x", Want: 2, Preview: "echo x x"},
	{Name: "anchored pattern", Command: []string{"go", "test"}, Pattern: `^go`, Want: 1, Preview: "go test"},
	{Name: "no match", Command: []string{"go", "test"}, Text: "vet", Want: 0},
}

func TestSearchCommandForms(t *testing.T) {
	for _, tt := range searchCommandTests {
		t.Run(tt.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: tt.Command, At: searchBase})

			res := runSearch(t, SearchOptions{Text: tt.Text, Pattern: tt.Pattern})
			if tt.Want == 0 {
				if len(res.Records) != 0 {
					t.Fatalf("records = %v, want none", searchSummary(res))
				}
				return
			}

			if len(res.Records) != 1 || res.Records[0].Place != SearchPlaceCommand {
				t.Fatalf("records = %v, want one command record", searchSummary(res))
			}
			if got := res.Records[0]; got.Count != tt.Want || got.Preview != tt.Preview {
				t.Errorf("record = count %d preview %q, want count %d preview %q", got.Count, got.Preview, tt.Want, tt.Preview)
			}
			if strings.ContainsAny(res.Records[0].Preview, "\n\t") {
				t.Errorf("preview %q is not one line", res.Records[0].Preview)
			}
		})
	}
}

func TestSearchPlainFormPreview(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"echo", "it's\ta\ntest"}, At: searchBase})

	// A typed apostrophe matches only the unquoted join, since cg ls writes it as '\''.
	res := runSearch(t, SearchOptions{Text: "it's"})
	if len(res.Records) != 1 {
		t.Fatalf("records = %v, want one", searchSummary(res))
	}
	if got, want := res.Records[0].Preview, `echo it's\ta\ntest`; got != want {
		t.Errorf("preview = %q, want %q", got, want)
	}
}

func TestSearchFailedStartMatchesCommandOnly(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir := seedRunDir(t, "FA11ED", nil)
	if err := WriteStartDebug(dir, &StartDebug{RunInfo: RunInfo{ID: "FA11ED", Command: []string{"nope", "boom"}, StartedAt: searchBase}, StartError: "not found"}); err != nil {
		t.Fatalf("WriteStartDebug: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stdout"), []byte("boom\n"), 0o644); err != nil {
		t.Fatalf("writing stdout: %v", err)
	}

	assertSummary(t, runSearch(t, SearchOptions{Text: "boom"}), "run:FA11ED:command:1")
}

func TestSearchInFlightRun(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir := seedRunDir(t, "R2NN3N", nil)
	if err := WriteStartInfo(dir, &StartInfo{RunInfo: RunInfo{ID: "R2NN3N", Command: []string{"tail", "-f"}, StartedAt: searchBase}}); err != nil {
		t.Fatalf("WriteStartInfo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stdout"), []byte("partial line"), 0o644); err != nil {
		t.Fatalf("writing stdout: %v", err)
	}

	assertSummary(t, runSearch(t, SearchOptions{Text: "partial"}), "run:R2NN3N:stdout:1")
}

func TestSearchPoolMembersCarryPoolID(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedPoolDir(t, "PPPPPP", &PoolManifest{
		ID: "PPPPPP", Commands: [][]string{{"echo", "needle"}}, StartedAt: searchBase,
		Runs: []PoolRunRecord{{Command: 0, RunID: "AAAAAA", Status: PoolRunFinished}},
	})
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"echo", "needle"}, At: searchBase, Pool: "PPPPPP", Stdout: "needle\n"})
	seedSearchRun(t, searchRunSeed{ID: "SSSSSS", Command: []string{"echo", "needle"}, At: searchBase.Add(-time.Hour)})

	res := runSearch(t, SearchOptions{Text: "needle"})
	assertSummary(t, res, "run:AAAAAA:command:1", "run:AAAAAA:stdout:1", "run:SSSSSS:command:1")
	for _, r := range res.Records[:2] {
		if r.Pool != "PPPPPP" {
			t.Errorf("record %s/%s pool = %q, want PPPPPP", r.ID, r.Place, r.Pool)
		}
	}

	if got := runSearch(t, SearchOptions{Text: "needle", Pool: "none"}); len(got.Records) != 1 || got.Records[0].ID != "SSSSSS" {
		t.Errorf("--pool none records = %v, want SSSSSS only", searchSummary(got))
	}
	if got := runSearch(t, SearchOptions{Text: "needle", Pool: "PPPPPP"}); len(got.Records) != 2 {
		t.Errorf("--pool PPPPPP records = %v, want AAAAAA's two", searchSummary(got))
	}
}

func TestSearchMatchSemantics(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"true"}, At: searchBase, Stdout: "Hello World\nhello\n"})

	assertSummary(t, runSearch(t, SearchOptions{Text: "hello"}), "run:AAAAAA:stdout:1")
	assertSummary(t, runSearch(t, SearchOptions{Text: "hello", CaseInsensitive: true}), "run:AAAAAA:stdout:2")
	assertSummary(t, runSearch(t, SearchOptions{Pattern: `^hello$`}), "run:AAAAAA:stdout:1")
	assertSummary(t, runSearch(t, SearchOptions{Pattern: `^hello`, CaseInsensitive: true}), "run:AAAAAA:stdout:2")
}

func TestSearchInvalidQuery(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	for name, opts := range map[string]SearchOptions{
		"neither":     {},
		"both":        {Text: "a", Pattern: "b"},
		"bad pattern": {Pattern: "("},
	} {
		if _, err := Search(context.Background(), opts); !errors.Is(err, ErrInvalidSearch) {
			t.Errorf("%s: err = %v, want ErrInvalidSearch", name, err)
		}
	}
}

type searchFilterTest struct {
	Name string
	Opts SearchOptions
	Want []string
}

// Three runs and one note, all matching "needle". The note is the newest.
func seedFilterCorpus(t *testing.T) {
	t.Helper()

	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"a"}, At: searchBase.Add(-3 * time.Hour), Stdout: "needle\n", Exit: 0, Cwd: "/work/a", Session: "S1"})
	seedSearchRun(t, searchRunSeed{ID: "BBBBBB", Command: []string{"b"}, At: searchBase.Add(-2 * time.Hour), Stdout: "needle\n", Exit: 1, Cwd: "/work/b", Session: "S2"})
	dir := seedRunDir(t, "CCCCCC", nil)
	if err := WriteStartInfo(dir, &StartInfo{RunInfo: RunInfo{ID: "CCCCCC", Command: []string{"c"}, StartedAt: searchBase.Add(-time.Hour)}}); err != nil {
		t.Fatalf("WriteStartInfo: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stdout"), []byte("needle\n"), 0o644); err != nil {
		t.Fatalf("writing stdout: %v", err)
	}
	seedNote(t, Note{ID: "NNNNNN", CreatedAt: searchBase, Message: "needle"})
}

var searchFilterTests = []searchFilterTest{
	{Name: "unfiltered", Opts: SearchOptions{}, Want: []string{"note:NNNNNN:message:1", "run:CCCCCC:stdout:1", "run:BBBBBB:stdout:1", "run:AAAAAA:stdout:1"}},
	{Name: "state all keeps notes", Opts: SearchOptions{State: "all"}, Want: []string{"note:NNNNNN:message:1", "run:CCCCCC:stdout:1", "run:BBBBBB:stdout:1", "run:AAAAAA:stdout:1"}},
	{Name: "pool any keeps notes", Opts: SearchOptions{Pool: "any"}, Want: []string{"note:NNNNNN:message:1", "run:CCCCCC:stdout:1", "run:BBBBBB:stdout:1", "run:AAAAAA:stdout:1"}},
	{Name: "state running drops notes", Opts: SearchOptions{State: "running"}, Want: []string{"run:CCCCCC:stdout:1"}},
	{Name: "state finished drops notes", Opts: SearchOptions{State: "finished"}, Want: []string{"run:BBBBBB:stdout:1", "run:AAAAAA:stdout:1"}},
	{Name: "exit code drops notes", Opts: SearchOptions{ExitCode: "!=0"}, Want: []string{"run:BBBBBB:stdout:1"}},
	{Name: "session drops notes", Opts: SearchOptions{SessionID: "S1"}, Want: []string{"run:AAAAAA:stdout:1"}},
	{Name: "cwd drops notes", Opts: SearchOptions{Cwd: "/work/b"}, Want: []string{"run:BBBBBB:stdout:1"}},
	{Name: "pool none drops notes", Opts: SearchOptions{Pool: "none"}, Want: []string{"run:CCCCCC:stdout:1", "run:BBBBBB:stdout:1", "run:AAAAAA:stdout:1"}},
	{Name: "since applies to notes and runs", Opts: SearchOptions{Since: "2026-12-01T10:30:00Z"}, Want: []string{"note:NNNNNN:message:1", "run:CCCCCC:stdout:1"}},
	{Name: "before applies to notes and runs", Opts: SearchOptions{Before: "2026-12-01T10:30:00Z"}, Want: []string{"run:BBBBBB:stdout:1", "run:AAAAAA:stdout:1"}},
}

func TestSearchFilters(t *testing.T) {
	for _, tt := range searchFilterTests {
		t.Run(tt.Name, func(t *testing.T) {
			seedFilterCorpus(t)

			tt.Opts.Text = "needle"
			assertSummary(t, runSearch(t, tt.Opts), tt.Want...)
		})
	}
}

type searchFilterErrorTest struct {
	Name  string
	Opts  SearchOptions
	Field string
}

var searchFilterErrorTests = []searchFilterErrorTest{
	{Name: "state", Opts: SearchOptions{State: "bogus"}, Field: "state"},
	{Name: "pool", Opts: SearchOptions{Pool: "not-an-id"}, Field: "pool"},
	{Name: "unknown pool", Opts: SearchOptions{Pool: "ZZZZZZ"}, Field: "pool"},
	{Name: "exit code", Opts: SearchOptions{ExitCode: "x"}, Field: "exit_code"},
	{Name: "since", Opts: SearchOptions{Since: "yesterday-ish"}, Field: "since"},
	{Name: "before", Opts: SearchOptions{Before: "nope"}, Field: "before"},
	{Name: "empty range", Opts: SearchOptions{Since: "2026-12-02", Before: "2026-12-01"}, Field: "since"},
}

func TestSearchFilterErrors(t *testing.T) {
	for _, tt := range searchFilterErrorTests {
		t.Run(tt.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"a"}, At: searchBase})

			tt.Opts.Text = "a"
			_, err := Search(context.Background(), tt.Opts)

			var fe *SearchFilterError
			if !errors.As(err, &fe) || fe.Field != tt.Field {
				t.Errorf("err = %v, want a SearchFilterError for %s", err, tt.Field)
			}
		})
	}
}

func TestSearchRelativeSinceUsesInjectedNow(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"a"}, At: searchBase.Add(-30 * time.Minute)})
	seedSearchRun(t, searchRunSeed{ID: "BBBBBB", Command: []string{"a"}, At: searchBase.Add(-3 * time.Hour)})

	assertSummary(t, runSearch(t, SearchOptions{Text: "a", Since: "1h", Now: searchBase}), "run:AAAAAA:command:1")
}

func TestSearchNoMatchIsEmptyNotNull(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	res := runSearch(t, SearchOptions{Text: "x"})
	if res.Records == nil || len(res.Records) != 0 || res.Truncated {
		t.Errorf("result = %+v, want empty non-nil records and no truncation", res)
	}
}

type searchLimitTest struct {
	Name      string
	Limit     int
	Want      []string
	Truncated bool
}

// Run B (newest) matches in three places and run A in one, so seven records exist across two runs
// and a note.
var searchLimitTests = []searchLimitTest{
	{Name: "limit cuts inside a run", Limit: 2, Want: []string{"run:BBBBBB:command:1", "run:BBBBBB:stdout:1"}, Truncated: true},
	{Name: "limit lands on a run boundary with more after", Limit: 3, Want: []string{"run:BBBBBB:command:1", "run:BBBBBB:stdout:1", "run:BBBBBB:stderr:1"}, Truncated: true},
	{Name: "limit equals the matches on the last candidate", Limit: 5, Want: []string{"run:BBBBBB:command:1", "run:BBBBBB:stdout:1", "run:BBBBBB:stderr:1", "run:AAAAAA:stdout:1", "note:NNNNNN:message:1"}, Truncated: false},
	{Name: "limit above the matches", Limit: 6, Want: []string{"run:BBBBBB:command:1", "run:BBBBBB:stdout:1", "run:BBBBBB:stderr:1", "run:AAAAAA:stdout:1", "note:NNNNNN:message:1"}, Truncated: false},
	{Name: "zero is unlimited", Limit: 0, Want: []string{"run:BBBBBB:command:1", "run:BBBBBB:stdout:1", "run:BBBBBB:stderr:1", "run:AAAAAA:stdout:1", "note:NNNNNN:message:1"}, Truncated: false},
	{Name: "negative is unlimited", Limit: -1, Want: []string{"run:BBBBBB:command:1", "run:BBBBBB:stdout:1", "run:BBBBBB:stderr:1", "run:AAAAAA:stdout:1", "note:NNNNNN:message:1"}, Truncated: false},
}

func TestSearchLimit(t *testing.T) {
	for _, tt := range searchLimitTests {
		t.Run(tt.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			seedSearchRun(t, searchRunSeed{ID: "BBBBBB", Command: []string{"needle"}, At: searchBase, Stdout: "needle\n", Stderr: "needle\n"})
			seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"quiet"}, At: searchBase.Add(-time.Hour), Stdout: "needle\n"})
			seedNote(t, Note{ID: "NNNNNN", CreatedAt: searchBase.Add(-2 * time.Hour), Message: "needle"})

			res := runSearch(t, SearchOptions{Text: "needle", Limit: tt.Limit})
			assertSummary(t, res, tt.Want...)
			if res.Truncated != tt.Truncated {
				t.Errorf("Truncated = %v, want %v", res.Truncated, tt.Truncated)
			}
		})
	}
}

// A scan that stops at the limit with an unscanned place left is truncated, even when nothing in
// that place would have matched.
func TestSearchTruncatedWhenLeftoverWouldNotMatch(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"needle"}, At: searchBase})

	res := runSearch(t, SearchOptions{Text: "needle", Limit: 1})
	assertSummary(t, res, "run:AAAAAA:command:1")
	if !res.Truncated {
		t.Errorf("Truncated = false, want true: the run's stdout and stderr were not read")
	}
}

func TestSearchRunsAndNotesInterleaveNewestFirst(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"x"}, At: searchBase.Add(-2 * time.Hour), Stdout: "needle\n"})
	seedSearchRun(t, searchRunSeed{ID: "CCCCCC", Command: []string{"x"}, At: searchBase, Stdout: "needle\n"})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: searchBase.Add(-time.Hour), Message: "needle"})
	seedNote(t, Note{ID: "DDDDDD", CreatedAt: searchBase.Add(time.Hour), Message: "needle"})

	assertSummary(t, runSearch(t, SearchOptions{Text: "needle"}),
		"note:DDDDDD:message:1", "run:CCCCCC:stdout:1", "note:BBBBBB:message:1", "run:AAAAAA:stdout:1")
}

// A run with no start record orders by its directory's mtime, the timestamp --since tests.
func TestSearchRunWithoutStartOrdersByMtime(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir := seedRunDir(t, "AAAAAA", nil)
	if err := os.WriteFile(filepath.Join(dir, "stdout"), []byte("needle\n"), 0o644); err != nil {
		t.Fatalf("writing stdout: %v", err)
	}
	old := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(dir, old, old); err != nil {
		t.Fatalf("Chtimes: %v", err)
	}

	assertSummary(t, runSearch(t, SearchOptions{Text: "needle", Since: "24h"}))
	assertSummary(t, runSearch(t, SearchOptions{Text: "needle", Since: "72h"}), "run:AAAAAA:stdout:1")
}

func TestSearchNoteMessage(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: searchBase, Message: "first\nneedle one\nplain\nneedle two"})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: searchBase.Add(-time.Hour), Message: "alpha\nbeta"})

	res := runSearch(t, SearchOptions{Text: "needle"})
	assertSummary(t, res, "note:AAAAAA:message:2")
	if res.Records[0].Preview != "needle one" {
		t.Errorf("preview = %q, want the first matching line", res.Records[0].Preview)
	}

	// A pattern that spans a line break matches the whole message and no single line. cg note grep
	// matches it too.
	res = runSearch(t, SearchOptions{Pattern: `alpha\nbeta`})
	assertSummary(t, res, "note:BBBBBB:message:1")
	if res.Records[0].Preview != "alpha" {
		t.Errorf("preview = %q, want the line where the match starts", res.Records[0].Preview)
	}

	notes, err := GrepNotes(GrepNoteOptions{Pattern: `alpha\nbeta`})
	if err != nil || len(notes) != 1 {
		t.Errorf("GrepNotes = %v, %v; want the same note, so parity holds", notes, err)
	}
}

func TestSearchNoteMultilineMatchStartsOnLaterLine(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: searchBase, Message: "one\nTWO\nthree"})

	res := runSearch(t, SearchOptions{Text: "two\nthree", CaseInsensitive: true})
	assertSummary(t, res, "note:AAAAAA:message:1")
	if res.Records[0].Preview != "TWO" {
		t.Errorf("preview = %q, want TWO", res.Records[0].Preview)
	}
}

type searchTagTest struct {
	Name    string
	Opts    SearchOptions
	Want    []string
	Preview string
}

var searchTagNote = Note{
	ID: "AAAAAA", CreatedAt: searchBase, Message: "no match here",
	Keys: map[string]string{"git_commit": "b96db30c4a1f", "pr": "12", "branch": "cg5"},
}

var searchTagTests = []searchTagTest{
	{Name: "value alone, any key", Opts: SearchOptions{Text: "b96db30"}, Want: []string{"note:AAAAAA:tags:1"}, Preview: "git_commit=b96db30c4a1f"},
	{Name: "key name", Opts: SearchOptions{Text: "git_commit"}, Want: []string{"note:AAAAAA:tags:1"}, Preview: "git_commit=b96db30c4a1f"},
	{Name: "pasted key=value", Opts: SearchOptions{Text: "pr=12"}, Want: []string{"note:AAAAAA:tags:1"}, Preview: "pr=12"},
	{Name: "start-anchored pattern on a value", Opts: SearchOptions{Pattern: `^b96db30`}, Want: []string{"note:AAAAAA:tags:1"}, Preview: "git_commit=b96db30c4a1f"},
	{Name: "end-anchored pattern on a value", Opts: SearchOptions{Pattern: `4a1f$`}, Want: []string{"note:AAAAAA:tags:1"}, Preview: "git_commit=b96db30c4a1f"},
	{Name: "end-anchored pattern on a short value", Opts: SearchOptions{Pattern: `^12$`}, Want: []string{"note:AAAAAA:tags:1"}, Preview: "pr=12"},
	{Name: "matches in value and in key=value counts the tag once", Opts: SearchOptions{Pattern: `12`}, Want: []string{"note:AAAAAA:tags:1"}, Preview: "pr=12"},
	{Name: "two tags count two, preview is first in key order", Opts: SearchOptions{Pattern: `[0-9]{2}`}, Want: []string{"note:AAAAAA:tags:2"}, Preview: "git_commit=b96db30c4a1f"},
	{Name: "nothing", Opts: SearchOptions{Text: "absent"}, Want: []string{}},
}

func TestSearchNoteTags(t *testing.T) {
	for _, tt := range searchTagTests {
		t.Run(tt.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			seedNote(t, searchTagNote)

			res := runSearch(t, tt.Opts)
			assertSummary(t, res, tt.Want...)
			if len(res.Records) > 0 {
				if res.Records[0].Preview != tt.Preview {
					t.Errorf("preview = %q, want %q", res.Records[0].Preview, tt.Preview)
				}
				if res.Records[0].Keys["pr"] != "12" {
					t.Errorf("keys = %v, want the note's tags", res.Records[0].Keys)
				}
			}
		})
	}
}

func TestSearchNoteMatchingMessageAndTagsYieldsTwoAdjacentRecords(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: searchBase, Message: "see abc123", Keys: map[string]string{"commit": "abc123"}})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: searchBase.Add(-time.Hour), Message: "see abc123", Keys: map[string]string{"commit": "abc123"}})

	res := runSearch(t, SearchOptions{Text: "abc123"})
	assertSummary(t, res, "note:AAAAAA:message:1", "note:AAAAAA:tags:1", "note:BBBBBB:message:1", "note:BBBBBB:tags:1")

	limited := runSearch(t, SearchOptions{Text: "abc123", Limit: 1})
	assertSummary(t, limited, "note:AAAAAA:message:1")
	if !limited.Truncated {
		t.Errorf("Truncated = false, want true: a note took one of its two slots")
	}
}

func TestSearchPreviewCapAndInvalidUTF8(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{
		ID: "AAAAAA", Command: []string{"x"}, At: searchBase,
		Stdout: "needle " + strings.Repeat("é", 300) + "\n", Stderr: "needle \xff\xfe bad\n",
	})

	res := runSearch(t, SearchOptions{Text: "needle"})
	assertSummary(t, res, "run:AAAAAA:stdout:1", "run:AAAAAA:stderr:1")

	long := res.Records[0].Preview
	if n := utf8.RuneCountInString(long); n != SearchPreviewWidth || !strings.HasSuffix(long, "…") {
		t.Errorf("long preview has %d characters and ends %q, want %d ending in an ellipsis", n, long[len(long)-3:], SearchPreviewWidth)
	}

	bad := res.Records[1].Preview
	if !utf8.ValidString(bad) || bad != "needle \ufffd bad" {
		t.Errorf("invalid-UTF-8 preview = %q, want a valid string with U+FFFD", bad)
	}
}

func TestSearchCancelledStopsReading(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"x"}, At: searchBase, Stdout: "needle\n"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := Search(ctx, SearchOptions{Text: "needle"}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// A planted symlink in place of a stream is skipped, not followed and not fatal.
func TestSearchSkipsUnreadableStream(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("needle\n"), 0o644); err != nil {
		t.Fatalf("writing secret: %v", err)
	}

	dir := seedRunDir(t, "AAAAAA", &Meta{RunInfo: RunInfo{ID: "AAAAAA", Command: []string{"x"}, StartedAt: searchBase}})
	if err := os.Remove(filepath.Join(dir, "stdout")); err != nil {
		t.Fatalf("removing stdout: %v", err)
	}
	if err := os.Symlink(secret, filepath.Join(dir, "stdout")); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	if res := runSearch(t, SearchOptions{Text: "needle"}); len(res.Records) != 0 {
		t.Errorf("records = %v, want none: the symlink must not be followed", searchSummary(res))
	}
}

// A stream that exists but cannot be read is an error, not a missing match. A pruned stream is not.
func TestSearchReturnsOpenErrorsButSkipsMissingStreams(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{ID: "AAAAAA", Command: []string{"x"}, At: searchBase, Stdout: "needle\n"})
	seedSearchRun(t, searchRunSeed{ID: "BBBBBB", Command: []string{"x"}, At: searchBase.Add(-time.Hour), Stdout: "needle\n"})

	if err := os.Remove(filepath.Join(CaptureRoot(), "BBBBBB", "stdout")); err != nil {
		t.Fatalf("removing stdout: %v", err)
	}
	assertSummary(t, runSearch(t, SearchOptions{Text: "needle"}), "run:AAAAAA:stdout:1")

	path := filepath.Join(CaptureRoot(), "AAAAAA", "stdout")
	if err := os.Chmod(path, 0); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	if f, err := os.Open(path); err == nil {
		f.Close()
		t.Skip("file stays readable with mode 0, as when running as root")
	}

	_, err := Search(context.Background(), SearchOptions{Text: "needle"})
	if !errors.Is(err, fs.ErrPermission) || !strings.Contains(err.Error(), "stdout of AAAAAA") {
		t.Errorf("err = %v, want a permission error naming stdout of AAAAAA", err)
	}
}
