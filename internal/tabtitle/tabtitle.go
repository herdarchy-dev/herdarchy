// Package tabtitle holds pure rules for Herdr tab title selection,
// formatting, lifecycle transitions, and manual-rename protection.
package tabtitle

import (
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// FallbackTitle is used when no role, terminal, prompt, or directory title exists.
	FallbackTitle = "作業"
	// BlockedTitle is shown while an agent waits for approval or input.
	BlockedTitle = "承認または入力待ち"
	// MaxTitleRunes caps the cleaned title fragment before adding status prefixes.
	MaxTitleRunes = 32
)

var (
	reANSI            = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	reGenericTabLabel = regexp.MustCompile(`^tab(?:[\s\-_#]*[0-9]+)?$`)
	reHostPathTitle   = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9._-]+:`)
	reAbsPathTitle    = regexp.MustCompile(`^/(?:[^/\s]+/)+`)
	reShellEnv        = regexp.MustCompile(`^env(?:\s|$)`)
	reShellCD         = regexp.MustCompile(`^cd(?:\s|$)`)
	reShellAssignment = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=[^\s]+(?:\s|$)`)
	reShellFlag       = regexp.MustCompile(`\s-[A-Za-z0-9]`)
	reShellOperator   = regexp.MustCompile(`&&|\|\||[;|]`)
)

var genericTabLabels = map[string]bool{
	// Shells
	"sh": true, "bash": true, "zsh": true, "fish": true,
	"dash": true, "ksh": true, "csh": true, "tcsh": true,
	"nu": true, "nushell": true, "pwsh": true, "powershell": true,
	// Terminal/tab defaults
	"shell": true, "terminal": true, "term": true, "tmux": true,
	"default": true, "untitled": true, FallbackTitle: true,
	// Coding agent tool defaults
	"claude": true, "claude code": true, "codex": true, "openai codex": true,
	"agy": true, "antigravity": true, "gemini": true, "gemini cli": true,
	"pi": true, "cursor": true, "aider": true,
}

var leadingPrefixes = []string{"🚧", "✋", "⛔", "✅", "💤", "🚨", "🏁", "🤖", "💬"}

// IsGenericTabLabel reports whether label is blank, numeric, a default tab name,
// or a generic shell/terminal/agent title rather than a manual human label.
func IsGenericTabLabel(label string) bool {
	s := strings.TrimSpace(label)
	if s == "" {
		return true
	}
	allDigits := true
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return true
	}
	lower := strings.ToLower(s)
	if reGenericTabLabel.MatchString(lower) {
		return true
	}
	return genericTabLabels[strings.TrimPrefix(lower, "-")]
}

// CleanText strips ANSI escapes, control characters, and repeated leading
// status/role prefixes, collapses whitespace, and caps length at MaxTitleRunes.
func CleanText(value string) string {
	s := reANSI.ReplaceAllString(value, "")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	for {
		trimmed := s
		for _, p := range leadingPrefixes {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, p))
		}
		if trimmed == s {
			break
		}
		s = trimmed
	}
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return FallbackTitle
	}
	runes := []rune(s)
	if len(runes) > MaxTitleRunes {
		return trimTruncatedTitle(string(runes[:MaxTitleRunes]))
	}
	return s
}

func trimTruncatedTitle(s string) string {
	runes := []rune(s)
	openStart, openLength := -1, 0
	for i := 0; i < len(runes); {
		if runes[i] != '`' {
			i++
			continue
		}
		end := i + 1
		for end < len(runes) && runes[end] == '`' {
			end++
		}
		length := end - i
		if openStart < 0 {
			openStart, openLength = i, length
		} else if length == openLength {
			openStart, openLength = -1, 0
		}
		i = end
	}
	if openStart >= 0 {
		s = string(runes[:openStart])
	}
	s = strings.TrimSpace(s)
	s = strings.TrimSuffix(s, ":")
	s = strings.TrimSpace(s)
	if s == "" {
		return FallbackTitle
	}
	return s
}

