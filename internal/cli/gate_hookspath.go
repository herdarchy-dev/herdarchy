package cli

import "strings"

// hooksPathForbidden are the characters that let a command do more than one
// plain `git config` read. A command holding any of them keeps the refusal.
const hooksPathForbidden = ";&|<>()$`\\'\"#{}*?[]~\n"

// hooksPathFlags are the only flags a read-only query may carry.
var hooksPathFlags = map[string]bool{
	"--local": true, "--global": true, "--system": true, "--worktree": true,
	"--show-origin": true, "--show-scope": true, "--null": true, "-z": true,
}

// hooksPathReadForms select what to read; at most one may appear.
var hooksPathReadForms = map[string]bool{
	"--get": true, "--get-all": true, "--get-regexp": true, "--list": true, "-l": true,
}

// hooksPathReadOnly reports whether cmd is, as a whole, an exact read-only
// `git config` query: `git config` (or `git config get|list`), flags from a
// fixed set, at most one read form and at most one key or pattern word.
// Anything else is not proven to be a read.
func hooksPathReadOnly(cmd string) bool {
	cmd = strings.TrimSpace(cmd)
	for _, r := range cmd {
		if r < 0x20 || r > 0x7e || strings.ContainsRune(hooksPathForbidden, r) {
			return false
		}
	}
	words := strings.Split(cmd, " ")
	if len(words) < 2 || words[0] != "git" || words[1] != "config" {
		return false
	}
	words = words[2:]
	reads, list := 0, false
	if len(words) > 0 && (words[0] == "get" || words[0] == "list") {
		reads++
		list = words[0] == "list"
		words = words[1:]
	}
	keys := 0
	for _, w := range words {
		switch {
		case hooksPathFlags[w]:
		case hooksPathReadForms[w]:
			reads++
			list = list || w == "--list" || w == "-l"
		case strings.HasPrefix(w, "--type=") || strings.HasPrefix(w, "--default="):
		case w != "" && !strings.HasPrefix(w, "-"):
			keys++
		default:
			return false
		}
	}
	return reads <= 1 && keys <= 1 && !(list && keys > 0)
}
