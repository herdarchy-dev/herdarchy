package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func gateHarness(t *testing.T, head string) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" && strings.Contains(strings.Join(args, " "), "rev-parse HEAD") {
			if head == "" {
				return nil, errors.New("fatal: not a git repository")
			}
			return []byte(head + "\n"), nil
		}
		return nil, errors.New("unexpected command: " + name)
	}
	return h
}

func errorField(t *testing.T, doc map[string]any, key string) string {
	t.Helper()
	info, _ := doc["error"].(map[string]any)
	s, _ := info[key].(string)
	return s
}

// A merge approval whose HEAD cannot be resolved must say so, without claiming a cause.
func TestGateMergeOutsideCheckoutNamesCwd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		args  []string
		where string
	}{
		{"empty dir", nil, "in the current directory"},
		{"explicit dir", []string{"--cwd", "/some/repo"}, "in /some/repo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := gateHarness(t, "")
			args := append([]string{"gate", "bash", "--command", "gh pr merge 25 --squash"}, tc.args...)
			code, doc := h.result(args...)
			assertError(t, code, doc, ExitRefused, store.CodeApprovalStaleHead)
			msg := errorField(t, doc, "message")
			for _, want := range []string{"needs the HEAD of a git checkout", "could not be resolved " + tc.where} {
				if !strings.Contains(msg, want) {
					t.Errorf("message %q lacks %q", msg, want)
				}
			}
			if strings.Contains(msg, `""`) || strings.Contains(msg, "not a git checkout") {
				t.Errorf("message %q is malformed or claims an unchecked cause", msg)
			}
			next := errorField(t, doc, "next_action")
			for _, want := range []string{"Run the command from the repository", "--cwd <repo>"} {
				if !strings.Contains(next, want) {
					t.Errorf("next_action %q lacks %q", next, want)
				}
			}
			if strings.Contains(next, "HEAD changed") {
				t.Errorf("next_action %q blames a HEAD change", next)
			}
		})
	}
}

// A reply that is already answered or closed must be told how to continue.
func TestMailReReplyNextActionSendsNewAsk(t *testing.T) {
	t.Parallel()
	f := storeFailure(&store.Error{Code: store.CodeMailRe, Err: errors.New("closed")})
	if !strings.Contains(f.next, "herdarchy mail send --to <role> --ask") {
		t.Errorf("next_action %q does not offer a new ask", f.next)
	}
}

// A refused worktree add must offer the read-only ways to compare with origin/main.
func TestGateWorktreeAddOffersReadOnlyCompare(t *testing.T) {
	t.Parallel()
	h := gateHarness(t, "aaaa111122223333")
	code, doc := h.result("gate", "bash", "--command", "git worktree add ../wt feat/x")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	next := errorField(t, doc, "next_action")
	for _, want := range []string{
		"git diff origin/main...HEAD",
		"git show origin/main:<path>",
		"git switch --detach origin/main",
	} {
		if !strings.Contains(next, want) {
			t.Errorf("next_action %q lacks %q", next, want)
		}
	}
}
