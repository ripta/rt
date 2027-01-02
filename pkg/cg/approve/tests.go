package approve

import (
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"
)

// TestEntry is one entry of a rules file's tests section: a command and the verdict the file is
// expected to give it. Exactly one of Command and Shell is set.
//
// ShellCommands is every command the Shell string runs, in the order the splitter finds them. It is
// never empty for a shell entry that parsed.
type TestEntry struct {
	Line          int
	Command       []string
	Shell         string
	ShellCommands [][]string
	Cwd           string
	Env           map[string]string
	Expect        string
	Sandbox       string
}

// argvs lists the commands the entry judges: its one argv, or each command of its shell string.
func (e TestEntry) argvs() [][]string {
	if e.Shell != "" {
		return e.ShellCommands
	}

	return [][]string{e.Command}
}

// The words an entry's expect may take.
const (
	ExpectRun    = "run"
	ExpectRefuse = "refuse"
	ExpectPrompt = "prompt"
)

// MaxShellTestBytes caps the length of a shell test string. The parser recurses once per nesting
// level, and a few hundred kilobytes of open braces overflow the stack, which no recover catches.
// Measured, parsing a worst-case nest of 64 KiB took 55 ms and 17 MB, and 4 KiB took 2 ms and 1 MB.
// No real command line comes near the cap.
const MaxShellTestBytes = 4096

// ParseTests reads the tests section of a rules file's bytes. It validates every entry and reports
// each problem with its line, so a caller sees them all at once.
//
// The loader never calls it. A rules file loads whatever its tests section holds, so a malformed entry
// can only be reported and never stops a server.
func ParseTests(raw []byte) ([]TestEntry, []error) {
	var node yaml.Node
	if err := yaml.Unmarshal(raw, &node); err != nil {
		return nil, []error{fmt.Errorf("reading tests: %w", err)}
	}

	section := findMapValue(rootMapping(&node), "tests")
	if section == nil {
		return nil, nil
	}

	if section.Kind != yaml.SequenceNode {
		return nil, []error{fmt.Errorf("line %d: tests must be a list of entries", section.Line)}
	}

	var (
		entries []TestEntry
		errs    []error
	)

	seen := map[*yaml.Node]bool{}

	for _, item := range section.Content {
		entry, entryErrs := parseTestEntry(item)
		entryErrs = append(entryErrs, binaryTagErrors(item, seen)...)
		errs = append(errs, entryErrs...)

		if len(entryErrs) == 0 {
			entries = append(entries, entry)
		}
	}

	return entries, errs
}

func parseTestEntry(item *yaml.Node) (TestEntry, []error) {
	entry := TestEntry{Line: item.Line}

	if item.Kind != yaml.MappingNode {
		return entry, []error{fmt.Errorf("line %d: a test must be a mapping with command or shell, and expect", item.Line)}
	}

	var errs []error

	fail := func(line int, format string, args ...any) {
		errs = append(errs, fmt.Errorf("line %d: %s", line, fmt.Sprintf(format, args...)))
	}

	known := isKeyOf(placeTest)

	for i := 0; i+1 < len(item.Content); i += 2 {
		if key := item.Content[i]; !known(key.Value) {
			fail(key.Line, "unknown key %q in a test", key.Value)
		}
	}

	command, shell := findMapValue(item, "command"), findMapValue(item, "shell")

	switch {
	case command != nil && shell != nil:
		fail(item.Line, "a test takes command or shell, not both")
	case command == nil && shell == nil:
		fail(item.Line, "a test needs command or shell")
	case command != nil:
		var argv []string

		if err := command.Decode(&argv); err != nil || len(argv) == 0 || command.Kind != yaml.SequenceNode || slices.Contains(argv, "") {
			fail(command.Line, "command must be a non-empty list of non-empty strings")
		}

		entry.Command = argv
	default:
		if shell.Kind != yaml.ScalarNode || shell.Value == "" {
			fail(shell.Line, "shell must be a non-empty string")
		}

		entry.Shell = shell.Value

		if len(shell.Value) > MaxShellTestBytes {
			fail(shell.Line, "shell is %d bytes, over the limit of %d", len(shell.Value), MaxShellTestBytes)

			break
		}

		switch commands, err := ShellCommands(shell.Value); {
		case err != nil:
			fail(shell.Line, "shell does not parse as Bash: %v", err)
		case len(commands) == 0:
			fail(shell.Line, "shell holds no command")
		default:
			entry.ShellCommands = commands
		}
	}

	if v := findMapValue(item, "cwd"); v != nil {
		if v.Kind != yaml.ScalarNode || v.Value == "" {
			fail(v.Line, "cwd must be a non-empty string")
		}

		entry.Cwd = v.Value
	}

	if v := findMapValue(item, "sandbox"); v != nil {
		if v.Kind != yaml.ScalarNode || v.Value == "" {
			fail(v.Line, "sandbox must be a non-empty string")
		}

		entry.Sandbox = v.Value

		if len(entry.ShellCommands) > 1 {
			fail(v.Line, "sandbox needs a shell string of one command, and this one runs %d. Split it into one test per command", len(entry.ShellCommands))
		}
	}

	if v := findMapValue(item, "env"); v != nil {
		var env map[string]string

		if err := v.Decode(&env); err != nil || v.Kind != yaml.MappingNode {
			fail(v.Line, "env must be a mapping of strings")
		}

		entry.Env = env
	}

	switch v := findMapValue(item, "expect"); {
	case v == nil:
		fail(item.Line, "a test needs expect, one of %s, %s, or %s", ExpectRun, ExpectRefuse, ExpectPrompt)
	case !slices.Contains([]string{ExpectRun, ExpectRefuse, ExpectPrompt}, v.Value) || v.Kind != yaml.ScalarNode:
		fail(v.Line, "expect %q is not one of %s, %s, or %s", v.Value, ExpectRun, ExpectRefuse, ExpectPrompt)
	default:
		entry.Expect = v.Value
	}

	return entry, errs
}
