package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/ripta/rt/pkg/cg/model"
)

func TestHandleMetaSuccess(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	sig := 15
	seedRunDir(t, "AAAAAA", &model.Meta{
		RunInfo:     model.RunInfo{ID: "AAAAAA", Command: []string{"echo", "hi"}},
		ExitCode:    -1,
		Signal:      &sig,
		DurationMs:  12,
		StdoutLines: 1,
		Usage:       &model.Usage{Source: model.UsageSourceRusageChildren, UserUS: 8000, SystemUS: 3000},
	})

	_, out, err := handleMeta(context.Background(), nil, metaInput{ID: "AAAAAA"})
	if err != nil {
		t.Fatalf("handleMeta: %v", err)
	}
	if out.ID != "AAAAAA" {
		t.Errorf("ID = %q, want AAAAAA", out.ID)
	}
	if out.State != "finished" {
		t.Errorf("State = %q, want finished", out.State)
	}
	if out.ExitCode == nil || *out.ExitCode != -1 {
		t.Errorf("ExitCode = %v, want -1", out.ExitCode)
	}
	if out.Signal == nil || *out.Signal != 15 {
		t.Errorf("Signal = %v, want 15", out.Signal)
	}
	if out.StdoutLines == nil || *out.StdoutLines != 1 {
		t.Errorf("StdoutLines = %v, want 1", out.StdoutLines)
	}
	if out.Usage == nil || out.Usage.Source != model.UsageSourceRusageChildren || out.Usage.UserUS != 8000 {
		t.Errorf("Usage = %+v, want source=%s user_us=8000", out.Usage, model.UsageSourceRusageChildren)
	}
}

func TestHandleMetaReportsSessionID(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	seedRunDir(t, "AAAAAA", &model.Meta{
		RunInfo: model.RunInfo{ID: "AAAAAA", Command: []string{"echo", "hi"}, SessionID: "SESS"},
	})

	_, out, err := handleMeta(context.Background(), nil, metaInput{ID: "AAAAAA"})
	if err != nil {
		t.Fatalf("handleMeta: %v", err)
	}
	if out.SessionID != "SESS" {
		t.Errorf("SessionID = %q, want %q", out.SessionID, "SESS")
	}
}

func TestHandleMetaPoolReportsSessionID(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	m := runningPoolManifest("AAAAAA")
	m.SessionID = "SESS"
	seedPoolDir(t, "AAAAAA", m)

	_, out, err := handleMeta(context.Background(), nil, metaInput{ID: "AAAAAA"})
	if err != nil {
		t.Fatalf("handleMeta: %v", err)
	}
	if out.Manifest == nil {
		t.Fatalf("Manifest is nil, want the pool manifest")
	}
	if out.Manifest.SessionID != "SESS" {
		t.Errorf("Manifest.SessionID = %q, want %q", out.Manifest.SessionID, "SESS")
	}
}

func TestHandleMetaUnknownID(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, _, err := handleMeta(context.Background(), nil, metaInput{ID: "ZZZZZZ"})
	if err == nil {
		t.Fatalf("expected error for unknown ID")
	}
	if !strings.Contains(err.Error(), "unknown run id: ZZZZZZ") {
		t.Errorf("error = %q, want to contain unknown run id message", err.Error())
	}
}

func TestHandleMetaInvalidID(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	_, _, err := handleMeta(context.Background(), nil, metaInput{ID: "lowercase"})
	if err == nil {
		t.Fatalf("expected error for invalid ID format")
	}
	if !strings.Contains(err.Error(), "unknown run id") {
		t.Errorf("error = %q, want unknown run id message", err.Error())
	}
}

func TestHandleMetaInFlight(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	seedRunDir(t, "AAAAAA", nil)

	_, out, err := handleMeta(context.Background(), nil, metaInput{ID: "AAAAAA"})
	if err != nil {
		t.Fatalf("handleMeta: %v", err)
	}
	if out.ID != "AAAAAA" {
		t.Errorf("ID = %q, want AAAAAA", out.ID)
	}
	if out.State != "running" {
		t.Errorf("State = %q, want running", out.State)
	}
	if out.Command != nil {
		t.Errorf("Command = %v, want nil for in-flight", out.Command)
	}
	if out.ExitCode != nil {
		t.Errorf("ExitCode = %v, want nil for in-flight", out.ExitCode)
	}
	if out.StartedAt != nil {
		t.Errorf("StartedAt = %v, want nil for in-flight", out.StartedAt)
	}
	if out.Usage != nil {
		t.Errorf("Usage = %v, want nil for in-flight", out.Usage)
	}
}

