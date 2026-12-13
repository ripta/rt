package session

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func claudeMarker(pid int, id string) Marker {
	return Marker{ClaudePid: pid, ClaudeStartedAt: epoch, SessionID: id}
}

func TestMarkerRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	table := newFakeTable(proc(100, 1, 0, "claude"))

	if err := WriteMarker(dir, claudeMarker(100, "sess-a")); err != nil {
		t.Fatalf("WriteMarker: %v", err)
	}

	got, err := ReadMarker(dir, 100, table)
	if err != nil {
		t.Fatalf("ReadMarker: %v", err)
	}
	if got.SessionID != "sess-a" || got.Version != MarkerVersion || got.ClaudePid != 100 {
		t.Errorf("marker = %+v", got)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", dirInfo.Mode().Perm())
	}

	fileInfo, err := os.Stat(filepath.Join(dir, "100.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fileInfo.Mode().Perm() != 0o600 {
		t.Errorf("file mode = %v, want 0600", fileInfo.Mode().Perm())
	}
}

// The marker is rewritten whole under one fixed name, so a second write never leaves two files.
func TestMarkerRewriteReplacesWhole(t *testing.T) {
	dir := t.TempDir()
	table := newFakeTable(proc(100, 1, 0, "claude"))

	for _, id := range []string{"sess-a", "sess-b"} {
		if err := WriteMarker(dir, claudeMarker(100, id)); err != nil {
			t.Fatalf("WriteMarker: %v", err)
		}
	}

	got, err := ReadMarker(dir, 100, table)
	if err != nil || got.SessionID != "sess-b" {
		t.Fatalf("got %+v, %v", got, err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "100.json" {
		t.Errorf("entries = %v, want only 100.json", entries)
	}
}

func TestWriteMarkerLoosensNothing(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "sessions")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	if err := WriteMarker(dir, claudeMarker(100, "sess-a")); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("dir mode = %v, want 0700", info.Mode().Perm())
	}
}

type invalidWriteTest struct {
	Name   string
	Marker Marker
}

var invalidWriteTests = []invalidWriteTest{
	{Name: "no pid", Marker: claudeMarker(0, "sess-a")},
	{Name: "empty id", Marker: claudeMarker(100, "")},
	{Name: "id with a space", Marker: claudeMarker(100, "a b")},
	{Name: "id with a newline", Marker: claudeMarker(100, "a\nb")},
	{Name: "oversized id", Marker: claudeMarker(100, strings.Repeat("x", maxSessionID+1))},
}

func TestWriteMarkerRefusesInvalid(t *testing.T) {
	for _, test := range invalidWriteTests {
		t.Run(test.Name, func(t *testing.T) {
			dir := t.TempDir()
			if err := WriteMarker(dir, test.Marker); err == nil {
				t.Fatal("expected an error")
			}

			entries, _ := os.ReadDir(dir)
			if len(entries) != 0 {
				t.Errorf("wrote %v", entries)
			}
		})
	}
}

type badMarkerTest struct {
	Name    string
	Content string
	Setup   func(t *testing.T, path string)
}

const goodStart = `"claude_started_at":"2026-12-08T09:00:00Z"`

var badMarkerTests = []badMarkerTest{
	{Name: "not json", Content: "nope"},
	{Name: "empty file", Content: ""},
	{Name: "unknown version", Content: `{"version":2,"claude_pid":100,` + goodStart + `,"session_id":"a"}`},
	{Name: "no version", Content: `{"claude_pid":100,` + goodStart + `,"session_id":"a"}`},
	{Name: "wrong pid", Content: `{"version":1,"claude_pid":101,` + goodStart + `,"session_id":"a"}`},
	{Name: "no start", Content: `{"version":1,"claude_pid":100,"session_id":"a"}`},
	{Name: "empty session", Content: `{"version":1,"claude_pid":100,` + goodStart + `,"session_id":""}`},
	{Name: "session with control character", Content: `{"version":1,"claude_pid":100,` + goodStart + `,"session_id":"a\u0000b"}`},
	{
		Name:    "oversized",
		Content: `{"version":1,"claude_pid":100,` + goodStart + `,"session_id":"a","pad":"` + strings.Repeat("x", maxMarkerBytes) + `"}`,
	},
	{
		Name: "directory",
		Setup: func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil {
				t.Fatal(err)
			}
		},
	},
	{
		Name: "fifo",
		Setup: func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	},
	{
		Name: "symlink to a good file",
		Setup: func(t *testing.T, path string) {
			target := filepath.Join(filepath.Dir(path), "target")
			good := `{"version":1,"claude_pid":100,` + goodStart + `,"session_id":"a"}`
			if err := os.WriteFile(target, []byte(good), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		},
	},
}

