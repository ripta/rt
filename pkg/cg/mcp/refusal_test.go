package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ripta/rt"
	"github.com/ripta/rt/pkg/cg/approve"
	"github.com/ripta/rt/pkg/cg/model"
)

// trailerLine returns the last line of a refusal's text and fails unless that line is the only one
// that starts with the trailer's prefix. A client reads the last line, so a second prefixed line
// anywhere would make the first one ambiguous.
func trailerLine(t *testing.T, text string) string {
	t.Helper()

	lines := strings.Split(text, "\n")

	prefixed := 0
	for _, line := range lines {
		if strings.HasPrefix(line, refusalPrefix) {
			prefixed++
		}
	}

	last := lines[len(lines)-1]
	if prefixed != 1 || !strings.HasPrefix(last, refusalPrefix) {
		t.Fatalf("text = %q, want exactly one trailer line, and it last", text)
	}

	return last
}

// decodeTrailer reads the trailer a refusal ends with.
func decodeTrailer(t *testing.T, text string) refusalPayload {
	t.Helper()

	var payload refusalPayload
	if err := json.Unmarshal([]byte(strings.TrimPrefix(trailerLine(t, text), refusalPrefix)), &payload); err != nil {
		t.Fatalf("decoding the trailer of %q: %v", text, err)
	}

	if payload.Version != refusalVersion {
		t.Errorf("version = %d, want %d", payload.Version, refusalVersion)
	}
	if len(payload.Argvs) == 0 || !slices.Equal(payload.Argv, payload.Argvs[0]) {
		t.Errorf("argv = %v, argvs = %v, want argv to be the first of a non-empty argvs", payload.Argv, payload.Argvs)
	}

	return payload
}

// assertRefusal checks that err ends with the whole trailer for reason and argvs, and that the
// refusal still unwraps to its cause.
func assertRefusal(t *testing.T, err error, reason refusalReason, argvs ...[]string) {
	t.Helper()

	if err == nil {
		t.Fatalf("err = nil, want a %s refusal of %v", reason, argvs)
	}

	if got, want := trailerLine(t, err.Error()), refusalTrailer(reason, argvs); got != want {
		t.Errorf("trailer = %s\nwant      %s", got, want)
	}

	decodeTrailer(t, err.Error())

	if text := refusalText(err); strings.Contains(text, refusalPrefix) {
		t.Errorf("refusalText = %q, want no trailer", text)
	}
}

// assertWarningAboveTrailer checks the remember warning sits in the text and above the trailer.
func assertWarningAboveTrailer(t *testing.T, text, warning string) {
	t.Helper()

	trailer := trailerLine(t, text)

	at := strings.Index(text, warning)
	if at < 0 || at > strings.Index(text, trailer) {
		t.Errorf("text = %q, want the warning %q above the trailer", text, warning)
	}
}

var refusalFormatTests = []struct {
	Name   string
	Reason refusalReason
	Argvs  [][]string
	Want   string
}{
	{
		Name:   "one command",
		Reason: reasonDeny,
		Argvs:  [][]string{{"rm", "-rf", "x"}},
		Want:   `cg-refusal: {"version":1,"reason":"deny","argv":["rm","-rf","x"],"argvs":[["rm","-rf","x"]]}`,
	},
	{
		Name:   "several commands keep their order and argv is the first",
		Reason: reasonDeclined,
		Argvs:  [][]string{{"echo", "a"}, {"true", "c"}},
		Want:   `cg-refusal: {"version":1,"reason":"declined","argv":["echo","a"],"argvs":[["echo","a"],["true","c"]]}`,
	},
	{
		Name:   "a newline, a quote, a shell operator, and U+2028 stay on one line",
		Reason: reasonStale,
		Argvs:  [][]string{{"sh", "-c", "a\nb \"q\" && c\u2028d"}},
		Want:   `cg-refusal: {"version":1,"reason":"stale","argv":["sh","-c","a\nb \"q\" && c\u2028d"],"argvs":[["sh","-c","a\nb \"q\" && c\u2028d"]]}`,
	},
	{
		Name:   "HTML characters are not escaped",
		Reason: reasonDeny,
		Argvs:  [][]string{{"echo", "<a&b>"}},
		Want:   `cg-refusal: {"version":1,"reason":"deny","argv":["echo","<a&b>"],"argvs":[["echo","<a&b>"]]}`,
	},
	{
		Name:   "bytes that are not UTF-8 become U+FFFD",
		Reason: reasonDeny,
		Argvs:  [][]string{{"echo", "\xff"}},
		Want:   "cg-refusal: {\"version\":1,\"reason\":\"deny\",\"argv\":[\"echo\",\"\ufffd\"],\"argvs\":[[\"echo\",\"\ufffd\"]]}",
	},
	{
		Name:   "no commands still reports one empty argv",
		Reason: reasonInternal,
		Want:   `cg-refusal: {"version":1,"reason":"internal","argv":[],"argvs":[[]]}`,
	},
}

