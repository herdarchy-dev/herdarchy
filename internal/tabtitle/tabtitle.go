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

// Input is the current state for one managed pane's tab label.
type Input struct {
	Tier, Role, RoleState string
	Consult               bool
	ConsultTitle, CWD     string
	AgentStatus           string
	TerminalTitle         string
	TurnBusy, APIError    bool
	QuestionWaiting       bool
}

// Project returns a deterministic label and whether the pane is managed.
func Project(in Input) (label string, managed bool) {
	managed = in.Consult || in.Role != ""
	if !managed {
		return "", false
	}
	name := in.Role
	if in.Consult {
		name = strings.TrimSpace(in.ConsultTitle)
		if name == "" {
			name = filepath.Base(strings.TrimSpace(in.CWD))
		}
		if name == "." || name == string(filepath.Separator) {
			name = "consult"
		}
	}
	name = CleanText(name)

	prefix := ""
	if in.Consult {
		prefix = "💬 "
	} else if in.Tier == "meta" || in.Tier == "lead" {
		prefix = "🤖 "
	}

	status := strings.TrimSpace(in.AgentStatus)
	emoji := "💤"
	switch {
	case (in.RoleState == "collected" || in.RoleState == "closed") && status != "working":
		emoji = "🏁"
	case status == "blocked":
		emoji = "✋"
	case in.QuestionWaiting || TerminalNeedsUserInput(in.TerminalTitle):
		emoji = "❓"
	case isErrorStatus(status) || (in.APIError && status != "working" && !in.TurnBusy):
		emoji = "🚨"
	case status == "working" || in.TurnBusy:
		emoji = "🚧"
	case status == "done":
		emoji = "✅"
	}
	return prefix + emoji + " " + name, true
}

func isErrorStatus(status string) bool {
	status = strings.ToLower(strings.TrimSpace(status))
	return status == "error" || status == "api_error" || status == "failed" || status == "failure" ||
		strings.Contains(status, "429") || strings.Contains(status, "403")
}

// CleanText strips control sequences and caps a normalized label fragment.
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

// TerminalNeedsUserInput recognizes common permission or confirmation prompts.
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
