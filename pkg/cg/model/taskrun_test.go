package model

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func taskInfoFixture(id string) TaskInfo {
	until := time.Date(2026, 12, 21, 12, 1, 0, 0, time.UTC)
	excerpt := 100

	return TaskInfo{TaskID: id, TaskTool: "cg_run", WaitUntil: &until, WaitTimeoutMs: 60000, ExcerptBytes: &excerpt, ExcerptFrom: "tail"}
}

// TestTaskInfoIsOnEveryRunRecord pins ADR run record parity for the task fields. A run that finished,
// failed to start, or is still going must all name the task that started it, or a restarted server
// could rebuild the result for two of the three states only.
func TestTaskInfoIsOnEveryRunRecord(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	info := RunInfo{ID: "AAAAAA", Command: []string{"true"}, StartedAt: time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC), TaskInfo: taskInfoFixture("task-A")}

	seedRunDir(t, "AAAAAA", &Meta{RunInfo: info})

	failed := seedRunDir(t, "BBBBBB", nil)
	if err := WriteStartDebug(failed, &StartDebug{RunInfo: RunInfo{ID: "BBBBBB", TaskInfo: taskInfoFixture("task-B")}, StartError: "boom"}); err != nil {
		t.Fatalf("WriteStartDebug: %v", err)
	}

	running := seedRunDir(t, "CCCCCC", nil)
	if err := WriteStartInfo(running, &StartInfo{RunInfo: RunInfo{ID: "CCCCCC", StartedAt: info.StartedAt, TaskInfo: taskInfoFixture("task-C")}}); err != nil {
		t.Fatalf("WriteStartInfo: %v", err)
	}

	got, err := ScanTaskRuns()
	if err != nil {
		t.Fatalf("ScanTaskRuns: %v", err)
	}

	for task, id := range map[string]string{"task-A": "AAAAAA", "task-B": "BBBBBB", "task-C": "CCCCCC"} {
		if got[task] != id {
			t.Errorf("scan[%s] = %q, want %q", task, got[task], id)
		}

		run, err := ReadTaskRun(id)
		if err != nil {
			t.Fatalf("ReadTaskRun %s: %v", id, err)
		}

		ri := run.Info()
		if ri == nil || ri.TaskID != task || ri.WaitTimeoutMs != 60000 || ri.ExcerptFrom != "tail" || ri.WaitUntil == nil {
			t.Errorf("%s record = %+v, want the task fields", id, ri)
		}
	}
}

// TestTaskInfoOldRecordsDecode covers a record written before the fields existed. It must decode
// with the fields empty, and must not write them back, so a server that never ran a task leaves its
// records as they were.
func TestTaskInfoOldRecordsDecode(t *testing.T) {
	var old Meta
	if err := json.Unmarshal([]byte(`{"id":"AAAAAA","command":["true"],"started_at":"2026-12-21T12:00:00Z","exit_code":0}`), &old); err != nil {
		t.Fatalf("decoding an old record: %v", err)
	}

	if old.TaskID != "" || old.WaitUntil != nil || old.WaitTimeoutMs != 0 {
		t.Errorf("old record decoded with task fields: %+v", old.TaskInfo)
	}

	raw, err := json.Marshal(&old)
	if err != nil {
		t.Fatalf("encoding: %v", err)
	}

	for _, key := range []string{"task_id", "wait_until", "wait_timeout_ms", "excerpt_bytes", "excerpt_from"} {
		if strings.Contains(string(raw), key) {
			t.Errorf("a run with no task wrote %q: %s", key, raw)
		}
	}
}

// TestScanTaskRunsWithoutACaptureRoot covers a machine that never ran a command. The scan finds no
// task and no error, so the first poll for an unknown id answers unknown, not an internal error.
func TestScanTaskRunsWithoutACaptureRoot(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	got, err := ScanTaskRuns()
	if err != nil || len(got) != 0 {
		t.Fatalf("scan = %v, %v; want an empty map", got, err)
	}
}

