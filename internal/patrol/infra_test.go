package patrol

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestClassifySSHError(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"ssh: exit status 255: \"Certificate expired for user\"", InfraSSHCertExpired},
		{"Permission denied (publickey).", InfraSSHAuthFailed},
		{"ssh: connect to host box port 22: Connection timed out", InfraSSHTimeout},
		{"ssh_dial: Connection timed out during banner exchange", InfraSSHTimeout},
		{"Connection to UNKNOWN port 65535 timed out", InfraSSHTimeout},
		{"ssh: connect to host box port 22: context deadline exceeded", InfraSSHTimeout},
		{"ssh: Could not resolve hostname box: nodename nor servname provided", InfraSSHUnreachable},
		{"ssh: connect to host box port 22: No route to host", InfraSSHUnreachable},
		{"something else failed", InfraSSHError},
	}
	for _, tc := range cases {
		got, summary, next := ClassifySSHError(tc.in)
		if got != tc.want || summary == "" || next == "" {
			t.Errorf("ClassifySSHError(%q) = (%q, %q, %q), want code %q", tc.in, got, summary, next, tc.want)
		}
	}
}

func TestDetectQuotaOrAPIStop(t *testing.T) {
	usageTip := "Tip: When signed in with ChatGPT, use /usage to check your account usage and access available usage limit resets."
	oldScrollback := "API Error: spend_limit_exceeded\n" + strings.Repeat("normal output line\n", quotaInspectTailLines+10)
	trailingBlanks := "Error: HTTP 429 Too Many Requests\n" + strings.Repeat("\n", 40)
	multibyte := "Error: rate limit — " + strings.Repeat("日本語テスト", 30) + "\n"

	cases := []struct {
		name string
		text string
		want string
		ok   bool
	}{
		{"clean idle prompt", "All tests passed.\n> \n", "", false},
		{"fresh cleared session context 0% used", "Context 0% used\n> \n", "", false},
		{"codex usage tip alone", usageTip, "", false},
		{"codex usage tip after finished turn", "Finished turn.\n\n" + usageTip, "", false},
		{"usage hint", "Hint: check your account usage limit with /usage.", "", false},
		{"usage limit mentioned in prose", "The /usage command shows account usage limit resets.", "", false},
		{"auth banner without glyph", "Login reached its time limit; sign in to continue.", InfraAPIAuthExpired, true},
		{"auth banner with glyph", "⚠ Login reached its time limit; sign in to continue.", InfraAPIAuthExpired, true},
		{"rate limit banner without glyph", "Error 429: Too Many Requests", InfraAPIRateLimit, true},
		{"rate limit banner with glyph and quote", "└ \"Error 429: Too Many Requests\"", InfraAPIRateLimit, true},
		{"quota banner without glyph", "You've hit your usage limit.", InfraAPIQuotaLimit, true},
		{"quota banner with glyph", "● You've hit your usage limit.", InfraAPIQuotaLimit, true},
		{"reached quota limit banner", "You've reached your daily quota limit.", InfraAPIQuotaLimit, true},
		{"individual quota banner", "Individual quota reached", InfraAPIQuotaLimit, true},
		{"resource exhausted standalone", "RESOURCE_EXHAUSTED", InfraAPIQuotaLimit, true},
		{"resource exhausted error", "Error: RESOURCE_EXHAUSTED", InfraAPIQuotaLimit, true},
		{"resource exhausted API error", "API Error: RESOURCE_EXHAUSTED", InfraAPIQuotaLimit, true},
		{"resource exhausted executor error", "Agent executor error: RESOURCE_EXHAUSTED", InfraAPIQuotaLimit, true},
		{"quota modal heading", "Quota limit reached", InfraAPIQuotaLimit, true},
		{"quota modal heading in box", "│ Quota limit reached │", InfraAPIQuotaLimit, true},
		{"antigravity quota modal heading", "Antigravity CLI  quota limit reached", InfraAPIQuotaLimit, true},
		{"antigravity quota modal heading in box", "┌ Antigravity CLI   quota limit reached ┐", InfraAPIQuotaLimit, true},
		{"reconnect banner without glyph", "Stream disconnected before completion", InfraAPIReconnecting, true},
		{"reconnect banner with glyph", "⎿ Stream disconnected before completion", InfraAPIReconnecting, true},
		{"api error banner without glyph", "API Error: upstream unavailable", InfraAPIError, true},
		{"api error banner with glyph", "└ API Error: upstream unavailable", InfraAPIError, true},
		{"content safety error with HTTP 400", "API Error: HTTP 400 FAILED_PRECONDITION: Request blocked by content safety filters", InfraAPIContentSafety, true},
		{"content safety precedes rate-limit fallback", "API Error: HTTP 429 FAILED_PRECONDITION: content safety filters blocked the request", InfraAPIContentSafety, true},
		{"content safety precedes quota fallback", "API Error: RESOURCE_EXHAUSTED FAILED_PRECONDITION: content safety filters blocked the request", InfraAPIContentSafety, true},
		{"content safety precedes generic API error fallback", "API Error: FAILED_PRECONDITION: content safety filters blocked the request", InfraAPIContentSafety, true},
		{"content safety error on adjacent banner lines", "HTTP 400\nFAILED_PRECONDITION\nRequest blocked by content safety filters", InfraAPIContentSafety, true},
		{"content safety continuation banner", "API Error: HTTP 400 FAILED_PRECONDITION\n⎿ Request blocked by content safety filters", InfraAPIContentSafety, true},
		{"standalone failed precondition safety banner", "FAILED_PRECONDITION: blocked by content safety filters", InfraAPIContentSafety, true},
		{"prompt line with safety terms is ignored", "❯ FAILED_PRECONDITION: content safety filters are mentioned here", "", false},
		{"content safety phrase in prose", "The request failed because content safety filters rejected it; this is explanatory prose.", "", false},
		{"failed precondition and safety phrase in prose", "This example says FAILED_PRECONDITION means content safety filters rejected the prompt.", "", false},
		{"newer auth banner wins over older content safety error", "API Error: HTTP 400 FAILED_PRECONDITION: Request blocked by content safety filters\nLogin reached its time limit; sign in to continue.", InfraAPIAuthExpired, true},
		{"claude rate-limit menu cursor on first option", "╭ Usage limit reached ─────────╮\n│ ❯ 1. Stop and wait for limit to reset │\n│   2. Wait here, then continue automatically shortly │\n╰───────────────────────────────╯", InfraAPIQuotaLimit, true},
		{"claude rate-limit menu cursor on second option with ansi", "\x1b[34m╭ Usage limit reached ─────────╮\x1b[0m\n│   1. Stop and wait for limit to reset │\n│ ❯ 2. Wait here, then continue automatically shortly │\n╰───────────────────────────────╯", InfraAPIQuotaLimit, true},
		{"newer auth banner wins over older Claude menu", "╭ Usage limit reached ─────────╮\n│ ❯ 1. Stop and wait for limit to reset │\n│   2. Wait here, then continue automatically shortly │\n╰───────────────────────────────╯\nLogin reached its time limit; sign in to continue.", InfraAPIAuthExpired, true},
		{"claude rate-limit menu with one option", "❯ 1. Stop and wait for limit to reset\nThis menu waits here, then continue automatically shortly.", "", false},
		{"Claude menu options in reverse order", "2. Wait here, then continue automatically shortly\n1. Stop and wait for limit to reset", "", false},
		{"claude menu phrases in prose", "The first choice is stop and wait for limit to reset.\nThe second choice is wait here, then continue automatically shortly.", "", false},
		{"prose says review stopped with 429", "BLOCKED: the review stopped with HTTP 429", "", false},
		{"prose mentions quota modal", "The quota limit reached message is shown above.", "", false},
		{"bullet prose mentions budget refusal", "• BLOCKED: the budget guard refused the request", "", false},
		{"dash bullet begins with 429", "- 429 Too Many Requests was returned twice", "", false},
		{"example rate limit check", "└ example_rate_limit: ok", "", false},
		{"example review reports transient failure", "└ example review: transient failure (rate limit exceeded): exit status 1", "", false},
		{"greater-than bullet before banner text", "> Error: HTTP 429 Too Many Requests", "", false},
		{"asterisk bullet before banner text", "* Error: HTTP 429 Too Many Requests", "", false},
		{"numbered bullet before banner text", "1. Error: HTTP 429 Too Many Requests", "", false},
		{"tip describes usage reset", "└ Tip: usage limit resets tomorrow.", "", false},
		{"quota hit banner with ansi", "done\n\x1b[31mYou've hit your usage limit. Try again at 3pm.\x1b[0m\n", InfraAPIQuotaLimit, true},
		{"budget guard refusal", "Budget guard refused request.\n", InfraAPIQuotaLimit, true},
		{"spend limit", "API Error: spend_limit_exceeded\n", InfraAPIQuotaLimit, true},
		{"rate limit 429", "Error: HTTP 429 Too Many Requests\n", InfraAPIRateLimit, true},
		{"reconnecting stall", "Reconnecting... attempt 4/5\n", InfraAPIReconnecting, true},
		{"reconnecting waiting for network", "Reconnecting... waiting for network\n", InfraAPIReconnecting, true},
		{"stream disconnected", "stream disconnected before completion\n", InfraAPIReconnecting, true},
		{"connection failed", "Connection failed; retrying request\n", InfraAPIReconnecting, true},
		{"claude login time limit", "Login reached its time limit · Please run /login\n", InfraAPIAuthExpired, true},
		{"claude sign-in expired", "Stopped 6d ago: sign-in expired. Run /login, then send a message to resume.\n", InfraAPIAuthExpired, true},
		{"api error connection lost", "⎿  API Error: Connection lost mid-response\n", InfraAPIError, true},
		{"api error retrying ignored", "API Error: timeout · Retrying in 5s\n", "", false},
		{"unrelated 429 number in code", "const port = 4290\n> ", "", false},
		{"quota modal heading 30 lines from bottom", "Quota limit reached\n" + strings.Repeat("│ detail │\n", 29), InfraAPIQuotaLimit, true},
		{"stale scrollback above 50-line window ignored", oldScrollback, "", false},
		{"trailing blank lines trimmed before window", trailingBlanks, InfraAPIRateLimit, true},
		{"multibyte utf8 snippet stays valid", multibyte, InfraAPIRateLimit, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, excerpt, ok := DetectQuotaOrAPIStop(tc.text)
			if ok != tc.ok || code != tc.want {
				t.Fatalf("DetectQuotaOrAPIStop = (%q, %q, %v), want (%q, %v)", code, excerpt, ok, tc.want, tc.ok)
			}
			if !utf8.ValidString(excerpt) {
				t.Fatalf("excerpt is invalid UTF-8: %q", excerpt)
			}
			if len([]rune(excerpt)) > 120 {
				t.Fatalf("excerpt too long: %d runes", len([]rune(excerpt)))
			}
		})
	}
}

