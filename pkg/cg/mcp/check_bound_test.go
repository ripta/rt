package mcp

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/ripta/rt/pkg/cg/approve"
)

// A candidate chooses the text of every result field. Each string field of a result is cut, so a
// field added later that the bound misses fails here and not in a client's context.
func TestBoundTestResultCutsEveryStringField(t *testing.T) {
	long := strings.Repeat("a", 5*maxCheckText)

	var r approve.TestResult

	v := reflect.ValueOf(&r).Elem()
	for i := 0; i < v.NumField(); i++ {
		switch v.Field(i).Kind() {
		case reflect.String:
			v.Field(i).SetString(long)
		case reflect.Slice:
			v.Field(i).Set(reflect.ValueOf([]string{long, long}))
		}
	}

	boundTestResult(&r)

	for i := 0; i < v.NumField(); i++ {
		name := v.Type().Field(i).Name

		switch v.Field(i).Kind() {
		case reflect.String:
			if got := v.Field(i).Len(); got > maxCheckText+len("…") {
				t.Errorf("%s holds %d bytes after the bound, want at most %d", name, got, maxCheckText)
			}
		case reflect.Slice:
			total := 0
			for j := 0; j < v.Field(i).Len(); j++ {
				total += v.Field(i).Index(j).Len()
			}

			if total > maxCheckText+2*len("…") {
				t.Errorf("%s holds %d bytes after the bound, want at most about %d", name, total, maxCheckText)
			}
		}
	}
}

func TestCheckBoundsASandboxNameItEchoes(t *testing.T) {
	g := newTestGate(t, "version: 1\nallow:\n  - prefix: [echo]\n", false)

	candidate := "version: 1\nallow:\n  - prefix: [echo]\ntests:\n  - command: [echo]\n    expect: run\n    sandbox: " + strings.Repeat("s", 400_000) + "\n"

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(candidate)})

	if out.Tests == nil || len(out.Tests.Results) != 1 {
		t.Fatalf("tests = %.300s, want one judged result", marshalled(t, out.Tests))
	}

	if size := len(marshalled(t, out)); size > 8<<10 {
		t.Errorf("response is %d bytes for a 400,000 byte sandbox name, want it bounded", size)
	}
}

// One rule of a candidate matches every command. A 40 KB candidate of 2,100 identical allow rules
// and 5 commands returned 1.65 MB before the lists were capped.
func TestCheckVerdictListsAreBounded(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	var rules strings.Builder
	rules.WriteString("version: 1\nallow:\n")

	for i := 0; i < 5*maxCheckVerdictItems; i++ {
		rules.WriteString("  - prefix: [echo]\n")
	}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo", "a"}, {"echo", "b"}}, Candidate: strPtr(rules.String())})

	for _, cmd := range out.Commands {
		v := cmd.Restart
		if v == nil {
			t.Fatalf("restart verdict missing: %.300s", marshalled(t, out.Restart))
		}

		if len(v.Matches) > maxCheckVerdictItems || len(v.Deciding) > maxCheckVerdictItems {
			t.Errorf("matches = %d and deciding = %d, want each at most %d", len(v.Matches), len(v.Deciding), maxCheckVerdictItems)
		}

		if v.Rule == nil || v.Decision != "run" {
			t.Errorf("verdict = %+v, want the deciding rule kept", v)
		}

		want := fmt.Sprintf("matches: %d more are not shown", 4*maxCheckVerdictItems)
		if !slicesContain(v.NotShown, want) {
			t.Errorf("not_shown = %q, want %q", v.NotShown, want)
		}
	}
}

func slicesContain(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}

	return false
}

// A rule's pattern, message, and sandbox name come from the candidate, and a verdict echoes them in
// several lists. They are cut like a test's text.
func TestCheckCutsTheRuleTextAVerdictEchoes(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	long := strings.Repeat("p", 300_000)
	candidate := "version: 1\ndeny:\n  - prefix: [echo, " + long + "]\n    message: " + strings.Repeat("m", 300_000) + "\nallow:\n  - prefix: [echo]\n"

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo", long}}, Candidate: strPtr(candidate)})

	restart := out.Commands[0].Restart
	if restart == nil || restart.Rule == nil {
		t.Fatalf("restart = %.300s, want a deciding rule", marshalled(t, out.Commands[0]))
	}

	if len(restart.Rule.Pattern) > maxCheckText+len("…") || len(restart.Rule.Message) > maxCheckMessage+len("…") || len(restart.Refusal) > maxCheckMessage+len("…") {
		t.Errorf("rule pattern %d, message %d, refusal %d bytes, want each cut", len(restart.Rule.Pattern), len(restart.Rule.Message), len(restart.Refusal))
	}

	if live := marshalled(t, out.Commands[0].Live); len(live) > 8<<10 {
		t.Errorf("the live verdict is %d bytes, want it bounded", len(live))
	}
}

