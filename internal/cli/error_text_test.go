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

// A merge approval outside a git checkout must name the real cause, not a HEAD change.
func TestGateMergeOutsideCheckoutNamesCwd(t *testing.T) {
	h := gateHarness(t, "")
	code, doc := h.result("gate", "bash", "--command", "gh pr merge 25 --squash")
	assertError(t, code, doc, ExitRefused, store.CodeApprovalStaleHead)
	next := errorField(t, doc, "next_action")
	for _, want := range []string{"not a git checkout", "--cwd <repo>", "from the repository"} {
		if !strings.Contains(next, want) {
			t.Errorf("next_action %q lacks %q", next, want)
		}
	}
	if strings.Contains(next, "HEAD changed") {
		t.Errorf("next_action %q blames a HEAD change", next)
	}
}

// A reply that is already answered or closed must be told how to continue.
func TestMailReReplyNextActionSendsNewAsk(t *testing.T) {
	f := storeFailure(&store.Error{Code: store.CodeMailRe, Err: errors.New("closed")})
	if !strings.Contains(f.next, "herdarchy mail send --to <role> --ask") {
		t.Errorf("next_action %q does not offer a new ask", f.next)
	}
}

// A refused worktree add must offer the read-only ways to compare with origin/main.
func TestGateWorktreeAddOffersReadOnlyCompare(t *testing.T) {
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
