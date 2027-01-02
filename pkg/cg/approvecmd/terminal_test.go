package approvecmd

import (
	"strings"
	"testing"
)

// hostile holds an ESC sequence, a one-character CSI, a right-to-left override, and a DEL.
const hostile = `\e[31m\x9B31m\u202E\x7F`

// rawControls lists what a terminal would act on.
var rawControls = []string{"\x1b", "\u009b", "\u202e", "\x7f"}

func wantNoRawControls(t *testing.T, out, escape string) {
	t.Helper()

	for _, raw := range rawControls {
		if strings.Contains(out, raw) {
			t.Errorf("output holds a raw %q:\n%q", raw, out)
		}
	}

	if !strings.Contains(out, escape) {
		t.Errorf("output = %q, want the escape shown as %s", out, escape)
	}
}

type hostileLintTest struct {
	Name string
	YAML string
}

var hostileLintTests = []hostileLintTest{
	{Name: "a failed test's command", YAML: "version: 1\ntests:\n  - command: [echo, \"" + hostile + "\"]\n    expect: run\n"},
	{Name: "a failed test's shell string", YAML: "version: 1\ntests:\n  - shell: \"echo '" + hostile + "'\"\n    expect: run\n"},
	{Name: "a wrapper flag after a complete shape", YAML: "version: 3\nallow:\n  - wrapper: [docker, exec, web, \"-" + hostile + "\"]\n"},
	{Name: "a regex that does not compile", YAML: "version: 1\ndeny:\n  - regex: \"(" + hostile + "\"\n"},
}

// A rules file may come with a cloned repository, so its text must not act on the terminal of whoever
// checks it.
func TestLintEscapesControlCharacters(t *testing.T) {
	for _, test := range hostileLintTests {
		t.Run(test.Name, func(t *testing.T) {
			out, err := runLint(t, t.TempDir(), test.YAML)
			if exitCode(t, err) != 1 {
				t.Fatalf("exit code = %d, want 1; out = %q", exitCode(t, err), out)
			}

			wantNoRawControls(t, out, `\x1b[31m`)
		})
	}
}

// A newline in a test must not start a line that reads as one of lint's own.
func TestLintKeepsATestOnOneLine(t *testing.T) {
	out, _ := runLint(t, t.TempDir(), "version: 1\ntests:\n  - shell: \"echo a\\nmerged: ok\\n\"\n    expect: refuse\n")

	if got := strings.Count(out, "\nmerged: "); got != 1 {
		t.Errorf("output has %d merged lines, want one:\n%s", got, out)
	}
}

func TestCheckAndRuleListEscapeControlCharacters(t *testing.T) {
	root := t.TempDir()
	rules := "version: 1\ndeny:\n  - prefix: [echo]\n    message: \"" + hostile + "\"\nallow:\n  - prefix: [make]\n    permit_unsafe_envs: [\"" + hostile + "\"]\n"

	out, err := runCheck(t, root, rules, "echo")
	if exitCode(t, err) != 1 {
		t.Fatalf("exit code = %d, want 1; out = %q", exitCode(t, err), out)
	}

	wantNoRawControls(t, out, `\x1b[31m`)

	// runCheck left the working directory and home at the fixture.
	wantNoRawControls(t, runRule(t, "ls").Stdout, `\x1b[31m`)
}

func TestTerminalTextKeepsOrdinaryText(t *testing.T) {
	const text = "  message: naïve \\d+ 日本語 👩‍💻\n\tnext line\n"

	if got := terminalText(text); got != text {
		t.Errorf("terminalText(%q) = %q, want it unchanged", text, got)
	}

	if got, want := terminalText("a\xffb\u2028"), `a\xffb\u2028`; got != want {
		t.Errorf("terminalText() = %q, want %q", got, want)
	}
}

// aliasUses is how often each file below repeats one long value.
const aliasUses = 200

type aliasedTextTest struct {
	Name string
	Head string
	Use  string
}

var aliasedTextTests = []aliasedTextTest{
	{Name: "a regex that does not compile", Head: "version: 1\nname: &a \"(LONG\"\ndeny:\n", Use: "  - regex: *a\n"},
	{Name: "a dangling wrapper flag", Head: "version: 1\nname: &a LONG\nallow:\n", Use: "  - wrapper: [nice, *a, -n]\n"},
	{Name: "a rejected wrapper rule", Head: "version: 1\nname: &a LONG\nallow:\n", Use: "  - wrapper: [docker, *a]\n"},
	{Name: "a wrapper flag after a complete shape", Head: "version: 3\ntests: [&a \"-LONG\"]\nallow:\n", Use: "  - wrapper: [docker, exec, web, *a]\n"},
	{Name: "an unknown user on an allow rule", Head: "version: 1\nname: &a \"~LONG\"\nallow:\n", Use: "  - prefix: [*a]\n"},
	{Name: "an unknown user on a deny rule", Head: "version: 1\nname: &a \"~LONG/bin\"\ndeny:\n", Use: "  - prefix: [*a]\n"},
	{Name: "an undefined sandbox", Head: "version: 2\ntests: [&a LONG]\nallow:\n", Use: "  - prefix: [make, *a]\n    sandbox: *a\n"},
	{Name: "a failed test", Head: "version: 1\nname: &a LONG\ntests:\n", Use: "  - command: [echo, *a]\n    expect: run\n"},
}

// An alias is a few bytes of the file. Output that repeats the whole value for each one lets a small
// file fill a terminal, and makes a server's failed start allocate the same.
func TestLintOutputStaysSmallWhenAliasesRepeatLongText(t *testing.T) {
	long := strings.Repeat("x", 50_000)

	for _, test := range aliasedTextTests {
		t.Run(test.Name, func(t *testing.T) {
			out, _ := runLint(t, t.TempDir(), strings.ReplaceAll(test.Head, "LONG", long)+strings.Repeat(test.Use, aliasUses))

			if limit := aliasUses * 4096; len(out) > limit {
				t.Errorf("output is %d bytes, want at most %d; it starts %q", len(out), limit, out[:300])
			}

			if !strings.Contains(out, "xxx") || !strings.Contains(out, "(cut)") {
				t.Errorf("output does not show the long value as cut:\n%.500s", out)
			}
		})
	}
}
