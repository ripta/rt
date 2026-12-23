package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/pflag"

	"github.com/ripta/rt/pkg/cg/model"
)

var searchToolBase = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

type searchToolRun struct {
	ID      string
	Command []string
	At      time.Time
	Stdout  string
	Stderr  string
	Exit    int
	Cwd     string
	Pool    string
}

func seedSearchToolRun(t *testing.T, r searchToolRun) {
	t.Helper()

	cmd := r.Command
	if cmd == nil {
		cmd = []string{"echo", "hi"}
	}

	dir := seedRunDir(t, r.ID, &model.Meta{
		RunInfo:  model.RunInfo{ID: r.ID, Command: cmd, StartedAt: r.At, Cwd: r.Cwd, Pool: r.Pool},
		ExitCode: r.Exit,
	})
	if err := os.WriteFile(filepath.Join(dir, "stdout"), []byte(r.Stdout), 0o644); err != nil {
		t.Fatalf("writing stdout: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stderr"), []byte(r.Stderr), 0o644); err != nil {
		t.Fatalf("writing stderr: %v", err)
	}
}

func callSearchTool(t *testing.T, args map[string]any) *mcpsdk.CallToolResult {
	t.Helper()

	ctx := context.Background()
	server := mustServer(t)(newServer("test", time.Now(), "SESS", &gate{blindlyAllow: true}, nil))

	serverTransport, clientTransport := mcpsdk.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server.Connect: %v", err)
	}
	t.Cleanup(func() { _ = ss.Close() })

	client := mcpsdk.NewClient(&mcpsdk.Implementation{Name: "test-client", Version: "0"}, nil)
	cs, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "cg_search", Arguments: args})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	return res
}

func searchToolResult(t *testing.T, res *mcpsdk.CallToolResult) model.SearchResult {
	t.Helper()

	if res.IsError {
		t.Fatalf("tool error: %s", toolErrorText(res))
	}

	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshaling structured content: %v", err)
	}

	var out model.SearchResult
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshaling search result: %v", err)
	}

	return out
}

func toolErrorText(res *mcpsdk.CallToolResult) string {
	var text strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcpsdk.TextContent); ok {
			text.WriteString(tc.Text)
		}
	}

	return text.String()
}

func indentSearchResult(t *testing.T, r model.SearchResult) string {
	t.Helper()

	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		t.Fatalf("marshaling search result: %v", err)
	}

	return string(data)
}

func runSearchCLI(t *testing.T, args ...string) model.SearchResult {
	t.Helper()

	var out, errOut bytes.Buffer

	cmd := model.NewSearchCommand()
	cmd.SetOut(&out)
	cmd.SetErr(&errOut)
	cmd.SetArgs(append([]string{"-o", "json"}, args...))

	if err := cmd.Execute(); err != nil {
		t.Fatalf("cg search: %v (stderr: %s)", err, errOut.String())
	}

	var res model.SearchResult
	if err := json.Unmarshal(out.Bytes(), &res); err != nil {
		t.Fatalf("unmarshaling CLI output %q: %v", out.String(), err)
	}

	return res
}

func seedSearchToolCorpus(t *testing.T) {
	t.Helper()

	t.Setenv("TMPDIR", t.TempDir())

	seedSearchToolRun(t, searchToolRun{ID: "AAAAA1", Command: []string{"go", "test", "./..."}, At: searchToolBase, Stdout: "ok needle one\nplain\n", Cwd: "/work"})
	seedSearchToolRun(t, searchToolRun{ID: "AAAAA2", At: searchToolBase.Add(time.Hour), Stderr: "boom needle\n", Exit: 1, Cwd: "/work"})
	seedSearchToolRun(t, searchToolRun{ID: "AAAAA3", At: searchToolBase.Add(2 * time.Hour), Stdout: "needle in pool\n", Cwd: "/other", Pool: "POOL01"})
	seedNote(t, "NOTE01", searchToolBase.Add(30*time.Minute), map[string]string{"commit": "needle123"}, "a needle in a note")
}

type searchParityTest struct {
	Name string
	Args map[string]any
	CLI  []string
}

