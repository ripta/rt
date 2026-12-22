package model

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// seedSearchGolden builds a corpus with every record form: a run matching in three places, a pool
// member, a failed-looking escape in output, and a note matching in message and tags.
func seedSearchGolden(t *testing.T) {
	t.Helper()

	t.Setenv("TMPDIR", t.TempDir())
	seedPoolDir(t, "PPPPPP", &PoolManifest{
		ID: "PPPPPP", Commands: [][]string{{"echo", "needle"}}, StartedAt: searchBase,
		Runs: []PoolRunRecord{{Command: 0, RunID: "BBBBBB", Status: PoolRunFinished}},
	})
	seedSearchRun(t, searchRunSeed{
		ID: "AAAAAA", Command: []string{"sh", "-c", "echo needle"}, At: searchBase.Add(-time.Hour),
		Stdout: "a needle\nanother needle\n", Stderr: "\x1b[31mneedle\x1b[0m\ttabbed\n",
	})
	seedSearchRun(t, searchRunSeed{ID: "BBBBBB", Command: []string{"echo", "x"}, At: searchBase, Pool: "PPPPPP", Stdout: "needle\n"})
	seedNote(t, Note{
		ID: "NNNNNN", CreatedAt: searchBase.Add(-30 * time.Minute), Message: "found a needle\nand another",
		Keys: map[string]string{"commit": "needle123", "pr": "7"},
	})
}

func TestSearchCommandTableGolden(t *testing.T) {
	seedSearchGolden(t)

	stdout, stderr, err := runCgSplit("search", "--text", "needle")
	if err != nil {
		t.Fatalf("search: %v (stderr=%q)", err, stderr)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want empty", stderr)
	}
	if strings.Contains(stdout, "\x1b") {
		t.Errorf("table holds a raw ESC byte: %q", stdout)
	}

	assertGolden(t, "search/table.stdout.golden", stdout)
}

func TestSearchCommandJSONGolden(t *testing.T) {
	seedSearchGolden(t)

	stdout, stderr, err := runCgSplit("search", "--text", "needle", "-o", "json", "--limit", "5")
	if err != nil {
		t.Fatalf("search: %v (stderr=%q)", err, stderr)
	}
	if stderr != "" {
		t.Errorf("JSON output must not print the truncation notice, stderr = %q", stderr)
	}

	assertGolden(t, "search/json.stdout.golden", stdout)
}

func TestSearchCommandNoMatchExitsZero(t *testing.T) {
	seedSearchGolden(t)

	stdout, stderr, err := runCgSplit("search", "--text", "absent")
	if err != nil || stderr != "" {
		t.Fatalf("err = %v, stderr = %q; want success", err, stderr)
	}
	if stdout != "KIND   ID   PLACE   COUNT   DETAIL   PREVIEW\n" {
		t.Errorf("stdout = %q, want only the header", stdout)
	}

	stdout, _, err = runCgSplit("search", "--text", "absent", "-o", "json")
	if err != nil || !strings.Contains(stdout, `"records": []`) || !strings.Contains(stdout, `"truncated": false`) {
		t.Errorf("json = %q, err = %v; want empty records and truncated false", stdout, err)
	}
}

type searchUsageTest struct {
	Name string
	Args []string
	Want string
}

var searchUsageTests = []searchUsageTest{
	{Name: "no query", Args: []string{"search"}, Want: "exactly one of text or pattern"},
	{Name: "two queries", Args: []string{"search", "--text", "a", "--pattern", "b"}, Want: "exactly one of text or pattern"},
	{Name: "bad pattern", Args: []string{"search", "--pattern", "("}, Want: "invalid pattern"},
	{Name: "bad state", Args: []string{"search", "--text", "a", "--state", "bogus"}, Want: "invalid --state"},
	{Name: "bad exit code", Args: []string{"search", "--text", "a", "--exit-code", "x"}, Want: "invalid --exit-code"},
	{Name: "bad since", Args: []string{"search", "--text", "a", "--since", "later"}, Want: "invalid --since"},
	{Name: "bad pool", Args: []string{"search", "--text", "a", "--pool", "nope"}, Want: "invalid --pool"},
	{Name: "bad output", Args: []string{"search", "--text", "a", "-o", "wide"}, Want: "invalid --output"},
}

func TestSearchCommandBadFlagsExitTwo(t *testing.T) {
	for _, tt := range searchUsageTests {
		t.Run(tt.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			stdout, stderr, err := runCgSplit(tt.Args...)

			var exitErr *ExitError
			if !errors.As(err, &exitErr) || exitErr.Code != 2 {
				t.Fatalf("err = %v, want exit code 2", err)
			}
			if stdout != "" || !strings.Contains(stderr, tt.Want) {
				t.Errorf("stdout = %q, stderr = %q; want empty stdout and %q on stderr", stdout, stderr, tt.Want)
			}
		})
	}
}

