package patrol

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Generic OpenSSH error and agent API/quota stop classification codes.
const (
	InfraSSHCertExpired = "ssh_cert_expired"
	InfraSSHAuthFailed  = "ssh_auth_failed"
	InfraSSHTimeout     = "ssh_timeout"
	// InfraRemoteCommandTimeout is a local deadline that expired after ssh
	// had connected, so the remote command was slow.
	InfraRemoteCommandTimeout = "remote_command_timeout"
	InfraSSHUnreachable       = "ssh_unreachable"
	InfraSSHError             = "ssh_error"
	InfraAPIRateLimit         = "api_rate_limit"
	InfraAPIQuotaLimit        = "api_quota_limit"
	InfraAPIContentSafety     = "api_content_safety"
	InfraAPIAuthExpired       = "api_auth_expired"
	InfraAPIReconnecting      = "api_reconnecting"
	InfraAPIError             = "api_error"
)

var (
	ansiCSIRe              = regexp.MustCompile(`\x1b\[[0-9;?<>]*[ -/]*[@-~]`)
	ansiOSCRe              = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	stoppedSignInBannerRe  = regexp.MustCompile(`^stopped \S+ ago: sign-in expired(?:[.: ]|$)`)
	quotaModalHeadingRe    = regexp.MustCompile(`(?i)^antigravity cli\s+quota limit reached$`)
	quotaResetRelativeRe   = regexp.MustCompile(`(?i)^resets in\s+((?:\d+\s*[hms]\s*)+)$`)
	contentSafetyHTTP400Re = regexp.MustCompile(`(?i)\b(?:http|error|status)\s+400\b|^400\b`)
	failedPreconditionRe   = regexp.MustCompile(`(?i)\bfailed_precondition\b`)
)

// StripANSI removes terminal escape sequences for text inspection.
func StripANSI(s string) string {
	s = ansiOSCRe.ReplaceAllString(s, "")
	s = ansiCSIRe.ReplaceAllString(s, "")
	return s
}

// ClassifyRemoteError classifies the error of an ssh call. A local context
// deadline is decided on the error value, not its text: ssh connected and the
// remote command was slow. Any other error goes through ClassifySSHError, so
// ssh's own stderr is never mistaken for a local deadline.
func ClassifyRemoteError(err error) (code, summary, nextAction string) {
	if errors.Is(err, context.DeadlineExceeded) {
		return InfraRemoteCommandTimeout, "remote command timed out",
			"The remote host answered but the command was slow. Check the load on the host and retry."
	}
	return ClassifySSHError(err.Error())
}

// DetectCodexHookApprovalFailure matches either the hook failure emitted when
// approval is stale or Codex's hook review screen.
func DetectCodexHookApprovalFailure(paneText string) bool {
	lines := strings.Split(StripANSI(paneText), "\n")
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i-1]) == "• Hook failed" &&
			strings.TrimSpace(lines[i]) == "└ plugin contents changed; hook approval required" {
			return true
		}
	}
	for i, raw := range lines {
		if strings.TrimSpace(raw) != "Hooks need review" {
			continue
		}
		for j := i + 1; j < len(lines) && j <= i+8; j++ {
			option := strings.TrimSpace(lines[j])
			option = strings.TrimSpace(strings.TrimPrefix(option, "›"))
			if option == "2. Trust all and continue" {
				return true
			}
		}
	}
	return false
}

// DetectCodexHookScriptMissing matches a Codex hook failure line ("Blocked by
// hook" or "Hook failed") whose nearby output reports a missing or deleted
// hook script ("can't open file" or "No such file or directory").
func DetectCodexHookScriptMissing(paneText string) bool {
	lines := strings.Split(StripANSI(paneText), "\n")
	for i, raw := range lines {
		line := strings.ToLower(strings.TrimSpace(raw))
		if !strings.Contains(line, "blocked by hook") && !strings.Contains(line, "hook failed") {
			continue
		}
		for j := i; j < len(lines) && j <= i+6; j++ {
			near := strings.ToLower(strings.TrimSpace(lines[j]))
			if strings.Contains(near, "can't open file") || strings.Contains(near, "no such file or directory") {
				return true
			}
		}
	}
	return false
}

