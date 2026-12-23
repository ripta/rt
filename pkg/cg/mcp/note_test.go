package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ripta/rt/pkg/cg/model"
)

// seedNote writes a note JSON file directly under model.NotesRoot with a controlled
// ID and created_at, so ordering tests do not depend on wall-clock resolution.
func seedNote(t *testing.T, id string, createdAt time.Time, keys map[string]string, message string) {
	t.Helper()
	root := model.NotesRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir notes root: %v", err)
	}
	n := model.Note{ID: id, CreatedAt: createdAt, Keys: keys, Message: message}
	data, err := json.MarshalIndent(&n, "", "  ")
	if err != nil {
		t.Fatalf("marshal note: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, id+".json"), data, 0o644); err != nil {
		t.Fatalf("write note %s: %v", id, err)
	}
}

func noteAdd(t *testing.T, in noteAddInput) noteAddOutput {
	t.Helper()
	_, out, err := handleNoteAdd(context.Background(), nil, in)
	if err != nil {
		t.Fatalf("handleNoteAdd: %v", err)
	}
	return out
}

func noteList(t *testing.T, in noteListInput) noteListOutput {
	t.Helper()
	_, out, err := handleNoteList(context.Background(), nil, in)
	if err != nil {
		t.Fatalf("handleNoteList: %v", err)
	}
	return out
}

func TestHandleNoteAddThenList(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	added := noteAdd(t, noteAddInput{Message: "baseline suite is green", Keys: map[string]string{"run": "4KQ2ZP"}})
	if !model.IsValidRunID(added.ID) {
		t.Errorf("added ID %q is not a valid Crockford ID", added.ID)
	}
	if added.Message != "baseline suite is green" {
		t.Errorf("Message = %q, want %q", added.Message, "baseline suite is green")
	}
	if added.Keys["run"] != "4KQ2ZP" {
		t.Errorf("Keys[run] = %q, want 4KQ2ZP", added.Keys["run"])
	}

	out := noteList(t, noteListInput{})
	if len(out.Notes) != 1 {
		t.Fatalf("len(notes) = %d, want 1", len(out.Notes))
	}
	if out.Notes[0].ID != added.ID {
		t.Errorf("listed ID = %q, want %q", out.Notes[0].ID, added.ID)
	}
}

func TestHandleNoteAddEmptyMessage(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, _, err := handleNoteAdd(context.Background(), nil, noteAddInput{Message: ""})
	if err == nil {
		t.Fatalf("expected error for empty message")
	}
}

func TestHandleNoteListNewestFirst(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, "AAAAAA", base, nil, "oldest")
	seedNote(t, "BBBBBB", base.Add(time.Minute), nil, "middle")
	seedNote(t, "CCCCCC", base.Add(2*time.Minute), nil, "newest")

	out := noteList(t, noteListInput{})
	if len(out.Notes) != 3 {
		t.Fatalf("len(notes) = %d, want 3", len(out.Notes))
	}
	want := []string{"newest", "middle", "oldest"}
	for i, w := range want {
		if out.Notes[i].Message != w {
			t.Errorf("notes[%d].Message = %q, want %q", i, out.Notes[i].Message, w)
		}
	}
}

func TestHandleNoteListKeyExistenceFilter(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, "AAAAAA", base, map[string]string{"run": "4KQ2ZP"}, "has run")
	seedNote(t, "BBBBBB", base.Add(time.Minute), map[string]string{"env": "ci"}, "no run")

	out := noteList(t, noteListInput{Key: "run"})
	if len(out.Notes) != 1 {
		t.Fatalf("len(notes) = %d, want 1", len(out.Notes))
	}
	if out.Notes[0].Message != "has run" {
		t.Errorf("Message = %q, want %q", out.Notes[0].Message, "has run")
	}
}

func TestHandleNoteListKeyValueFilter(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, "AAAAAA", base, map[string]string{"run": "4KQ2ZP"}, "match")
	seedNote(t, "BBBBBB", base.Add(time.Minute), map[string]string{"run": "ZZZZZZ"}, "other")

	want := "4KQ2ZP"
	out := noteList(t, noteListInput{Key: "run", Value: &want})
	if len(out.Notes) != 1 {
		t.Fatalf("len(notes) = %d, want 1", len(out.Notes))
	}
	if out.Notes[0].Message != "match" {
		t.Errorf("Message = %q, want %q", out.Notes[0].Message, "match")
	}
}

