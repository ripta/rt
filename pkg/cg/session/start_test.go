package session

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type startFixture struct {
	Dir   string
	Table *fakeTable
	Rec   *recorder
	Deps  StartDeps
}

// newStartFixture runs the hook as a child of Claude Code 100, which has a direct server 102 and a
// wrapped server 104, beside a second Claude Code with its own server.
func newStartFixture(t *testing.T) *startFixture {
	t.Helper()

	f := &startFixture{Dir: filepath.Join(t.TempDir(), "sessions"), Table: twoSessionTable(), Rec: &recorder{}}
	f.Deps = StartDeps{
		Table:   f.Table,
		Dir:     func() (string, error) { return f.Dir, nil },
		Now:     func() time.Time { return epoch },
		Getppid: func() int { return 100 },
		Send:    f.Rec.send,
	}
	return f
}

func hookJSON(source, id string) string {
	return `{"session_id":"` + id + `","transcript_path":"/t.jsonl","cwd":"/w","hook_event_name":"SessionStart","source":"` + source + `"}`
}

type sourceTest struct {
	Name       string
	Source     string
	WantSignal []int
}

// Only a clear signals. A startup must not signal a server that is still starting, and a
// compaction keeps its session, so none of the others drops anything.
var sourceTests = []sourceTest{
	{Name: "clear", Source: "clear", WantSignal: []int{102, 104}},
	{Name: "startup", Source: "startup"},
	{Name: "resume", Source: "resume"},
	{Name: "compact", Source: "compact"},
	{Name: "fork", Source: "fork"},
	{Name: "a source added later", Source: "somethingnew"},
}

func TestStartSignalsOnlyOnClear(t *testing.T) {
	for _, test := range sourceTests {
		t.Run(test.Name, func(t *testing.T) {
			f := newStartFixture(t)

			if err := Start(strings.NewReader(hookJSON(test.Source, "sess-b")), f.Deps); err != nil {
				t.Fatalf("Start: %v", err)
			}

			if got := f.Rec.pids(); !slices.Equal(got, test.WantSignal) {
				t.Errorf("signalled %v, want %v", got, test.WantSignal)
			}

			m, err := ReadMarker(f.Dir, 100, f.Table)
			if err != nil || m.SessionID != "sess-b" {
				t.Errorf("marker = %+v, %v; every source writes it", m, err)
			}
		})
	}
}

// What the marker holds never decides the signal. A clear that repeats the session ID in the
// marker still signals, because a process that outlived the clear may have written it back.
func TestStartSignalsWhateverTheMarkerHolds(t *testing.T) {
	f := newStartFixture(t)

	if err := WriteMarker(f.Dir, Marker{ClaudePid: 100, ClaudeStartedAt: epoch, SessionID: "sess-b"}); err != nil {
		t.Fatal(err)
	}
	if err := Start(strings.NewReader(hookJSON("clear", "sess-b")), f.Deps); err != nil {
		t.Fatal(err)
	}

	if got := f.Rec.pids(); !slices.Equal(got, []int{102, 104}) {
		t.Errorf("signalled %v, want both servers", got)
	}
}