// ClassifySSHError categorizes standard OpenSSH failure text into a stable
// code, short summary, and generic next action without leaking raw secrets.
func ClassifySSHError(errText string) (code, summary, nextAction string) {
	lower := strings.ToLower(errText)
	switch {
	case strings.Contains(lower, "certificate expired") ||
		strings.Contains(lower, "cert expired") ||
		strings.Contains(lower, "certificate has expired") ||
		strings.Contains(lower, "invalid certificate"):
		return InfraSSHCertExpired, "SSH certificate expired",
			"Renew your SSH certificate and retry."
	case strings.Contains(lower, "permission denied") ||
		strings.Contains(lower, "authentication failed") ||
		strings.Contains(lower, "publickey"):
		return InfraSSHAuthFailed, "SSH authentication failed",
			"Check SSH keys, agent forwarding, or certificate validity."
	case strings.Contains(lower, "connection timed out") ||
		strings.Contains(lower, "operation timed out") ||
		strings.Contains(lower, "deadline exceeded") ||
		strings.Contains(lower, "connection to ") && strings.Contains(lower, " port ") && strings.Contains(lower, "timed out"):
		return InfraSSHTimeout, "SSH connection timed out",
			"Check network or VPN connectivity and host reachability."
	case strings.Contains(lower, "could not resolve hostname") ||
		strings.Contains(lower, "no route to host") ||
		strings.Contains(lower, "network is unreachable") ||
		strings.Contains(lower, "connection refused") ||
		strings.Contains(lower, "connection closed") ||
		strings.Contains(lower, "kex_exchange_identification"):
		return InfraSSHUnreachable, "SSH host unreachable",
			"Check network/VPN connectivity and the remote SSH daemon."
	default:
		return InfraSSHError, "SSH command failed",
			"Inspect SSH connectivity and ensure herdarchy is installed on the host."
	}
}

const quotaInspectTailLines = 50

var quotaStopBannerPrefixes = []string{
	"api error:",
	"error:",
	"error 429",
	"agent executor error:",
	"error running remote compact task:",
	"login reached its time limit",
	"not logged in",
	"authentication expired",
	"remote control disconnected",
	"you've hit your",
	"you've reached your",
	"individual quota reached",
	"resource_exhausted",
	"connection failed",
	"stream disconnected",
	// These are existing positive cases and are rendered as standalone banners.
	"budget guard refused",
	"reconnecting...",
}

const quotaModalFrameChars = " \t│┃╭╮╰╯┌┐└┘─━┏┓┗┛"

func quotaModalHeading(line string) bool {
	line = strings.TrimSpace(strings.Trim(line, quotaModalFrameChars))
	lower := strings.ToLower(line)
	return lower == "quota limit reached" || quotaModalHeadingRe.MatchString(line)
}

func quotaInspectLines(paneText string) []string {
	plain := StripANSI(paneText)
	lines := strings.Split(strings.ReplaceAll(plain, "\r\n", "\n"), "\n")
	nonblank := make([]string, 0, len(lines))
	for _, line := range lines {
		if strings.TrimSpace(line) != "" {
			nonblank = append(nonblank, line)
		}
	}
	if len(nonblank) > quotaInspectTailLines {
		nonblank = nonblank[len(nonblank)-quotaInspectTailLines:]
	}
	return nonblank
}

func hasQuotaStopBannerPrefix(line string) bool {
	line = strings.TrimLeftFunc(line, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("⚠∷●■⎿└\"'`“”‘’«»„‟", r)
	})
	lower := strings.ToLower(line)
	for _, prefix := range quotaStopBannerPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return stoppedSignInBannerRe.MatchString(lower)
}

func contentSafetyLineBody(line string) string {
	line = strings.TrimSpace(strings.Trim(line, quotaModalFrameChars))
	line = strings.TrimLeftFunc(line, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune("⚠∷●■⎿└\"'`“”‘’«»„‟", r)
	})
	return strings.ToLower(strings.TrimSpace(line))
}

func isContentSafetyBannerBody(normalized string) bool {
	for _, prefix := range []string{"http 400", "error 400", "status 400", "400 ", "failed_precondition", "api error:", "error:"} {
		if strings.HasPrefix(normalized, prefix) {
			return true
		}
	}
	return false
}