// UsefulTerminalTitle returns a cleaned terminal title unless it is blank,
// generic, or looks like a shell path, command line, or user@host:path prompt.
func UsefulTerminalTitle(value string) string {
	raw := strings.TrimSpace(reANSI.ReplaceAllString(value, ""))
	if raw == "" || looksLikeShellPathOrCommand(raw) {
		return ""
	}
	cleaned := CleanText(raw)
	if looksLikeShellPathOrCommand(cleaned) || IsGenericTabLabel(cleaned) {
		return ""
	}
	return cleaned
}

func looksLikeShellPathOrCommand(s string) bool {
	words := shellWords(s)
	if len(words) > 0 {
		if looksLikeShellPath(words[0]) || words[0] == "env" || words[0] == "cd" {
			return true
		}
		for _, word := range words[1:] {
			if strings.HasPrefix(word, "--") || reShellFlag.MatchString(" "+word) {
				return true
			}
		}
	}
	return strings.Contains(s, " --") ||
		reHostPathTitle.MatchString(s) ||
		reShellEnv.MatchString(s) ||
		reShellCD.MatchString(s) ||
		reShellAssignment.MatchString(s) ||
		reShellFlag.MatchString(s) ||
		reShellOperator.MatchString(s)
}

func looksLikeShellPath(s string) bool {
	return reAbsPathTitle.MatchString(s) ||
		strings.HasPrefix(s, "~/") ||
		strings.HasPrefix(s, "./") ||
		strings.HasPrefix(s, "../")
}

// shellWords removes simple shell quoting so command paths and flags are
// recognized even when the terminal title quotes individual arguments.
func shellWords(s string) []string {
	var words []string
	var word strings.Builder
	var quote rune
	escaped, active := false, false
	flush := func() {
		if active {
			words = append(words, word.String())
			word.Reset()
			active = false
		}
	}
	for _, r := range s {
		if escaped {
			word.WriteRune(r)
			escaped = false
			active = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			active = true
			continue
		}
		switch r {
		case '\\':
			escaped, active = true, true
		case '\'', '"':
			quote, active = r, true
		case ' ', '\t', '\n', '\r':
			flush()
		default:
			word.WriteRune(r)
			active = true
		}
	}
	if escaped {
		word.WriteRune('\\')
	}
	flush()
	return words
}

// FirstNonEmptyLine returns the first non-empty trimmed line of value,
// ignoring Herdarchy wake-nudge lines.
func FirstNonEmptyLine(value string) string {
	for _, line := range strings.Split(value, "\n") {
		s := strings.TrimSpace(line)
		if s == "" {
			continue
		}
		if strings.HasPrefix(s, "Herdarchy:") ||
			strings.HasPrefix(s, "📥 Herdarchy:") ||
			strings.HasPrefix(s, "Herdarchy mail:") {
			return ""
		}
		return s
	}
	return ""
}

// ResolveTitle picks a short deterministic tab title from role metadata,
// terminal titles, cached state, user prompt, or working directory basename.
func ResolveTitle(roleTitle, terminalTitle, cachedTitle, event, prompt, cwd string) string {
	if strings.TrimSpace(roleTitle) != "" {
		return CleanText(roleTitle)
	}
	if t := UsefulTerminalTitle(terminalTitle); t != "" {
		return t
	}
	if t := UsefulTerminalTitle(cachedTitle); t != "" {
		return t
	}
	if event == "UserPromptSubmit" {
		if p := FirstNonEmptyLine(prompt); p != "" {
			return CleanText(p)
		}
	}
	if base := filepath.Base(strings.TrimSpace(cwd)); base != "" && base != "." && base != "/" {
		return CleanText(base)
	}
	return FallbackTitle
}

// FormatLabel maps a hook event, agent status, title, and role tier to a tab label.
func FormatLabel(event, agentStatus, title, tier string) string {
	active := CleanText(title)
	prefix := rolePrefix(tier)
	if strings.EqualFold(agentStatus, "blocked") {
		return prefix + "✋ " + BlockedTitle
	}
	return prefix + statusEmoji(event, agentStatus) + " " + active
}