// The checker must stay alive and small whatever the candidate holds. yaml.v3 stops deep nesting and
// alias expansion itself, and this pins that the stop reaches the response as a small answer.
func TestCheckSurvivesHostileYAML(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	const mib = 1 << 20

	var block, blockMap strings.Builder

	for i := 0; i < 1000; i++ {
		block.WriteString(strings.Repeat(" ", i+1) + "-\n")
	}

	for i := 0; i < 1400; i++ {
		blockMap.WriteString(strings.Repeat(" ", i+1) + "a:\n")
	}

	var alias strings.Builder

	alias.WriteString("version: 1\na: &a [x, x, x, x, x, x, x, x, x]\n")

	prev := "a"
	for i := 0; i < 30; i++ {
		name := fmt.Sprintf("b%d", i)
		alias.WriteString(name + ": &" + name + " [" + strings.Repeat("*"+prev+", ", 9) + "*" + prev + "]\n")
		prev = name
	}

	alias.WriteString("tests: *" + prev + "\n")

	tests := map[string]string{
		"deep flow sequences":  "version: 1\ntests: " + strings.Repeat("[", mib-20),
		"closed flow nesting":  "version: 1\ntests: " + strings.Repeat("[", mib/2-20) + strings.Repeat("]", mib/2-20),
		"deep flow mappings":   "version: 1\ntests: " + strings.Repeat("{a: ", mib/4-20),
		"deep block sequences": "version: 1\ntests:\n" + block.String(),
		"deep block mappings":  "version: 1\ntests:\n" + blockMap.String(),
		"an alias bomb":        alias.String(),
	}

	for name, candidate := range tests {
		t.Run(name, func(t *testing.T) {
			out := mustCheck(t, g, checkCaps{}, checkInput{Commands: [][]string{{"echo"}}, Candidate: strPtr(candidate)})

			if size := len(marshalled(t, out)); size > 8<<10 {
				t.Errorf("response is %d bytes, want it small", size)
			}
		})
	}
}

// The worst response the bounds allow in the dimensions a candidate reaches cheaply: the most
// commands, each behind a wrapper chain of the deepest the lists keep and matching tied rules whose
// text is as long as a cut allows, the most test entries with every field long, and the most
// issues. Every character of text is "<", which JSON escapes to six bytes, so the figure is the
// worst encoding and not the friendliest. An aliased name adds the issue quotes a long name makes.
// The ceiling is the measured response, rounded up, and a field that escapes the bounds pushes the
// response through it.
func TestCheckWorstResponseStaysUnderTheCeiling(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	long := strings.Repeat("<", 1000)

	var b strings.Builder
	b.WriteString("version: 1\ndeny:\n")

	for i := 0; i < 5*maxCheckVerdictItems; i++ {
		b.WriteString("  - prefix: [echo]\n    message: " + long + "\n")
	}

	b.WriteString("allow:\n")

	for i := 0; i < 5*maxCheckVerdictItems; i++ {
		b.WriteString("  - prefix: [echo, " + long + "]\n")
		b.WriteString("  - prefix: [echo]\n")
		b.WriteString("  - wrapper: [nice]\n")
	}

	b.WriteString("tests:\n")

	for i := 0; i < 2*maxCheckTests; i++ {
		b.WriteString("  - command: [echo, " + long + "]\n    expect: refuse\n    sandbox: " + long + "\n")
	}

	for i := 0; i < 3*maxCheckIssues; i++ {
		b.WriteString("  - command: [echo]\n    expect: " + long + "\n")
	}

	commands := make([][]string, maxPoolCommands)
	for i := range commands {
		commands[i] = append(slices.Repeat([]string{"nice"}, 3*maxCheckVerdictItems), "echo", "<")
	}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: commands, Candidate: strPtr(b.String())})
	if out.Tests == nil || len(out.Tests.Results) != maxCheckTests {
		t.Fatalf("tests = %.300s, want %d results", marshalled(t, out.Tests), maxCheckTests)
	}

	t.Logf("worst response: %d bytes for a %d byte candidate; commands %d, tests %d, restart %d", len(marshalled(t, out)), b.Len(), len(marshalled(t, out.Commands)), len(marshalled(t, out.Tests)), len(marshalled(t, out.Restart)))

	assertUnderCeiling(t, out)
}

// The restart side's own text is the other way a candidate reaches the response: issues that quote
// a long aliased name, and a candidate that would not load. Both stay under the ceiling too.
func TestCheckWorstRestartIssuesStayUnderTheCeiling(t *testing.T) {
	g := newTestGate(t, "version: 1\n", false)

	var b strings.Builder
	b.WriteString("version: 2\nallow:\n  - prefix: [a]\n    sandbox: &n \"" + strings.Repeat("<", 4000) + "\"\n")

	for i := 0; i < 4*maxCheckIssues; i++ {
		b.WriteString("  - prefix: [a]\n    sandbox: *n\n")
	}

	commands := make([][]string, maxPoolCommands)
	for i := range commands {
		commands[i] = []string{"echo", strings.Repeat("<", 2000)}
	}

	out := mustCheck(t, g, checkCaps{}, checkInput{Commands: commands, Candidate: strPtr(b.String())})

	t.Logf("worst issues response: %d bytes; restart %d", len(marshalled(t, out)), len(marshalled(t, out.Restart)))

	assertUnderCeiling(t, out)
}

func assertUnderCeiling(t *testing.T, out checkOutput) {
	t.Helper()

	if out.TooLarge != "" {
		t.Errorf("the response was replaced: %s", out.TooLarge)
	}

	if size := len(marshalled(t, out)); size > maxCheckResponseBytes {
		t.Errorf("response is %d bytes, want at most %d", size, maxCheckResponseBytes)
	}
}