func TestHandleMetaPool(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	m := runningPoolManifest("PPPPPP")
	dir := seedPoolDir(t, "PPPPPP", m)
	seedLockFile(t, dir)

	_, out, err := handleMeta(context.Background(), nil, metaInput{ID: "PPPPPP"})
	if err != nil {
		t.Fatalf("handleMeta: %v", err)
	}
	if out.State != "abandoned" {
		t.Errorf("State = %q, want abandoned for a released lock", out.State)
	}
	if out.Manifest == nil || out.Manifest.ID != "PPPPPP" || len(out.Manifest.Runs) != 1 {
		t.Errorf("Manifest = %+v, want the seeded manifest", out.Manifest)
	}

	holdRunLock(t, dir)
	_, out, err = handleMeta(context.Background(), nil, metaInput{ID: "PPPPPP"})
	if err != nil {
		t.Fatalf("handleMeta: %v", err)
	}
	if out.State != "running" {
		t.Errorf("State = %q, want running for a held lock", out.State)
	}

	finishPoolManifest(m)
	if err := model.WritePoolManifest(dir, m); err != nil {
		t.Fatalf("WritePoolManifest: %v", err)
	}
	_, out, err = handleMeta(context.Background(), nil, metaInput{ID: "PPPPPP"})
	if err != nil {
		t.Fatalf("handleMeta: %v", err)
	}
	if out.State != "finished" {
		t.Errorf("State = %q, want finished", out.State)
	}
	if out.Manifest == nil || out.Manifest.FinishedAt == nil {
		t.Errorf("Manifest = %+v, want finished_at set", out.Manifest)
	}
}

func TestHandleMetaInFlightWithStartInfo(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	dir := seedRunDir(t, "AAAAAA", nil)
	if err := model.WriteStartInfo(dir, &model.StartInfo{RunInfo: model.RunInfo{Command: []string{"sleep", "9"}, Cwd: "/work"}}); err != nil {
		t.Fatalf("WriteStartInfo: %v", err)
	}

	_, out, err := handleMeta(context.Background(), nil, metaInput{ID: "AAAAAA"})
	if err != nil {
		t.Fatalf("handleMeta: %v", err)
	}
	if out.State != "running" {
		t.Errorf("State = %q, want running", out.State)
	}
	if out.Cwd != "/work" {
		t.Errorf("Cwd = %q, want /work from start.json", out.Cwd)
	}
	if len(out.Command) != 2 || out.Command[0] != "sleep" {
		t.Errorf("Command = %v, want start.json command", out.Command)
	}
}

// TestHandleMetaReportsTaskFields covers run record parity for the task fields. cg_meta must show
// the task id, the end of the wait, and the excerpt arguments for a finished run, a running run, and
// one that failed to start. A reader that showed them for one state only would hide which task owns a
// run.
func TestHandleMetaReportsTaskFields(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	until := time.Date(2026, 12, 21, 12, 1, 0, 0, time.UTC)
	task := model.TaskInfo{TaskID: "task-1", WaitUntil: &until, WaitTimeoutMs: 60000, ExcerptBytes: 10, ExcerptFrom: "tail"}

	seedRunDir(t, "AAAAAA", &model.Meta{RunInfo: model.RunInfo{ID: "AAAAAA", Command: []string{"true"}, TaskInfo: task}})

	running := seedRunDir(t, "BBBBBB", nil)
	if err := model.WriteStartInfo(running, &model.StartInfo{RunInfo: model.RunInfo{ID: "BBBBBB", Command: []string{"true"}, TaskInfo: task}}); err != nil {
		t.Fatalf("WriteStartInfo: %v", err)
	}

	failed := seedRunDir(t, "CCCCCC", nil)
	if err := model.WriteStartDebug(failed, &model.StartDebug{RunInfo: model.RunInfo{ID: "CCCCCC", Command: []string{"true"}, TaskInfo: task}, StartError: "boom"}); err != nil {
		t.Fatalf("WriteStartDebug: %v", err)
	}

	for _, id := range []string{"AAAAAA", "BBBBBB", "CCCCCC"} {
		_, out, err := handleMeta(context.Background(), nil, metaInput{ID: id})
		if err != nil {
			t.Fatalf("handleMeta %s: %v", id, err)
		}

		got := out.TaskInfo
		if id == "CCCCCC" && out.Debug != nil {
			got = out.Debug.TaskInfo
		}

		if got.TaskID != "task-1" || got.WaitUntil == nil || !got.WaitUntil.Equal(until) || got.WaitTimeoutMs != 60000 || got.ExcerptFrom != "tail" || got.ExcerptBytes != 10 {
			t.Errorf("%s task fields = %+v, want %+v", id, got, task)
		}
	}
}
