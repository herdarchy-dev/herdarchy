package herdr

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// EmptyInput reports whether rawPane (from `herdr pane read --source visible --raw`)
// shows an idle, empty single-line input prompt for agentCLI ("codex" or "agy").
// It is intentionally conservative: any typed text, multiline draft, modal picker,
// unrecognized layout, or unsupported CLI (including "claude") returns false.
func EmptyInput(agentCLI, rawPane string) bool {
	if !SupportsNudge(agentCLI) || rawPane == "" {
		return false
	}
	lines := strings.Split(strings.TrimSuffix(rawPane, "\n"), "\n")
	switch agentCLI {
	case "codex":
		return codexEmptyInput(lines)
	case "agy":
		return agyEmptyInput(lines)
	default:
		return false
	}
}

// EmptyInputForRetry applies the conservative empty-input guard to retry targets.
func EmptyInputForRetry(agentCLI, rawPane string) bool {
	if agentCLI == "claude" {
		return rawPane != "" && claudeEmptyInput(strings.Split(strings.TrimSuffix(rawPane, "\n"), "\n"))
	}
	return EmptyInput(agentCLI, rawPane)
}

// codexEmptyInput checks for Codex's padded single-line prompt:
// blank padding row, a row starting with '›' whose remaining text is only
// spaces or SGR-dim placeholder text, and a blank padding row below it.
func codexEmptyInput(lines []string) bool {
	for i := len(lines) - 1; i >= 0; i-- {
		plain := strings.TrimLeftFunc(stripANSI(lines[i]), unicode.IsSpace)
		if !strings.HasPrefix(plain, "›") {
			continue
		}
		if i == 0 || !isBlankLine(lines[i-1]) {
			return false
		}
		if i+1 >= len(lines) || !isBlankLine(lines[i+1]) {
			return false
		}
		return emptyAfterPrompt(lines[i], '›', false)
	}
	return false
}

// agyEmptyInput checks for Antigravity's single-line prompt bounded above and
// below by horizontal rule lines ('─' repeated), with a '>' prompt whose
// remaining text is only spaces or SGR-dim placeholder text.
func agyEmptyInput(lines []string) bool {
	for i := len(lines) - 1; i >= 0; i-- {
		plain := strings.TrimLeftFunc(stripANSI(lines[i]), unicode.IsSpace)
		if !strings.HasPrefix(plain, ">") {
			continue
		}
		if i == 0 || i+1 >= len(lines) || !isRuleLine(lines[i-1]) || !isRuleLine(lines[i+1]) {
			return false
		}
		return emptyAfterPrompt(lines[i], '>', true)
	}
	return false
}

func claudeEmptyInput(lines []string) bool {
	for i := len(lines) - 1; i >= 0; i-- {
		plain := strings.TrimLeftFunc(stripANSI(lines[i]), unicode.IsSpace)
		if strings.HasPrefix(plain, "❯") {
			return i > 0 && i+1 < len(lines) && isRuleLine(lines[i-1]) && isRuleLine(lines[i+1]) && emptyAfterPrompt(lines[i], '❯', true)
		}
	}
	return false
}

func isBlankLine(raw string) bool {
	return strings.TrimSpace(stripANSI(raw)) == ""
}

func isRuleLine(raw string) bool {
	s := strings.TrimSpace(stripANSI(raw))
	if utf8.RuneCountInString(s) < 10 {
		return false
	}
	for _, r := range s {
		if r != '─' {
			return false
		}
	}
	return true
}

// stripANSI removes ANSI CSI and OSC escape sequences from s.
func stripANSI(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if next, ok := skipEscape(s, i); ok {
			i = next
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

// emptyAfterPrompt walks raw with ANSI SGR state tracking, skips leading
// whitespace and the first marker rune, and returns true iff every remaining
// non-whitespace rune is rendered as placeholder text (SGR dim attribute 2, or
// muted gray foreground 90 / 38;5;8 when allowMutedGray is true for Antigravity).
func emptyAfterPrompt(raw string, marker rune, allowMutedGray bool) bool {
	dim := false
	mutedGray := false
	seenMarker := false
	for i := 0; i < len(raw); {
		if raw[i] == 0x1b {
			if params, next, isSGR := parseCSI(raw, i); next > i {
				if isSGR {
					dim, mutedGray = applySGRStyle(dim, mutedGray, params)
				}
				i = next
				continue
			}
			if next, ok := skipEscape(raw, i); ok {
				i = next
				continue
			}
		}
		r, size := utf8.DecodeRuneInString(raw[i:])
		i += size
		if !seenMarker {
			if unicode.IsSpace(r) {
				continue
			}
			if r != marker {
				return false
			}
			seenMarker = true
			continue
		}
		if unicode.IsSpace(r) {
			continue
		}
		if !dim && !(allowMutedGray && mutedGray) {
			return false
		}
	}
	return seenMarker
}

func applySGRStyle(dim, mutedGray bool, params string) (bool, bool) {
	if params == "" {
		return false, false
	}
	parts := strings.Split(params, ";")
	for i := 0; i < len(parts); i++ {
		switch parts[i] {
		case "", "0":
			dim = false
			mutedGray = false
		case "2":
			dim = true
		case "22":
			dim = false
		case "90":
			mutedGray = true
		case "30", "31", "32", "33", "34", "35", "36", "37", "39",
			"91", "92", "93", "94", "95", "96", "97":
			mutedGray = false
		case "38":
			// Extended foreground color: 38;5;8 is bright-black (muted gray).
			if i+1 < len(parts) {
				switch parts[i+1] {
				case "5":
					mutedGray = i+2 < len(parts) && parts[i+2] == "8"
					i += 2
				case "2":
					mutedGray = false
					i += 4
				}
			}
		case "48", "58":
			// Extended background/underline color: skip sub-parameters.
			if i+1 < len(parts) {
				switch parts[i+1] {
				case "5":
					i += 2
				case "2":
					i += 4
				}
			}
		}
	}
	return dim, mutedGray
}

// parseCSI checks for an ANSI CSI sequence starting at s[i] == 0x1b.
// It returns the parameter bytes, the index after the sequence, and whether
// the final byte is 'm' (SGR).
func parseCSI(s string, i int) (params string, next int, isSGR bool) {
	if i+1 >= len(s) || s[i] != 0x1b || s[i+1] != '[' {
		return "", i, false
	}
	j := i + 2
	for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
		j++
	}
	paramEnd := j
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
		j++
	}
	if j >= len(s) || s[j] < 0x40 || s[j] > 0x7e {
		return "", i, false
	}
	params = s[i+2 : paramEnd]
	private := len(params) > 0 && params[0] >= 0x3c && params[0] <= 0x3f
	return params, j + 1, s[j] == 'm' && paramEnd == j && !private
}

// skipEscape skips a CSI, OSC, or two-byte ESC sequence starting at s[i].
func skipEscape(s string, i int) (int, bool) {
	if i >= len(s) || s[i] != 0x1b {
		return i, false
	}
	if i+1 >= len(s) {
		return i + 1, true
	}
	switch s[i+1] {
	case '[':
		if _, next, _ := parseCSI(s, i); next > i {
			return next, true
		}
		return i + 2, true
	case ']':
		j := i + 2
		for j < len(s) {
			if s[j] == 0x07 {
				return j + 1, true
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2, true
			}
			j++
		}
		return len(s), true
	default:
		return i + 2, true
	}
}
