package mcp

import (
	"context"
	"fmt"
	"path/filepath"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/model"
)

// searchInput is the argument shape for `cg_search`. Exactly one of text or pattern must be set. The
// JSON names match the filter names that model.SearchFilterError reports.
type searchInput struct {
	Text            string `json:"text,omitempty" jsonschema:"fixed-string substring to match; mutually exclusive with pattern"`
	Pattern         string `json:"pattern,omitempty" jsonschema:"RE2 regular expression to match; mutually exclusive with text"`
	CaseInsensitive bool   `json:"case_insensitive,omitempty" jsonschema:"fold case when matching"`
	Since           string `json:"since,omitempty" jsonschema:"only search runs started, and notes created, at or after TIME: a relative duration meaning ago (e.g. 4h, 7d), an RFC3339 timestamp, or a bare YYYY-MM-DD date at local midnight"`
	Before          string `json:"before,omitempty" jsonschema:"only search runs started, and notes created, strictly before TIME, same grammar as since"`
	SessionID       string `json:"session_id,omitempty" jsonschema:"only search runs tagged with this cg mcp session ID (the session_id from cg_info); returns no notes"`
	State           string `json:"state,omitempty" jsonschema:"which runs to search: all|finished|running|failed|abandoned|unknown; default all; anything but all returns no notes"`
	ExitCode        string `json:"exit_code,omitempty" jsonschema:"filter finished runs by exit code: N (equals), !=N, >=N, >N, <N, or <=N; returns no notes"`
	Cwd             string `json:"cwd,omitempty" jsonschema:"only search runs whose recorded working directory matches this absolute path; a relative path is rejected; returns no notes"`
	Pool            string `json:"pool,omitempty" jsonschema:"a pool ID to search that pool's members, \"none\" for standalone runs only, or \"any\" (the default) for every run; a pool ID or none returns no notes"`
	Limit           int    `json:"limit,omitempty" jsonschema:"maximum number of records to return; default 20, max 1000"`
}

// searchRecord and searchOutput are the wire shapes for `cg_search`. They alias the shared engine
// types so the MCP response and `cg search -o json` stay identical.
type searchRecord = model.SearchRecord
type searchOutput = model.SearchResult

func registerSearch(s *mcpsdk.Server) {
	addTool(s, &mcpsdk.Tool{
		Name:        "cg_search",
		Description: "Find the runs and notes that hold a string, in one call. Searches every run's captured stdout and stderr, every run's command line, and every note's message and tags. Supply exactly one of text (fixed string) or pattern (RE2 regex), and optionally case_insensitive. Returns the same JSON as `cg search -o json`: one record per place that matched, never the matching lines. A record names its kind (run or note), its id, the place (stdout, stderr, command, message, or tags), a match count, and a one-line preview of the first match. Records are newest first. `limit` counts records, not runs: a run yields up to three records and a note up to two. It defaults to 20 and is capped at 1000. `truncated` is true when the scan stopped at the limit with something left unscanned, so more records may or may not exist. The since, before, session_id, state, exit_code, cwd, and pool inputs narrow which runs are searched, as the cg_list filters do. since and before also apply to notes. A narrowing session_id, state, exit_code, cwd, or pool returns no notes. cwd must be an absolute path. Use cg_search to find which run or note holds a string. Use cg_grep to see every matching line in one run whose ID you know. Use cg_note_grep to get whole notes by message body.",
	}, handleSearch)
}

func handleSearch(ctx context.Context, _ *mcpsdk.CallToolRequest, in searchInput) (*mcpsdk.CallToolResult, searchOutput, error) {
	limit := clampListLimit(in.Limit)

	if in.Cwd != "" && !filepath.IsAbs(in.Cwd) {
		return nil, searchOutput{}, fmt.Errorf("invalid cwd %q: want an absolute path, since the server's working directory is not the caller's", in.Cwd)
	}

	out, err := model.Search(ctx, model.SearchOptions{
		Text:            in.Text,
		Pattern:         in.Pattern,
		CaseInsensitive: in.CaseInsensitive,
		Since:           in.Since,
		Before:          in.Before,
		SessionID:       in.SessionID,
		State:           in.State,
		ExitCode:        in.ExitCode,
		Cwd:             in.Cwd,
		Pool:            in.Pool,
		Limit:           limit,
	})
	if err != nil {
		return nil, searchOutput{}, err
	}

	return nil, out, nil
}