// A marker read never blocks, and any file that is not a well-formed marker reads as no session.
// The fifo case would hang a reader that opened it blocking, which the test timeout would report.
func TestReadMarkerMalformed(t *testing.T) {
	table := newFakeTable(proc(100, 1, 0, "claude"))

	for _, test := range badMarkerTests {
		t.Run(test.Name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "100.json")

			if test.Setup != nil {
				test.Setup(t, path)
			} else if err := os.WriteFile(path, []byte(test.Content), 0o600); err != nil {
				t.Fatal(err)
			}

			_, err := ReadMarker(dir, 100, table)
			if !errors.Is(err, ErrNoSession) || !errors.Is(err, errMarkerUnusable) {
				t.Fatalf("err = %v, want an unusable marker", err)
			}
		})
	}
}

func TestReadMarkerMissing(t *testing.T) {
	_, err := ReadMarker(t.TempDir(), 100, newFakeTable())
	if !errors.Is(err, ErrNoSession) || !errors.Is(err, errMarkerMissing) {
		t.Fatalf("err = %v, want a missing marker", err)
	}
}

// A marker outlives its process. A new process that reuses the pid has another start time and
// must never read it, and a pid with no process reads as stale too.
func TestReadMarkerStale(t *testing.T) {
	dir := t.TempDir()
	if err := WriteMarker(dir, claudeMarker(100, "sess-a")); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		Name  string
		Table *fakeTable
	}{
		{Name: "pid reused", Table: newFakeTable(proc(100, 1, time.Hour, "vim"))},
		{Name: "process gone", Table: newFakeTable()},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			_, err := ReadMarker(dir, 100, test.Table)
			if !errors.Is(err, ErrNoSession) || !errors.Is(err, errMarkerStale) {
				t.Fatalf("err = %v, want a stale marker", err)
			}
		})
	}
}

func TestReadMarkerToleratesStartSkew(t *testing.T) {
	dir := t.TempDir()
	if err := WriteMarker(dir, claudeMarker(100, "sess-a")); err != nil {
		t.Fatal(err)
	}

	table := newFakeTable(proc(100, 1, time.Second, "claude"))
	if _, err := ReadMarker(dir, 100, table); err != nil {
		t.Fatalf("a one second skew must still match: %v", err)
	}
}

type findMarkerTest struct {
	Name    string
	Table   *fakeTable
	Markers map[int]string
	Want    string
	WantErr error
}

// The server is pid 300 in every case.
var findMarkerTests = []findMarkerTest{
	{
		Name:    "direct child",
		Table:   newFakeTable(proc(100, 1, 0, "claude"), proc(300, 100, 0, "cg", "mcp")),
		Markers: map[int]string{100: "inner"},
		Want:    "inner",
	},
	{
		Name: "through a wrapper",
		Table: newFakeTable(
			proc(100, 1, 0, "claude"), proc(200, 100, 0, "sh", "wrap.sh"), proc(300, 200, 0, "cg", "mcp"),
		),
		Markers: map[int]string{100: "inner"},
		Want:    "inner",
	},
	{
		Name: "nearest marker wins",
		Table: newFakeTable(
			proc(50, 1, 0, "claude"), proc(100, 50, 0, "claude"), proc(300, 100, 0, "cg", "mcp"),
		),
		Markers: map[int]string{50: "outer", 100: "inner"},
		Want:    "inner",
	},
	{
		Name: "inner hook never ran so the outer session is adopted",
		Table: newFakeTable(
			proc(50, 1, 0, "claude"), proc(100, 50, 0, "claude"), proc(300, 100, 0, "cg", "mcp"),
		),
		Markers: map[int]string{50: "outer"},
		Want:    "outer",
	},
	{
		Name: "marker of a reused pid is passed over",
		Table: newFakeTable(
			proc(50, 1, 0, "claude"), proc(100, 50, time.Hour, "zsh"), proc(300, 100, 0, "cg", "mcp"),
		),
		Markers: map[int]string{50: "outer", 100: "dead"},
		Want:    "outer",
	},
	{
		Name:    "no marker anywhere",
		Table:   newFakeTable(proc(100, 1, 0, "claude"), proc(300, 100, 0, "cg", "mcp")),
		WantErr: errMarkerMissing,
	},
	{
		Name:    "server has no parent in the table",
		Table:   newFakeTable(proc(300, 999, 0, "cg", "mcp")),
		WantErr: errMarkerMissing,
	},
}

