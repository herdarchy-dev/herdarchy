package gate

import (
	"regexp"
	"strings"
)

// hooksPathFlags are the only flags a read-only query may carry. They must all
// come before the key or pattern word: after it git reads them as a value.
var hooksPathFlags = map[string]bool{
	"--local": true, "--global": true, "--system": true, "--worktree": true,
	"--show-origin": true, "--show-scope": true, "--null": true, "-z": true,
}

// hooksPathReadForms select what to read; at most one may appear.
var hooksPathReadForms = map[string]bool{
	"--get": true, "--get-all": true, "--get-regexp": true, "--list": true, "-l": true,
}

var (
	reHooksPathBytes = regexp.MustCompile(`^[A-Za-z0-9._=/ -]+$`)
	reHooksPathType  = regexp.MustCompile(`^--type=[a-z-]+$`)
	reHooksPathDef   = regexp.MustCompile(`^--default=[A-Za-z0-9._/-]+$`)
	reHooksPathKey   = regexp.MustCompile(`^[A-Za-z0-9._][A-Za-z0-9._-]*$`)
)

// HooksPathReadOnly reports whether the raw, untrimmed cmd is an exact
// read-only `git config` query: `git config` (or `git config get|list`), flags
// from a fixed set, at most one read form, then at most one key or pattern
// word, which must be last. The command may hold only [A-Za-z0-9._=/-] and
// single spaces, with no leading or trailing space. Anything else is not
// proven to be a read.
func HooksPathReadOnly(cmd string) bool {
	if !reHooksPathBytes.MatchString(cmd) ||
		strings.HasPrefix(cmd, " ") || strings.HasSuffix(cmd, " ") || strings.Contains(cmd, "  ") {
		return false
	}
	words := strings.Split(cmd, " ")
	if len(words) < 2 || words[0] != "git" || words[1] != "config" {
		return false
	}
	words = words[2:]
	reads, list, getRegexp := 0, false, false
	if len(words) > 0 && (words[0] == "get" || words[0] == "list") {
		reads++
		list = words[0] == "list"
		words = words[1:]
	}
	for i, w := range words {
		switch {
		case hooksPathFlags[w], reHooksPathType.MatchString(w), reHooksPathDef.MatchString(w):
		case hooksPathReadForms[w]:
			reads++
			list = list || w == "--list" || w == "-l"
			getRegexp = getRegexp || w == "--get-regexp"
		case reHooksPathKey.MatchString(w):
			// The key or pattern word: it must be last, and a list takes none.
			// Require a dotted key (unless --get-regexp) so bare subcommands
			// such as `edit`, `set`, or `unset` never pass.
			return i == len(words)-1 && !list && reads <= 1 && (strings.Contains(w, ".") || getRegexp)
		default:
			return false
		}
	}
	return reads <= 1
}
