package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ripta/rt/pkg/cg/model"
)

// lookupPool seeds a pool directory the way the pool supervisor leaves it. State is a RunState
// constant: finished has a final manifest, running has none, abandoned has none and a released lock,
// and failed has only a debug record.
type lookupPool struct {
	ID    string
	State string
	Task  model.TaskInfo

	// MemberExit is the exit code of the pool's one member, which writes "boom" to its stdout.
	MemberExit int
	StartErr   string
}

func seedLookupPool(t *testing.T, p lookupPool) {
	t.Helper()

	dir := filepath.Join(model.CaptureRoot(), p.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	if p.State == model.RunStateFailed {
		if err := model.WriteStartDebug(dir, &model.StartDebug{RunInfo: model.RunInfo{ID: p.ID, StartedAt: taskTestStart, TaskInfo: p.Task}, StartError: p.StartErr}); err != nil {
			t.Fatalf("WriteStartDebug: %v", err)
		}

		return
	}

	member := filepath.Join(model.CaptureRoot(), "MEMBR1")
	if err := os.MkdirAll(member, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	for name, body := range map[string]string{"stdout": "boom\n", "stderr": ""} {
		if err := os.WriteFile(filepath.Join(member, name), []byte(body), 0o600); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}

	exit := p.MemberExit
	m := &model.PoolManifest{
		ID:          p.ID,
		Commands:    [][]string{{"true"}},
		Repeat:      1,
		Parallelism: 1,
		OnError:     model.OnErrorContinue,
		StartedAt:   taskTestStart,
		TaskInfo:    p.Task,
		Runs:        []model.PoolRunRecord{{Command: 0, RunID: "MEMBR1", Status: model.PoolRunRunning}},
	}

	if p.State == model.RunStateFinished {
		finished := taskTestStart.Add(time.Second)
		m.FinishedAt = &finished
		m.Runs[0].Status, m.Runs[0].ExitCode = model.PoolRunFinished, &exit
	}

	if err := model.WritePoolManifest(dir, m); err != nil {
		t.Fatalf("WritePoolManifest: %v", err)
	}

	if p.State == model.RunStateAbandoned {
		if err := os.WriteFile(filepath.Join(dir, model.LockFilename), nil, 0o600); err != nil {
			t.Fatalf("writing the released lock: %v", err)
		}
	}
}

func poolLookupTask(id string, waitMs int, until time.Time, excerpt *int) model.TaskInfo {
	return model.TaskInfo{TaskID: id, TaskTool: toolRunMany, WaitUntil: &until, WaitTimeoutMs: waitMs, ExcerptBytes: excerpt}
}

type poolLookupTest struct {
	Name string
	Pool lookupPool

	// Advance moves the clock before the poll.
	Advance time.Duration

	WantUnknown bool
	WantStatus  string
	WantText    []string
	AbsentText  []string
}

var poolLookupTests = []poolLookupTest{
	{
		Name:       "a finished pool answers with its summary",
		Pool:       lookupPool{ID: "AAAAAA", State: model.RunStateFinished, Task: poolLookupTask("t1", 60000, taskTestStart.Add(time.Minute), nil)},
		WantStatus: taskCompleted,
		WantText:   []string{`"succeeded":1`, `"id":"AAAAAA"`, `"wait_timeout_ms_used":60000`, `"total":1`},
		AbsentText: []string{"timed_out"},
	},
	{
		Name:       "a pool that finished after the stored wait still answers with its summary",
		Pool:       lookupPool{ID: "AAAAAA", State: model.RunStateFinished, Task: poolLookupTask("t1", 1000, taskTestStart.Add(time.Second), nil)},
		Advance:    time.Hour,
		WantStatus: taskCompleted,
		WantText:   []string{`"succeeded":1`},
		AbsentText: []string{"timed_out"},
	},
	{
		Name:       "a pool before its stored wait ends is working",
		Pool:       lookupPool{ID: "BBBBBB", State: model.RunStateRunning, Task: poolLookupTask("t1", 60000, taskTestStart.Add(time.Minute), nil)},
		Advance:    30 * time.Second,
		WantStatus: taskWorking,
		WantText:   nil,
	},
	{
		Name:       "a pool past its stored wait answers timed out with a partial summary",
		Pool:       lookupPool{ID: "BBBBBB", State: model.RunStateRunning, Task: poolLookupTask("t1", 60000, taskTestStart.Add(time.Minute), nil)},
		Advance:    2 * time.Minute,
		WantStatus: taskCompleted,
		WantText:   []string{`"timed_out":true`, `"id":"BBBBBB"`, `"running":1`, `"elapsed_ms":60000`, `"wait_timeout_ms_used":60000`},
	},
	{
		Name:       "wait=false answers with the pool id and that it started, whatever the pool is doing",
		Pool:       lookupPool{ID: "BBBBBB", State: model.RunStateRunning, Task: poolLookupTask("t1", 0, taskTestStart, nil)},
		Advance:    time.Hour,
		WantStatus: taskCompleted,
		WantText:   []string{`"started":true`, `"id":"BBBBBB"`},
		AbsentText: []string{"timed_out", "runs"},
	},
	{
		Name:       "a start failure answers with the start error in a pool's shape",
		Pool:       lookupPool{ID: "CCCCCC", State: model.RunStateFailed, Task: poolLookupTask("t1", 60000, taskTestStart, nil), StartErr: "restart cg"},
		WantStatus: taskCompleted,
		WantText:   []string{`"start_error":"restart cg"`, `"id":"CCCCCC"`},
		AbsentText: []string{"truncated", "stdout_excerpt"},
	},
	{
		Name:       "an abandoned pool fails and never reports success",
		Pool:       lookupPool{ID: "DDDDDD", State: model.RunStateAbandoned, Task: poolLookupTask("t1", 60000, taskTestStart.Add(time.Minute), nil)},
		WantStatus: taskFailed,
	},
	{
		Name:        "a pool no task started stays unknown",
		Pool:        lookupPool{ID: "EEEEEE", State: model.RunStateFinished},
		WantUnknown: true,
	},
	{
		Name:       "an absent excerpt cap reads as the default",
		Pool:       lookupPool{ID: "FFFFFF", State: model.RunStateFinished, MemberExit: 2, Task: poolLookupTask("t1", 60000, taskTestStart.Add(time.Minute), nil)},
		WantStatus: taskCompleted,
		WantText:   []string{`"failed":1`, "boom"},
	},
	{
		Name:       "an explicit zero excerpt cap stays zero",
		Pool:       lookupPool{ID: "FFFFFF", State: model.RunStateFinished, MemberExit: 2, Task: poolLookupTask("t1", 60000, taskTestStart.Add(time.Minute), intPtr(0))},
		WantStatus: taskCompleted,
		WantText:   []string{`"failed":1`},
		AbsentText: []string{"boom"},
	},
}

// TestTaskRunLookupPools covers the poll a restarted server answers for a pool task, from the pool's
// manifest or its failed-start record. Each row is one state a pool can be in when the poll arrives.
// It would catch a pool answered in a single run's shape, such as a start failure that carries an
// empty excerpt and a false truncated flag, an abandoned pool reported as a success, a wait=false call
// reported as waiting, or an excerpt cap of zero read as the default.
func TestTaskRunLookupPools(t *testing.T) {
	for _, test := range poolLookupTests {
		t.Run(test.Name, func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())

			clock := &fakeClock{now: taskTestStart}
			lookup := newTaskRunLookup(clock.Now)

			seedLookupPool(t, test.Pool)
			clock.Advance(test.Advance)

			w, ok := lookup.answer("t1")
			if test.WantUnknown {
				if ok {
					t.Fatalf("answer = %+v, want unknown", w)
				}

				return
			}

			if !ok {
				t.Fatalf("no answer for a task whose pool is on disk")
			}

			if w.Status != test.WantStatus {
				t.Fatalf("status = %q, want %q (%s)", w.Status, test.WantStatus, w.StatusMessage)
			}

			if w.Status == taskWorking && !strings.Contains(w.StatusMessage, "pool is running as "+test.Pool.ID) {
				t.Errorf("status message = %q, want it to name the pool", w.StatusMessage)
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