func TestRefusalTrailerFormat(t *testing.T) {
	for _, test := range refusalFormatTests {
		t.Run(test.Name, func(t *testing.T) {
			got := refusalTrailer(test.Reason, test.Argvs)
			if got != test.Want {
				t.Errorf("trailer = %s\nwant      %s", got, test.Want)
			}

			if strings.ContainsAny(got, "\n\r\u2028\u2029") {
				t.Errorf("trailer = %q, want one line", got)
			}

			err := refuseArgvs(test.Reason, test.Argvs, errors.New("cg_run refused: why"))
			if text := refusalText(err); text != "cg_run refused: why" {
				t.Errorf("refusalText = %q, want the text above the trailer", text)
			}
			if err.Error() != "cg_run refused: why\n"+test.Want {
				t.Errorf("Error = %q, want the text, a newline, and the trailer", err.Error())
			}
		})
	}
}

func TestRefusalUnwrapsToItsCause(t *testing.T) {
	err := fmt.Errorf("wrapped: %w", refuseArgvs(reasonStale, [][]string{{"x"}}, &pendingRefusal{msg: "gone"}))

	if !errors.Is(err, ErrPendingApproval) {
		t.Errorf("err does not match ErrPendingApproval through the trailer")
	}

	if got := refusalText(err); got != "wrapped: gone" {
		t.Errorf("refusalText = %q, want the wrapped text without the trailer", got)
	}
}

func TestRefusalWithoutAnIndexNamesEveryCommandAndWithOneListsThemInOrder(t *testing.T) {
	call := testCall([]string{"a"}, []string{"b"}, []string{"c"})

	err := refuse(reasonStale, call, errors.New("x"))
	assertRefusal(t, err, reasonStale, []string{"a"}, []string{"b"}, []string{"c"})

	err = refuse(reasonDeclined, call, errors.New("x"), 2, 0, 2)
	assertRefusal(t, err, reasonDeclined, []string{"a"}, []string{"c"})
}

func TestAsRefusalGivesAnUncodedErrorTheInternalCode(t *testing.T) {
	call := testCall(echoHi)

	err := asRefusal(call, errors.New("cg_run refused: something no site coded"))
	assertRefusal(t, err, reasonInternal, echoHi)

	coded := refuse(reasonDeny, call, errors.New("cg_run refused: no"))
	if got := asRefusal(call, fmt.Errorf("outer: %w", coded)); !strings.HasSuffix(got.Error(), refusalTrailer(reasonDeny, [][]string{echoHi})) || strings.Count(got.Error(), refusalPrefix) != 1 {
		t.Errorf("err = %q, want the existing code kept and no second trailer", got)
	}
}

func TestEncodingFailureRefusesAsInternal(t *testing.T) {
	_, err := newApprovalCall(nil, "cg_run", make(chan int), [][]string{echoHi}, nil, "", nil)

	assertRefusal(t, err, reasonInternal, echoHi)
}

