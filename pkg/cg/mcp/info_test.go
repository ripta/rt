package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt/pkg/cg/approve"
)

func TestCollectInfoUptimeAndBuild(t *testing.T) {
	started := time.Date(2026, 6, 16, 12, 0, 0, 0, time.UTC)
	now := started.Add(1500 * time.Millisecond)

	out, err := collectInfo("v1.2.3", started, "SESS", now, nil, nil)
	if err != nil {
		t.Fatalf("collectInfo: %v", err)
	}
	if !out.StartedAt.Equal(started) {
		t.Errorf("StartedAt = %v, want %v", out.StartedAt, started)
	}
	if out.UptimeMs != 1500 {
		t.Errorf("UptimeMs = %d, want 1500", out.UptimeMs)
	}
	if out.SessionID != "SESS" {
		t.Errorf("SessionID = %q, want %q", out.SessionID, "SESS")
	}
	if out.Build.Version != "v1.2.3" {
		t.Errorf("Build.Version = %q, want %q", out.Build.Version, "v1.2.3")
	}
	if out.Cwd == "" {
		t.Errorf("Cwd is empty")
	}
}

func TestCollectInfoCaptureRoot(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)

	out, err := collectInfo("v1.2.3", time.Now(), "SESS", time.Now(), nil, nil)
	if err != nil {
		t.Fatalf("collectInfo: %v", err)
	}
	if want := filepath.Join(tmp, "cg"); out.CaptureRoot != want {
		t.Errorf("CaptureRoot = %q, want %q", out.CaptureRoot, want)
	}
}

// TestTwoServersReportDistinctSessionIDs confirms cg_info echoes the server's
// own session ID over the wire, so two differently-minted servers report
// different IDs. The IDs are fixed here rather than minted; distinctness of
// freshly-minted IDs is the generator's contract, covered in the model package.
func TestTwoServersReportDistinctSessionIDs(t *testing.T) {
	if got := serverInfoSessionID(t, "S1"); got != "S1" {
		t.Errorf("first server session_id = %q, want %q", got, "S1")
	}
	if got := serverInfoSessionID(t, "S2"); got != "S2" {
		t.Errorf("second server session_id = %q, want %q", got, "S2")
	}
}

// serverInfoSessionID builds a server with sessionID, calls cg_info over an
// in-memory transport, and returns the reported session_id.
func serverInfoSessionID(t *testing.T, sessionID string) string {
	t.Helper()

	ctx := context.Background()
	server := mustServer(t)(newServer("test", time.Now(), sessionID, &gate{blindlyAllow: true}, nil))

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

	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "cg_info"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("tool error: %+v", res.Content)
	}

	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshaling structured content: %v", err)
	}
	var out infoOutput
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshaling info: %v", err)
	}
	return out.SessionID
}

func TestServerSendsInstructionsOnInitialize(t *testing.T) {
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

	if got := cs.InitializeResult().Instructions; got != serverInstructions("") {
		t.Errorf("Instructions = %q, want serverInstructions", got)
	}
}

func TestAllowedEnvReportsOnlySetAllowlistedVars(t *testing.T) {
	t.Setenv("USER", "tester")
	t.Setenv("SECRET_TOKEN", "do-not-leak")

	env := allowedEnv()

	if env["USER"] != "tester" {
		t.Errorf("USER = %q, want %q", env["USER"], "tester")
	}
	if _, ok := env["SECRET_TOKEN"]; ok {
		t.Errorf("SECRET_TOKEN leaked into env output")
	}
	for k := range env {
		allowed := false
		for _, a := range infoEnvAllowlist {
			if a == k {
				allowed = true
				break
			}
		}
		if !allowed {
			t.Errorf("reported non-allowlisted variable %q", k)
		}
	}
}

func TestAllowedEnvOmitsUnsetVars(t *testing.T) {
	// t.Setenv registers cleanup, then immediately unset so the variable is
	// absent for the duration of the test but restored afterward.
	t.Setenv("TMPDIR", "placeholder")
	if err := os.Unsetenv("TMPDIR"); err != nil {
		t.Fatalf("unsetenv: %v", err)
	}
	if _, ok := allowedEnv()["TMPDIR"]; ok {
		t.Errorf("unset allowlisted variable reported in env output")
	}
}

func TestInfoReportsRuleWarnings(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - wrapper: [sudo, -u]\n  - prefix: [echo]\n", false)

	ctx := context.Background()
	server := mustServer(t)(newServer("test", time.Now(), "SESS", g, nil))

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

	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "cg_info"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshaling structured content: %v", err)
	}
	var out infoOutput
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshaling info: %v", err)
	}

	if len(out.RuleWarnings) != 1 || !strings.Contains(out.RuleWarnings[0], "wrapper [sudo, -u]") {
		t.Errorf("RuleWarnings = %v, want the dangling flag warning", out.RuleWarnings)
	}
}

func TestInfoWithoutAStoreReportsNoWarnings(t *testing.T) {
	if got := (&gate{blindlyAllow: true}).ruleWarnings(); got != nil {
		t.Errorf("ruleWarnings = %v, want nil", got)
	}
}

func callInfo(t *testing.T, g *gate) infoOutput {
	t.Helper()

	ctx := context.Background()
	server := mustServer(t)(newServer("test", time.Now(), "SESS", g, nil))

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

	res, err := cs.CallTool(ctx, &mcpsdk.CallToolParams{Name: "cg_info"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}

	data, err := json.Marshal(res.StructuredContent)
	if err != nil {
		t.Fatalf("marshaling structured content: %v", err)
	}

	var out infoOutput
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("unmarshaling info: %v", err)
	}

	return out
}

func TestInfoListsEachRulesFileWithItsState(t *testing.T) {
	root := t.TempDir()
	for _, rel := range []string{".cg.yaml", ".claude/cg.yaml"} {
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("version: 1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	out := callInfo(t, newTestGateAt(t, root, "", false))

	want := []approve.RuleFile{
		{Layer: approve.GlobalLayerLabel, Path: filepath.Join(root, "no-global.yaml"), State: approve.RuleFileAbsent},
		{Layer: approve.ProjectLayerLabel, Path: filepath.Join(root, ".cg.yaml"), State: approve.RuleFileLoaded},
		{Layer: approve.ProjectLayerLabel, Path: filepath.Join(root, ".cg/approve.yaml"), State: approve.RuleFileAbsent},
		{Layer: approve.ProjectLayerLabel, Path: filepath.Join(root, ".claude/cg.yaml"), State: approve.RuleFileShadowed},
	}
	if !slices.Equal(out.RuleFiles, want) {
		t.Errorf("RuleFiles = %+v, want %+v", out.RuleFiles, want)
	}
}

func TestInfoRuleFileLabelsMatchLint(t *testing.T) {
	out := callInfo(t, newTestGate(t, "", false))

	if len(out.RuleFiles) == 0 || out.RuleFiles[0].Layer != "global" || out.RuleFiles[1].Layer != "project" {
		t.Errorf("RuleFiles = %+v, want the global and project labels cg lint prints", out.RuleFiles)
	}
}

func TestInfoWithoutAStoreListsNoRuleFiles(t *testing.T) {
	if got := (&gate{blindlyAllow: true}).ruleFiles(); got != nil {
		t.Errorf("ruleFiles = %v, want nil", got)
	}
}
