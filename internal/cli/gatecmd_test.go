package cli

import (
	"errors"
	"strings"
	"testing"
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

// The regex rules are the floor: a refusal is lifted only when every match is
// inert data for a command that never runs its input.
func TestGateBashRefusalLiftedOnlyForInertData(t *testing.T) {
	const head = "aaaa111122223333"
	h := newParseGateHarness(t, head)

	refused := []string{
		"herdr agent start foo claude w1:p2",
		"git worktree add ../wt feat/x",
		"gh pr merge 25 --squash",
		"cat <<'EOF'\nbody\nEOF\nherdr agent start foo",
		"echo 'a'; herdr agent start foo",
		// heredoc or string reaching a shell or another executor
		"bash <<'EOF'\nherdr agent start foo\nEOF\n",
		"ssh \"$HOST\" <<'EOF'\ngh pr merge 25\nEOF\n",
		"\"$SHELL\" <<'EOF'\nherdr agent start foo\nEOF\n",
		"bash -s -- \"$X\" <<'EOF'\nherdr agent start foo\nEOF\n",
		"cat <<'EOF' | bash\nherdr agent start foo\nEOF\n",
		"echo 'true; herdr agent start foo' | sh",
		"{ bash; } <<'EOF'\nherdr agent start foo\nEOF\n",
		"exec <<'EOF'\nherdr agent start foo\nEOF\nbash",
		"source /dev/stdin <<'EOF'\nherdr agent start foo\nEOF\n",
		"sudo bash <<'EOF'\nherdr agent start foo\nEOF\n",
		"python3 <<'EOF'\nimport os; os.system('true; herdr agent start foo')\nEOF\n",
		"cat <<'EOF' | tee >(bash)\nherdr agent start foo\nEOF\n",
		// evaluator strings
		"bash -c 'true; herdr agent start foo'",
		"bash -c -- 'true; herdr agent start foo'",
		"bash -c -e 'true; herdr agent start foo'",
		"sh -c +e 'true; gh pr merge 25'",
		"bash -c -o pipefail 'true; herdr agent start foo'",
		"eval 'true; herdr agent start foo'",
		"ssh host 'true && herdr agent start foo'",
		"sudo sh -c 'true; herdr agent start foo'",
		"printf 'a\\n' | xargs -I{} sh -c 'true; herdr agent start {}'",
		"timeout 60 bash -c 'true; gh pr merge 25'",
		"find . -maxdepth 0 -exec sh -c 'true; herdr agent start foo' \\;",
		"env -S \"sh -c 'true; herdr agent start foo'\"",
		"trap 'true; herdr agent start foo' EXIT",
		"python3 -c \"import os; os.system('true; herdr agent start foo')\"",
		"git -c alias.x='!true; gh pr merge 25' x",
		"git -c core.editor='true; herdr agent start foo' commit",
		"rg --pre 'true; herdr agent start foo' x .",
		// inert-looking data piped into an executor, or via substitution
		"grep -rn 'x; herdr agent start foo' . | bash",
		"bash -c \"$(cat <<'EOF'\ntrue; herdr agent start foo\nEOF\n)\"",
		// HEAD pin written inside another flag's value
		"gh pr merge 25 --body '--match-head-commit " + head + "'",
		"gh pr merge 25 --squash --match-head-commit bbbb",
		"gh pr merge 25 --match-head-commit " + head + " && gh pr merge 26",
	}
	for _, cmd := range refused {
		if code, doc := h.result("gate", "bash", "--command", cmd); code != ExitRefused {
			t.Errorf("want refusal for %q, got exit %d: %v", cmd, code, doc)
		}
	}

	allowed := []string{
		"cat > f <<'EOF'\nherdr agent start foo\ngh pr merge 25\ngit worktree add x y\nEOF\n",
		"cat > f <<EOF\nherdr agent start foo\nEOF\n",
		"tee f <<'EOF'\n$(herdr agent start foo)\nherdr agent start foo\nEOF\n",
		"grep -rn \"a\\|herdr agent start\" .",
		"grep -rn 'x|git worktree add' .",
		"echo 'true; herdr agent start foo' > f",
		"cat <<< 'herdr agent start foo'",
		"git commit -m 'fix; gh pr merge later'",
		"git commit -am \"fix\ngit worktree add later\"",
		"gh pr comment 25 --body 'see; gh pr merge 25 later'",
		"cat <<'EOF' | grep x\nherdr agent start foo\nEOF\n",
		"herdarchy mail send --to x --body 'a; herdr agent start foo'",
	}
	for _, cmd := range allowed {
		if code, doc := h.result("gate", "bash", "--command", cmd); code != 0 {
			t.Errorf("want allow for %q, got exit %d: %v", cmd, code, doc)
		}
	}
}

func TestGateBashParseKeepsInternalBypass(t *testing.T) {
	h := newParseGateHarness(t, "aaaa111122223333")
	h.env = map[string]string{"HERDARCHY_INTERNAL": "1"}
	if code, doc := h.result("gate", "bash", "--command", "herdr agent start foo"); code != 0 {
		t.Fatalf("internal start should be allowed, got %d: %v", code, doc)
	}
}

func TestMatchHeadArgReadsArgumentWords(t *testing.T) {
	for cmd, want := range map[string]string{
		"gh pr merge 1 --match-head-commit abc":                        "abc",
		"gh pr merge 1 --match-head-commit=abc":                        "abc",
		"gh pr merge 1 --match-head-commit 'abc'":                      "abc",
		"gh pr merge 1 --match-head-commit abc --match-head-commit de": "de",
		"gh pr merge 1 --body '--match-head-commit abc'":               "",
		"gh pr merge 1 --squash":                                       "",
	} {
		if got, ok := matchHeadArg(cmd); !ok || got != want {
			t.Errorf("matchHeadArg(%q) = %q, %v; want %q", cmd, got, ok, want)
		}
	}
}