func rolePrefix(tier string) string {
	switch tier {
	case "meta", "lead":
		return "🤖 "
	case "consult":
		return "💬 "
	default:
		return ""
	}
}

func statusEmoji(event, status string) string {
	status = strings.ToLower(strings.TrimSpace(status))
	switch status {
	case "gone", "collected", "closed":
		return "🏁"
	case "blocked":
		return "✋"
	}
	if event == "StopFailure" || event == "APIError" || status == "error" || status == "api_error" ||
		status == "failed" || status == "failure" || strings.Contains(status, "429") || strings.Contains(status, "403") {
		return "🚨"
	}
	if event == "UserPromptSubmit" || event == "PreInvocation" || event == "ModelRequestOK" {
		return "🚧"
	}
	if event == "Stop" || status == "done" {
		return "✅"
	}
	if status == "idle" {
		return "💤"
	}
	return "🚧"
}

// CanReplace protects manual tab renames: once previousLabel is known, only
// an exact match may be overwritten. Before any managed label is recorded,
// only generic, status-prefixed, or matching role-default labels are replaced.
func CanReplace(currentLabel, previousLabel, role, tier string) bool {
	if previousLabel != "" {
		return currentLabel == previousLabel
	}
	_, status := managedLabelParts(currentLabel)
	return IsGenericTabLabel(currentLabel) ||
		(role != "" && currentLabel == role) ||
		(tier == "meta" && currentLabel == "🤖 Meta") ||
		status != ""
}

// LifecycleLabel maps Herdr pane lifecycle status changes onto a cached label.
func LifecycleLabel(agentStatus, previousLabel, cachedTitle string) string {
	prefix, previousStatus := managedLabelParts(previousLabel)
	status := strings.ToLower(strings.TrimSpace(agentStatus))
	if previousStatus == "🏁" && status != "working" {
		return previousLabel
	}
	if previousStatus == "🚨" && (status == "idle" || status == "done") {
		return previousLabel
	}
	emoji := statusEmoji("", status)
	if status != "working" && status != "idle" && status != "done" && status != "blocked" &&
		status != "error" && status != "api_error" && status != "failed" && status != "failure" &&
		status != "gone" && status != "collected" && status != "closed" && !strings.Contains(status, "429") && !strings.Contains(status, "403") {
		return ""
	}
	if cachedTitle == "" {
		cachedTitle = labelTitle(previousLabel, prefix)
	}
	if emoji == "✋" {
		return prefix + emoji + " " + BlockedTitle
	}
	return prefix + emoji + " " + CleanText(cachedTitle)
}

// LifecycleLabelForTier applies the current role or consultation prefix to a
// lifecycle label, including when replacing a legacy or different prefix.
func LifecycleLabelForTier(agentStatus, previousLabel, cachedTitle, tier string) string {
	label := LifecycleLabel(agentStatus, previousLabel, cachedTitle)
	if label == "" {
		return ""
	}
	previousPrefix, _ := managedLabelParts(previousLabel)
	prefix := rolePrefix(tier)
	if prefix == "" {
		prefix = previousPrefix
	}
	return prefix + strings.TrimPrefix(label, previousPrefix)
}

func managedLabelParts(label string) (prefix, status string) {
	s := strings.TrimSpace(label)
	for _, p := range []string{"🤖 ", "💬 "} {
		if strings.HasPrefix(s, p) {
			prefix, s = p, strings.TrimSpace(strings.TrimPrefix(s, p))
			break
		}
	}
	for _, p := range []string{"🚧", "✋", "⛔", "✅", "💤", "🚨", "🏁"} {
		if strings.HasPrefix(s, p) {
			return prefix, p
		}
	}
	return prefix, ""
}

func labelTitle(label, prefix string) string {
	s := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(label), prefix))
	_, status := managedLabelParts(label)
	if status != "" {
		s = strings.TrimSpace(strings.TrimPrefix(s, status))
	}
	return CleanText(s)
}
