package mcp

import (
	"encoding/json"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/ripta/rt/pkg/cg/model"
)

const (
	// taskRescanInterval is the most often a miss rescans the capture root. Claude Code polls an
	// unknown id every 2 seconds for 5 minutes, and a scan reads every run directory.
	taskRescanInterval = time.Minute

	// maxTaskAnswers bounds the finished answers the lookup keeps. They are kept so a terminal answer
	// never changes on a later poll.
	maxTaskAnswers = 256

	// maxTaskAnswerBytes bounds the finished answers by size as well. A held pool result measures about
	// 330 KB at worst, so the count alone would allow about 84 MB. The store holds 64 results near
	// 21 MB, and this is a little above that. An answer dropped for the bound is rebuilt from its run
	// record on the next poll, so the bound costs one read and never an answer.
	maxTaskAnswerBytes = 24 << 20

	// maxTaskRuns bounds the task-to-run entries registered by this server. Four times the store's cap
	// keeps every live task and a long tail of dropped ones. An evicted entry costs one rescan, since
	// the run record still names its task, so eviction never makes a live task unanswerable.
	maxTaskRuns = 4 * maxTasks
)

// taskRunLookup answers tasks/get for a task id the store does not hold, from the run record of the run
// that task started. A restarted server holds no task, and a live one drops a finished task for the
// cap. A task that never reached its run has no record, so its id stays unknown.
//
// The answers are the result the task would have held, except that the gate's warnings are lost: a
// restart result may lack the remember warning, the one exception to a result matching the
// synchronous call's.
type taskRunLookup struct {
	now  func() time.Time
	scan func() (map[string]string, error)

	mu sync.Mutex

	// runs holds the runs this server started, oldest first in runIDs. scanned holds the last scan's
	// result and is replaced whole, so scans never accumulate.
	runs     map[string]string
	runIDs   []string
	scanned  map[string]string
	final    map[string]*taskWire
	finalIDs []string
	sizes    map[string]int
	bytes    int
	lastScan time.Time
	scanDone bool
}

func newTaskRunLookup(now func() time.Time) *taskRunLookup {
	return &taskRunLookup{now: now, scan: model.ScanTaskRuns, runs: map[string]string{}, final: map[string]*taskWire{}, sizes: map[string]int{}}
}