func TestSanitizedTailExcerpt(t *testing.T) {
	input := "old line\n\n\x1b[31msecond line\x1b[0m\nlast\x01 line\n"
	got := SanitizedTailExcerpt(input, 2, 200)
	if got != `second line | "last\x01 line"` {
		t.Fatalf("SanitizedTailExcerpt = %q, want sanitized last two lines", got)
	}
	if strings.ContainsAny(got, "\x1b\x01") {
		t.Fatalf("excerpt contains raw control characters: %q", got)
	}
	short := SanitizedTailExcerpt("日本語の長い行です", 1, 6)
	if !utf8.ValidString(short) || len([]rune(short)) != 6 {
		t.Fatalf("truncated excerpt = %q, want valid UTF-8 with 6 runes", short)
	}
	if SanitizedTailExcerpt("line", 0, 10) != "" {
		t.Fatal("zero-line excerpt should be empty")
	}
}

func TestDetectQuotaResetHint(t *testing.T) {
	loc := time.FixedZone("fixture", -7*60*60)
	cases := []struct {
		name string
		text string
		now  time.Time
		want time.Time
		ok   bool
	}{
		{name: "relative compact", text: "Resets in 98h32m2s", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), want: time.Date(2027, 1, 6, 11, 32, 2, 0, loc), ok: true},
		{name: "relative spaced", text: "Resets in 2h 30m", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), want: time.Date(2027, 1, 2, 11, 30, 0, 0, loc), ok: true},
		{name: "relative minutes", text: "Resets in 45m", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), want: time.Date(2027, 1, 2, 9, 45, 0, 0, loc), ok: true},
		{name: "calendar date with at", text: "Resets Jan 4 at 10:20 AM", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), want: time.Date(2027, 1, 4, 10, 20, 0, 0, loc), ok: true},
		{name: "calendar date with comma", text: "Resets Jan 4, 10:20 AM", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), want: time.Date(2027, 1, 4, 10, 20, 0, 0, loc), ok: true},
		{name: "time only", text: "Resets at 3:00 PM", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), want: time.Date(2027, 1, 2, 15, 0, 0, 0, loc), ok: true},
		{name: "past month day rolls year", text: "Resets Jan 4 at 10:20 AM", now: time.Date(2027, 12, 31, 9, 0, 0, 0, loc), want: time.Date(2028, 1, 4, 10, 20, 0, 0, loc), ok: true},
		{name: "past time only rolls day", text: "Resets at 3:00 PM", now: time.Date(2027, 1, 2, 16, 0, 0, 0, loc), want: time.Date(2027, 1, 3, 15, 0, 0, 0, loc), ok: true},
		{name: "unparsed hint retained", text: "Resets after account review", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), ok: true},
		{name: "ansi and frame", text: "\x1b[31m│ Resets in 45m │\x1b[0m", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), want: time.Date(2027, 1, 2, 9, 45, 0, 0, loc), ok: true},
		{name: "uppercase tabbed relative and bottom frame", text: "╰ Resets in 2H\t30M ╯", now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), want: time.Date(2027, 1, 2, 11, 30, 0, 0, loc), ok: true},
		{name: "outside tail ignored", text: "Resets in 45m\n" + strings.Repeat("line\n", quotaInspectTailLines), now: time.Date(2027, 1, 2, 9, 0, 0, 0, loc), ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			until, hint, ok := DetectQuotaResetHint(tc.text, tc.now)
			if ok != tc.ok {
				t.Fatalf("DetectQuotaResetHint ok = %v, want %v", ok, tc.ok)
			}
			if tc.ok && hint == "" {
				t.Fatal("reset hint is empty")
			}
			if tc.want.IsZero() {
				if !until.IsZero() {
					t.Fatalf("until = %s, want zero", until)
				}
			} else if !until.Equal(tc.want) {
				t.Fatalf("until = %s, want %s", until, tc.want)
			}
		})
	}
}

