package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

// lookupRun seeds a run directory the way the supervisor leaves it, with the task fields in the
// record that state would hold.
type lookupRun struct {
	ID        string
	State     string
	Task      model.TaskInfo
	ExitCode  int
	StartErr  string
	Abandoned bool
}

func seedLookupRun(t *testing.T, r lookupRun) {
	t.Helper()

	dir := filepath.Join(model.CaptureRoot(), r.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	for name, body := range map[string]string{"stdout": "out\n", "stderr": ""} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}

	info := model.RunInfo{ID: r.ID, Command: []string{"true"}, StartedAt: taskTestStart, TaskInfo: r.Task}

	switch r.State {
	case model.RunStateFinished:
		if err := model.WriteMeta(dir, &model.Meta{RunInfo: info, FinishedAt: taskTestStart.Add(time.Second), DurationMs: 1000, ExitCode: r.ExitCode, StdoutLines: 1}); err != nil {
			t.Fatalf("WriteMeta: %v", err)
		}
	case model.RunStateFailed:
		if err := model.WriteStartDebug(dir, &model.StartDebug{RunInfo: info, StartError: r.StartErr}); err != nil {
			t.Fatalf("WriteStartDebug: %v", err)
		}
	default:
		if err := model.WriteStartInfo(dir, &model.StartInfo{RunInfo: info}); err != nil {
			t.Fatalf("WriteStartInfo: %v", err)
		}

		if r.Abandoned {
			if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0o600); err != nil {
				t.Fatalf("writing lock: %v", err)
			}
		}
	}
}

func lookupTask(id string, waitMs int, until time.Time) model.TaskInfo {
	return model.TaskInfo{TaskID: id, WaitUntil: &until, WaitTimeoutMs: waitMs}
}

type lookupTest struct {
	Name string
	Run  lookupRun

	// Advance moves the clock before the poll.
	Advance time.Duration

	WantUnknown bool
	WantStatus  string
	WantText    []string
	AbsentText  []string
}

var lookupTests = []lookupTest{
	{
		Name:       "a finished run answers with its result",
		Run:        lookupRun{ID: "AAAAAA", State: model.RunStateFinished, Task: lookupTask("t1", 60000, taskTestStart.Add(time.Minute))},
		WantStatus: taskCompleted,
		WantText:   []string{`"exit_code":0`, `"id":"AAAAAA"`, `"wait_timeout_ms_used":60000`},
	},
	{
		Name:       "a finished run that ended after the stored wait still answers with its result",
		Run:        lookupRun{ID: "AAAAAA", State: model.RunStateFinished, Task: lookupTask("t1", 1000, taskTestStart.Add(time.Second)), ExitCode: 3},
		Advance:    time.Hour,
		WantStatus: taskCompleted,
		WantText:   []string{`"exit_code":3`},
		AbsentText: []string{"timed_out"},
	},
	{
		Name:       "a run before its stored wait ends is working",
		Run:        lookupRun{ID: "BBBBBB", State: model.RunStateRunning, Task: lookupTask("t1", 60000, taskTestStart.Add(time.Minute))},
		Advance:    30 * time.Second,
		WantStatus: taskWorking,
	},
	{
		Name:       "a run past its stored wait answers timed out",
		Run:        lookupRun{ID: "BBBBBB", State: model.RunStateRunning, Task: lookupTask("t1", 60000, taskTestStart.Add(time.Minute))},
		Advance:    2 * time.Minute,
		WantStatus: taskCompleted,
		WantText:   []string{`"timed_out":true`, `"id":"BBBBBB"`},
	},
	{
		Name:       "wait=false answers with the run id and that it started, whatever the run is doing",
		Run:        lookupRun{ID: "BBBBBB", State: model.RunStateRunning, Task: lookupTask("t1", 0, taskTestStart)},
		Advance:    time.Hour,
		WantStatus: taskCompleted,
		WantText:   []string{`"started":true`, `"id":"BBBBBB"`},
		AbsentText: []string{"timed_out"},
	},
	{
		Name:       "a start failure answers with the start error",
		Run:        lookupRun{ID: "CCCCCC", State: model.RunStateFailed, Task: lookupTask("t1", 60000, taskTestStart), StartErr: "no such file"},
		WantStatus: taskCompleted,
		WantText:   []string{`"start_error":"no such file"`},
	},
	{
		Name:       "a dead run with no exit status fails",
		Run:        lookupRun{ID: "DDDDDD", State: model.RunStateRunning, Abandoned: true, Task: lookupTask("t1", 60000, taskTestStart.Add(time.Minute))},
		WantStatus: taskFailed,
	},
	{
		Name:        "a run no task started stays unknown",
		Run:         lookupRun{ID: "EEEEEE", State: model.RunStateFinished},
		WantUnknown: true,
	},
}

