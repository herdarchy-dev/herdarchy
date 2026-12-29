package patrol

import (
	"bytes"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	codexRolloutTailBytes = 4 << 20
	codexNoticeMaxBytes   = 500
	codexStallGrace       = 2 * time.Minute
)

var (
	codexSessionIDRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]*$`)
	codexQuotaRe     = regexp.MustCompile(`(?i)quota exceeded|insufficient_quota|spend_limit_exceeded|(hit|reached) your .*limit|usage limit.* (exceeded|reached)|budget.guard.*(refus|reject)|(refus|reject).*budget.guard`)
	codexRateRe      = regexp.MustCompile(`(?i)too many requests|rate_limit|rate limit.* (exceeded|reached)|(http|status|error) 429|\(429\)`)
	secretValueRe    = regexp.MustCompile(`(?i)(bearer\s+|\bsk-|(?:key|token|secret|password)["']?\s*[=:]\s*)\S+`)
)

type codexRolloutEvent struct {
	Timestamp time.Time `json:"timestamp"`
	Type      string    `json:"type"`
	Payload   struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
		Message json.RawMessage `json:"message"`
		Error   json.RawMessage `json:"error"`
	} `json:"payload"`
}

// DetectCodexRolloutAPIStop reports a rate-limit or quota failure that a Codex
// session logged in its rollout file and has not recovered from for at least
// codexStallGrace. A missing or unreadable rollout is not a finding.
func DetectCodexRolloutAPIStop(home, codexHome, sessionID string, now time.Time) (code, excerpt string, ok bool) {
	if !codexSessionIDRe.MatchString(sessionID) || (home == "" && codexHome == "") {
		return "", "", false
	}
	if codexHome == "" {
		codexHome = filepath.Join(home, ".codex")
	}
	tail, last := readCodexRolloutTail(filepath.Join(codexHome, "sessions"), sessionID)
	for _, line := range bytes.Split(tail, []byte("\n")) {
		var ev codexRolloutEvent
		if json.Unmarshal(line, &ev) != nil {
			continue
		}
		if !ev.Timestamp.IsZero() {
			last = ev.Timestamp
		}
		text, progress := ev.inspect()
		if progress {
			code, excerpt = "", ""
		}
		if c := classifyCodexFailure(text); c != "" {
			text = secretValueRe.ReplaceAllString(strings.Join(strings.Fields(text), " "), "${1}[redacted]")
			code, excerpt = c, trimSnippet(text, 120)
		}
	}
	if code == "" || now.Sub(last) < codexStallGrace {
		return "", "", false
	}
	return code, excerpt, true
}

// readCodexRolloutTail returns the end of sessions/YYYY/MM/DD/rollout-<time>-<session>.jsonl
// and the file's mtime.
func readCodexRolloutTail(root, sessionID string) ([]byte, time.Time) {
	paths, _ := fs.Glob(os.DirFS(root), "*/*/*/rollout-*-"+sessionID+".jsonl")
	if len(paths) == 0 {
		return nil, time.Time{}
	}
	path := filepath.Join(root, paths[len(paths)-1])
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, time.Time{}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, time.Time{}
	}
	defer f.Close()
	offset := max(0, info.Size()-codexRolloutTailBytes)
	tail, _ := io.ReadAll(io.NewSectionReader(f, offset, codexRolloutTailBytes))
	return tail, info.ModTime()
}

// inspect returns the failure text an event may carry and whether the event
// shows that the model answered or the turn ended.
func (ev codexRolloutEvent) inspect() (text string, progress bool) {
	p := ev.Payload
	switch {
	case ev.Type == "response_item" && (p.Role == "developer" || p.Role == "system"):
		var parts []struct{ Text string }
		_ = json.Unmarshal(p.Content, &parts)
		for _, part := range parts {
			// Longer or multi-line text is instructions or mail that may only discuss rate limits.
			notice := strings.TrimSpace(part.Text)
			if len(notice) <= codexNoticeMaxBytes && !strings.Contains(notice, "\n") && classifyCodexFailure(notice) != "" {
				return notice, false
			}
		}
	case ev.Type == "response_item":
		return "", p.Role == "assistant" || p.Type == "reasoning" || strings.HasSuffix(p.Type, "_call")
	case ev.Type == "event_msg":
		var detail struct{ Message string }
		if json.Unmarshal(p.Error, &text) != nil && json.Unmarshal(p.Error, &detail) == nil {
			text = detail.Message
		}
		if text == "" && strings.HasSuffix(p.Type, "error") {
			_ = json.Unmarshal(p.Message, &text)
		}
		return text, p.Type == "task_complete"
	}
	return "", false
}

func classifyCodexFailure(text string) string {
	switch {
	case codexQuotaRe.MatchString(text):
		return InfraAPIQuotaLimit
	case codexRateRe.MatchString(text):
		return InfraAPIRateLimit
	}
	return ""
}