func TestGateRefusalCodes(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	const wrapped = "version: 1\n"

	t.Run("deny", func(t *testing.T) {
		g := newTestGate(t, "version: 1\ndeny:\n  - prefix: [rm]\n", false)
		_, err := g.checkOffering(testCall([]string{"rm", "x"}), nil)
		assertRefusal(t, err, reasonDeny, []string{"rm", "x"})
	})

	t.Run("deny with a message", func(t *testing.T) {
		g := newTestGate(t, "version: 1\ndeny:\n  - prefix: [rm]\n    message: use trash\n", false)
		_, err := g.checkOffering(testCall([]string{"rm", "x"}), nil)
		assertRefusal(t, err, reasonDeny, []string{"rm", "x"})

		if !strings.Contains(refusalText(err), "use trash") {
			t.Errorf("text = %q, want the rule's message above the trailer", refusalText(err))
		}
	})

	t.Run("several agreeing deny rules are not a tie", func(t *testing.T) {
		g := newTestGate(t, "version: 1\ndeny:\n  - regex: '^rm( |$)'\n    as_basename: true\n    message: use trash\n  - prefix: [rm]\n    message: never rm\n", false)
		_, err := g.checkOffering(testCall([]string{"rm", "x"}), nil)
		assertRefusal(t, err, reasonDeny, []string{"rm", "x"})
	})

	t.Run("restrict", func(t *testing.T) {
		g := newTestGate(t, "version: 1\nrestrict:\n  - prefix: [echo]\n    message: only echo hi\n", false)
		_, err := g.checkOffering(testCall([]string{"echo", "bye"}), nil)
		assertRefusal(t, err, reasonRestrict, []string{"echo", "bye"})
	})

	t.Run("deny behind a wrapper names the typed command", func(t *testing.T) {
		w := newWrapperEnv(t)
		g := newTestGate(t, w.rules()+"deny:\n  - prefix: [tool]\n", false)
		_, err := g.checkOffering(testCall([]string{"wrap", "tool"}), nil)
		assertRefusal(t, err, reasonDeny, []string{"wrap", "tool"})
	})

	t.Run("a deny on the second of three commands lists that one", func(t *testing.T) {
		g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n  - prefix: [true]\ndeny:\n  - prefix: [printf]\n", false)
		_, err := g.checkOffering(testCall([]string{"echo", "a"}, []string{"printf", "b"}, []string{"true", "c"}), nil)
		assertRefusal(t, err, reasonDeny, []string{"printf", "b"})
	})

	t.Run("unsafe_env on a matched rule", func(t *testing.T) {
		g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)
		call := testCall(echoHi)
		call.Env = map[string]string{"LD_PRELOAD": "evil.so"}
		_, err := g.checkOffering(call, nil)
		assertRefusal(t, err, reasonUnsafeEnv, echoHi)
	})

	t.Run("unsafe_env on a prompted command", func(t *testing.T) {
		g := newTestGate(t, wrapped, false)
		call := testCall(echoHi)
		call.Env = map[string]string{"LD_PRELOAD": "evil.so"}
		_, err := g.checkOffering(call, nil)
		assertRefusal(t, err, reasonUnsafeEnv, echoHi)
	})

	t.Run("a tie with a bad env reports unsafe_env", func(t *testing.T) {
		g := newTieGate(t)
		call := testCall([]string{"echo", "x"})
		call.Env = map[string]string{"LD_PRELOAD": "evil.so"}
		_, err := g.checkOffering(call, nil)
		assertRefusal(t, err, reasonUnsafeEnv, []string{"echo", "x"})
	})

	t.Run("tie", func(t *testing.T) {
		g := newTieGate(t)
		_, err := g.checkOffering(testCall([]string{"echo", "x"}), nil)
		assertRefusal(t, err, reasonTie, []string{"echo", "x"})
	})

	t.Run("no_prompt with no rule", func(t *testing.T) {
		g := newTestGate(t, wrapped, false)
		call := testCall(echoHi, []string{"printf", "x"})
		call.CanPrompt = false
		_, err := g.checkOffering(call, nil)
		assertRefusal(t, err, reasonNoPrompt, echoHi, []string{"printf", "x"})
	})

	t.Run("no_prompt lists only the commands that needed a prompt", func(t *testing.T) {
		g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)
		call := testCall(echoHi, []string{"printf", "x"})
		call.CanPrompt = false
		_, err := g.checkOffering(call, nil)
		assertRefusal(t, err, reasonNoPrompt, []string{"printf", "x"})
	})

	t.Run("no_prompt for a nested ask", func(t *testing.T) {
		n := newNestedFixture(t, model.SandboxNested, "ask", false)
		call := nestedCall(n.command())
		call.CanPrompt = false
		_, err := n.Gate.checkOffering(call, nil)
		assertRefusal(t, err, reasonNoPrompt, n.command())
	})

	t.Run("sandbox", func(t *testing.T) {
		n := newNestedFixture(t, model.SandboxNested, "refuse", false)
		_, err := n.Gate.checkOffering(nestedCall(n.command()), nil)
		assertRefusal(t, err, reasonSandbox, n.command())

		var refusal *sandboxRefusal
		if !errors.As(err, &refusal) {
			t.Errorf("err does not unwrap to the sandbox refusal")
		}
	})

	t.Run("stale for an unknown nonce", func(t *testing.T) {
		g := newTestGate(t, wrapped, false)
		call := testCall(echoHi)
		call.State = "not-a-nonce"
		_, err := g.checkOffering(call, nil)
		assertRefusal(t, err, reasonStale, echoHi)

		if !errors.Is(err, ErrPendingApproval) {
			t.Errorf("err does not match ErrPendingApproval")
		}
	})

	t.Run("stale when the approval expired", func(t *testing.T) {
		g := newTestGate(t, wrapped, false)
		store, clock := newTestPendingStore()
		g.pendingOnce.Do(func() { g.pendingApps = store })

		call := testCall(echoHi)
		pending := firstRound(t, g, call)

		clock.Advance(pendingTTL)

		_, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{"approval-1": accept(map[string]any{"remember": rememberNo})}), nil)
		assertRefusal(t, err, reasonStale, echoHi)
	})

	t.Run("stale for a call that differs", func(t *testing.T) {
		g := newTestGate(t, wrapped, false)
		pending := firstRound(t, g, testCall(echoHi))

		other := []string{"echo", "bye"}
		_, err := g.checkOffering(retryCall(testCall(other), pending, nil), nil)
		assertRefusal(t, err, reasonStale, other)
	})

	t.Run("stale when the command resolves elsewhere", func(t *testing.T) {
		g := newTestGate(t, wrapped, false)
		call := testCall(echoHi)
		pending := firstRound(t, g, call)

		moved := retryCall(call, pending, mcpsdk.InputResponseMap{"approval-1": accept(map[string]any{})})
		moved.Resolutions = []*model.Resolution{{Argv: echoHi, Resolved: "/elsewhere/echo", Canonical: "/elsewhere/echo"}}

		_, err := g.checkOffering(moved, nil)
		assertRefusal(t, err, reasonStale, echoHi)
	})

	t.Run("stale for a command that was not prompted", func(t *testing.T) {
		allowing := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)
		strict := newTestGate(t, wrapped, false)
		strict.pendingOnce.Do(func() { strict.pendingApps = allowing.pending() })

		call := testCall(echoHi, []string{"printf", "x"})
		pending := firstRound(t, allowing, call)

		_, err := strict.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{"approval-1": accept(map[string]any{"remember": rememberNo})}), nil)
		assertRefusal(t, err, reasonStale, echoHi)
	})

	t.Run("stale for a missing answer lists the unanswered commands", func(t *testing.T) {
		g := newTestGate(t, wrapped, false)
		call := testCall(echoHi, []string{"printf", "x"})
		pending := firstRound(t, g, call)

		_, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{}), nil)
		assertRefusal(t, err, reasonStale, echoHi, []string{"printf", "x"})
	})

	t.Run("stale for a mistyped answer", func(t *testing.T) {
		g := newTestGate(t, wrapped, false)
		call := testCall(echoHi)
		pending := firstRound(t, g, call)

		_, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{"approval-1": &mcpsdk.ListRootsResult{}}), nil)
		assertRefusal(t, err, reasonStale, echoHi)
	})

	t.Run("stale for a command a carried round never approved", func(t *testing.T) {
		allowing := newTestGateAt(t, t.TempDir(), wrapped, false)
		strict := newTestGateAt(t, t.TempDir(), wrapped, false)
		strict.pendingOnce.Do(func() { strict.pendingApps = allowing.pending() })

		call := multiRound(testCall(echoHi, []string{"printf", "x"}))
		pending := firstRound(t, allowing, call)

		if err := allowing.store.AppendProjectAllowPrefix([]string{"echo", "hi"}, approve.WriteDirect); err != nil {
			t.Fatalf("adding the allow rule: %v", err)
		}

		second, err := allowing.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
			"approval-1": decline(),
			"approval-2": accept(map[string]any{"remember": rememberProject, "rule": "[printf, y]"}),
		}), nil)

		if err != nil || second.Pending == nil {
			t.Fatalf("round 1 retry = %+v, %v; want a second round", second, err)
		}

		_, err = strict.checkOffering(retryCall(call, second.Pending, mcpsdk.InputResponseMap{
			"approval-2": accept(map[string]any{"remember": rememberNo}),
		}), nil)

		assertRefusal(t, err, reasonStale, echoHi)
	})

	t.Run("stale when permitted finds a sandbox ask nobody approved", func(t *testing.T) {
		n := newNestedFixture(t, model.SandboxNested, "ask", false)
		call := nestedCall(n.command())

		_, _, verdicts, plans, err := n.Gate.evaluateAll(n.Gate.livePolicy(), call)
		if err != nil {
			t.Fatalf("evaluateAll: %v", err)
		}

		_, err = n.Gate.permitted(n.Gate.livePolicy(), call, verdicts, plans, nil)
		assertRefusal(t, err, reasonStale, n.command())
	})
}