func poolTaskFixture(id string) TaskInfo {
	info := taskInfoFixture(id)
	zero := 0
	info.TaskTool = "cg_run_many"
	info.ExcerptBytes = &zero

	return info
}

// TestTaskInfoExcerptBytesTellsZeroFromAbsent covers the excerpt field's three states. A pool that
// asked for no excerpts records an explicit zero, and a restarted server must not read that as the
// default. A record written before the field was a pointer carries a plain number, and a record with
// no value must stay empty on disk. The test would catch an int field with omitempty, which drops the
// zero and turns a pool's "no excerpts" into the default.
func TestTaskInfoExcerptBytesTellsZeroFromAbsent(t *testing.T) {
	zero, some := 0, 4096

	tests := []struct {
		Name string
		In   TaskInfo
		Want string
	}{
		{Name: "an explicit zero is written", In: TaskInfo{TaskID: "t", ExcerptBytes: &zero}, Want: `"excerpt_bytes":0`},
		{Name: "a value is written", In: TaskInfo{TaskID: "t", ExcerptBytes: &some}, Want: `"excerpt_bytes":4096`},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			raw, err := json.Marshal(test.In)
			if err != nil {
				t.Fatalf("encoding: %v", err)
			}

			if !strings.Contains(string(raw), test.Want) {
				t.Errorf("record = %s, want %s", raw, test.Want)
			}

			var back TaskInfo
			if err := json.Unmarshal(raw, &back); err != nil {
				t.Fatalf("decoding: %v", err)
			}

			if back.ExcerptBytes == nil || *back.ExcerptBytes != *test.In.ExcerptBytes {
				t.Errorf("round trip = %v, want %d", back.ExcerptBytes, *test.In.ExcerptBytes)
			}
		})
	}

	raw, err := json.Marshal(TaskInfo{TaskID: "t"})
	if err != nil || strings.Contains(string(raw), "excerpt_bytes") {
		t.Errorf("a record with no excerpt value wrote one: %s, %v", raw, err)
	}

	var old TaskInfo
	if err := json.Unmarshal([]byte(`{"task_id":"t","excerpt_bytes":4096}`), &old); err != nil || old.ExcerptBytes == nil || *old.ExcerptBytes != 4096 {
		t.Errorf("a record written with a plain number decoded to %+v, %v", old.ExcerptBytes, err)
	}
}

// TestSupervisePoolRecordsTheTaskOnItsManifestOnly covers where a pool's task fields land. The
// manifest names the task and says which tool started it, with an explicit zero excerpt cap kept. The
// member runs carry none of it, so a scan finds one record for the task id. The test would catch a
// pool that stamped its members too, which makes one task id name several records.
func TestSupervisePoolRecordsTheTaskOnItsManifestOnly(t *testing.T) {
	id, dir := newPoolTestDir(t)

	spec := poolSpec(t, []string{"echo", "one"}, []string{"echo", "two"})
	spec.TaskInfo = poolTaskFixture("task-P")

	if _, err := runPool(t, dir, spec); err != nil {
		t.Fatalf("supervisePool: %v", err)
	}

	m := readManifest(t, dir)
	if m.TaskID != "task-P" || m.TaskTool != "cg_run_many" || m.WaitTimeoutMs != 60000 || m.WaitUntil == nil || m.ExcerptBytes == nil || *m.ExcerptBytes != 0 {
		t.Errorf("manifest task fields = %+v, want the pool's, with an explicit zero excerpt cap", m.TaskInfo)
	}

	for i, rec := range m.Runs {
		meta, err := ReadMeta(filepath.Join(CaptureRoot(), rec.RunID))
		if err != nil {
			t.Fatalf("ReadMeta on member %d: %v", i, err)
		}

		if meta.TaskInfo.TaskID != "" || meta.TaskTool != "" || meta.ExcerptBytes != nil || meta.WaitUntil != nil {
			t.Errorf("member %d carries task fields: %+v", i, meta.TaskInfo)
		}
	}

	got, err := ScanTaskRuns()
	if err != nil || got["task-P"] != id {
		t.Fatalf("scan = %v, %v; want task-P to name the pool %s", got, err, id)
	}

	if len(got) != 1 {
		t.Errorf("scan = %v, want one record for the task", got)
	}

	run, err := ReadTaskRun(id)
	if err != nil {
		t.Fatalf("ReadTaskRun: %v", err)
	}

	if run.Pool == nil || run.State != RunStateFinished {
		t.Fatalf("pool read as state %q, pool %v; want a finished pool", run.State, run.Pool)
	}

	if info := run.Info(); info == nil || info.TaskID != "task-P" || info.TaskTool != "cg_run_many" {
		t.Errorf("Info() = %+v, want the manifest's task fields", info)
	}
}

