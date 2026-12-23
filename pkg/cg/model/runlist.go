package model

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"time"
)

// RunRow is one run or pool directory under the capture root, classified by the records it holds.
// ListRunRows builds it for `cg ls`, `cg_list`, and `cg search`, so the three agree on what a
// directory is.
type RunRow struct {
	id        string
	mtime     time.Time
	meta      *Meta
	debug     *StartDebug
	start     *StartInfo
	abandoned bool
	unknown   bool
	pool      *PoolManifest
	poolState string
	memberOf  string
	cwd       string
	sessionID string
}

// lsRow is the name `cg ls` has always used for a RunRow.
type lsRow = RunRow

// ID returns the run directory's name.
func (r RunRow) ID() string { return r.id }

// Mtime returns the run directory's modification time.
func (r RunRow) Mtime() time.Time { return r.mtime }

// Meta returns the finished run's record, or nil.
func (r RunRow) Meta() *Meta { return r.meta }

// Debug returns the start-failure record, or nil.
func (r RunRow) Debug() *StartDebug { return r.debug }

// Start returns the in-flight run's start record, or nil.
func (r RunRow) Start() *StartInfo { return r.start }

// Pool returns the pool manifest when the row is a pool summary, or nil.
func (r RunRow) Pool() *PoolManifest { return r.pool }

// IsPool reports whether the row is a pool summary rather than a run.
func (r RunRow) IsPool() bool { return r.pool != nil }

// MemberOf returns the ID of the pool the run belongs to, or an empty string.
func (r RunRow) MemberOf() string { return r.memberOf }

// Cwd returns the working directory the row recorded, or an empty string.
func (r RunRow) Cwd() string { return r.cwd }

// SessionID returns the cg mcp session that spawned the row, or an empty string.
func (r RunRow) SessionID() string { return r.sessionID }

// State returns the row's canonical state label.
func (r RunRow) State() string { return r.state() }

// FilterStartTime returns the timestamp --since and --before compare the row against.
func (r RunRow) FilterStartTime() (time.Time, bool) { return r.filterStartTime() }

// Command returns the recorded argv, or nil when the row carries none.
func (r RunRow) Command() []string {
	switch {
	case r.meta != nil:
		return r.meta.Command
	case r.debug != nil:
		return r.debug.Command
	case r.start != nil:
		return r.start.Command
	default:
		return nil
	}
}

// state reports the row's canonical state label for --state filtering. A
// pool row reports its own pool state, which already uses the same
// running/finished/abandoned vocabulary. lsRowValues's displayed STATE column
// matches this value, except a pool row's is prefixed with "pool:".
func (r RunRow) state() string {
	switch {
	case r.pool != nil:
		return r.poolState
	case r.debug != nil:
		return RunStateFailed
	case r.meta != nil:
		return RunStateFinished
	case r.unknown:
		return RunStateUnknown
	case r.abandoned:
		return RunStateAbandoned
	default:
		return RunStateRunning
	}
}

// filterStartTime returns the timestamp --since/--before compares this row
// against, and whether one is available. Pool, finished, and start-failed
// rows carry a precise recorded StartedAt. Running and abandoned rows do too
// when start.json survived. Everything else falls back to the directory's
// mtime, the same approximate source formatLsRow already uses for display.
func (r RunRow) filterStartTime() (time.Time, bool) {
	switch {
	case r.pool != nil:
		return r.pool.StartedAt, true
	case r.debug != nil:
		return r.debug.StartedAt, true
	case r.meta != nil:
		return r.meta.StartedAt, true
	case r.start != nil:
		return r.start.StartedAt, true
	case !r.mtime.IsZero():
		return r.mtime, true
	default:
		return time.Time{}, false
	}
}

// ErrUnknownPool is returned when RunFilter.Pool names a pool that does not exist.
var ErrUnknownPool = errors.New("unknown pool id")

// Values of RunFilter.Pool that are not pool IDs. An unset Pool collapses each pool's members
// behind one summary row. none keeps only standalone runs. any keeps every row, uncollapsed.
const (
	RunPoolNone = "none"
	RunPoolAny  = "any"
)

// RunStateAll is the RunFilter.State value that disables state filtering. An empty State does too.
const RunStateAll = "all"

