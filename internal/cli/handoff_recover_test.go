package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

type recoverRunner struct {
	agents string
	reads  []string
	i      int
	calls  [][]string
}

func (r *recoverRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	switch strings.Join(append([]string{name}, args...), " ") {
	case "herdr agent list":
		return []byte(r.agents), nil
	case "herdr pane send-keys w1:p1 esc", "herdr agent prompt w1:p1 continue":
		return []byte(`{"result":{"ok":true}}`), nil
	default:
		if len(args) == 6 && args[0] == "pane" && args[1] == "read" {
			i := min(r.i, len(r.reads)-1)
			r.i++
			return []byte(r.reads[i]), nil
		}
		return nil, fmt.Errorf("unexpected command %s %v", name, args)
	}
}

func quotaModal() string {
	return strings.Repeat("content\n", 30) + "\x1b[1mQuota limit reached\x1b[0m\n\x1b[2mPress Esc to close\x1b[0m\n"
}

func TestHandoffRecover(t *testing.T) {
	for _, tc := range []struct {
		name, agents, nudge, wantError string
		reads                          []string
		code, attempts, keys, prompts  int
	}{
		{"first poll", `{"result":{"agents":[{"name":"lead-a","pane_id":"w1:p1"}]}}`, "", "", []string{quotaModal(), "ready"}, ExitOK, 1, 1, 0},
		{"second poll and nudge", `{"result":{"agents":[{"name":"lead-a","pane_id":"w1:p1"}]}}`, "continue", "", []string{quotaModal(), quotaModal(), "ready"}, ExitOK, 2, 1, 1},
		{"missing dismissal cue", `{"result":{"agents":[{"name":"lead-a","pane_id":"w1:p1"}]}}`, "continue", "handoff_recover_no_modal", []string{"Quota limit reached\nPress Enter"}, 2, 0, 0, 0},
		{"persistent modal", `{"result":{"agents":[{"name":"lead-a","pane_id":"w1:p1"}]}}`, "continue", "handoff_recover_failed", []string{quotaModal(), quotaModal(), quotaModal(), quotaModal(), quotaModal(), quotaModal()}, 75, 0, 1, 0},
		{"non-live role", `{"result":{"agents":[{"name":"other","pane_id":"w1:p1"}]}}`, "", "role_not_found", nil, 2, 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &recoverRunner{agents: tc.agents, reads: tc.reads}
			var out, stderr bytes.Buffer
			code := runHandoffRecover(context.Background(), Env{Stdout: &out, Stderr: &stderr, Runner: r}, "lead-a", tc.nudge, true, func(context.Context) error { return nil })
			var doc map[string]any
			if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
				t.Fatalf("result %q: %v", out.String(), err)
			}
			if code != tc.code {
				t.Fatalf("exit=%d result=%v stderr=%s", code, doc, stderr.String())
			}
			if tc.wantError != "" {
				if got := doc["error"].(map[string]any)["code"]; got != tc.wantError {
					t.Fatalf("error=%v want %s", got, tc.wantError)
				}
			} else if data := doc["data"].(map[string]any); data["attempts"] != float64(tc.attempts) || data["dismissed"] != true || data["nudged"] != (tc.prompts == 1) {
				t.Fatalf("data=%v", data)
			}
			keys, prompts := 0, 0
			for _, call := range r.calls {
				if strings.Contains(strings.Join(call, " "), "pane send-keys") {
					keys++
				}
				if strings.Contains(strings.Join(call, " "), "agent prompt") {
					prompts++
				}
			}
			if keys != tc.keys || prompts != tc.prompts {
				t.Fatalf("keys/prompts=%d/%d, calls=%v", keys, prompts, r.calls)
			}
			if tc.prompts == 1 && strings.Join(r.calls[len(r.calls)-1], " ") != "herdr agent prompt w1:p1 continue" {
				t.Fatalf("nudge order: %v", r.calls)
			}
		})
	}
}