// TestTaskRunLookup covers the poll a restarted server answers from run records. Each row is one
// state a run can be in when the poll arrives. It would catch a rebuilt result that differs from the
// one the live task would have held, such as a finished run reported as timed out, or a wait=false
// call reported as waiting.
func TestTaskRunLookup(t *testing.T) {
	for _, test := range lookupTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			clock := &fakeClock{now: taskTestStart}
			lookup := newTaskRunLookup(clock.Now)

			seedLookupRun(t, test.Run)
			clock.Advance(test.Advance)

			w, ok := lookup.answer("t1")
			if test.WantUnknown {
				if ok {
					t.Fatalf("answer = %+v, want unknown", w)
				}

				return
			}

			if !ok {
				t.Fatalf("no answer for a task whose run is on disk")
			}

			if w.Status != test.WantStatus {
				t.Fatalf("status = %q, want %q (%s)", w.Status, test.WantStatus, w.StatusMessage)
			}

			text := resultTextOf(w)
			for _, want := range test.WantText {
				if !strings.Contains(text, want) {
					t.Errorf("result lacks %q:\n%s", want, text)
				}
			}

			for _, bad := range test.AbsentText {
				if strings.Contains(text, bad) {
					t.Errorf("result has %q:\n%s", bad, text)
				}
			}
		})
	}
}

// TestTaskRunLookupScansRarely covers the cost of a poll for an id with no run. Claude Code polls an
// unknown id every few seconds. The lookup scans the capture root once, then at most once a minute,
// by the injected clock. A task the server started itself is registered and never scans.
func TestTaskRunLookupScansRarely(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	clock := &fakeClock{now: taskTestStart}
	lookup := newTaskRunLookup(clock.Now)

	scans := 0
	lookup.scan = func() (map[string]string, error) {
		scans++

		return model.ScanTaskRuns()
	}

	for range 5 {
		if _, ok := lookup.answer("nope"); ok {
			t.Fatalf("answered for an id with no run")
		}
	}

	if scans != 1 {
		t.Errorf("scans after 5 polls = %d, want 1", scans)
	}

	clock.Advance(taskRescanInterval + time.Second)
	lookup.answer("nope")

	if scans != 2 {
		t.Errorf("scans after the interval = %d, want 2", scans)
	}

	seedLookupRun(t, lookupRun{ID: "AAAAAA", State: model.RunStateFinished, Task: lookupTask("live", 60000, taskTestStart.Add(time.Minute))})
	lookup.register("live", "AAAAAA")

	if _, ok := lookup.answer("live"); !ok {
		t.Fatalf("no answer for a registered task")
	}

	if scans != 2 {
		t.Errorf("a registered task scanned: scans = %d, want 2", scans)
	}
}

// TestTaskRunLookupKeepsTerminalAnswers covers a finished answer after its run directory is pruned.
// The answer a client already read must not turn into unknown on its next poll.
func TestTaskRunLookupKeepsTerminalAnswers(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	clock := &fakeClock{now: taskTestStart}
	lookup := newTaskRunLookup(clock.Now)

	seedLookupRun(t, lookupRun{ID: "AAAAAA", State: model.RunStateFinished, Task: lookupTask("t1", 60000, taskTestStart.Add(time.Minute))})

	first, ok := lookup.answer("t1")
	if !ok || first.Status != taskCompleted {
		t.Fatalf("first answer = %+v, %v", first, ok)
	}

	if err := os.RemoveAll(filepath.Join(model.CaptureRoot(), "AAAAAA")); err != nil {
		t.Fatalf("pruning: %v", err)
	}

	again, ok := lookup.answer("t1")
	if !ok || resultTextOf(again) != resultTextOf(first) {
		t.Errorf("second answer = %+v, %v; want the first answer", again, ok)
	}
}