func TestHandleNoteListEmptyValueMatches(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, "AAAAAA", base, map[string]string{"flag": ""}, "empty value")
	seedNote(t, "BBBBBB", base.Add(time.Minute), map[string]string{"flag": "set"}, "set value")

	empty := ""
	out := noteList(t, noteListInput{Key: "flag", Value: &empty})
	if len(out.Notes) != 1 {
		t.Fatalf("len(notes) = %d, want 1", len(out.Notes))
	}
	if out.Notes[0].Message != "empty value" {
		t.Errorf("Message = %q, want %q", out.Notes[0].Message, "empty value")
	}
}

func TestHandleNoteListDefaultLimit(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 25; i++ {
		id := fmt.Sprintf("A%05d", i)
		seedNote(t, id, base.Add(time.Duration(i)*time.Minute), nil, id)
	}

	out := noteList(t, noteListInput{})
	if len(out.Notes) != defaultListLimit {
		t.Fatalf("len(notes) = %d, want %d", len(out.Notes), defaultListLimit)
	}
}

func TestHandleNoteListExplicitLimit(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("A%05d", i)
		seedNote(t, id, base.Add(time.Duration(i)*time.Minute), nil, id)
	}

	out := noteList(t, noteListInput{Limit: 3})
	if len(out.Notes) != 3 {
		t.Fatalf("len(notes) = %d, want 3", len(out.Notes))
	}
}

func TestHandleNoteListEmptyStore(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	out := noteList(t, noteListInput{})
	if out.Notes == nil {
		t.Errorf("Notes = nil, want empty slice")
	}
	if len(out.Notes) != 0 {
		t.Errorf("len(notes) = %d, want 0", len(out.Notes))
	}
}

func TestHandleNoteDelete(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	added := noteAdd(t, noteAddInput{Message: "temporary"})

	_, out, err := handleNoteDelete(context.Background(), nil, noteDeleteInput{ID: added.ID})
	if err != nil {
		t.Fatalf("handleNoteDelete: %v", err)
	}
	if !out.Deleted || out.ID != added.ID {
		t.Errorf("out = %+v, want deleted %q", out, added.ID)
	}

	remaining := noteList(t, noteListInput{})
	if len(remaining.Notes) != 0 {
		t.Errorf("len(notes) = %d after delete, want 0", len(remaining.Notes))
	}
}

func TestHandleNoteDeleteUnknownID(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, _, err := handleNoteDelete(context.Background(), nil, noteDeleteInput{ID: "ZZZZZZ"})
	if err == nil {
		t.Fatalf("expected error for unknown ID")
	}
	if !strings.Contains(err.Error(), "unknown note id") {
		t.Errorf("error = %q, want unknown note id message", err.Error())
	}
}

func TestHandleNoteDeleteInvalidID(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, _, err := handleNoteDelete(context.Background(), nil, noteDeleteInput{ID: "../evil"})
	if err == nil {
		t.Fatalf("expected error for invalid ID")
	}
	if !strings.Contains(err.Error(), "invalid note id") {
		t.Errorf("error = %q, want invalid note id message", err.Error())
	}
}

func noteGrep(t *testing.T, in noteGrepInput) noteListOutput {
	t.Helper()
	_, out, err := handleNoteGrep(context.Background(), nil, in)
	if err != nil {
		t.Fatalf("handleNoteGrep: %v", err)
	}
	return out
}

func TestHandleNoteGrepText(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, "AAAAAA", base, nil, "baseline suite is green")
	seedNote(t, "BBBBBB", base.Add(time.Minute), nil, "migration pending")

	out := noteGrep(t, noteGrepInput{Text: "green"})
	if len(out.Notes) != 1 {
		t.Fatalf("len(notes) = %d, want 1", len(out.Notes))
	}
	if out.Notes[0].Message != "baseline suite is green" {
		t.Errorf("Message = %q, want green note", out.Notes[0].Message)
	}
}

