package mcp

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

const (
	defaultListLimit = 20
	maxListLimit     = 1000

	listStateAll = "all"

	listPoolNone = "none"
	listPoolAny  = "any"

	listKindPool = "pool"
)

// clampListLimit applies the limit rule the list-shaped tools share. A limit of 0 or less means
// the default, and one above the cap means the cap.
func clampListLimit(limit int) int {
	if limit <= 0 {
		return defaultListLimit
	}
	if limit > maxListLimit {
		return maxListLimit
	}

	return limit
}

// listInput is the argument shape for `cg_list`.
type listInput struct {
	Limit     int    `json:"limit,omitempty" jsonschema:"maximum number of runs to return; default 20, max 1000"`
	State     string `json:"state,omitempty" jsonschema:"which runs to surface: all|finished|running|failed|abandoned|unknown; default all"`
	Pool      string `json:"pool,omitempty" jsonschema:"pool handling: empty collapses members behind one row per pool, a pool ID lists that pool's members, \"none\" lists only standalone runs, \"any\" lists everything uncollapsed"`
	SessionID string `json:"session_id,omitempty" jsonschema:"only include runs and pools tagged with this cg mcp session ID (the session_id from cg_info); spans standalone and pool rows, and an unmatched session returns an empty list rather than an error"`
	ExitCode  string `json:"exit_code,omitempty" jsonschema:"filter finished runs by exit code: N (equals), !=N, >=N, >N, <N, or <=N; runs with no exit code never match and pool summary rows always pass through regardless"`
	Since     string `json:"since,omitempty" jsonschema:"only include runs started at or after TIME: a relative duration meaning ago (e.g. 4h, 7d), an RFC3339 timestamp, or a bare YYYY-MM-DD date at local midnight"`
	Before    string `json:"before,omitempty" jsonschema:"only include runs started strictly before TIME, same grammar as since"`
}

// listOutput is the result shape for `cg_list`.
type listOutput struct {
	Runs []listRun `json:"runs"`
}

// listRun is a single row in the cg_list response. Only `id` and `state` are
// guaranteed; the remaining meta-derived fields are populated for finished runs
// only. In-flight and abandoned rows carry `command` and `started_at` from
// start.json. When start.json is absent, `started_at` falls back to the run
// dir's mtime and `started_at_approx` is set, so callers can tell an estimate
// from a measurement. A row with no lock file, pid file, or start.json at all
// carries no liveness signal whatsoever and is reported as state: "unknown"
// rather than "running". Failed rows carry `start_error` and `command`.
//
// Pool rows carry kind: "pool" and member counts instead of a command; their
// timestamps come from the manifest. Member rows name their pool in `pool`.
type listRun struct {
	ID              string            `json:"id"`
	State           string            `json:"state"`
	Kind            string            `json:"kind,omitempty"`
	Pool            string            `json:"pool,omitempty"`
	SessionID       string            `json:"session_id,omitempty"`
	Counts          *model.PoolCounts `json:"counts,omitempty"`
	Command         []string          `json:"command,omitempty"`
	StartedAt       *time.Time        `json:"started_at,omitempty"`
	StartedAtApprox bool              `json:"started_at_approx,omitempty"`
	FinishedAt      *time.Time        `json:"finished_at,omitempty"`
	DurationMs      *int64            `json:"duration_ms,omitempty"`
	ExitCode        *int              `json:"exit_code,omitempty"`
	Signal          *int              `json:"signal,omitempty"`
	StdoutLines     *int64            `json:"stdout_lines,omitempty"`
	StderrLines     *int64            `json:"stderr_lines,omitempty"`
	StartError      string            `json:"start_error,omitempty"`
}

func registerList(s *mcpsdk.Server) {
	addTool(s, &mcpsdk.Tool{
		Name:        "cg_list",
		Description: "List recent capture runs, most-recent-first by directory mtime. The `state` input filters to all (default), finished, running, failed, abandoned, or unknown runs. Failed rows include state: \"failed\" and start_error. Running and abandoned rows carry id, state, command, and started_at from start.json, falling back to the run dir's mtime (with started_at_approx: true) when start.json is absent. An abandoned run is one whose supervisor died before recording the run's exit. A run with no lock file, pid file, or start.json at all carries no liveness signal and is reported as state: \"unknown\" rather than \"running\". The `exit_code` input filters finished runs by exit code: N (equals), !=N, >=N, >N, <N, or <=N; runs with no exit code (running, abandoned, unknown, start-failed) never match, and pool summary rows always pass through regardless of exit_code. The `since`/`before` inputs filter by start time: TIME accepts a relative duration meaning ago (e.g. 4h, 7d), a full RFC3339 timestamp, or a bare YYYY-MM-DD date at local midnight; since is inclusive, before is exclusive, and unlike exit_code these bounds do apply to pool rows, using the pool's own precise started_at. Pool members collapse behind one row per pool with kind: \"pool\" and member counts; the `pool` input expands them: a pool ID lists that pool's members, \"none\" lists only standalone runs, \"any\" lists everything uncollapsed. The `session_id` input filters to runs and pools stamped with that cg server session (from cg_info); it spans standalone and pool rows alike, and an unmatched session returns an empty list rather than an error.",
	}, handleList)
}

