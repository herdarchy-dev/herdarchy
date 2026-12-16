package cli

import (
	"strconv"
	"unicode"
	"unicode/utf8"
)

// printable returns s for text output. Values that come from herdr or the
// config may hold control characters, such as a newline or an ANSI escape,
// that would forge lines or drive the terminal: such a value, or one that is
// not valid UTF-8, is printed as a quoted Go string with those characters
// escaped.
func printable(s string) string {
	if !utf8.ValidString(s) {
		return strconv.Quote(s)
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return strconv.Quote(s)
		}
	}
	return s
}
