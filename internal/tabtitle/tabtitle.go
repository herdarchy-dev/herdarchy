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

var leadingPrefixes = []string{"🚧", "⛔", "✅", "🤖"}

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
		return string(runes[:MaxTitleRunes])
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
	return reAbsPathTitle.MatchString(s) ||
		strings.HasPrefix(s, "~/") ||
		strings.HasPrefix(s, "./") ||
		strings.HasPrefix(s, "../") ||
		strings.Contains(s, " --") ||
		reHostPathTitle.MatchString(s)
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
	prefix := ""
	if tier == "meta" || tier == "lead" {
		prefix = "🤖 "
	}
	if agentStatus == "blocked" {
		return prefix + "⛔ " + BlockedTitle
	}
	if event == "Stop" {
		return prefix + "✅ " + active
	}
	return prefix + "🚧 " + active
}

// CanReplace protects manual tab renames: once previousLabel is known, only
// an exact match may be overwritten. Before any managed label is recorded,
// only generic, status-prefixed, or matching role-default labels are replaced.
func CanReplace(currentLabel, previousLabel, role, tier string) bool {
	if previousLabel != "" {
		return currentLabel == previousLabel
	}
	if strings.HasPrefix(currentLabel, "🤖") {
		if tier != "meta" && tier != "lead" {
			return false
		}
		return (role != "" && currentLabel == role) ||
			(tier == "meta" && currentLabel == "🤖 Meta") ||
			strings.HasPrefix(currentLabel, "🤖 🚧 ") ||
			strings.HasPrefix(currentLabel, "🤖 ⛔ ") ||
			strings.HasPrefix(currentLabel, "🤖 ✅ ")
	}
	return IsGenericTabLabel(currentLabel) ||
		strings.HasPrefix(currentLabel, "🚧 ") ||
		strings.HasPrefix(currentLabel, "⛔ ") ||
		strings.HasPrefix(currentLabel, "✅ ") ||
		(role != "" && currentLabel == role)
}

// LifecycleLabel maps Herdr pane lifecycle status changes onto a cached label.
func LifecycleLabel(agentStatus, previousLabel, cachedTitle string) string {
	prefix := ""
	if strings.HasPrefix(previousLabel, "🤖 ") {
		prefix = "🤖 "
	}
	if agentStatus == "blocked" && strings.HasPrefix(previousLabel, prefix+"🚧") {
		return prefix + "⛔ " + BlockedTitle
	}
	if agentStatus == "working" && previousLabel == prefix+"⛔ "+BlockedTitle {
		return prefix + "🚧 " + CleanText(cachedTitle)
	}
	return ""
}