func TestHandleNoteGrepPatternNewestFirst(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, "AAAAAA", base, nil, "run 4KQ2ZP is slow")
	seedNote(t, "BBBBBB", base.Add(time.Minute), nil, "run ZZ11YY is fast")

	out := noteGrep(t, noteGrepInput{Pattern: `run \w+ is`})
	if len(out.Notes) != 2 {
		t.Fatalf("len(notes) = %d, want 2", len(out.Notes))
	}
	if out.Notes[0].ID != "BBBBBB" {
		t.Errorf("first ID = %q, want BBBBBB (newest-first)", out.Notes[0].ID)
	}
}

func TestHandleNoteGrepCaseInsensitive(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	seedNote(t, "AAAAAA", time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC), nil, "Migration DONE")

	sensitive := noteGrep(t, noteGrepInput{Text: "migration"})
	if len(sensitive.Notes) != 0 {
		t.Errorf("case-sensitive len = %d, want 0", len(sensitive.Notes))
	}
	insensitive := noteGrep(t, noteGrepInput{Text: "migration", CaseInsensitive: true})
	if len(insensitive.Notes) != 1 {
		t.Errorf("case-insensitive len = %d, want 1", len(insensitive.Notes))
	}
}

func TestHandleNoteGrepEmptyResult(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	seedNote(t, "AAAAAA", time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC), nil, "nothing here")

	out := noteGrep(t, noteGrepInput{Text: "absent"})
	if out.Notes == nil {
		t.Errorf("Notes = nil, want empty slice")
	}
	if len(out.Notes) != 0 {
		t.Errorf("len(notes) = %d, want 0", len(out.Notes))
	}
}

func TestHandleNoteGrepRequiresExactlyOneQuery(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, _, neither := handleNoteGrep(context.Background(), nil, noteGrepInput{})
	if neither == nil {
		t.Errorf("expected error when neither text nor pattern set")
	}
	_, _, both := handleNoteGrep(context.Background(), nil, noteGrepInput{Text: "a", Pattern: "b"})
	if both == nil {
		t.Errorf("expected error when both text and pattern set")
	}
}

const (
	noteCommitB96 = "b96db30c4a1f0e7d2b3c4d5e6f708192a3b4c5d6"
	noteCommitF9B = "f9be28f0a1b2c3d4e5f60718293a4b5c6d7e8f90"
)

// seedDriftedNotes seeds notes whose writers disagreed on the key name for a commit, plus notes
// whose values share a prefix.
func seedDriftedNotes(t *testing.T) {
	t.Helper()

	base := time.Date(2026, 7, 12, 10, 0, 0, 0, time.UTC)
	seedNote(t, "AAAAAA", base, map[string]string{"commit": noteCommitB96}, "a")
	seedNote(t, "BBBBBB", base.Add(time.Minute), map[string]string{"git_commit": noteCommitB96}, "b")
	seedNote(t, "CCCCCC", base.Add(2*time.Minute), map[string]string{"commit": noteCommitF9B}, "c")
	seedNote(t, "DDDDDD", base.Add(3*time.Minute), map[string]string{"pr": "12"}, "d")
	seedNote(t, "EEEEEE", base.Add(4*time.Minute), map[string]string{"pr": "123"}, "e")
	seedNote(t, "FFFFFF", base.Add(5*time.Minute), nil, "f")
}

func noteIDs(notes []note) string {
	ids := make([]string, len(notes))
	for i, n := range notes {
		ids[i] = n.ID
	}
	return strings.Join(ids, ",")
}

func TestHandleNoteListValueAloneFilter(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedDriftedNotes(t)

	want := noteCommitB96
	out := noteList(t, noteListInput{Value: &want})
	if got := noteIDs(out.Notes); got != "BBBBBB,AAAAAA" {
		t.Errorf("list {value} = %q, want BBBBBB,AAAAAA", got)
	}
}

type noteListFilterTest struct {
	name string
	in   noteListInput
	want string
}

var noteListFilterTests = []noteListFilterTest{
	{name: "value alone is exact", in: noteListInput{Value: strPtr("12")}, want: "DDDDDD"},
	{name: "prefix alone", in: noteListInput{ValuePrefix: strPtr("b96db30")}, want: "BBBBBB,AAAAAA"},
	{name: "prefix under a key", in: noteListInput{Key: "commit", ValuePrefix: strPtr("b96db30")}, want: "AAAAAA"},
}

