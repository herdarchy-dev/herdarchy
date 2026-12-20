package cli

import (
	"regexp"
	"strings"
)

var (
	// reGitConfigHooksPath matches a `git config` segment that names the key,
	// through to the end of the segment so flags after the key are seen too.
	reGitConfigHooksPath = regexp.MustCompile(`(?i)\bgit\b[^;&|\n]*\bconfig\b[^;&|\n]*\bcore\.hooksPath\b[^;&|\n]*`)
	reHeredocInert       = regexp.MustCompile(`^\s*(?:cat|tee)\b[^|;&\n<]*<<-?\s*["']?(\w+)["']?[^|;&\n]*$`)
	reEchoQuoted         = regexp.MustCompile(`(^|[;&|\n])(\s*(?:echo|printf)\s+(?:-[A-Za-z]+\s+)*)("[^"]*"|'[^']*')`)
	hooksPathWriteFlags  = []string{"--unset", "--unset-all", "--add", "--replace-all", "--file", "-f", "--blob"}
)

// hooksPathOverride reports whether cmd sets, unsets or overrides
// core.hooksPath through `git config`. Reading the value is allowed: the key
// alone, --get*, --list and --show-* with a read form.
func hooksPathOverride(cmd string) bool {
	for _, seg := range reGitConfigHooksPath.FindAllString(cmd, -1) {
		fields := strings.Fields(seg)
		afterKey := false
		for _, f := range fields {
			if strings.HasPrefix(f, ">") || strings.HasPrefix(f, "<") || strings.HasPrefix(f, "2>") {
				break
			}
			for _, w := range hooksPathWriteFlags {
				if f == w || strings.HasPrefix(f, w+"=") {
					return true
				}
			}
			isKey := strings.EqualFold(strings.Trim(f, `"'`), "core.hooksPath")
			if afterKey && !strings.HasPrefix(f, "-") && !isReadForm(fields) {
				return true // a value argument
			}
			if isKey {
				afterKey = true
			}
		}
	}
	return false
}

// isReadForm reports whether the fields hold --get, --get-all or --get-regexp.
// Their extra positional argument is a value pattern, not a value to set.
func isReadForm(fields []string) bool {
	for _, f := range fields {
		if f == "--get" || f == "--get-all" || f == "--get-regexp" {
			return true
		}
	}
	return false
}

// stripInertText removes text that is only written, never run: the body of a
// heredoc fed to cat or tee, and the quoted argument of echo or printf. The
// body is kept when the line pipes, chains or substitutes a command.
func stripInertText(cmd string) string {
	var kept []string
	tag := ""
	for _, line := range strings.Split(cmd, "\n") {
		if tag != "" {
			if strings.TrimSpace(line) == tag {
				tag = ""
			}
			continue
		}
		if m := reHeredocInert.FindStringSubmatch(line); m != nil && !strings.ContainsAny(line, "`$") {
			tag = m[1]
		}
		kept = append(kept, line)
	}
	return reEchoQuoted.ReplaceAllStringFunc(strings.Join(kept, "\n"), func(s string) string {
		m := reEchoQuoted.FindStringSubmatch(s)
		if strings.ContainsAny(m[3], "`$") {
			return s
		}
		return m[1] + m[2]
	})
}