func TestDetectQuotaOrAPIStopPreservesBannerExcerpt(t *testing.T) {
	line := `└ "Error 429: Too Many Requests"`
	_, excerpt, ok := DetectQuotaOrAPIStop(line)
	if !ok || excerpt != line {
		t.Fatalf("DetectQuotaOrAPIStop excerpt = (%q, %v), want (%q, true)", excerpt, ok, line)
	}
}

func TestClassifyRemoteError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want string
	}{
		{"local deadline", fmt.Errorf("ssh: %w", context.DeadlineExceeded), InfraRemoteCommandTimeout},
		{"ssh stderr mentions a deadline", errors.New(`ssh: exit status 255: "context deadline exceeded"`), InfraSSHTimeout},
		{"banner exchange", errors.New("ssh: exit status 255: Connection timed out during banner exchange"), InfraSSHTimeout},
		{"remote output with the same words", errors.New("ssh: exit status 1: connection pool timed out"), InfraSSHError},
	}
	for _, tc := range cases {
		if got, _, _ := ClassifyRemoteError(tc.err); got != tc.want {
			t.Errorf("%s: code = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestDetectCodexHookApprovalFailure(t *testing.T) {
	padded := "• Hook failed" + strings.Repeat(" ", 60) + "\r\n  └ plugin contents changed; hook approval required" + strings.Repeat(" ", 40) + "\n"
	reviewScreen := "Hooks need review\n3 hooks are new or changed.\nHooks can run outside the sandbox after you trust them.\n› 1. Review hooks\n  2. Trust all and continue\n  3. Continue without trusting (hooks won't run)\n"
	for text, want := range map[string]bool{
		"• Hook failed\n  └ plugin contents changed; hook approval required": true,
		padded: true,
		"\x1b[31m• Hook failed\x1b[0m\n  └ plugin contents changed; hook approval required": true,
		"• Hook failed\n\n  └ plugin contents changed; hook approval required":              false,
		"• Hook failed\n  └ some other reason":                                              false,
		reviewScreen: true,
		"Hooks need review\n  › 2. Trust all and continue": true,
		"Hooks need review":      false,
		"Trust all and continue": false,
		"Hooks need review\nPlease review this later.\nTrust all and continue": false,
	} {
		if got := DetectCodexHookApprovalFailure(text); got != want {
			t.Errorf("DetectCodexHookApprovalFailure(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestDetectCodexHookScriptMissing(t *testing.T) {
	for text, want := range map[string]bool{
		"Blocked by hook\n  python3: can't open file '/tmp/missing.py': [Errno 2] No such file or directory": true,
		"\x1b[31m• Hook failed\x1b[0m\n  └ sh: /tmp/hook.sh: No such file or directory":                      true,
		"Blocked by hook\nline1\nline2\nline3\nline4\nline5\ncan't open file '/tmp/late.py'":                 true,
		"Blocked by hook\n1\n2\n3\n4\n5\n6\nNo such file or directory":                                       false,
		"ls: /tmp/nope: No such file or directory":                                                           false,
		"• Hook failed\n  └ plugin contents changed; hook approval required":                                 false,
	} {
		if got := DetectCodexHookScriptMissing(text); got != want {
			t.Errorf("DetectCodexHookScriptMissing(%q) = %v, want %v", text, got, want)
		}
	}
}