func contentSafetyCueLine(line string) bool {
	for _, prefix := range []string{
		"blocked by content safety filters",
		"content safety filters",
		"request blocked by content safety filters",
		"request rejected by content safety filters",
	} {
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

func detectContentSafetyBanner(lines []string) (excerpt string, lineIndex int, ok bool) {
	for i := len(lines) - 1; i >= 0; i-- {
		body := contentSafetyLineBody(lines[i])
		if !isContentSafetyBannerBody(body) || (!contentSafetyHTTP400Re.MatchString(body) && !failedPreconditionRe.MatchString(body)) {
			continue
		}
		if strings.Contains(body, "content safety filters") {
			return trimSnippet(strings.TrimSpace(lines[i]), 120), i, true
		}
		for _, j := range []int{i - 1, i + 1} {
			if j < 0 || j >= len(lines) || !contentSafetyCueLine(contentSafetyLineBody(lines[j])) {
				continue
			}
			first, last := i, j
			if j < first {
				first, last = j, i
			}
			snippet := strings.TrimSpace(lines[first]) + " | " + strings.TrimSpace(lines[last])
			return trimSnippet(snippet, 120), last, true
		}
	}
	return "", -1, false
}

func claudeRateLimitOption(line, option, phrase string) bool {
	line = strings.TrimSpace(strings.Trim(line, quotaModalFrameChars))
	line = strings.TrimLeft(line, "❯›> ")
	lower := strings.ToLower(strings.TrimSpace(line))
	return strings.HasPrefix(lower, option+".") && strings.Contains(lower, phrase)
}

// DetectClaudeRateLimitMenu recognizes the two-option interactive Claude Code
// usage-limit menu in the bounded bottom pane tail.
func detectClaudeRateLimitMenu(lines []string) (excerpt string, lineIndex int, ok bool) {
	optionOne, optionTwo := -1, -1
	for i, line := range lines {
		if claudeRateLimitOption(line, "1", "stop and wait for limit to reset") {
			optionOne = i
		}
		if claudeRateLimitOption(line, "2", "wait here, then continue automatically shortly") {
			optionTwo = i
		}
	}
	if optionOne < 0 || optionTwo <= optionOne || optionTwo-optionOne > 3 {
		return "", -1, false
	}
	return trimSnippet(strings.TrimSpace(lines[optionOne])+" | "+strings.TrimSpace(lines[optionTwo]), 120), optionTwo, true
}

// DetectClaudeRateLimitMenu recognizes the two-option interactive Claude Code
// usage-limit menu in the bounded bottom pane tail.
func DetectClaudeRateLimitMenu(paneText string) (excerpt string, ok bool) {
	excerpt, _, ok = detectClaudeRateLimitMenu(quotaInspectLines(paneText))
	return excerpt, ok
}

// DetectQuotaOrAPIStop checks the bottom visible lines of a pane for standard
// API rate-limit, quota/spend exhaustion, or stalled reconnect banners.
func DetectQuotaOrAPIStop(paneText string) (code, excerpt string, ok bool) {
	lines := quotaInspectLines(paneText)
	specialCode, specialExcerpt, specialLine := "", "", -1
	if safetyExcerpt, safetyLine, hit := detectContentSafetyBanner(lines); hit {
		specialCode, specialExcerpt, specialLine = InfraAPIContentSafety, safetyExcerpt, safetyLine
	}
	if menuExcerpt, menuLine, hit := detectClaudeRateLimitMenu(lines); hit && menuLine > specialLine {
		specialCode, specialExcerpt, specialLine = InfraAPIQuotaLimit, menuExcerpt, menuLine
	}
	// Scan bottom-up so the most recent stop banner wins.
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if quotaModalHeading(line) {
			if specialLine >= i {
				return specialCode, specialExcerpt, true
			}
			return InfraAPIQuotaLimit, trimSnippet(line, 120), true
		}
		if !hasQuotaStopBannerPrefix(line) {
			continue
		}
		lower := strings.ToLower(line)
		switch {
		case strings.Contains(lower, "login reached its time limit") ||
			strings.Contains(lower, "run /login") ||
			strings.Contains(lower, "sign-in expired") ||
			strings.Contains(lower, "sign in expired") ||
			strings.Contains(lower, "session expired") ||
			strings.Contains(lower, "authentication expired") ||
			strings.Contains(lower, "oauth token expired"):
			if specialLine >= i {
				return specialCode, specialExcerpt, true
			}
			return InfraAPIAuthExpired, trimSnippet(line, 120), true
		case strings.Contains(lower, "spend_limit_exceeded") ||
			strings.Contains(lower, "resource_exhausted") ||
			strings.Contains(lower, "individual quota reached") ||
			strings.Contains(lower, "quota limit reached") ||
			strings.Contains(lower, "you've reached your") && strings.Contains(lower, "quota limit") ||
			(strings.Contains(lower, "usage limit") &&
				(strings.Contains(lower, "error") || strings.Contains(lower, "exceeded") ||
					strings.Contains(lower, "hit your") || strings.Contains(lower, "reached your") ||
					strings.Contains(lower, "exhausted"))) ||
			strings.Contains(lower, "quota exceeded") ||
			strings.Contains(lower, "insufficient_quota") ||
			strings.Contains(lower, "credit balance is too low") ||
			((strings.Contains(lower, "budget guard") || strings.Contains(lower, "budget-guard")) &&
				(strings.Contains(lower, "refus") || strings.Contains(lower, "reject"))) ||
			(strings.Contains(lower, "hit your") && strings.Contains(lower, "limit")):
			if specialLine >= i {
				return specialCode, specialExcerpt, true
			}
			return InfraAPIQuotaLimit, trimSnippet(line, 120), true
		case strings.Contains(lower, "too many requests") ||
			(strings.Contains(lower, "rate limit") &&
				(strings.Contains(lower, "error") || strings.Contains(lower, "exceeded"))) ||
			strings.Contains(lower, "rate_limit") ||
			strings.Contains(lower, "status 429") ||
			strings.Contains(lower, "http 429") ||
			strings.Contains(lower, "error 429"):
			if specialLine >= i {
				return specialCode, specialExcerpt, true
			}
			return InfraAPIRateLimit, trimSnippet(line, 120), true
		case strings.Contains(lower, "reconnecting...") ||
			strings.Contains(lower, "stream disconnected") ||
			strings.Contains(lower, "connection failed"):
			if specialLine >= i {
				return specialCode, specialExcerpt, true
			}
			return InfraAPIReconnecting, trimSnippet(line, 120), true
		case (strings.Contains(lower, "api error:") || strings.Contains(lower, "connection lost mid-response")) &&
			!strings.Contains(lower, "retrying in"):
			if specialLine >= i {
				return specialCode, specialExcerpt, true
			}
			return InfraAPIError, trimSnippet(line, 120), true
		}
	}
	if specialLine >= 0 {
		return specialCode, specialExcerpt, true
	}
	return "", "", false
}

// SanitizedTailExcerpt returns a bounded, printable excerpt of the last
// non-blank pane lines. ANSI sequences are removed before control characters
// are escaped for safe display.
func SanitizedTailExcerpt(paneText string, maxLines, maxRunes int) string {
	if maxLines <= 0 {
		return ""
	}
	lines := strings.Split(strings.ReplaceAll(StripANSI(paneText), "\r\n", "\n"), "\n")
	clean := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			clean = append(clean, Printable(line))
		}
	}
	if len(clean) > maxLines {
		clean = clean[len(clean)-maxLines:]
	}
	return trimSnippet(strings.Join(clean, " | "), maxRunes)
}

