package model

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// assertExitCode asserts err is an *ExitError carrying the given code.
func assertExitCode(t *testing.T, err error, want int) {
	t.Helper()
	var exitErr *ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("expected *ExitError, got %T: %v", err, err)
	}
	if exitErr.Code != want {
		t.Errorf("exit code = %d, want %d", exitErr.Code, want)
	}
}

// runCgIn invokes the cg command with a stdin reader and separate stdout/stderr
// buffers, so `cg note add` reading from stdin is deterministic.
func runCgIn(stdin string, args ...string) (stdout, stderr string, err error) {
	var outBuf, errBuf bytes.Buffer
	cmd := newTestRoot()
	cmd.SetIn(strings.NewReader(stdin))
	cmd.SetOut(&outBuf)
	cmd.SetErr(&errBuf)
	cmd.SetArgs(args)
	err = cmd.Execute()
	return outBuf.String(), errBuf.String(), err
}

func TestNoteAddThenLs(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	stdout, _, err := runCgSplit("note", "add", "-k", "run=4KQ2ZP", "baseline green")
	if err != nil {
		t.Fatalf("note add: %v", err)
	}
	id := strings.TrimSpace(stdout)
	if !IsValidRunID(id) {
		t.Fatalf("add printed %q, want a valid note ID", id)
	}

	lsOut, _, err := runCgSplit("note", "ls")
	if err != nil {
		t.Fatalf("note ls: %v", err)
	}
	if !strings.Contains(lsOut, id) {
		t.Errorf("ls output %q missing ID %q", lsOut, id)
	}
	if !strings.Contains(lsOut, "run=4KQ2ZP") {
		t.Errorf("ls output %q missing key tag", lsOut)
	}
	if !strings.Contains(lsOut, "  baseline green") {
		t.Errorf("ls output %q missing indented message", lsOut)
	}
}

func TestNoteAddFromStdin(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	stdout, _, err := runCgIn("piped message\n", "note", "add")
	if err != nil {
		t.Fatalf("note add: %v", err)
	}
	id := strings.TrimSpace(stdout)
	if !IsValidRunID(id) {
		t.Fatalf("add printed %q, want a valid note ID", id)
	}

	notes, err := ListNotes(ListNoteOptions{})
	if err != nil {
		t.Fatalf("ListNotes: %v", err)
	}
	if len(notes) != 1 || notes[0].Message != "piped message" {
		t.Errorf("stored notes = %+v, want one note with trimmed message", notes)
	}
}

func TestNoteAddEmptyMessageExit2(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, stderr, err := runCgIn("", "note", "add")
	assertExitCode(t, err, 2)
	if !strings.Contains(stderr, "must not be empty") {
		t.Errorf("stderr = %q, want empty-message error", stderr)
	}
}

func TestNoteAddBareKeyNoValue(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	if _, _, err := runCgSplit("note", "add", "-k", "flag", "tagged"); err != nil {
		t.Fatalf("note add: %v", err)
	}
	notes, err := ListNotes(ListNoteOptions{})
	if err != nil {
		t.Fatalf("ListNotes: %v", err)
	}
	if len(notes) != 1 {
		t.Fatalf("len(notes) = %d, want 1", len(notes))
	}
	if v, ok := notes[0].Keys["flag"]; !ok || v != "" {
		t.Errorf("Keys[flag] = %q, ok=%v; want empty value present", v, ok)
	}
}

func TestNoteLsJSON(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: base, Message: "first"})

	stdout, _, err := runCgSplit("note", "ls", "--json")
	if err != nil {
		t.Fatalf("note ls --json: %v", err)
	}
	var res noteListResult
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("unmarshal %q: %v", stdout, err)
	}
	if len(res.Notes) != 1 || res.Notes[0].ID != "AAAAAA" {
		t.Errorf("notes = %+v, want one note AAAAAA", res.Notes)
	}
}