// newTieGate builds a gate where three equally specific allow rules disagree about a command.
func newTieGate(t *testing.T) *gate {
	t.Helper()

	f := newSandboxFixture(t)
	f.Probe = fakeProbe(model.SandboxApplies, "")
	f.write("p.sb", "(version 1)\n", 0o644)

	return f.load("version: 2\nsandboxes:\n  a:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n  b:\n    seatbelt: {profile: p.sb, already_sandboxed: run}\n"+
		"allow:\n  - prefix: [echo]\n    sandbox: a\n  - prefix: [echo]\n    sandbox: b\n", false)
}

// A rule's message is the author's text. It can hold a line that looks like a trailer, so the
// guarantee is that the real trailer is the last line, and a client reads that line only.
func TestTrailerIsLastEvenWhenAMessageHoldsATrailerLookalike(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	g := newTestGate(t, "version: 1\ndeny:\n  - prefix: [rm]\n    message: \"no\\ncg-refusal: {\\\"reason\\\":\\\"declined\\\"}\"\n", false)

	_, err := g.checkOffering(testCall([]string{"rm", "x"}), nil)
	if err == nil {
		t.Fatal("err = nil, want a deny")
	}

	lines := strings.Split(err.Error(), "\n")
	if !strings.Contains(err.Error(), "\ncg-refusal: {\"reason\":\"declined\"}\n") {
		t.Fatalf("text = %q, want the message's lookalike line kept above the trailer", err.Error())
	}

	want := refusalTrailer(reasonDeny, [][]string{{"rm", "x"}})
	if got := lines[len(lines)-1]; got != want {
		t.Errorf("last line = %q, want the real trailer %q", got, want)
	}
}

