package model

import "testing"

type escapeControlCharsTest struct {
	Name string
	In   string
	Want string
}

// A string with a stored U+FFFD must survive: only a byte that fails to decode is escaped.
var escapeControlCharsTests = []escapeControlCharsTest{
	{Name: "plain text unchanged", In: "hello world", Want: "hello world"},
	{Name: "newline", In: "a\nb", Want: `a\nb`},
	{Name: "carriage return", In: "a\rb", Want: `a\rb`},
	{Name: "tab", In: "a\tb", Want: `a\tb`},
	{Name: "backslash", In: `C:\path`, Want: `C:\\path`},
	{Name: "ESC", In: "\x1b[31mred", Want: `\x1b[31mred`},
	{Name: "BEL and NUL", In: "a\x07b\x00", Want: `a\x07b\x00`},
	{Name: "VT and FF", In: "a\vb\fc", Want: `a\x0bb\x0cc`},
	{Name: "DEL", In: "a\x7fb", Want: `a\x7fb`},
	{Name: "C1 CSI", In: "a\u009bb", Want: `a\u009bb`},
	{Name: "invalid byte", In: "a\xffb", Want: `a\xffb`},
	{Name: "real replacement character kept", In: "a\ufffdb", Want: "a\ufffdb"},
	{Name: "multibyte text kept", In: "héllo 世界", Want: "héllo 世界"},
	{Name: "truncated sequence", In: "a\xe4\xb8", Want: `a\xe4\xb8`},
}

func TestEscapeControlChars(t *testing.T) {
	t.Parallel()

	for _, tt := range escapeControlCharsTests {
		t.Run(tt.Name, func(t *testing.T) {
			if got := escapeControlChars(tt.In); got != tt.Want {
				t.Errorf("escapeControlChars(%q) = %q, want %q", tt.In, got, tt.Want)
			}
		})
	}
}