func TestStartSignalsWhenTheMarkerWriteFails(t *testing.T) {
	failures := []struct {
		Name  string
		Setup func(f *startFixture, t *testing.T)
	}{
		{
			Name: "the sessions dir cannot be resolved",
			Setup: func(f *startFixture, t *testing.T) {
				f.Deps.Dir = func() (string, error) { return "", errors.New("no home") }
			},
		},
		{
			Name: "the sessions dir is a file",
			Setup: func(f *startFixture, t *testing.T) {
				if err := os.WriteFile(f.Dir, []byte("x"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			Name: "the Claude Code process cannot be read",
			Setup: func(f *startFixture, t *testing.T) {
				delete(f.Table.procs, 100)
			},
		},
	}

	for _, test := range failures {
		t.Run(test.Name, func(t *testing.T) {
			f := newStartFixture(t)
			test.Setup(f, t)

			err := Start(strings.NewReader(hookJSON("clear", "sess-b")), f.Deps)
			if err == nil {
				t.Fatal("expected the write failure to be reported")
			}

			if !slices.Contains(f.Rec.pids(), 102) {
				t.Errorf("signalled %v, want the direct server signalled anyway", f.Rec.pids())
			}
		})
	}
}

type inputTest struct {
	Name       string
	Input      string
	WantErr    string
	WantSignal bool
	WantMarker bool
}

var inputTests = []inputTest{
	{Name: "unknown keys are ignored", Input: `{"session_id":"s","source":"startup","brand_new":{"a":[1]},"model":"m"}`, WantMarker: true},
	{Name: "no source", Input: `{"session_id":"s"}`, WantErr: "no source"},
	{Name: "no session on startup", Input: `{"source":"startup"}`, WantErr: "session_id"},
	{Name: "no session on clear still signals", Input: `{"source":"clear"}`, WantErr: "session_id", WantSignal: true},
	{Name: "session with a space", Input: `{"session_id":"a b","source":"startup"}`, WantErr: "session_id"},
	{Name: "not json", Input: `session`, WantErr: "decoding"},
	{Name: "empty", Input: ``, WantErr: "decoding"},
	{Name: "oversized", Input: `{"session_id":"s","source":"clear","pad":"` + strings.Repeat("x", maxHookInput) + `"}`, WantErr: "larger than"},
}

func TestStartInput(t *testing.T) {
	for _, test := range inputTests {
		t.Run(test.Name, func(t *testing.T) {
			f := newStartFixture(t)

			err := Start(strings.NewReader(test.Input), f.Deps)
			if test.WantErr == "" && err != nil {
				t.Fatalf("Start: %v", err)
			}
			if test.WantErr != "" && (err == nil || !strings.Contains(err.Error(), test.WantErr)) {
				t.Fatalf("err = %v, want containing %q", err, test.WantErr)
			}

			if signalled := len(f.Rec.sent) > 0; signalled != test.WantSignal {
				t.Errorf("signalled = %v (%v), want %v", signalled, f.Rec, test.WantSignal)
			}

			_, merr := ReadMarker(f.Dir, 100, f.Table)
			if wrote := merr == nil; wrote != test.WantMarker {
				t.Errorf("marker written = %v (%v), want %v", wrote, merr, test.WantMarker)
			}
		})
	}
}

// A hook entry outlives the build that wrote it. The input every released build reads is the
// SessionStart payload that Claude Code 2.1.337 sent, with its extra fields.
func TestStartReadsTheObservedPayload(t *testing.T) {
	payload := `{"session_id":"11111111-2222-3333-4444-555555555555","transcript_path":"/x/y.jsonl",` +
		`"cwd":"/w","scratchpad_dir":"/s","hook_event_name":"SessionStart","source":"fork","model":"m",` +
		`"session_title":"t","seconds_since_last_response":37,"context_tokens":46646}`

	f := newStartFixture(t)
	if err := Start(strings.NewReader(payload), f.Deps); err != nil {
		t.Fatalf("Start: %v", err)
	}

	m, err := ReadMarker(f.Dir, 100, f.Table)
	if err != nil || m.SessionID != "11111111-2222-3333-4444-555555555555" {
		t.Errorf("marker = %+v, %v", m, err)
	}
}

func TestStartPrunesDeadMarkers(t *testing.T) {
	f := newStartFixture(t)

	if err := WriteMarker(f.Dir, claudeMarker(999, "dead")); err != nil {
		t.Fatal(err)
	}
	if err := Start(strings.NewReader(hookJSON("startup", "sess-b")), f.Deps); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(f.Dir, "999.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the marker of a dead process remains: %v", err)
	}
}

// A new server reading the marker of an old hook, and an old server never reading it, are the two
// marker skew directions. A marker of a version the reader does not know reads as no session,
// whichever side wrote it.
func TestFutureMarkerVersionReadsAsNoSession(t *testing.T) {
	f := newStartFixture(t)

	future := `{"version":2,"claude_pid":100,"claude_started_at":"2026-12-08T09:00:00Z","session_id":"s","extra":{}}`
	if err := os.MkdirAll(f.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.Dir, "100.json"), []byte(future), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := FindMarker(f.Dir, 102, f.Table)
	if !errors.Is(err, ErrNoSession) {
		t.Fatalf("err = %v, want no session", err)
	}
}

// A server that starts with the marker already present, as after a `/mcp` reconnect, reads it like
// any other server. The reader keeps no state about when the marker was written.
func TestServerStartedAfterTheMarkerReadsIt(t *testing.T) {
	f := newStartFixture(t)

	if err := Start(strings.NewReader(hookJSON("startup", "sess-b")), f.Deps); err != nil {
		t.Fatal(err)
	}

	f.Table.procs[900] = proc(900, 100, time.Minute, "/bin/cg", "mcp")

	m, err := FindMarker(f.Dir, 900, f.Table)
	if err != nil || m.SessionID != "sess-b" {
		t.Fatalf("marker = %+v, %v", m, err)
	}
}

type orphanTest struct {
	Name   string
	Parent int
}

var orphanTests = []orphanTest{
	{Name: "reparented to init", Parent: 1},
	{Name: "no parent", Parent: 0},
}

// A hook whose Claude Code process has already exited sees init as its parent. It must not write a
// marker for pid 1, and it must not signal servers it cannot tie to a Claude Code process.
func TestStartRefusesAnOrphanedHook(t *testing.T) {
	for _, test := range orphanTests {
		t.Run(test.Name, func(t *testing.T) {
			f := newStartFixture(t)
			f.Deps.Getppid = func() int { return test.Parent }
			f.Table.procs[1] = proc(1, 0, 0, "/sbin/launchd")

			err := Start(strings.NewReader(hookJSON("clear", "sess-b")), f.Deps)
			if err == nil || !strings.Contains(err.Error(), "Claude Code process") {
				t.Fatalf("err = %v, want an error naming the missing Claude Code process", err)
			}
			if len(f.Rec.sent) != 0 {
				t.Errorf("signalled %v", f.Rec)
			}
			if _, err := os.Stat(f.Dir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the sessions dir was created: %v", err)
			}
		})
	}
}