// TestTaskRunLookupBoundsItsRegisteredRuns covers the table of runs this server started. It holds at
// most maxTaskRuns entries, oldest out. An evicted entry must not make a live task unanswerable: the
// run record still names the task, so the next miss scans at once, without waiting out the rescan
// interval. It would catch a table that grows for the life of the server, or an eviction that left a
// working task unknown for a minute.
func TestTaskRunLookupBoundsItsRegisteredRuns(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	clock := &fakeClock{now: taskTestStart}
	lookup := newTaskRunLookup(clock.Now)

	scans := 0
	lookup.scan = func() (map[string]string, error) {
		scans++

		return model.ScanTaskRuns()
	}

	if _, ok := lookup.answer("nobody"); ok || scans != 1 {
		t.Fatalf("setup: scans = %d, want one scan for an unknown id", scans)
	}

	seedLookupRun(t, lookupRun{ID: "AAAAAA", State: model.RunStateRunning, Task: lookupTask("oldest", 60000, taskTestStart.Add(time.Minute))})
	lookup.register("oldest", "AAAAAA")

	for i := range maxTaskRuns + 5 {
		lookup.register(fmt.Sprintf("later-%d", i), "ZZZZZZ")
	}

	if len(lookup.runs) != maxTaskRuns || len(lookup.runIDs) != maxTaskRuns {
		t.Fatalf("registered runs = %d (%d ids), want %d", len(lookup.runs), len(lookup.runIDs), maxTaskRuns)
	}

	if _, ok := lookup.runs["oldest"]; ok {
		t.Fatalf("the oldest entry was not evicted")
	}

	w, ok := lookup.answer("oldest")
	if !ok || w.Status != taskWorking {
		t.Fatalf("evicted live task = %+v, %v; want it found and working", w, ok)
	}

	if scans != 2 {
		t.Errorf("scans = %d, want the eviction to allow one rescan inside the interval", scans)
	}
}

// TestTaskRunLookupBoundsItsFinishedAnswers covers the cache of terminal answers. It holds at most
// maxTaskAnswers, oldest out, so a long-lived server does not keep every result it ever delivered.
func TestTaskRunLookupBoundsItsFinishedAnswers(t *testing.T) {
	lookup := newTaskRunLookup((&fakeClock{now: taskTestStart}).Now)

	for i := range maxTaskAnswers + 5 {
		lookup.keep(fmt.Sprintf("t%d", i), &taskWire{TaskID: fmt.Sprintf("t%d", i)})
	}

	if len(lookup.final) != maxTaskAnswers || len(lookup.finalIDs) != maxTaskAnswers {
		t.Fatalf("kept answers = %d (%d ids), want %d", len(lookup.final), len(lookup.finalIDs), maxTaskAnswers)
	}

	if _, ok := lookup.final["t0"]; ok {
		t.Errorf("the oldest answer was not dropped")
	}

	if _, ok := lookup.final[fmt.Sprintf("t%d", maxTaskAnswers+4)]; !ok {
		t.Errorf("the newest answer is missing")
	}
}

// TestTaskRunLookupBoundsItsFinishedAnswersByBytes covers the size bound on the same cache. Fewer
// than maxTaskAnswers large results must still stay under maxTaskAnswerBytes, oldest out. A dropped
// answer is rebuilt from its run record on the next poll. It would catch a count-only bound, which
// holds about 84 MB of pool results.
func TestTaskRunLookupBoundsItsFinishedAnswersByBytes(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	clock := &fakeClock{now: taskTestStart}
	lookup := newTaskRunLookup(clock.Now)

	seedLookupRun(t, lookupRun{ID: "AAAAAA", State: model.RunStateFinished, Task: lookupTask("t1", 60000, taskTestStart.Add(time.Minute))})

	first, ok := lookup.answer("t1")
	if !ok || first.Status != taskCompleted {
		t.Fatalf("first answer = %+v, %v", first, ok)
	}

	const big = 1 << 20

	filler := strings.Repeat("x", big)
	count := 2 * maxTaskAnswerBytes / big

	if count >= maxTaskAnswers {
		t.Fatalf("setup: %d fillers reach the count bound of %d", count, maxTaskAnswers)
	}

	for i := range count {
		lookup.keep(fmt.Sprintf("big-%d", i), &taskWire{Result: &mcpsdk.CallToolResult{Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: filler}}}})
	}

	if lookup.bytes > maxTaskAnswerBytes {
		t.Errorf("kept %d bytes, want at most %d", lookup.bytes, maxTaskAnswerBytes)
	}

	if len(lookup.final) != len(lookup.finalIDs) || len(lookup.final) != len(lookup.sizes) {
		t.Errorf("tables disagree: %d answers, %d ids, %d sizes", len(lookup.final), len(lookup.finalIDs), len(lookup.sizes))
	}

	if _, ok := lookup.final["t1"]; ok {
		t.Fatalf("the oldest answer was not dropped for size")
	}

	if _, ok := lookup.final[fmt.Sprintf("big-%d", count-1)]; !ok {
		t.Errorf("the newest answer is missing")
	}

	again, ok := lookup.answer("t1")
	if !ok || resultTextOf(again) != resultTextOf(first) {
		t.Errorf("rebuilt answer = %+v, %v; want the first answer", again, ok)
	}
}
