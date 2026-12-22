package model

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func taskInfoFixture(id string) TaskInfo {
	until := time.Date(2026, 12, 21, 12, 1, 0, 0, time.UTC)

	return TaskInfo{TaskID: id, WaitUntil: &until, WaitTimeoutMs: 60000, ExcerptBytes: 100, ExcerptFrom: "tail"}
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
