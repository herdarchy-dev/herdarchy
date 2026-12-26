// Package tabtitle projects managed pane state onto a deterministic tab label.
package tabtitle

import (
	"path/filepath"
	"regexp"
	"strings"
)

const (
	FallbackTitle = "作業"
	MaxTitleRunes = 32
)

var reANSI = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)

// Input is the current state used to project one managed pane's tab label.
type Input struct {
	Tier, Role, RoleState string
	Consult               bool
	ConsultTitle, CWD     string
	AgentStatus           string
	TerminalTitle         string
	TurnBusy, APIError    bool
	QuestionWaiting       bool
}

// Project returns the deterministic label for managed roles and consultations.
// A false managed result means callers must leave the tab label untouched.
func Project(in Input) (label string, managed bool) {
	managed = in.Consult || in.Role != ""
	if !managed {
		return "", false
	}

	name := in.Role
	if in.Consult {
		name = firstNonEmpty(in.ConsultTitle, cwdBase(in.CWD), "consult")
	}
	name = CleanText(name)

	prefix := ""
	if in.Consult {
		prefix = "💬 "
	} else {
		switch in.Tier {
		case "meta", "lead":
			prefix = "🤖 "
		}
	}

	status := strings.TrimSpace(in.AgentStatus)
	switch {
	case (in.RoleState == "collected" || in.RoleState == "closed") && status != "working":
		return prefix + "🏁 " + name, true
	case status == "blocked":
		return prefix + "✋ " + name, true
	case in.QuestionWaiting || TerminalNeedsUserInput(in.TerminalTitle):
		return prefix + "❓ " + name, true
	case isErrorStatus(status) || (in.APIError && status != "working" && !in.TurnBusy):
		return prefix + "🚨 " + name, true
	case status == "working" || in.TurnBusy:
		return prefix + "🚧 " + name, true
	case status == "done":
		return prefix + "✅ " + name, true
	default:
		return prefix + "💤 " + name, true
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

func cwdBase(cwd string) string {
	cwd = strings.TrimSpace(cwd)
	if cwd == "" {
		return ""
	}
	base := filepath.Base(cwd)
	if base == "." || base == string(filepath.Separator) {
		return ""
	}
	return base
}

func isErrorStatus(status string) bool {
	status = strings.ToLower(strings.TrimSpace(status))
	return status == "error" || status == "api_error" || status == "failed" || status == "failure" ||
		strings.Contains(status, "429") || strings.Contains(status, "403")
}

// CleanText removes ANSI escapes and controls, normalizes whitespace, trims
// repeated leading status prefixes, and caps the label fragment length.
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
		for _, prefix := range []string{"🚧", "✋", "⛔", "✅", "💤", "🚨", "🏁", "❓", "🤖", "💬"} {
			trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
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

// TerminalNeedsUserInput recognizes common terminal titles for an active
// permission or confirmation prompt.
func TerminalNeedsUserInput(title string) bool {
	s := strings.ToLower(strings.TrimSpace(reANSI.ReplaceAllString(title, "")))
	for _, marker := range []string{
		"waiting for input", "waiting for your input", "awaiting input", "awaiting your response",
		"needs input", "needs your input", "input required", "approval required",
		"permission required", "press enter to continue", "continue? (y/n)", "(y/n)", "(y/n)?",
	} {
		if strings.Contains(s, marker) {
			return true
		}
	}
	return false
}