// DetectQuotaResetHint finds the most recent printable quota reset line in the
// same bounded pane tail used for quota stop detection. Unrecognized reset
// formats still return their hint, but leave until zero.
func DetectQuotaResetHint(paneText string, now time.Time) (until time.Time, hint string, ok bool) {
	lines := quotaInspectLines(paneText)
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		body := strings.TrimSpace(strings.Trim(line, quotaModalFrameChars))
		if !strings.HasPrefix(strings.ToLower(body), "resets ") {
			continue
		}
		hint = Printable(line)
		return parseQuotaResetUntil(body, now), hint, true
	}
	return time.Time{}, "", false
}

func parseQuotaResetUntil(line string, now time.Time) time.Time {
	if m := quotaResetRelativeRe.FindStringSubmatch(line); len(m) == 2 {
		d, err := time.ParseDuration(strings.ToLower(strings.Join(strings.Fields(m[1]), "")))
		if err == nil {
			until := now.Add(d)
			if until.After(now) {
				return until
			}
		}
		return time.Time{}
	}

	value := strings.TrimSpace(line[len("Resets"):])
	for _, layout := range []string{"Jan 2 at 3:04 PM", "Jan 2, 3:04 PM"} {
		parsed, err := time.ParseInLocation(layout, value, now.Location())
		if err != nil {
			continue
		}
		until := time.Date(now.Year(), parsed.Month(), parsed.Day(), parsed.Hour(), parsed.Minute(), 0, 0, now.Location())
		if until.Month() != parsed.Month() || until.Day() != parsed.Day() {
			return time.Time{}
		}
		if !until.After(now) {
			until = until.AddDate(1, 0, 0)
		}
		if until.After(now) {
			return until
		}
		return time.Time{}
	}
	if parsed, err := time.ParseInLocation("at 3:04 PM", value, now.Location()); err == nil {
		until := time.Date(now.Year(), now.Month(), now.Day(), parsed.Hour(), parsed.Minute(), 0, 0, now.Location())
		if !until.After(now) {
			until = until.AddDate(0, 0, 1)
		}
		if until.After(now) {
			return until
		}
	}
	return time.Time{}
}

func trimSnippet(s string, maxRunes int) string {
	s = Printable(s)
	runes := []rune(s)
	if maxRunes <= 0 || len(runes) <= maxRunes {
		return s
	}
	if maxRunes <= 3 {
		return string(runes[:maxRunes])
	}
	return string(runes[:maxRunes-3]) + "..."
}
