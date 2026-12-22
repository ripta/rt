package model

import (
	"errors"
	"fmt"
	"io/fs"
)

// ScanTaskRuns maps the id of every MCP task that started a run to that run's id. A run whose
// records carry no task id is left out. A capture root that does not exist holds no task.
//
// The scan reads every run directory, so a caller that polls must cache its answer.
func ScanTaskRuns() (map[string]string, error) {
	rows, err := ListRunRows(RunFilter{Pool: RunPoolAny})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return map[string]string{}, nil
		}

		return nil, fmt.Errorf("scanning runs for task ids: %w", err)
	}

	out := make(map[string]string)

	for _, r := range rows {
		var id string

		switch {
		case r.pool != nil:
			id = r.pool.TaskID
		case r.meta != nil:
			id = r.meta.TaskID
		case r.debug != nil:
			id = r.debug.TaskID
		case r.start != nil:
			id = r.start.TaskID
		}

		if id != "" {
			out[id] = r.ID()
		}
	}

	return out, nil
}

// TaskRun is one run or pool as a restarted server reads it to answer for the task that started it.
// State is one of the RunState constants. Meta is set for a finished run, Debug for one that failed to
// start, and Start for one that was still running when its directory was read. Pool is set instead of
// those for a pool that started, whatever state it is in. A pool that failed to start has a Debug
// record like a run's, whose TaskTool says it was a pool.
type TaskRun struct {
	ID    string
	Dir   string
	State string
	Meta  *Meta
	Debug *StartDebug
	Start *StartInfo
	Pool  *PoolManifest
}

// Info returns the shared start-time record of the run, or nil when no record survived. A pool has no
// run record, so it reports its manifest's task fields, with the manifest's id, start, and directory.
func (r *TaskRun) Info() *RunInfo {
	switch {
	case r.Pool != nil:
		return &RunInfo{ID: r.Pool.ID, Cwd: r.Pool.Cwd, SessionID: r.Pool.SessionID, StartedAt: r.Pool.StartedAt, TaskInfo: r.Pool.TaskInfo}
	case r.Meta != nil:
		return &r.Meta.RunInfo
	case r.Debug != nil:
		return &r.Debug.RunInfo
	case r.Start != nil:
		return &r.Start.RunInfo
	}

	return nil
}

// ReadTaskRun classifies one run directory by the records it holds, as `cg ls` does. A run with no lock
// and no start record has no liveness signal, so it reads as unknown, never as running.
func ReadTaskRun(id string) (*TaskRun, error) {
	dir, err := LookupRunDir(id)

	run := &TaskRun{ID: id, Dir: dir}

	switch {
	case err == nil:
		m, err := ReadMeta(dir)
		if err != nil {
			return nil, fmt.Errorf("reading meta.json for %s: %w", id, err)
		}

		run.State, run.Meta = RunStateFinished, m

	case errors.Is(err, ErrFailedRun):
		d, err := ReadStartDebug(dir)
		if err != nil {
			return nil, fmt.Errorf("reading debug.json for %s: %w", id, err)
		}

		run.State, run.Debug = RunStateFailed, d

	case errors.Is(err, ErrIncompleteRun):
		if m, perr := ReadPoolManifest(dir); perr == nil {
			run.State, run.Pool = PoolState(dir, m), m

			return run, nil
		}

		hasLock := LockFileExists(dir)
		abandoned := RunLockReleased(dir)

		if s, err := ReadStartInfo(dir); err == nil {
			run.Start = s
		}

		switch {
		case !hasLock && run.Start == nil:
			run.State = RunStateUnknown
		case abandoned:
			run.State = RunStateAbandoned
		default:
			run.State = RunStateRunning
		}

	default:
		return nil, err
	}

	return run, nil
}