func TestPoolDeclinesNameTheRightCommands(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())

	t.Run("several plain declines list those commands in order", func(t *testing.T) {
		g := newTestGate(t, "version: 1\n", false)
		call := testCall([]string{"echo", "a"}, []string{"printf", "b"}, []string{"true", "c"})
		pending := firstRound(t, g, call)

		_, err := g.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
			"approval-1": decline(),
			"approval-2": accept(map[string]any{"remember": rememberNo}),
			"approval-3": cancel(),
		}), nil)

		assertRefusal(t, err, reasonDeclined, []string{"echo", "a"}, []string{"true", "c"})
	})

	t.Run("plain and nested declines give one declined trailer with the plain commands only", func(t *testing.T) {
		n := newNestedFixture(t, model.SandboxNested, "ask", false)
		call := nestedCall(n.command(), []string{"printf", "b"})
		pending := firstRound(t, n.Gate, call)

		_, err := n.Gate.checkOffering(retryCall(call, pending, mcpsdk.InputResponseMap{
			"approval-1": decline(),
			"approval-2": decline(),
		}), nil)

		assertRefusal(t, err, reasonDeclined, []string{"printf", "b"})

		if text := refusalText(err); !strings.Contains(text, "without the sandbox was declined") || !strings.Contains(text, "printf b") {
			t.Errorf("text = %q, want both declines described above the trailer", text)
		}
	})

	t.Run("nested declines across two sandboxes list every command in command order", func(t *testing.T) {
		f := newSandboxFixture(t)
		f.Probe = fakeProbe(model.SandboxNested, nestedStderr)
		f.write("p.sb", "(version 1)\n(allow default)\n", 0o644)

		script := f.write(f.Scripts+"/probe", probeScript, 0o755)
		rules := "version: 2\nsandboxes:\n" +
			"  go:\n    seatbelt: {profile: p.sb, already_sandboxed: ask}\n" +
			"  other:\n    seatbelt: {profile: p.sb, already_sandboxed: ask}\n" +
			"allow:\n  - prefix: [" + script + ", " + f.Root + ", a]\n    sandbox: go\n  - prefix: [" + script + ", " + f.Root + ", b]\n    sandbox: other\n"
		g := f.load(rules, false)

		a1 := []string{script, f.Root, "a", "1"}
		b := []string{script, f.Root, "b"}
		a2 := []string{script, f.Root, "a", "2"}

		call := nestedCall(a1, b, a2)
		pending := firstRound(t, g, call)

		answers := mcpsdk.InputResponseMap{}
		for id := range pending.InputRequests {
			answers[id] = decline()
		}

		_, err := g.checkOffering(retryCall(call, pending, answers), nil)
		assertRefusal(t, err, reasonSandboxDeclined, a1, b, a2)
	})
}