func TestNoteLsNewestFirst(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: base, Message: "oldest"})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: base.Add(time.Minute), Message: "middle"})
	seedNote(t, Note{ID: "CCCCCC", CreatedAt: base.Add(2 * time.Minute), Message: "newest"})

	stdout, _, err := runCgSplit("note", "ls")
	if err != nil {
		t.Fatalf("note ls: %v", err)
	}
	if strings.Index(stdout, "newest") > strings.Index(stdout, "oldest") {
		t.Errorf("ls output not newest-first:\n%s", stdout)
	}
}

func TestNoteLsKeyExistenceFilter(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: base, Keys: map[string]string{"run": "4KQ2ZP"}, Message: "has run"})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: base.Add(time.Minute), Keys: map[string]string{"env": "ci"}, Message: "no run"})

	stdout, _, err := runCgSplit("note", "ls", "-k", "run")
	if err != nil {
		t.Fatalf("note ls -k run: %v", err)
	}
	if !strings.Contains(stdout, "has run") || strings.Contains(stdout, "no run") {
		t.Errorf("ls -k run output = %q, want only 'has run'", stdout)
	}
}

func TestNoteLsKeyValueFilter(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: base, Keys: map[string]string{"run": "4KQ2ZP"}, Message: "match"})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: base.Add(time.Minute), Keys: map[string]string{"run": "ZZZZZZ"}, Message: "other"})

	stdout, _, err := runCgSplit("note", "ls", "-k", "run=4KQ2ZP")
	if err != nil {
		t.Fatalf("note ls -k run=4KQ2ZP: %v", err)
	}
	if !strings.Contains(stdout, "match") || strings.Contains(stdout, "other") {
		t.Errorf("ls -k run=4KQ2ZP output = %q, want only 'match'", stdout)
	}
}

func TestNoteLsLimit(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: base, Message: "one"})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: base.Add(time.Minute), Message: "two"})
	seedNote(t, Note{ID: "CCCCCC", CreatedAt: base.Add(2 * time.Minute), Message: "three"})

	stdout, _, err := runCgSplit("note", "ls", "-n", "1")
	if err != nil {
		t.Fatalf("note ls -n 1: %v", err)
	}
	if !strings.Contains(stdout, "three") || strings.Contains(stdout, "two") {
		t.Errorf("ls -n 1 output = %q, want only newest note 'three'", stdout)
	}
}

func TestNoteGrepText(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: base, Message: "baseline suite is green"})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: base.Add(time.Minute), Message: "migration pending"})

	stdout, _, err := runCgSplit("note", "grep", "--text", "green")
	if err != nil {
		t.Fatalf("note grep --text green: %v", err)
	}
	if !strings.Contains(stdout, "baseline suite is green") || strings.Contains(stdout, "migration") {
		t.Errorf("grep output = %q, want only the green note", stdout)
	}
}

func TestNoteGrepPatternJSON(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, Note{ID: "AAAAAA", CreatedAt: base, Message: "run 4KQ2ZP is slow"})
	seedNote(t, Note{ID: "BBBBBB", CreatedAt: base.Add(time.Minute), Message: "run ZZ11YY is fast"})

	stdout, _, err := runCgSplit("note", "grep", "--pattern", `run \w+ is`, "--json")
	if err != nil {
		t.Fatalf("note grep --pattern --json: %v", err)
	}
	var res noteListResult
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("unmarshal %q: %v", stdout, err)
	}
	if len(res.Notes) != 2 || res.Notes[0].ID != "BBBBBB" {
		t.Errorf("notes = %+v, want two matches newest-first", res.Notes)
	}
}

func TestNoteGrepIgnoreCase(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	seedNote(t, Note{ID: "AAAAAA", CreatedAt: time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC), Message: "Migration DONE"})

	sensitive, _, err := runCgSplit("note", "grep", "--text", "migration")
	if err != nil {
		t.Fatalf("note grep sensitive: %v", err)
	}
	if strings.Contains(sensitive, "Migration") {
		t.Errorf("case-sensitive grep matched, output = %q", sensitive)
	}

	insensitive, _, err := runCgSplit("note", "grep", "--text", "migration", "-i")
	if err != nil {
		t.Fatalf("note grep -i: %v", err)
	}
	if !strings.Contains(insensitive, "Migration DONE") {
		t.Errorf("case-insensitive grep missed note, output = %q", insensitive)
	}
}