func handleList(_ context.Context, _ *mcpsdk.CallToolRequest, in listInput) (*mcpsdk.CallToolResult, listOutput, error) {
	limit := clampListLimit(in.Limit)

	poolFilter := in.Pool
	switch {
	case poolFilter == "", poolFilter == listPoolNone, poolFilter == listPoolAny, model.IsValidRunID(poolFilter):
	default:
		return nil, listOutput{}, fmt.Errorf("invalid pool %q: want a pool ID, none, or any", in.Pool)
	}

	state := in.State
	if state == "" {
		state = listStateAll
	}
	switch state {
	case listStateAll, stateFinished, stateRunning, stateFailed, stateAbandoned, stateUnknown:
	default:
		return nil, listOutput{}, fmt.Errorf("invalid state %q: want all|finished|running|failed|abandoned|unknown", in.State)
	}

	var exitFilter *model.ExitCodeFilter
	if in.ExitCode != "" {
		f, err := model.ParseExitCodeFilter(in.ExitCode)
		if err != nil {
			return nil, listOutput{}, fmt.Errorf("invalid exit_code: %w", err)
		}
		exitFilter = &f
	}

	now := time.Now()
	var sinceT, beforeT *time.Time
	if in.Since != "" {
		t, err := model.ParseFilterTime(in.Since, now)
		if err != nil {
			return nil, listOutput{}, fmt.Errorf("invalid since: %w", err)
		}
		sinceT = &t
	}
	if in.Before != "" {
		t, err := model.ParseFilterTime(in.Before, now)
		if err != nil {
			return nil, listOutput{}, fmt.Errorf("invalid before: %w", err)
		}
		beforeT = &t
	}
	timeFilter, err := model.NewTimeRangeFilter(sinceT, beforeT)
	if err != nil {
		return nil, listOutput{}, err
	}

	rows, err := model.ListRunRows(model.RunFilter{
		Pool:      poolFilter,
		State:     state,
		ExitCode:  exitFilter,
		Time:      timeFilter,
		SessionID: in.SessionID,
	})
	if errors.Is(err, fs.ErrNotExist) {
		return nil, listOutput{Runs: []listRun{}}, nil
	}
	if err != nil {
		return nil, listOutput{}, err
	}

	sort.Slice(rows, func(i, j int) bool {
		return rows[i].Mtime().After(rows[j].Mtime())
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}

	out := listOutput{Runs: make([]listRun, len(rows))}
	for i, r := range rows {
		out.Runs[i] = listRunFromRow(r)
	}
	return nil, out, nil
}

// listRunFromRow converts one classified row to its cg_list shape.
func listRunFromRow(r model.RunRow) listRun {
	switch {
	case r.Pool() != nil:
		m := r.Pool()
		counts := m.Counts()
		started := m.StartedAt
		return listRun{
			ID:         r.ID(),
			State:      r.State(),
			Kind:       listKindPool,
			SessionID:  m.SessionID,
			Counts:     &counts,
			StartedAt:  &started,
			FinishedAt: m.FinishedAt,
		}
	case r.Debug() != nil:
		dbg := r.Debug()
		started := dbg.StartedAt
		return listRun{
			ID:         r.ID(),
			State:      stateFailed,
			Pool:       dbg.Pool,
			SessionID:  dbg.SessionID,
			Command:    dbg.Command,
			StartedAt:  &started,
			StartError: dbg.StartError,
		}
	case r.Meta() != nil:
		meta := r.Meta()
		started := meta.StartedAt
		finished := meta.FinishedAt
		duration := meta.DurationMs
		exit := meta.ExitCode
		stdoutLines := meta.StdoutLines
		stderrLines := meta.StderrLines
		out := listRun{
			ID:          meta.ID,
			State:       stateFinished,
			Pool:        meta.Pool,
			SessionID:   meta.SessionID,
			Command:     meta.Command,
			StartedAt:   &started,
			FinishedAt:  &finished,
			DurationMs:  &duration,
			ExitCode:    &exit,
			StdoutLines: &stdoutLines,
			StderrLines: &stderrLines,
		}
		if meta.Signal != nil {
			sig := *meta.Signal
			out.Signal = &sig
		}
		return out
	}

	// A running capture writes start.json with its command and precise start time. Without it the
	// run dir's mtime stands in, and the row says so.
	out := listRun{ID: r.ID(), State: r.State()}
	if si := r.Start(); si != nil {
		started := si.StartedAt
		out.StartedAt = &started
		out.Command = si.Command
		out.Pool = si.Pool
		out.SessionID = si.SessionID
		return out
	}

	started := r.Mtime()
	out.StartedAt = &started
	out.StartedAtApprox = true
	return out
}
