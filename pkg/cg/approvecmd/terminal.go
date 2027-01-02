package approvecmd

import (
	"fmt"
	"io"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/ripta/rt/pkg/cg/approve"
)

// terminalWriter escapes what a terminal would act on. The text output of these commands goes through
// it, since it repeats rules files, and a project's file may come with a cloned repository.
//
// It works on one Write at a time, so a character must not be split across two.
type terminalWriter struct{ w io.Writer }

func (t terminalWriter) Write(p []byte) (int, error) {
	if _, err := io.WriteString(t.w, terminalText(string(p))); err != nil {
		return 0, err
	}

	return len(p), nil
}

// textOut and textErr are the command's streams for text output. JSON output does not use them.
func textOut(cmd *cobra.Command) io.Writer { return terminalWriter{cmd.OutOrStdout()} }

func textErr(cmd *cobra.Command) io.Writer { return terminalWriter{cmd.ErrOrStderr()} }

// terminalText escapes control characters, line separators, bidirectional controls, and bytes that are
// not UTF-8. Newlines and tabs stay, since a rule's message may span lines. A backslash stays as it is,
// because much of this text is already quoted.
func terminalText(s string) string {
	var b strings.Builder

	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])

		switch {
		case r == utf8.RuneError && size == 1, r < 0x80 && unicode.IsControl(r) && r != '\n' && r != '\t':
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r >= 0x80 && (unicode.IsControl(r) || unicode.In(r, unicode.Bidi_Control, unicode.Zl, unicode.Zp)):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteString(s[i : i+size])
		}

		i += size
	}

	return b.String()
}

// testLabel names a test's command on one line, so a newline in it cannot start a line that reads as
// one of the command's own.
func testLabel(r approve.TestResult) string {
	return strings.ReplaceAll(approve.CutText(r.Label()), "\n", `\n`)
}