var searchParityTests = []searchParityTest{
	{
		Name: "text",
		Args: map[string]any{"text": "needle"},
		CLI:  []string{"--text", "needle"},
	},
	{
		Name: "pattern ignoring case",
		Args: map[string]any{"pattern": "^NEEDLE", "case_insensitive": true},
		CLI:  []string{"--pattern", "^NEEDLE", "--ignore-case"},
	},
	{
		Name: "command line",
		Args: map[string]any{"text": "go test"},
		CLI:  []string{"--text", "go test"},
	},
	{
		Name: "failed runs",
		Args: map[string]any{"text": "needle", "state": "finished", "exit_code": "!=0"},
		CLI:  []string{"--text", "needle", "--state", "finished", "--exit-code", "!=0"},
	},
	{
		Name: "cwd",
		Args: map[string]any{"text": "needle", "cwd": "/work"},
		CLI:  []string{"--text", "needle", "--cwd", "/work"},
	},
	{
		Name: "pool",
		Args: map[string]any{"text": "needle", "pool": "none"},
		CLI:  []string{"--text", "needle", "--pool", "none"},
	},
	{
		Name: "time range",
		Args: map[string]any{"text": "needle", "since": "2026-12-01T12:30:00Z", "before": "2026-12-01T14:00:00Z"},
		CLI:  []string{"--text", "needle", "--since", "2026-12-01T12:30:00Z", "--before", "2026-12-01T14:00:00Z"},
	},
	{
		Name: "limit",
		Args: map[string]any{"text": "needle", "limit": 2},
		CLI:  []string{"--text", "needle", "--limit", "2"},
	},
	{
		Name: "no match",
		Args: map[string]any{"text": "absent"},
		CLI:  []string{"--text", "absent"},
	},
}

// TestSearchToolMatchesCLI proves the tool returns what `cg search -o json` prints for the same
// inputs. It catches an input the tool drops or maps to a different filter. It does not prove either
// side finds the right records, which the model tests do.
func TestSearchToolMatchesCLI(t *testing.T) {
	for _, test := range searchParityTests {
		t.Run(test.Name, func(t *testing.T) {
			seedSearchToolCorpus(t)

			got := indentSearchResult(t, searchToolResult(t, callSearchTool(t, test.Args)))
			want := indentSearchResult(t, runSearchCLI(t, test.CLI...))

			if got != want {
				t.Errorf("tool JSON differs from CLI JSON\n got: %s\nwant: %s", got, want)
			}
		})
	}
}

// TestSearchToolInputsMirrorCommandFlags catches a filter added to the command and left off the tool.
func TestSearchToolInputsMirrorCommandFlags(t *testing.T) {
	want := map[string]bool{}
	model.NewSearchCommand().Flags().VisitAll(func(f *pflag.Flag) {
		name := strings.ReplaceAll(f.Name, "-", "_")
		switch name {
		case "output", "help":
			return
		case "ignore_case":
			name = "case_insensitive"
		}
		want[name] = true
	})

	var props map[string]any
	for _, tool := range listedTools(t) {
		if tool.Name != "cg_search" {
			continue
		}

		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("marshaling schema: %v", err)
		}

		var schema struct {
			Properties map[string]any `json:"properties"`
			Required   []string       `json:"required"`
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatalf("unmarshaling schema: %v", err)
		}
		if len(schema.Required) != 0 {
			t.Errorf("required inputs = %v, want none", schema.Required)
		}

		props = schema.Properties
	}

	if props == nil {
		t.Fatal("cg_search is not listed")
	}

	for name := range want {
		if _, ok := props[name]; !ok {
			t.Errorf("tool has no input %q for the command flag", name)
		}
	}
	for name := range props {
		if !want[name] {
			t.Errorf("tool input %q has no command flag", name)
		}
	}
}

// TestSearchToolSearchesManyRunsInOneCall proves one call spans many runs, notes, and places.
func TestSearchToolSearchesManyRunsInOneCall(t *testing.T) {
	seedSearchToolCorpus(t)

	out := searchToolResult(t, callSearchTool(t, map[string]any{"text": "needle"}))

	got := map[string]bool{}
	for _, r := range out.Records {
		got[r.Kind+":"+r.ID+":"+r.Place] = true
	}

	for _, want := range []string{"run:AAAAA1:stdout", "run:AAAAA2:stderr", "run:AAAAA3:stdout", "note:NOTE01:message", "note:NOTE01:tags"} {
		if !got[want] {
			t.Errorf("missing record %s in %v", want, out.Records)
		}
	}
}

// TestSearchToolLimitDefaultsAndCaps proves limit clamps as cg_list's does and the description says so.
func TestSearchToolLimitDefaultsAndCaps(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	for i := 0; i < 25; i++ {
		seedSearchToolRun(t, searchToolRun{
			ID:     fmt.Sprintf("BBB%03d", i),
			At:     searchToolBase.Add(time.Duration(i) * time.Minute),
			Stdout: "needle\n",
		})
	}

	tests := []struct {
		Name      string
		Limit     any
		Records   int
		Truncated bool
	}{
		{"unset", nil, 20, true},
		{"zero", 0, 20, true},
		{"negative", -3, 20, true},
		{"explicit", 5, 5, true},
	}

	for _, test := range tests {
		t.Run(test.Name, func(t *testing.T) {
			args := map[string]any{"text": "needle"}
			if test.Limit != nil {
				args["limit"] = test.Limit
			}

			out := searchToolResult(t, callSearchTool(t, args))
			if len(out.Records) != test.Records || out.Truncated != test.Truncated {
				t.Errorf("got %d records, truncated=%v; want %d, %v", len(out.Records), out.Truncated, test.Records, test.Truncated)
			}
		})
	}

	desc := searchToolDescription(t)
	for _, want := range []string{"defaults to 20", "capped at 1000"} {
		if !strings.Contains(desc, want) {
			t.Errorf("description lacks %q", want)
		}
	}
}