// TestPoolSupervisedStartFailureKeepsTheTask covers a pool that never started. Its only record is
// debug.json, which must name the task and the tool, so a restarted server can answer with the start
// error in a pool's shape. The test would catch a failed start that dropped the fields.
func TestPoolSupervisedStartFailureKeepsTheTask(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	spec := poolSpec(t, []string{"echo", "one"})
	spec.Repeat = -1
	spec.TaskInfo = poolTaskFixture("task-F")

	_, err := PoolSupervised(spec)

	var sf *StartFailure
	if !errors.As(err, &sf) {
		t.Fatalf("PoolSupervised error = %v, want *StartFailure", err)
	}

	dbg, err := ReadStartDebug(sf.Dir)
	if err != nil {
		t.Fatalf("ReadStartDebug: %v", err)
	}

	if dbg.TaskID != "task-F" || dbg.TaskTool != "cg_run_many" || dbg.ExcerptBytes == nil || *dbg.ExcerptBytes != 0 {
		t.Errorf("debug task fields = %+v, want the pool's", dbg.TaskInfo)
	}

	got, err := ScanTaskRuns()
	if err != nil || got["task-F"] != sf.RunID {
		t.Errorf("scan = %v, %v; want task-F to name %s", got, err, sf.RunID)
	}

	run, err := ReadTaskRun(sf.RunID)
	if err != nil || run.State != RunStateFailed || run.Info() == nil || run.Info().TaskTool != "cg_run_many" {
		t.Errorf("ReadTaskRun = %+v, %v; want a failed start naming the pool tool", run, err)
	}
}

// TestReadTaskRunClassifiesAPool covers the three states a pool directory can be in when a restarted
// server reads it. A pool that is still going and one whose supervisor died both lack a final
// manifest, and only the released lock tells them apart. The test would catch a reader that took an
// abandoned pool for a running one, which a task would then wait on forever.
func TestReadTaskRunClassifiesAPool(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	finished := time.Date(2026, 12, 21, 12, 5, 0, 0, time.UTC)
	base := PoolManifest{Commands: [][]string{{"true"}}, StartedAt: finished.Add(-time.Minute), TaskInfo: poolTaskFixture("task-P")}

	done := base
	done.ID, done.FinishedAt = "AAAAAA", &finished

	running := base
	running.ID = "BBBBBB"

	dead := base
	dead.ID = "CCCCCC"

	seedPoolDir(t, "AAAAAA", &done)
	seedPoolDir(t, "BBBBBB", &running)

	deadDir := seedPoolDir(t, "CCCCCC", &dead)
	if err := os.WriteFile(filepath.Join(deadDir, LockFilename), nil, 0o600); err != nil {
		t.Fatalf("writing the released lock: %v", err)
	}

	for id, want := range map[string]string{"AAAAAA": RunStateFinished, "BBBBBB": RunStateRunning, "CCCCCC": RunStateAbandoned} {
		run, err := ReadTaskRun(id)
		if err != nil {
			t.Fatalf("ReadTaskRun %s: %v", id, err)
		}

		if run.State != want || run.Pool == nil {
			t.Errorf("%s = state %q, pool %v; want %q", id, run.State, run.Pool, want)
		}
	}
}
