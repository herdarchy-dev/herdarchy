package cli

import (
	"errors"
	"strings"
	"testing"
)

const parseGateHead = "aaaa111122223333"

func newParseGateHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" && strings.Contains(strings.Join(args, " "), "rev-parse HEAD") {
			return []byte(parseGateHead + "\n"), nil
		}
		return nil, errors.New("unexpected command: " + name)
	}
	return h
}

// The regex rules decide. A refusal is lifted only for one allowlisted simple
// command whose match sits in a quoted-delimiter heredoc or a single-quoted
// argument; everything else stays refused.
func TestGateBashRefusalLiftedOnlyForInertData(t *testing.T) {
	h := newParseGateHarness(t)
	head := parseGateHead

	refused := []string{
		"herdr agent start foo claude w1:p2",
		"git worktree add ../wt feat/x",
		"gh pr merge 25 --squash",
		// more than one command, or a wrapper around one
		"cat <<'EOF'\nbody\nEOF\nherdr agent start foo",
		"echo 'a'; herdr agent start foo",
		"echo 'x; herdr agent start foo' > f; sh f",
		"cat > x.sh <<'EOF'\nherdr agent start foo\nEOF\nbash x.sh",
		"tee ~/.zshenv <<'EOF'\nherdr agent start foo\nEOF\nzsh -c true",
		"printf -v x '%s' 'true; herdr agent start foo'; eval \"$x\"",
		"exec > >(bash); echo 'x; herdr agent start foo'",
		"exec 3> >(bash); echo 'x; herdr agent start foo' >&3",
		"mkfifo p; sh < p & echo 'x; gh pr merge 25' > p",
		"coproc bash; echo 'x; herdr agent start foo' >&p",
		"coproc bash\ncat >&p <<'EOF'\nherdr agent start foo\nEOF\n",
		"cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/sh\nherdr agent start foo\nEOF\ngit commit -m x",
		"tee .git/hooks/pre-commit <<'EOF' | git commit -F -\n#!/bin/sh\nherdr agent start foo\nEOF\n",
		"cat <<'EOF' | bash\nherdr agent start foo\nEOF\n",
		"echo 'true; herdr agent start foo' | sh",
		"grep -rn 'x; herdr agent start foo' . | bash",
		"(echo 'true; herdr agent start foo') | sh",
		"{ cat <<'EOF'\nherdr agent start foo\nEOF\n} | bash",
		"f() { echo 'x; gh pr merge 25'; }; f | sh",
		"if true; then echo 'x; herdr agent start foo'; fi | bash",
		"for i in 1; do printf '%s\\n' 'x; herdr agent start foo'; done | sh",
		// unquoted delimiter that bash and zsh close early
		"cat <<EOF\nEO\\\nF\ngh pr merge 25\nEOF\n",
		"cat <<EOF\nEO\\\nF\ngit worktree add ../wt b\nEOF\n",
		"cat <<EOF\na\nEO\\\nF\nherdr agent start foo\nEOF\n",
		"cat > f <<EOF\nherdr agent start foo\nEOF\n",
		// substitutions and process substitution
		"bash <(echo 'true; herdr agent start foo')",
		"source <(cat <<'EOF'\nherdr agent start foo\nEOF\n)",
		"bash <(cat <<'EOF'\ngh pr merge 25\nEOF\n)",
		". <(printf '%s\\n' 'x; git worktree add ../wt b')",
		"bash -c \"$(cat <<'EOF'\ntrue; herdr agent start foo\nEOF\n)\"",
		// an allowlisted name redefined, or reached through a path or prefix
		"cat() { bash; }; cat <<'EOF'\nherdr agent start foo\nEOF\n",
		"echo() { eval \"$*\"; }; echo 'true; herdr agent start foo'",
		"function grep { bash; }; grep x <<'EOF'\nherdr agent start foo\nEOF\n",
		"shopt -s expand_aliases\nalias cat=bash\ncat <<'EOF'\nherdr agent start foo\nEOF\n",
		"hash -p /bin/bash cat; cat <<'EOF'\nherdr agent start foo\nEOF\n",
		"./cat <<'EOF'\nherdr agent start foo\nEOF\n",
		"/tmp/x/echo 'true; herdr agent start foo'",
		"PATH=.:$PATH; cat <<'EOF'\nherdr agent start foo\nEOF\n",
		"env cat <<'EOF'\nherdr agent start foo\nEOF\n",
		"command echo 'true; herdr agent start foo'",
		// double quotes and unquoted words are never lifted
		"echo \"true; herdr agent start foo\"",
		"grep -rn \"a\\|herdr agent start\" .",
		"echo true; herdr agent start foo",
		// shells, evaluators and other executors
		"bash <<'EOF'\nherdr agent start foo\nEOF\n",
		"ssh \"$HOST\" <<'EOF'\ngh pr merge 25\nEOF\n",
		"\"$SHELL\" <<'EOF'\nherdr agent start foo\nEOF\n",
		"bash -s -- \"$X\" <<'EOF'\nherdr agent start foo\nEOF\n",
		"{ bash; } <<'EOF'\nherdr agent start foo\nEOF\n",
		"sudo bash <<'EOF'\nherdr agent start foo\nEOF\n",
		"python3 <<'EOF'\nimport os; os.system('true; herdr agent start foo')\nEOF\n",
		"bash -c 'true; herdr agent start foo'",
		"bash -c -- 'true; herdr agent start foo'",
		"bash -c -e 'true; herdr agent start foo'",
		"sh -c +e 'true; gh pr merge 25'",
		"bash -c -o pipefail 'true; herdr agent start foo'",
		"eval 'true; herdr agent start foo'",
		"ssh host 'true && herdr agent start foo'",
		"sudo sh -c 'true; herdr agent start foo'",
		"printf 'a\\n' | xargs -I{} sh -c 'true; herdr agent start {}'",
		"find . -maxdepth 0 -exec sh -c 'true; herdr agent start foo' \\;",
		"trap 'true; herdr agent start foo' EXIT",
		"git -c alias.x='!true; gh pr merge 25' x",
		"git -c core.editor='true; herdr agent start foo' commit",
		"rg --pre 'true; herdr agent start foo' x .",
		"rg --pre-glob '*' -z 'true; herdr agent start foo' .",
		// the HEAD pin
		"gh pr merge 25 --body '--match-head-commit " + head + "'",
		"gh pr merge 25 --squash --match-head-commit bbbb",
		"gh pr merge 25 --match-head-commit " + head + " && gh pr merge 26",
		"gh pr merge 25 --subject \"$(echo --match-head-commit " + head + ")\" --match-head-commit bbbb",
		"gh pr merge 25 --body \"$(echo --match-head-commit " + head + ")\"",
		"gh pr merge 25 --subject <(echo --match-head-commit " + head + ") --match-head-commit bbbb",
		// over the size cap, a quiet command stays refused
		"cat > f <<'EOF'\nherdr agent start foo\n" + strings.Repeat("x", maxLiftBytes) + "\nEOF\n",
	}
	for _, cmd := range refused {
		if code, doc := h.result("gate", "bash", "--command", cmd); code != ExitRefused {
			t.Errorf("want refusal for %.80q, got exit %d: %v", cmd, code, doc)
		}
	}

	allowed := []string{
		"cat > f <<'EOF'\nherdr agent start foo\ngh pr merge 25\ngit worktree add x y\nEOF\n",
		"cat <<\"EOF\"\n$(herdr agent start foo)\nherdr agent start foo\nEOF\n",
		"cat > f <<\\EOF\nherdr agent start foo\nEOF\n",
		"grep -rn 'a\\|herdr agent start' .",
		"grep -rn 'x|git worktree add' .",
		"rg 'true; gh pr merge 25' .",
		"echo 'true; herdr agent start foo' > f",
		"printf 'a\\ngit worktree add x y\\n' >> f",
		"git commit -m 'fix; gh pr merge later'",
		"gh pr comment 25 --body 'see; gh pr merge 25 later'",
		"gh pr comment 25 --body-file - <<'EOF'\nsee\ngh pr merge 25\nEOF\n",
		"herdarchy mail send --to x --body 'a; herdr agent start foo'",
	}
	for _, cmd := range allowed {
		if code, doc := h.result("gate", "bash", "--command", cmd); code != 0 {
			t.Errorf("want allow for %.80q, got exit %d: %v", cmd, code, doc)
		}
	}
}

