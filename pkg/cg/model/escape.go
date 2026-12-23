package model

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// escapeControlChars makes s safe to print in one line of a terminal table. It escapes the
// backslash first, then every control character, then every byte that is not valid UTF-8.
//
// C0 controls, DEL, and C1 controls all count. U+009B is the single-character form of CSI, and
// terminals act on it. A raw VT or FF also breaks tabwriter's column math, so \n, \r, and \t keep
// their short forms and the rest use \xNN or \uNNNN.
//
// A backslash is doubled so a stored `\x1b` stays distinct from a stored ESC byte. A string that
// has been through this function must not go through it again.
func escapeControlChars(s string) string {
	var b strings.Builder

	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])

		switch {
		case r == utf8.RuneError && size == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x80 && unicode.IsControl(r):
			fmt.Fprintf(&b, `\x%02x`, r)
		case unicode.IsControl(r):
			fmt.Fprintf(&b, `\u%04x`, r)
		default:
			b.WriteString(s[i : i+size])
		}

		i += size
	}

	return b.String()
}
