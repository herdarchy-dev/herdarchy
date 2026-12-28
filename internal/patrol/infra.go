package patrol

import (
	"context"
	"errors"
	"regexp"
	"strings"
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
	InfraAPIAuthExpired       = "api_auth_expired"
	InfraAPIReconnecting      = "api_reconnecting"
	InfraAPIError             = "api_error"
)

var (
	ansiCSIRe             = regexp.MustCompile(`\x1b\[[0-9;?<>]*[ -/]*[@-~]`)
	ansiOSCRe             = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	stoppedSignInBannerRe = regexp.MustCompile(`^stopped \S+ ago: sign-in expired(?:[.: ]|$)`)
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

const quotaInspectTailLines = 25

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
	"connection failed",
	"stream disconnected",
	// These are existing positive cases and are rendered as standalone banners.
	"budget guard refused",
	"reconnecting...",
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

// DetectQuotaOrAPIStop checks the bottom visible lines of a pane for standard
// API rate-limit, quota/spend exhaustion, or stalled reconnect banners.
func DetectQuotaOrAPIStop(paneText string) (code, excerpt string, ok bool) {
	plain := StripANSI(paneText)
	lines := strings.Split(strings.ReplaceAll(plain, "\r\n", "\n"), "\n")
	// Drop trailing blank lines so the tail window covers actual visible text.
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) > quotaInspectTailLines {
		lines = lines[len(lines)-quotaInspectTailLines:]
	}
	// Scan bottom-up so the most recent stop banner wins.
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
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
			return InfraAPIAuthExpired, trimSnippet(line, 120), true
		case strings.Contains(lower, "spend_limit_exceeded") ||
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
			return InfraAPIQuotaLimit, trimSnippet(line, 120), true
		case strings.Contains(lower, "too many requests") ||
			(strings.Contains(lower, "rate limit") &&
				(strings.Contains(lower, "error") || strings.Contains(lower, "exceeded"))) ||
			strings.Contains(lower, "rate_limit") ||
			strings.Contains(lower, "status 429") ||
			strings.Contains(lower, "http 429") ||
			strings.Contains(lower, "error 429"):
			return InfraAPIRateLimit, trimSnippet(line, 120), true
		case strings.Contains(lower, "reconnecting...") ||
			strings.Contains(lower, "stream disconnected") ||
			strings.Contains(lower, "connection failed"):
			return InfraAPIReconnecting, trimSnippet(line, 120), true
		case (strings.Contains(lower, "api error:") || strings.Contains(lower, "connection lost mid-response")) &&
			!strings.Contains(lower, "retrying in"):
			return InfraAPIError, trimSnippet(line, 120), true
		}
	}
	return "", "", false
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