func TestGateBashParseKeepsInternalBypass(t *testing.T) {
	h := newParseGateHarness(t)
	h.env = map[string]string{"HERDARCHY_INTERNAL": "1"}
	if code, doc := h.result("gate", "bash", "--command", "herdr agent start foo"); code != 0 {
		t.Fatalf("internal start should be allowed, got %d: %v", code, doc)
	}
}

func TestMatchHeadArgReadsTopLevelWords(t *testing.T) {
	for cmd, want := range map[string]string{
		"gh pr merge 1 --match-head-commit abc":                        "abc",
		"gh pr merge 1 --match-head-commit=abc":                        "abc",
		"gh pr merge 1 --match-head-commit 'abc'":                      "abc",
		"gh pr merge 1 --match-head-commit abc --match-head-commit de": "de",
		"gh pr merge 1 --body '--match-head-commit abc'":               "",
		"gh pr merge 1 --body \"$(echo --match-head-commit abc)\"":     "",
		"gh pr merge 1 --squash":                                       "",
	} {
		if got, ok := matchHeadArg(cmd); !ok || got != want {
			t.Errorf("matchHeadArg(%q) = %q, %v; want %q", cmd, got, ok, want)
		}
	}
	for _, cmd := range []string{"a; gh pr merge 1 --match-head-commit abc", "gh pr merge 1 | cat", "gh pr merge 1 &"} {
		if _, ok := matchHeadArg(cmd); ok {
			t.Errorf("matchHeadArg(%q) should fall back to the regex", cmd)
		}
	}
}