func TestNoteGrepRequiresExactlyOneQuery(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, _, neither := runCgSplit("note", "grep")
	assertExitCode(t, neither, 2)

	_, _, both := runCgSplit("note", "grep", "--text", "a", "--pattern", "b")
	assertExitCode(t, both, 2)
}

func TestNoteRm(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	seedNote(t, Note{ID: "AAAAAA", CreatedAt: time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC), Message: "temporary"})

	stdout, _, err := runCgSplit("note", "rm", "AAAAAA")
	if err != nil {
		t.Fatalf("note rm: %v", err)
	}
	if strings.TrimSpace(stdout) != "AAAAAA" {
		t.Errorf("rm stdout = %q, want AAAAAA", stdout)
	}

	notes, err := ListNotes(ListNoteOptions{})
	if err != nil {
		t.Fatalf("ListNotes: %v", err)
	}
	if len(notes) != 0 {
		t.Errorf("len(notes) = %d after rm, want 0", len(notes))
	}
}

func TestNoteRmUnknownIDExit1(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, stderr, err := runCgSplit("note", "rm", "ZZZZZZ")
	assertExitCode(t, err, 1)
	if !strings.Contains(stderr, "unknown note id: ZZZZZZ") {
		t.Errorf("stderr = %q, want unknown-id message", stderr)
	}
}

func TestNoteRmInvalidIDExit2(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, stderr, err := runCgSplit("note", "rm", "../evil")
	assertExitCode(t, err, 2)
	if !strings.Contains(stderr, "invalid note id") {
		t.Errorf("stderr = %q, want invalid-id message", stderr)
	}
}

func TestNoteLsValueAloneFilter(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedDriftedNotes(t)

	stdout, _, err := runCgSplit("note", "ls", "--json", "-k", "="+noteCommitB96)
	if err != nil {
		t.Fatalf("note ls -k =value: %v", err)
	}

	var res noteListResult
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("unmarshal %q: %v", stdout, err)
	}
	if got := noteIDs(res.Notes); got != "BBBBBB,AAAAAA" {
		t.Errorf("ls -k =value = %q, want BBBBBB,AAAAAA", got)
	}
}

type noteLsFilterTest struct {
	name string
	args []string
	want string
}

var noteLsFilterTests = []noteLsFilterTest{
	{name: "value alone is exact", args: []string{"-k", "=12"}, want: "DDDDDD"},
	{name: "prefix alone", args: []string{"--value-prefix", "b96db30"}, want: "BBBBBB,AAAAAA"},
	{name: "prefix under a key", args: []string{"-k", "commit", "--value-prefix", "b96db30"}, want: "AAAAAA"},
}

func TestNoteLsValueFilters(t *testing.T) {
	for _, tt := range noteLsFilterTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			seedDriftedNotes(t)

			stdout, _, err := runCgSplit(append([]string{"note", "ls", "--json"}, tt.args...)...)
			if err != nil {
				t.Fatalf("note ls %v: %v", tt.args, err)
			}

			var res noteListResult
			if err := json.Unmarshal([]byte(stdout), &res); err != nil {
				t.Fatalf("unmarshal %q: %v", stdout, err)
			}
			if got := noteIDs(res.Notes); got != tt.want {
				t.Errorf("note ls %v = %q, want %q", tt.args, got, tt.want)
			}
		})
	}
}

type noteLsUsageTest struct {
	name       string
	args       []string
	wantStderr string
}

var noteLsUsageTests = []noteLsUsageTest{
	{name: "exact value with a prefix", args: []string{"-k", "pr=12", "--value-prefix", "1"}, wantStderr: "not both"},
	{name: "empty prefix", args: []string{"--value-prefix", ""}, wantStderr: "must not be empty"},
}

