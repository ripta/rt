package mcp

import (
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

// The same sandbox name aliased onto two hundred rules is 1 MB of candidate that every issue quotes.
// It returned 50 MB and allocated about 600 MB before the load stopped the expansion.
func TestCheckAliasedLongNameStaysSmall(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	var b strings.Builder
	b.WriteString("version: 2\nallow:\n  - prefix: [a]\n    sandbox: &n \"" + strings.Repeat("s", 1_000_000) + "\"\n")

	for i := 0; i < 199; i++ {
		b.WriteString("  - prefix: [a]\n    sandbox: *n\n")
	}

	var before, after runtime.MemStats

	runtime.GC()
	runtime.ReadMemStats(&before)

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(b.String())})

	runtime.ReadMemStats(&after)

	if size := len(marshalled(t, out)); size > 16<<10 {
		t.Errorf("response is %d bytes, want it small", size)
	}

	alloc := (after.TotalAlloc - before.TotalAlloc) >> 20
	t.Logf("alias case: %d byte candidate, %d byte response, %d MB allocated", b.Len(), len(marshalled(t, out)), alloc)

	if alloc > 64 {
		t.Errorf("the call allocated %d MB, want the expansion stopped before it multiplies", alloc)
	}

	if out.Restart.State != restartNotEvaluated || out.Restart.NotEvaluated == nil {
		t.Errorf("state = %q, not evaluated = %+v, want %q", out.Restart.State, out.Restart.NotEvaluated, restartNotEvaluated)
	}
}

// aliasBombRules is a valid file whose aliases add about 5 MB. A server loads it, so a restart would
// start. The fresh load refuses to expand it, and the response must say it did not evaluate and never
// that a restart fails.
func aliasBombRules() string {
	var b strings.Builder
	b.WriteString("version: 1\nallow:\n  - prefix: [echo]\nname: &n \"" + strings.Repeat("s", 64<<10) + "\"\ntests: [")

	for i := 0; i < 80; i++ {
		b.WriteString("*n, ")
	}

	b.WriteString("*n]\n")

	return b.String()
}

func TestCheckAliasBombIsNotEvaluatedAndNeverReadAsAFailedRestart(t *testing.T) {
	g := newTestGate(t, aliasBombRules(), false)

	tests := map[string]checkInput{
		"on disk":   {Commands: [][]string{{"echo"}}},
		"candidate": {Commands: [][]string{{"echo"}}, Candidate: strPtr(aliasBombRules())},
	}

	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			out := mustCheck(t, g, checkCaps{}, in)

			cmd := out.Commands[0]
			if out.Restart.State != restartNotEvaluated || out.Restart.NotEvaluated == nil || !strings.Contains(out.Restart.NotEvaluated.Reason, "aliases") {
				t.Errorf("restart = %+v, want not_evaluated with the aliases as the reason", out.Restart)
			}

			if cmd.Restart != nil || cmd.Differs || out.RestartRequired != "" || out.Tests != nil || len(out.Restart.Issues) != 0 {
				t.Errorf("command = %+v, restart_required = %q, tests = %v, issues = %v, want no restart verdict, no difference, no tests, and no issue", cmd, out.RestartRequired, out.Tests != nil, out.Restart.Issues)
			}

			if cmd.Live.Decision != "run" {
				t.Errorf("live = %q, want the live verdict untouched", cmd.Live.Decision)
			}
		})
	}
}

// A bound applied before the comparison makes two verdicts that differ past the cut compare equal.
func TestCheckComparesVerdictsBeforeCuttingThem(t *testing.T) {
	prefix := strings.Repeat("s", 250)

	rules := func(suffix string) string {
		return "version: 2\nsandboxes:\n  " + prefix + suffix + ":\n    seatbelt: {profile: p.sb, already_sandboxed: run}\nallow:\n  - prefix: [echo]\n    sandbox: " + prefix + suffix + "\n"
	}

	g := testSandboxFixture(t).load(rules("A"), false)

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(rules("B"))})

	if !out.Commands[0].Differs || out.RestartRequired == "" {
		t.Errorf("differs = %v, restart_required = %q, want a difference between two names that share a 250 byte prefix", out.Commands[0].Differs, out.RestartRequired)
	}
}

// fillStrings sets every string reachable from v to long, and gives every slice and pointer one
// element, so a field the response gains later is reached without a line here.
func fillStrings(v reflect.Value, long string) {
	switch v.Kind() {
	case reflect.String:
		v.SetString(long)
	case reflect.Pointer:
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}

		fillStrings(v.Elem(), long)
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillStrings(v.Index(0), long)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				fillStrings(v.Field(i), long)
			}
		}
	}
}

type longString struct {
	Path string
	Text string
}

func longStrings(v reflect.Value, path string, found *[]longString) {
	switch v.Kind() {
	case reflect.String:
		if v.Len() > backstopText+len("…") {
			*found = append(*found, longString{Path: path, Text: fmt.Sprintf("%d bytes", v.Len())})
		}
	case reflect.Pointer:
		if !v.IsNil() {
			longStrings(v.Elem(), path, found)
		}
	case reflect.Slice:
		for i := 0; i < v.Len(); i++ {
			longStrings(v.Index(i), path+"[]", found)
		}
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if v.Type().Field(i).IsExported() {
				longStrings(v.Field(i), path+"."+v.Type().Field(i).Name, found)
			}
		}
	}
}

// The response type is walked whole, so a field added to any part of it that the cut misses fails
// here, whichever struct it lives in.
func TestBoundOutputCutsEveryStringOfTheResponse(t *testing.T) {
	var out checkOutput

	fillStrings(reflect.ValueOf(&out).Elem(), strings.Repeat("a", 10*backstopText))

	out.bound()

	var found []longString

	longStrings(reflect.ValueOf(out), "checkOutput", &found)

	for _, f := range found {
		t.Errorf("%s holds %s after the cut, want at most %d", f.Path, f.Text, backstopText)
	}
}

func TestBoundOutputLeavesTheCallersArgvAlone(t *testing.T) {
	argv := []string{"echo", strings.Repeat("a", 10*backstopText)}
	out := checkOutput{Commands: []checkCommand{{Command: argv}}}

	out.bound()

	if len(argv[1]) != 10*backstopText {
		t.Errorf("the caller's argv was cut to %d bytes, want it untouched", len(argv[1]))
	}

	if len(out.Commands[0].Command[1]) > backstopText+len("…") {
		t.Errorf("the echoed command holds %d bytes, want it cut", len(out.Commands[0].Command[1]))
	}
}

// A field-by-field cut can miss a field. The size check cannot, so a response over the ceiling
// is replaced by a small one that says so.
func TestCapResponseReplacesAnOversizedResponse(t *testing.T) {
	out := checkOutput{Commands: []checkCommand{{Command: []string{"echo", strings.Repeat("a", 5000)}}}}

	small := capResponse(out, 1000, "cg lint")

	if small.TooLarge == "" || len(small.Commands) != 0 || len(marshalled(t, small)) > 1000 {
		t.Fatalf("capResponse = %s, want a small response that says it was too large", marshalled(t, small))
	}

	for _, part := range []string{"bytes", "1000", "fewer commands", "lint"} {
		if !strings.Contains(small.TooLarge, part) {
			t.Errorf("too_large = %q, want it to mention %q", small.TooLarge, part)
		}
	}

	if kept := capResponse(out, 1<<20, "cg lint"); kept.TooLarge != "" || len(kept.Commands) != 1 {
		t.Errorf("a response under the ceiling changed: %s", marshalled(t, kept))
	}
}