// TestSearchToolCapsLimit proves handleSearch applies the 1000 cap. Notes are cheap to seed, and a
// handler that stops clamping would return all 1001 records.
func TestSearchToolCapsLimit(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	for i := 0; i < maxListLimit+1; i++ {
		seedNote(t, fmt.Sprintf("N%05d", i), searchToolBase.Add(time.Duration(i)*time.Second), nil, "needle")
	}

	_, out, err := handleSearch(context.Background(), nil, searchInput{Text: "needle", Limit: maxListLimit + 5000})
	if err != nil {
		t.Fatalf("handleSearch: %v", err)
	}
	if len(out.Records) != maxListLimit || !out.Truncated {
		t.Errorf("got %d records, truncated=%v; want %d, true", len(out.Records), out.Truncated, maxListLimit)
	}
}

type clampListLimitTest struct {
	Name string
	In   int
	Want int
}

var clampListLimitTests = []clampListLimitTest{
	{"zero", 0, defaultListLimit},
	{"negative", -1, defaultListLimit},
	{"in range", 7, 7},
	{"at the cap", 1000, 1000},
	{"above the cap", 1001, 1000},
}

func TestClampListLimit(t *testing.T) {
	for _, test := range clampListLimitTests {
		t.Run(test.Name, func(t *testing.T) {
			if got := clampListLimit(test.In); got != test.Want {
				t.Errorf("clampListLimit(%d) = %d, want %d", test.In, got, test.Want)
			}
		})
	}
}

func searchToolDescription(t *testing.T) string {
	t.Helper()

	for _, tool := range listedTools(t) {
		if tool.Name == "cg_search" {
			return tool.Description
		}
	}

	t.Fatal("cg_search is not listed")

	return ""
}

func TestSearchToolRejectsRelativeCwd(t *testing.T) {
	seedSearchToolCorpus(t)

	res := callSearchTool(t, map[string]any{"text": "needle", "cwd": "work"})
	if !res.IsError {
		t.Fatalf("expected a tool error, got %+v", res.StructuredContent)
	}

	text := toolErrorText(res)
	for _, want := range []string{"cwd", "absolute"} {
		if !strings.Contains(text, want) {
			t.Errorf("error %q does not mention %q", text, want)
		}
	}

	if searchToolResult(t, callSearchTool(t, map[string]any{"text": "needle", "cwd": "/work"})).Records == nil {
		t.Error("an absolute cwd found nothing")
	}
}

// TestSearchToolStopsWhenCancelled catches a handler that drops the call's context, which would let
// a cancelled call read every run.
func TestSearchToolStopsWhenCancelled(t *testing.T) {
	seedSearchToolCorpus(t)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, out, err := handleSearch(ctx, nil, searchInput{Text: "needle"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if len(out.Records) != 0 {
		t.Errorf("records = %v, want none", out.Records)
	}
}

type searchInvalidTest struct {
	Name string
	Args map[string]any
	Want string
}

var searchInvalidTests = []searchInvalidTest{
	{"neither text nor pattern", map[string]any{}, "exactly one"},
	{"both text and pattern", map[string]any{"text": "a", "pattern": "b"}, "exactly one"},
	{"bad pattern", map[string]any{"pattern": "("}, "pattern"},
	{"bad state", map[string]any{"text": "a", "state": "sleeping"}, "state"},
	{"bad exit code", map[string]any{"text": "a", "exit_code": "abc"}, "exit_code"},
	{"bad since", map[string]any{"text": "a", "since": "whenever"}, "since"},
	{"bad pool", map[string]any{"text": "a", "pool": "nope!"}, "pool"},
}

func TestSearchToolRejectsInvalidInput(t *testing.T) {
	for _, test := range searchInvalidTests {
		t.Run(test.Name, func(t *testing.T) {
			seedSearchToolCorpus(t)

			res := callSearchTool(t, test.Args)
			if !res.IsError {
				t.Fatalf("expected a tool error, got %+v", res.StructuredContent)
			}
			if text := toolErrorText(res); !strings.Contains(text, test.Want) {
				t.Errorf("error %q does not mention %q", text, test.Want)
			}
		})
	}
}

func TestServerInstructionsNameSearchJSON(t *testing.T) {
	if !strings.Contains(baseServerInstructions, "cg search -o json") {
		t.Error("server instructions do not name cg search -o json")
	}
}

func TestSearchToolDescriptionSaysWhenToUseIt(t *testing.T) {
	desc := searchToolDescription(t)

	for _, want := range []string{"cg_grep", "cg_note_grep", "cg search -o json"} {
		if !strings.Contains(desc, want) {
			t.Errorf("description lacks %q", want)
		}
	}
}
