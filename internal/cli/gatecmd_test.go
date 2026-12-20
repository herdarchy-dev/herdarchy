package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newParseGateHarness(t *testing.T, head string) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" && strings.Contains(strings.Join(args, " "), "rev-parse HEAD") {
			return []byte(head + "\n"), nil
		}
		return nil, errors.New("unexpected command: " + name)
	}
	return h
}

func TestGateBashFindsCommandsByParsing(t *testing.T) {
	const head = "aaaa111122223333"
	h := newParseGateHarness(t, head)

	refused := []string{
		"herdr agent start foo claude w1:p2",
		"/usr/local/bin/herdr agent start foo",
		"env X=1 herdr agent start foo",
		"env -u X herdr agent start foo",
		"command herdr agent start foo",
		"exec herdr agent start foo",
		"X=1 herdr agent start foo",
		"echo $(herdr agent start foo)",
		"echo \"$(herdr agent start foo)\"",
		"true && herdr agent start foo",
		"cat <<EOF\n$(herdr agent start foo)\nEOF\n",
		"cat <<'EOF'\nbody\nEOF\nherdr agent start foo",
		"# note\nherdr agent start foo",
		"bash -c 'true; herdr agent start foo'",
		"sh -c \"true && herdr agent start foo\"",
		"zsh -c 'git worktree add x y'",
		"bash -lc 'echo hi; gh pr merge 25'",
		"eval 'true; herdr agent start foo'",
		"ssh host 'true && herdr agent start foo'",
		"ssh -p 22 host herdr agent start foo",
		"bash <<'EOF'\nherdr agent start foo\nEOF\n",
		"sh <<< 'herdr agent start foo'",
		"ssh host <<'EOF'\ngit worktree add x y\nEOF\n",
		"bash <<EOF\n${X}\nherdr agent start foo\nEOF\n",
		"bash -c \"$X; herdr agent start foo\"",
		"herdr \\agent start foo",
		"herdr $'agent' start foo",
		"git worktree add ../wt feat/x",
		"git -C /repo worktree add ../wt feat/x",
		"/usr/bin/git worktree add ../wt feat/x",
		"gh pr merge 25 --squash",
		"command gh pr merge 25 --squash",
		"gh pr merge 25 --squash --match-head-commit bbbb",
		"gh pr merge 25 --match-head-commit " + head + " && gh pr merge 26",
	}
	for _, cmd := range refused {
		code, _ := h.result("gate", "bash", "--command", cmd)
		if code == 0 {
			t.Errorf("want refusal for %q, got allow", cmd)
			continue
		}
	}

	allowed := []string{
		"cat > f <<'EOF'\nherdr agent start foo\ngh pr merge 25\ngit worktree add x y\nEOF\n",
		"cat > f <<'EOF'\n$(herdr agent start foo)\nEOF\n",
		"cat > f <<EOF\nherdr agent start foo\nEOF\n",
		"grep -rn \"a\\|herdr agent start\" .",
		"grep -rn 'x|git worktree add' .",
		"echo 'herdr agent start foo'",
		"echo \"gh pr merge 25\"",
		"echo hi # herdr agent start foo",
		"cat <<< 'herdr agent start foo'",
		"cat <<< 'gh pr merge 25'",
	}
	for _, cmd := range allowed {
		if code, doc := h.result("gate", "bash", "--command", cmd); code != 0 {
			t.Errorf("want allow for %q, got exit %d: %v", cmd, code, doc)
		}
	}

	// A parse error falls back to the regex scan, so text that looked like a
	// command before is still refused.
	code, doc := h.result("gate", "bash", "--command", "herdr agent start foo 'unterminated")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
}

func TestGateBashParseKeepsInternalBypass(t *testing.T) {
	h := newParseGateHarness(t, "aaaa111122223333")
	h.env = map[string]string{"HERDARCHY_INTERNAL": "1"}
	if code, doc := h.result("gate", "bash", "--command", "herdr agent start foo"); code != 0 {
		t.Fatalf("internal start should be allowed, got %d: %v", code, doc)
	}
}
