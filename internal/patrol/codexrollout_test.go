package patrol

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDetectCodexRolloutAPIStop(t *testing.T) {
	last := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	event := func(kind, payload string) string {
		return fmt.Sprintf(`{"timestamp":%q,"type":%q,"payload":%s}`+"\n", last.Format(time.RFC3339Nano), kind, payload)
	}
	message := func(role, text string) string {
		return event("response_item", fmt.Sprintf(`{"type":"message","role":%q,"content":[{"type":"input_text","text":%q}]}`, role, text))
	}
	limited := message("developer", "API check failed: https://api.example.test/v1/responses HTTP 4xx (429)")
	prompt := message("user", "Build the parser.") + event("event_msg", `{"type":"item_completed","item":{"type":"UserMessage"}}`)
	for _, tc := range []struct {
		name, rollout, session string
		age                    time.Duration
		want                   string
	}{
		{"429 then only a prompt", limited + prompt, "s-1", 2 * time.Minute, InfraAPIRateLimit},
		{"insufficient quota", message("system", "Request failed: insufficient_quota"), "s-1", time.Hour, InfraAPIQuotaLimit},
		{"spend limit error event", event("event_msg", `{"type":"error","message":"spend_limit_exceeded"}`), "s-1", time.Hour, InfraAPIQuotaLimit},
		{"turn ended by 429", message("assistant", "Working.") + event("event_msg", `{"type":"task_complete","error":{"message":"unexpected status 429, Bearer example-value"}}`), "s-1", time.Hour, InfraAPIRateLimit},
		{"malformed lines", "cut\"}}\n" + limited + "{\n[]\n", "s-1", time.Hour, InfraAPIRateLimit},
		{"missing timestamp uses mtime", strings.Replace(limited, "timestamp", "other", 1), "s-1", time.Hour, InfraAPIRateLimit},
		{"grace period", limited + prompt, "s-1", 2*time.Minute - time.Second, ""},
		{"grace period from mtime", strings.Replace(limited, "timestamp", "other", 1), "s-1", time.Minute, ""},
		{"recovered by assistant", limited + message("assistant", "Done."), "s-1", time.Hour, ""},
		{"recovered by function call", limited + event("response_item", `{"type":"function_call"}`), "s-1", time.Hour, ""},
		{"recovered by custom tool call", limited + event("response_item", `{"type":"custom_tool_call"}`), "s-1", time.Hour, ""},
		{"recovered by completed turn", limited + event("event_msg", `{"type":"task_complete"}`), "s-1", time.Hour, ""},
		{"user mentions 429", message("user", "Why HTTP 429?"), "s-1", time.Hour, ""},
		{"assistant mentions 429", message("assistant", "It was HTTP 429."), "s-1", time.Hour, ""},
		{"instructions mention 429", message("developer", "Rules:\n- On HTTP 429, stop."), "s-1", time.Hour, ""},
		{"benign budget guard status", message("developer", "Budget guard skipped."), "s-1", time.Hour, ""},
		{"empty session", limited, "", time.Hour, ""},
		{"path traversal", limited, "../evil", time.Hour, ""},
		{"glob", limited, "*", time.Hour, ""},
		{"missing rollout", limited, "s-2", time.Hour, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, ".codex", "sessions", "2026", "01", "02", "rollout-2026-01-02T03-04-05-s-1.jsonl")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tc.rollout), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, last, last); err != nil {
				t.Fatal(err)
			}
			code, excerpt, ok := DetectCodexRolloutAPIStop(home, "", tc.session, last.Add(tc.age))
			if code != tc.want || ok != (tc.want != "") || (excerpt != "") != ok || strings.Contains(excerpt, "example-value") {
				t.Fatalf("got (%q, %q, %v), want code %q", code, excerpt, ok, tc.want)
			}
		})
	}
}