func TestFindMarker(t *testing.T) {
	for _, test := range findMarkerTests {
		t.Run(test.Name, func(t *testing.T) {
			dir := t.TempDir()
			for pid, id := range test.Markers {
				if err := WriteMarker(dir, claudeMarker(pid, id)); err != nil {
					t.Fatal(err)
				}
			}

			got, err := FindMarker(dir, 300, test.Table)
			if test.WantErr != nil {
				if !errors.Is(err, test.WantErr) {
					t.Fatalf("err = %v, want %v", err, test.WantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("FindMarker: %v", err)
			}
			if got.SessionID != test.Want {
				t.Errorf("session = %q, want %q", got.SessionID, test.Want)
			}
		})
	}
}

// A malformed marker on the nearest process ends the walk. It is no evidence about an outer
// session, and trusting the outer one would let a forged file choose which session applies.
func TestFindMarkerStopsAtUnusableMarker(t *testing.T) {
	dir := t.TempDir()
	table := newFakeTable(
		proc(50, 1, 0, "claude"), proc(100, 50, 0, "claude"), proc(300, 100, 0, "cg", "mcp"),
	)

	if err := WriteMarker(dir, claudeMarker(50, "outer")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "100.json"), []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := FindMarker(dir, 300, table)
	if !errors.Is(err, errMarkerUnusable) {
		t.Fatalf("err = %v, want an unusable marker", err)
	}
}

func TestFindMarkerEndsOnAParentCycle(t *testing.T) {
	table := newFakeTable(proc(100, 200, 0, "a"), proc(200, 100, 0, "b"), proc(300, 100, 0, "cg", "mcp"))

	_, err := FindMarker(t.TempDir(), 300, table)
	if !errors.Is(err, ErrNoSession) {
		t.Fatalf("err = %v, want no session", err)
	}
}

type pruneCase struct {
	Name string
	File string
	Keep bool
}

var pruneCases = []pruneCase{
	{Name: "live", File: "100.json", Keep: true},
	{Name: "gone", File: "101.json"},
	{Name: "pid reused", File: "102.json"},
	{Name: "name that is no pid", File: "100x.json", Keep: true},
	{Name: "fresh temp file", File: ".tmp-fresh", Keep: true},
	{Name: "stale temp file", File: ".tmp-old"},
	{Name: "unrelated file", File: "notes.txt", Keep: true},
}

func TestPruneMarkers(t *testing.T) {
	dir := t.TempDir()
	table := newFakeTable(proc(100, 1, 0, "claude"), proc(102, 1, time.Hour, "vim"))
	now := epoch.Add(24 * time.Hour)

	for _, pid := range []int{100, 101, 102} {
		if err := WriteMarker(dir, claudeMarker(pid, "s"+strconv.Itoa(pid))); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"100x.json", ".tmp-fresh", ".tmp-old", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(filepath.Join(dir, ".tmp-old"), now, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(filepath.Join(dir, ".tmp-fresh"), now, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}

	if err := PruneMarkers(dir, table, now); err != nil {
		t.Fatalf("PruneMarkers: %v", err)
	}

	for _, c := range pruneCases {
		_, err := os.Stat(filepath.Join(dir, c.File))
		if exists := err == nil; exists != c.Keep {
			t.Errorf("%s (%s): exists = %v, want %v", c.Name, c.File, exists, c.Keep)
		}
	}
}

func TestPruneMarkersMissingDir(t *testing.T) {
	if err := PruneMarkers(filepath.Join(t.TempDir(), "absent"), newFakeTable(), epoch); err != nil {
		t.Fatalf("PruneMarkers: %v", err)
	}
}

func TestMarkerLocationIsFixed(t *testing.T) {
	if got, want := markerPath("/d", 4242), filepath.Join("/d", "4242.json"); got != want {
		t.Errorf("path = %q, want %q", got, want)
	}
	if MarkerVersion != 1 {
		t.Errorf("version = %d, want 1", MarkerVersion)
	}
}

type pruneLiveTest struct {
	Name    string
	Content string
	Table   *fakeTable
	Keep    bool
}

const (
	futureMarker = `{"version":2,"claude_pid":100,"claude_started_at":"2026-12-08T09:00:00Z","session_id":"s","new":{}}`
	v1Marker     = `{"version":1,"claude_pid":100,"claude_started_at":"2026-12-08T09:00:00Z","session_id":"s"}`
)

// A build that reads version 1 cannot read a later envelope's start time, so a live pid keeps its
// file. A newer cg's marker for a live Claude Code must survive an older cg's hook in another
// session. Only a pid that is gone, or that a v1 file shows was reused, loses its marker.
var pruneLiveTests = []pruneLiveTest{
	{Name: "future version for a live pid", Content: futureMarker, Table: newFakeTable(proc(100, 1, 0, "claude")), Keep: true},
	{Name: "malformed file for a live pid", Content: "garbage", Table: newFakeTable(proc(100, 1, 0, "claude")), Keep: true},
	{Name: "future version for a gone pid", Content: futureMarker, Table: newFakeTable()},
	{Name: "malformed file for a gone pid", Content: "garbage", Table: newFakeTable()},
	{Name: "readable marker for a reused pid", Content: v1Marker, Table: newFakeTable(proc(100, 1, time.Hour, "vim"))},
	{Name: "readable marker for a live pid", Content: v1Marker, Table: newFakeTable(proc(100, 1, 0, "claude")), Keep: true},
}

func TestPruneMarkersKeepsWhatItCannotReadForALivePid(t *testing.T) {
	for _, test := range pruneLiveTests {
		t.Run(test.Name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "100.json")
			if err := os.WriteFile(path, []byte(test.Content), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := PruneMarkers(dir, test.Table, epoch); err != nil {
				t.Fatalf("PruneMarkers: %v", err)
			}

			_, err := os.Stat(path)
			if exists := err == nil; exists != test.Keep {
				t.Errorf("exists = %v, want %v", exists, test.Keep)
			}
		})
	}
}

// The marker directory follows the state directory, so a hook and a server that resolve it from
// different environments disagree about where the marker is. The server then finds none.
func TestMarkerDirFollowsTheStateDirectory(t *testing.T) {
	hookState, serverState := t.TempDir(), t.TempDir()

	t.Setenv("XDG_STATE_HOME", hookState)
	hookDir, err := DefaultDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(hookState, "cg", "sessions"); hookDir != want {
		t.Fatalf("hook dir = %q, want %q", hookDir, want)
	}

	if err := WriteMarker(hookDir, claudeMarker(100, "sess-a")); err != nil {
		t.Fatal(err)
	}

	t.Setenv("XDG_STATE_HOME", serverState)
	serverDir, err := DefaultDir()
	if err != nil {
		t.Fatal(err)
	}

	table := newFakeTable(proc(100, 1, 0, "claude"), proc(300, 100, 0, "cg", "mcp"))
	if _, err := FindMarker(serverDir, 300, table); !errors.Is(err, ErrNoSession) {
		t.Fatalf("err = %v, want no session when the state directories differ", err)
	}
	if _, err := FindMarker(hookDir, 300, table); err != nil {
		t.Fatalf("the shared directory must still work: %v", err)
	}
}