func TestNoteLsValueFilterUsageErrors(t *testing.T) {
	for _, tt := range noteLsUsageTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			seedDriftedNotes(t)

			stdout, stderr, err := runCgSplit(append([]string{"note", "ls"}, tt.args...)...)
			assertExitCode(t, err, 2)
			if !strings.Contains(stderr, tt.wantStderr) {
				t.Errorf("stderr = %q, want it to contain %q", stderr, tt.wantStderr)
			}
			if stdout != "" {
				t.Errorf("stdout = %q, want no notes on a usage error", stdout)
			}
		})
	}
}

func TestNoteKeys(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	stdout, _, err := runCgSplit("note", "keys")
	if err != nil {
		t.Fatalf("note keys on an empty store: %v", err)
	}
	if stdout != "" {
		t.Errorf("note keys on an empty store = %q, want nothing", stdout)
	}

	seedDriftedNotes(t)

	stdout, _, err = runCgSplit("note", "keys")
	if err != nil {
		t.Fatalf("note keys: %v", err)
	}
	if want := "NOTES  KEY\n    2  commit\n    2  pr\n    1  git_commit\n"; stdout != want {
		t.Errorf("note keys =\n%s\nwant\n%s", stdout, want)
	}

	stdout, _, err = runCgSplit("note", "keys", "--json")
	if err != nil {
		t.Fatalf("note keys --json: %v", err)
	}

	var res noteKeysResult
	if err := json.Unmarshal([]byte(stdout), &res); err != nil {
		t.Fatalf("unmarshal %q: %v", stdout, err)
	}
	if len(res.Keys) != 3 || res.Keys[0] != (NoteKeyCount{Key: "commit", Notes: 2}) {
		t.Errorf("note keys --json = %+v, want three keys led by commit", res.Keys)
	}
}

// TestNoteAddReportsNewKey proves the writer learns of a new key on stderr, while stdout stays the
// bare ID that scripts read.
func TestNoteAddReportsNewKey(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedDriftedNotes(t)

	stdout, stderr, err := runCgSplit("note", "add", "-k", "sha="+noteCommitB96, "drifted")
	if err != nil {
		t.Fatalf("note add: %v", err)
	}

	id := strings.TrimSpace(stdout)
	if !IsValidRunID(id) {
		t.Fatalf("add printed %q, want only a note ID", stdout)
	}
	if want := "note " + id + ": no other note carries the key \"sha\". Keys in use: commit (2), pr (2), git_commit (1). Run `cg note keys` for the full list.\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}

	_, stderr, err = runCgSplit("note", "add", "-k", "commit="+noteCommitF9B, "known key")
	if err != nil {
		t.Fatalf("note add: %v", err)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want nothing for a key in use", stderr)
	}
}

func TestNoteAddJSONCarriesNewKeys(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedDriftedNotes(t)

	stdout, stderr, err := runCgSplit("note", "add", "--json", "-k", "sha=x", "drifted")
	if err != nil {
		t.Fatalf("note add --json: %v", err)
	}
	if stderr != "" {
		t.Errorf("stderr = %q, want the report in the JSON only", stderr)
	}

	var added AddedNote
	if err := json.Unmarshal([]byte(stdout), &added); err != nil {
		t.Fatalf("unmarshal %q: %v", stdout, err)
	}
	if !IsValidRunID(added.ID) || len(added.NewKeys) != 1 || added.NewKeys[0] != "sha" || len(added.KeysInUse) != 3 {
		t.Errorf("note add --json = %+v, want an ID, new key sha, and three keys in use", added)
	}
}

type noteHelpTest struct {
	name string
	args []string
}

var noteHelpTests = []noteHelpTest{
	{name: "note", args: []string{"note", "--help"}},
	{name: "note add", args: []string{"note", "add", "--help"}},
	{name: "note keys", args: []string{"note", "keys", "--help"}},
}

func TestNoteHelpNamesRecommendedKeys(t *testing.T) {
	for _, tt := range noteHelpTests {
		t.Run(tt.name, func(t *testing.T) {
			stdout, _, err := runCgSplit(tt.args...)
			if err != nil {
				t.Fatalf("%v: %v", tt.args, err)
			}
			if !strings.Contains(stdout, NoteKeyGuidance) {
				t.Errorf("%v help does not carry the recommended keys:\n%s", tt.args, stdout)
			}
		})
	}
}