// The default --limit is 20, as in cg ls, and a cut result says so on stderr in the table form only.
func TestSearchCommandDefaultLimitTruncates(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	for i := range 25 {
		id := fmt.Sprintf("R%05d", i)
		seedSearchRun(t, searchRunSeed{ID: id, Command: []string{"needle"}, At: searchBase.Add(time.Duration(i) * time.Minute)})
	}

	stdout, stderr, err := runCgSplit("search", "--text", "needle")
	if err != nil {
		t.Fatalf("search: %v", err)
	}
	if rows := strings.Count(stdout, "\n") - 1; rows != DefaultSearchLimit {
		t.Errorf("table has %d rows, want %d", rows, DefaultSearchLimit)
	}
	if !strings.Contains(stderr, "--limit 20") {
		t.Errorf("stderr = %q, want a notice naming --limit", stderr)
	}

	stdout, stderr, err = runCgSplit("search", "--text", "needle", "--limit", "0")
	if err != nil || stderr != "" || strings.Count(stdout, "\n")-1 != 25 {
		t.Errorf("--limit 0: err = %v, stderr = %q, rows = %d; want all 25 and no notice", err, stderr, strings.Count(stdout, "\n")-1)
	}

	stdout, _, err = runCgSplit("search", "--text", "needle", "-o", "json")
	if err != nil || !strings.Contains(stdout, `"truncated": true`) {
		t.Errorf("json = %q, err = %v; want truncated true", stdout, err)
	}
}

// Captured output reaches the table only through the escaper, and the preview cap holds after
// escaping. Two hundred ESC bytes would be 800 characters if cut before escaping.
func TestSearchTableEscapesAndCapsPreview(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedSearchRun(t, searchRunSeed{
		ID: "AAAAAA", Command: []string{"x"}, At: searchBase,
		Stdout: "needle" + strings.Repeat("\x1b", 200) + "\n",
		Stderr: "needle\x9b\xff" + strings.Repeat("é", 200) + "\n",
	})
	seedNote(t, Note{ID: "NNNNNN", CreatedAt: searchBase.Add(-time.Hour), Message: "needle", Keys: map[string]string{"k\x1b": "v\x07"}})

	stdout, _, err := runCgSplit("search", "--text", "needle")
	if err != nil {
		t.Fatalf("search: %v", err)
	}

	for _, b := range []string{"\x1b", "\x07", "\u009b", "\xff"} {
		if strings.Contains(stdout, b) {
			t.Errorf("table holds raw %q: %q", b, stdout)
		}
	}

	for _, line := range strings.Split(strings.TrimSpace(stdout), "\n")[1:] {
		preview := line[strings.LastIndex(line, "   ")+3:]
		if n := utf8.RuneCountInString(preview); n > SearchPreviewWidth {
			t.Errorf("preview %q has %d characters, want at most %d", preview, n, SearchPreviewWidth)
		}
		if strings.HasSuffix(preview, "…") && strings.HasSuffix(strings.TrimSuffix(preview, "…"), `\x1`) {
			t.Errorf("preview %q was cut inside an escape", preview)
		}
	}

	if !strings.Contains(stdout, `k\x1b=v\x07`) {
		t.Errorf("table = %q, want the tag escaped in the detail column", stdout)
	}
}

func TestEscapeAndCap(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("\x1b", 200)
	got := escapeAndCap(long)
	if n := utf8.RuneCountInString(got); n > SearchPreviewWidth || !strings.HasSuffix(got, "…") {
		t.Errorf("escapeAndCap(200 ESC) has %d characters, want at most %d ending in an ellipsis", n, SearchPreviewWidth)
	}
	if strings.Contains(strings.TrimSuffix(got, "…")[len(got)-8:], "\x1b") {
		t.Errorf("escapeAndCap left a raw ESC: %q", got)
	}

	if got, want := escapeAndCap(strings.Repeat("a", 100)), strings.Repeat("a", 100); got != want {
		t.Errorf("a string of exactly the width was cut: %q", got)
	}
	if got := escapeAndCap(strings.Repeat("a", 101)); utf8.RuneCountInString(got) != SearchPreviewWidth {
		t.Errorf("escapeAndCap(101 chars) = %d characters, want %d", utf8.RuneCountInString(got), SearchPreviewWidth)
	}
}