func TestHandleNoteListValueFilters(t *testing.T) {
	for _, tt := range noteListFilterTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			seedDriftedNotes(t)

			out := noteList(t, tt.in)
			if got := noteIDs(out.Notes); got != tt.want {
				t.Errorf("list = %q, want %q", got, tt.want)
			}
		})
	}
}

type noteListErrorTest struct {
	name    string
	in      noteListInput
	wantErr string
}

var noteListErrorTests = []noteListErrorTest{
	{name: "value with a prefix", in: noteListInput{Value: strPtr("12"), ValuePrefix: strPtr("1")}, wantErr: "not both"},
	{name: "empty prefix", in: noteListInput{ValuePrefix: strPtr("")}, wantErr: "must not be empty"},
}

func TestHandleNoteListValueFilterErrors(t *testing.T) {
	for _, tt := range noteListErrorTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			seedDriftedNotes(t)

			_, _, err := handleNoteList(context.Background(), nil, tt.in)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("handleNoteList error = %v, want it to contain %q", err, tt.wantErr)
			}
		})
	}
}

func TestHandleNoteKeys(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, empty, err := handleNoteKeys(context.Background(), nil, noteKeysInput{})
	if err != nil {
		t.Fatalf("handleNoteKeys on an empty store: %v", err)
	}
	if empty.Keys == nil || len(empty.Keys) != 0 {
		t.Errorf("keys on an empty store = %#v, want an empty non-nil list", empty.Keys)
	}

	seedDriftedNotes(t)

	_, out, err := handleNoteKeys(context.Background(), nil, noteKeysInput{})
	if err != nil {
		t.Fatalf("handleNoteKeys: %v", err)
	}

	got := make([]string, len(out.Keys))
	for i, k := range out.Keys {
		got[i] = fmt.Sprintf("%s=%d", k.Key, k.Notes)
	}
	if want := "commit=2,pr=2,git_commit=1"; strings.Join(got, ",") != want {
		t.Errorf("keys = %q, want %q", strings.Join(got, ","), want)
	}
}

func TestHandleNoteAddReportsNewKey(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	seedDriftedNotes(t)

	added := noteAdd(t, noteAddInput{Message: "drifted", Keys: map[string]string{"sha": noteCommitB96}})
	if len(added.NewKeys) != 1 || added.NewKeys[0] != "sha" {
		t.Errorf("NewKeys = %v, want [sha]", added.NewKeys)
	}
	if len(added.KeysInUse) != 3 || added.KeysInUse[0].Key != "commit" {
		t.Errorf("KeysInUse = %+v, want three keys led by commit", added.KeysInUse)
	}

	known := noteAdd(t, noteAddInput{Message: "known", Keys: map[string]string{"commit": noteCommitF9B}})
	if len(known.NewKeys) != 0 || len(known.KeysInUse) != 0 {
		t.Errorf("add with a key in use reported NewKeys = %v, KeysInUse = %+v, want neither", known.NewKeys, known.KeysInUse)
	}
}

// TestNoteToolSchemas checks the note tools as a client sees them. The add result keeps the note's
// fields at the top level beside the key report, so a caller that read id before still finds it.
func TestNoteToolSchemas(t *testing.T) {
	byName := make(map[string]*listedSchema)
	descriptions := make(map[string]string)
	for _, tool := range listedTools(t) {
		data, err := json.Marshal(tool.OutputSchema)
		if err != nil {
			t.Fatalf("%s: marshaling output schema: %v", tool.Name, err)
		}

		var schema listedSchema
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatalf("%s: unmarshaling output schema: %v", tool.Name, err)
		}

		byName[tool.Name] = &schema
		descriptions[tool.Name] = tool.Description
	}

	add := byName["cg_note_add"]
	if add == nil {
		t.Fatal("cg_note_add is not listed")
	}
	for _, field := range []string{"id", "created_at", "message", "keys", "new_keys", "keys_in_use"} {
		if add.Properties[field] == nil {
			t.Errorf("cg_note_add output has no top-level %q", field)
		}
	}

	if byName["cg_note_keys"] == nil {
		t.Fatal("cg_note_keys is not listed")
	}

	for _, name := range []string{"cg_note_add", "cg_note_keys"} {
		if !strings.Contains(descriptions[name], model.NoteKeyGuidance) {
			t.Errorf("%s description does not carry the recommended keys", name)
		}
	}
}