// RunFilter holds parsed filters over run rows. Callers validate and parse their own inputs, since
// each surface words its errors differently.
type RunFilter struct {
	// Pool is empty, RunPoolNone, RunPoolAny, or a pool ID.
	Pool string

	State string

	// ExitCode, Cwd, and a bound of Time are unset when nil. A pool summary row passes ExitCode.
	ExitCode  *ExitCodeFilter
	Time      TimeRangeFilter
	Cwd       *CwdFilter
	SessionID string
}

// ListRunRows reads the capture root, classifies each run and pool directory, and applies f in a
// fixed order: pool, state, exit code, time, cwd, session. The rows come back in directory order,
// unsorted and unlimited. A missing capture root surfaces as fs.ErrNotExist. A pool ID that names
// no pool yields an error.
func ListRunRows(f RunFilter) ([]RunRow, error) {
	root := CaptureRoot()
	entries, err := ReadCaptureRoot()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		return nil, fmt.Errorf("reading capture root: %w", err)
	}

	memberMode := f.Pool != "" && f.Pool != RunPoolNone && f.Pool != RunPoolAny

	rows := make([]RunRow, 0, len(entries))
	poolDirs := make(map[string]bool)
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !IsValidRunID(name) {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		row := RunRow{id: name, mtime: info.ModTime()}
		dir := filepath.Join(root, name)
		if m, err := ReadMeta(dir); err == nil {
			row.meta = m
			row.memberOf = m.Pool
			row.cwd = m.Cwd
			row.sessionID = m.SessionID
		} else if p, err := ReadPoolManifest(dir); err == nil {
			row.pool = p
			row.poolState = PoolState(dir, p)
			row.cwd = p.Cwd
			row.sessionID = p.SessionID
			poolDirs[name] = true
		} else if d, err := ReadStartDebug(dir); err == nil {
			row.debug = d
			row.memberOf = d.Pool
			row.cwd = d.Cwd
			row.sessionID = d.SessionID
		} else {
			hasLock := LockFileExists(dir)
			row.abandoned = RunLockReleased(dir)
			if s, err := ReadStartInfo(dir); err == nil {
				row.start = s
				row.memberOf = s.Pool
				row.cwd = s.Cwd
				row.sessionID = s.SessionID
			}
			row.unknown = !hasLock && row.start == nil
		}
		rows = append(rows, row)
	}

	// Collapse before truncating so a big pool cannot bury the listing. A
	// member whose pool dir is gone is an orphan and counts as standalone.
	kept := rows[:0]
	for _, r := range rows {
		switch {
		case memberMode:
			if r.memberOf != f.Pool {
				continue
			}
		case f.Pool == RunPoolAny:
		case f.Pool == RunPoolNone:
			if r.pool != nil || (r.memberOf != "" && poolDirs[r.memberOf]) {
				continue
			}
		default:
			if r.pool == nil && r.memberOf != "" && poolDirs[r.memberOf] {
				continue
			}
		}
		kept = append(kept, r)
	}
	rows = kept

	if memberMode && len(rows) == 0 && !poolDirs[f.Pool] {
		return nil, fmt.Errorf("%w: %s", ErrUnknownPool, f.Pool)
	}

	if f.State != "" && f.State != RunStateAll {
		kept = rows[:0]
		for _, r := range rows {
			if r.state() == f.State {
				kept = append(kept, r)
			}
		}
		rows = kept
	}

	if f.ExitCode != nil {
		kept = rows[:0]
		for _, r := range rows {
			switch {
			case r.pool != nil:
				kept = append(kept, r) // pool summary rows always pass through
			case r.meta != nil && f.ExitCode.Match(r.meta.ExitCode):
				kept = append(kept, r)
			}
		}
		rows = kept
	}

	if f.Time.Since != nil || f.Time.Before != nil {
		kept = rows[:0]
		for _, r := range rows {
			if t, ok := r.filterStartTime(); ok && f.Time.Match(t) {
				kept = append(kept, r)
			}
		}
		rows = kept
	}

	if f.Cwd != nil {
		kept = rows[:0]
		for _, r := range rows {
			if f.Cwd.Match(r.cwd) {
				kept = append(kept, r)
			}
		}
		rows = kept
	}

	// A plain equality match on the row's own session, spanning standalone and
	// pool rows. An unmatched session lists nothing rather than erroring.
	if f.SessionID != "" {
		kept = rows[:0]
		for _, r := range rows {
			if r.sessionID == f.SessionID {
				kept = append(kept, r)
			}
		}
		rows = kept
	}

	return rows, nil
}