// register records the run a task started, so a poll for a task the cap dropped needs no scan.
func (l *taskRunLookup) register(taskID, runID string) {
	if l == nil {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if _, ok := l.runs[taskID]; !ok {
		l.runIDs = append(l.runIDs, taskID)
	}

	l.runs[taskID] = runID

	for len(l.runIDs) > maxTaskRuns {
		delete(l.runs, l.runIDs[0])
		l.runIDs = l.runIDs[1:]

		// The next miss must scan at once, so an evicted live task is found without waiting out the
		// rescan interval.
		l.scanDone = false
	}
}

// answer is the layer's unknown hook. It reports false for an id with no run record.
func (l *taskRunLookup) answer(taskID string) (*taskWire, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if w, ok := l.final[taskID]; ok {
		c := *w

		return &c, true
	}

	runID, ok := l.runs[taskID]
	if !ok {
		runID, ok = l.scanned[taskID]
	}

	if !ok {
		now := l.now()
		if l.scanDone && now.Sub(l.lastScan) < taskRescanInterval {
			return nil, false
		}

		found, err := l.scan()
		if err != nil {
			return nil, false
		}

		l.scanned, l.scanDone, l.lastScan = found, true, now

		if runID, ok = found[taskID]; !ok {
			return nil, false
		}
	}

	run, err := model.ReadTaskRun(runID)
	if err != nil {
		return nil, false
	}

	w, terminal := l.wireFor(taskID, run)
	if w == nil {
		return nil, false
	}

	if terminal {
		l.keep(taskID, w)
	}

	c := *w

	return &c, true
}

// keep remembers a terminal answer, dropping the oldest while the count or the byte bound is
// reached. An answer larger than the byte bound is not kept.
func (l *taskRunLookup) keep(taskID string, w *taskWire) {
	size := 0
	if b, err := json.Marshal(w); err == nil {
		size = len(b)
	}

	if size > maxTaskAnswerBytes {
		return
	}

	for len(l.finalIDs) > 0 && (len(l.finalIDs) >= maxTaskAnswers || l.bytes+size > maxTaskAnswerBytes) {
		oldest := l.finalIDs[0]

		l.bytes -= l.sizes[oldest]

		delete(l.final, oldest)
		delete(l.sizes, oldest)

		l.finalIDs = l.finalIDs[1:]
	}

	l.final[taskID] = w
	l.sizes[taskID] = size
	l.bytes += size
	l.finalIDs = append(l.finalIDs, taskID)
}

// wireFor builds the task a run or pool record stands for, and whether the answer is final. A pool
// answers by the same rules, with a pool's result shape.
//
//   - A run that failed to start answers with the start-error result.
//   - A call that did not wait answers at once with the run id and that it started, as the
//     synchronous call does, whatever the run is doing now.
//   - A finished run answers with the run's result.
//   - A run still going answers working until the stored wait ends, then with the timed-out result.
//   - A run that died with no exit status fails. It is never a success.
func (l *taskRunLookup) wireFor(taskID string, run *model.TaskRun) (*taskWire, bool) {
	info := run.Info()
	if info == nil {
		return nil, false
	}

	w := &taskWire{
		TaskID:         taskID,
		CreatedAt:      info.StartedAt.UTC().Format(time.RFC3339Nano),
		LastUpdatedAt:  info.StartedAt.UTC().Format(time.RFC3339Nano),
		PollIntervalMs: approvalTaskPollMs,
	}

	if run.Pool != nil || info.TaskTool == toolRunMany {
		return l.poolWireFor(w, run, info)
	}

	capture := &model.CaptureRun{ID: run.ID, Dir: run.Dir}

	excerpt := defaultExcerptBytes
	if info.ExcerptBytes != nil && *info.ExcerptBytes > 0 {
		excerpt = *info.ExcerptBytes
	}

	switch {
	case run.State == model.RunStateFailed:
		w.Status = taskCompleted
		w.Result = toolResultOf(runOutput{ID: run.ID, StartError: run.Debug.StartError}, nil)

		return w, true

	case info.WaitTimeoutMs == 0:
		w.Status = taskCompleted
		w.Result = toolResultOf(runOutput{ID: run.ID, Started: true}, nil)

		return w, true

	case run.State == model.RunStateFinished:
		out := finishedOutput(capture, excerpt, info.ExcerptFrom)
		out.WaitTimeoutMsUsed = info.WaitTimeoutMs

		w.Status = taskCompleted
		w.LastUpdatedAt = run.Meta.FinishedAt.UTC().Format(time.RFC3339Nano)
		w.Result = toolResultOf(out, nil)

		return w, true

	case run.State == model.RunStateRunning:
		now := l.now()
		until := now

		if info.WaitUntil != nil {
			until = *info.WaitUntil
		}

		if now.Before(until) {
			w.Status = taskWorking
			w.StatusMessage = "Approved. The command is running as " + run.ID + "."
			w.LastUpdatedAt = now.UTC().Format(time.RFC3339Nano)

			return w, false
		}

		out := timedOutOutput(capture, excerpt, info.ExcerptFrom)
		out.WaitTimeoutMsUsed = info.WaitTimeoutMs
		out.timedOutFields = timedOutFieldsAt(until, info.StartedAt, info.StartedAt, expectedRun(info.Command, info.Cwd))

		w.Status = taskCompleted
		w.LastUpdatedAt = until.UTC().Format(time.RFC3339Nano)
		w.Result = toolResultOf(out, nil)

		return w, true
	}

	w.Status = taskFailed
	w.StatusMessage = "The run " + run.ID + " ended with no exit status. Read it with cg_meta."
	w.Error = &taskError{Code: jsonrpc.CodeInternalError, Message: w.StatusMessage}
	w.LastUpdatedAt = l.now().UTC().Format(time.RFC3339Nano)

	return w, true
}

// poolWireFor is wireFor for a pool. The manifest carries the task fields, and a pool that failed to
// start carries them in its debug record. A pool's excerpt cap treats an absent value as the default
// and an explicit zero as no excerpts, so the record keeps the two apart.
//
// A pool that died with no final manifest fails, as a run with no exit status does.
func (l *taskRunLookup) poolWireFor(w *taskWire, run *model.TaskRun, info *model.RunInfo) (*taskWire, bool) {
	excerpt := poolExcerptBytes(info.ExcerptBytes)

	switch {
	case run.State == model.RunStateFailed:
		w.Status = taskCompleted
		w.Result = toolResultOf(runManyOutput{ID: run.ID, StartError: run.Debug.StartError}, nil)

		return w, true

	case info.WaitTimeoutMs == 0:
		w.Status = taskCompleted
		w.Result = toolResultOf(runManyOutput{ID: run.ID, Started: true}, nil)

		return w, true

	case run.State == model.RunStateFinished:
		summary, err := buildPoolSummary(run.Dir, excerpt)
		if err != nil {
			return nil, false
		}

		w.Status = taskCompleted
		if run.Pool.FinishedAt != nil {
			w.LastUpdatedAt = run.Pool.FinishedAt.UTC().Format(time.RFC3339Nano)
		}

		w.Result = toolResultOf(runManyOutput{ID: run.ID, WaitTimeoutMsUsed: info.WaitTimeoutMs, poolSummary: summary}, nil)

		return w, true

	case run.State == model.RunStateRunning:
		now := l.now()
		until := now

		if info.WaitUntil != nil {
			until = *info.WaitUntil
		}

		if now.Before(until) {
			w.Status = taskWorking
			w.StatusMessage = "Approved. The pool is running as " + run.ID + "."
			w.LastUpdatedAt = now.UTC().Format(time.RFC3339Nano)

			return w, false
		}

		summary, err := buildPoolSummary(run.Dir, excerpt)
		if err != nil {
			return nil, false
		}

		out := runManyOutput{ID: run.ID, TimedOut: true, WaitTimeoutMsUsed: info.WaitTimeoutMs, poolSummary: summary}
		out.timedOutFields = timedOutFieldsAt(until, run.Pool.StartedAt, run.Pool.StartedAt, expectedPoolManifest(run.Pool))

		w.Status = taskCompleted
		w.LastUpdatedAt = until.UTC().Format(time.RFC3339Nano)
		w.Result = toolResultOf(out, nil)

		return w, true
	}

	w.Status = taskFailed
	w.StatusMessage = "The pool " + run.ID + " ended with no final status. Read it with cg_meta."
	w.Error = &taskError{Code: jsonrpc.CodeInternalError, Message: w.StatusMessage}
	w.LastUpdatedAt = l.now().UTC().Format(time.RFC3339Nano)

	return w, true
}