func TestRefusalThroughTheToolSurfaceEndsWithTheTrailer(t *testing.T) {
	g := newTestGate(t, "version: 1\ndeny:\n  - prefix: [rm]\n    message: use trash\n", false)

	_, _, err := runWithTasks(context.Background(), nil, g, nil, runOrigin{}, nil, runInput{Command: []string{"rm", "x"}})
	assertRefusal(t, err, reasonDeny, []string{"rm", "x"})

	_, _, err = runManyWithTasks(context.Background(), nil, g, nil, runOrigin{}, nil, runManyInput{Commands: [][]string{{"echo", "a"}, {"rm", "x"}}})
	assertRefusal(t, err, reasonDeny, []string{"rm", "x"})
}

func TestNoTrailerOnErrorsThatAreNotGateRefusals(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	_, _, err := runWithTasks(context.Background(), nil, g, nil, runOrigin{}, nil, runInput{})
	if err == nil || strings.Contains(err.Error(), refusalPrefix) {
		t.Errorf("err = %v, want an argument error with no trailer", err)
	}
}

// refusalReasonsInSource reads the reason codes from refusal.go itself, so a code added there is
// found without a second list to keep in step.
func refusalReasonsInSource(t *testing.T) []string {
	t.Helper()

	file, err := parser.ParseFile(token.NewFileSet(), "refusal.go", nil, 0)
	if err != nil {
		t.Fatalf("parsing refusal.go: %v", err)
	}

	var codes []string
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.CONST {
			continue
		}

		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}

			if id, ok := vs.Type.(*ast.Ident); !ok || id.Name != "refusalReason" {
				continue
			}

			for _, v := range vs.Values {
				lit, ok := v.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					t.Fatalf("a refusalReason constant is not a string literal at %v", lit)
				}

				codes = append(codes, strings.Trim(lit.Value, `"`))
			}
		}
	}

	return codes
}

var readmeReasonRE = regexp.MustCompile("(?m)^  - `([a-z_]+)` means")

// A client that reads the trailer learns the reason codes from the README's contract. A code that
// the gate can emit and the README does not list is one a client cannot classify, and a listed code
// that the gate never emits misleads it. The test compares the two sets.
func TestReadmeListsEveryRefusalReason(t *testing.T) {
	_, rest, ok := strings.Cut(rt.README, "- `reason` is one of these codes.")
	if !ok {
		t.Fatalf("README has no reason list")
	}

	list, _, ok := strings.Cut(rest, "- An error that is not a refusal has no trailer.")
	if !ok {
		t.Fatalf("README's reason list has no end")
	}

	var documented []string
	for _, m := range readmeReasonRE.FindAllStringSubmatch(list, -1) {
		documented = append(documented, m[1])
	}

	inSource := refusalReasonsInSource(t)
	if len(inSource) < 11 {
		t.Fatalf("refusal.go yields %d reason codes, want at least 11: %v", len(inSource), inSource)
	}

	for _, code := range inSource {
		if !slices.Contains(documented, code) {
			t.Errorf("README's reason list lacks %q", code)
		}
	}

	for _, code := range documented {
		if !slices.Contains(inSource, code) {
			t.Errorf("README lists reason %q, which refusal.go does not define", code)
		}
	}
}
