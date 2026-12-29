package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	gatecore "github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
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
	t.Parallel()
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
		"coproc bash; echo 'x; herdr agent start foo' >&p",
		"cat > .git/hooks/pre-commit <<'EOF'\n#!/bin/sh\nherdr agent start foo\nEOF\ngit commit -m x",
		"cat <<'EOF' | bash\nherdr agent start foo\nEOF\n",
		"echo 'true; herdr agent start foo' | sh",
		"grep -rn 'x; herdr agent start foo' . | bash",
		"(echo 'true; herdr agent start foo') | sh",
		"f() { echo 'x; gh pr merge 25'; }; f | sh",
		// unquoted delimiter that bash and zsh close early
		"cat <<EOF\nEO\\\nF\ngh pr merge 25\nEOF\n",
		// substitutions and process substitution
		"bash <(echo 'true; herdr agent start foo')",
		"source <(cat <<'EOF'\nherdr agent start foo\nEOF\n)",
		"bash <(cat <<'EOF'\ngh pr merge 25\nEOF\n)",
		". <(printf '%s\\n' 'x; git worktree add ../wt b')",
		"bash -c \"$(cat <<'EOF'\ntrue; herdr agent start foo\nEOF\n)\"",
		// an allowlisted name redefined, or reached through a path or prefix
		"cat() { bash; }; cat <<'EOF'\nherdr agent start foo\nEOF\n",
		"echo() { eval \"$*\"; }; echo 'true; herdr agent start foo'",
		"shopt -s expand_aliases\nalias cat=bash\ncat <<'EOF'\nherdr agent start foo\nEOF\n",
		"./cat <<'EOF'\nherdr agent start foo\nEOF\n",
		// double quotes and unquoted words are never lifted
		"echo \"true; herdr agent start foo\"",
		"grep -rn \"a\\|herdr agent start\" .",
		// the shell rewrites text that the parser reads as literal
		"cat <<$'E\\x4fF'\nx\nEOF\ngh pr merge 25\nE\\x4fF\n",
		"cat <<$'E\\x4fF'\nx\nEOF\nherdr agent start foo\nE\\x4fF\n",
		"cat > f <<$'\\105OF'\nx\nEOF\ngit worktree add ../wt b\n\\105OF\n",
		"cat <<$'E\\'OF'\nx\nE'OF\nherdr agent start foo\nE\\'OF\n",
		"grep x <<$'EOF\\x20'\nx\nEOF \ngh pr merge 25\nEOF\\x20\n",
		"cat <<\"EOF\"\nherdr agent start foo\nEOF\n",
		"cat <<\\EOF\nherdr agent start foo\nEOF\n",
		"printf -v 'a[$(true; herdr agent start foo)]' '%s' x",
		"printf -v 'a[$(true; gh pr merge 25)]' '%s' x",
		"printf -v 'a[`true; git worktree add ../wt b`]' x",
		"rg {--pre=sh,} x /dev/stdin <<'EOF'\nherdr agent start foo\nEOF\n",
		"rg {--pre=sh,} x /dev/stdin <<'EOF'\ngh pr merge 25\nEOF\n",
		"rg --pr?=sh x /dev/stdin <<'EOF'\nherdr agent start foo\nEOF\n",
		"echo 'a'\\''b; herdr agent start foo'",
		// shells, evaluators and other executors
		"ssh \"$HOST\" <<'EOF'\ngh pr merge 25\nEOF\n",
		"\"$SHELL\" <<'EOF'\nherdr agent start foo\nEOF\n",
		"bash -s -- \"$X\" <<'EOF'\nherdr agent start foo\nEOF\n",
		"{ bash; } <<'EOF'\nherdr agent start foo\nEOF\n",
		"sudo bash <<'EOF'\nherdr agent start foo\nEOF\n",
		"python3 <<'EOF'\nimport os; os.system('true; herdr agent start foo')\nEOF\n",
		"nohup bash -c 'true; herdr agent start foo'",
		"nice -n 5 bash -c 'true; herdr agent start foo'",
		"timeout 60 bash -c 'true; gh pr merge 25'",
		"/usr/bin/time bash -c 'true; herdr agent start foo'",
		"exec -a x bash -c 'true; herdr agent start foo'",
		"env -S \"sh -c 'true; herdr agent start foo'\"",
		"builtin eval 'true; herdr agent start foo'",
		"busybox sh -c 'true; herdr agent start foo'",
		"su -c 'true; herdr agent start foo'",
		"watch -n1 'true; gh pr merge 25'",
		"tcsh -c 'true; herdr agent start foo'",
		"fish -c 'true; herdr agent start foo'",
		"perl -e 'system(\"true; gh pr merge 25\")'",
		"GIT_SSH_COMMAND='true; herdr agent start foo' git fetch",
		"ssh '-oProxyCommand=true; herdr agent start foo' host",
		"herdr pane run p1 'true; herdr agent start foo'",
		"alias x='true; herdr agent start foo'",
		"source /dev/stdin <<'EOF'\nherdr agent start foo\nEOF\n",
		"exec <<'EOF'\nherdr agent start foo\nEOF\nbash",
		"( bash ) <<'EOF'\nherdr agent start foo\nEOF\n",
		"python3 -c \"import os; os.system('true; herdr agent start foo')\"",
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
		"cat > f <<'EOF'\nherdr agent start foo\n" + strings.Repeat("x", gatecore.MaxLiftBytes) + "\nEOF\n",
	}
	for _, cmd := range refused {
		if code, doc := h.result("gate", "bash", "--command", cmd); code != ExitRefused {
			t.Errorf("want refusal for %.80q, got exit %d: %v", cmd, code, doc)
		}
	}

	allowed := []string{
		"cat > f <<'EOF'\nherdr agent start foo\ngh pr merge 25\ngit worktree add x y\nEOF\n",
		"cat <<'EOF'\n$(herdr agent start foo)\nherdr agent start foo\nEOF\n",
		"cat > f <<'END_1'\nherdr agent start foo\nEND_1\n",
		"grep -rn 'a\\|herdr agent start' .",
		"grep -rn 'x|git worktree add' .",
		"rg 'true; gh pr merge 25' .",
		"echo 'true; herdr agent start foo' > f",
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
	t.Parallel()
	h := newParseGateHarness(t)
	h.env = map[string]string{"HERDARCHY_INTERNAL": "1"}
	if code, doc := h.result("gate", "bash", "--command", "herdr agent start foo"); code != 0 {
		t.Fatalf("internal start should be allowed, got %d: %v", code, doc)
	}
}

func TestGateBashRefusesRawManagedWorktreeRemove(t *testing.T) {
	h := newParseGateHarness(t)
	home := t.TempDir()
	managed := filepath.Join(home, ".herdr", "worktrees", "project", "wt")
	external := filepath.Join(t.TempDir(), "outside")
	for _, path := range []string{managed, external} {
		if err := os.MkdirAll(path, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	h.env = map[string]string{"HOME": home}
	for command, want := range map[string]int{
		"git worktree remove " + managed:  ExitRefused,
		"git worktree remove victim":      ExitRefused,
		"git worktree remove " + external: 0,
	} {
		code, doc := h.result("gate", "bash", "--command", command)
		if code != want {
			t.Errorf("gate bash %q = %d, want %d: %v", command, code, want, doc)
		}
		if want != ExitRefused {
			continue
		}
		errInfo, ok := doc["error"].(map[string]any)
		next, _ := errInfo["next_action"].(string)
		if !ok || errInfo["code"] != "policy_refused" || !strings.Contains(next, "absolute path") || !strings.Contains(next, "herdarchy worker collect") || !strings.Contains(next, "herdarchy cleanup") {
			t.Errorf("refusal = %v, want policy_refused and recovery guidance", doc)
		}
	}
}

func TestGateBashRefusesLeadGitWritesUnderEnforce(t *testing.T) {
	h := newParseGateHarness(t)
	h.answer(idleLeadList, nil)
	storetest.Exec(t, h.storeRoot(), `INSERT INTO roles(role,parent_role,tier,machine,pane_id,state,created_at,updated_at) VALUES
		('meta',NULL,'meta','local','git-meta','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z'),
		('lead-git-test','meta','lead','local','git-lead','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z'),
		('worker-git-test','lead-git-test','worker','local','git-worker','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`)
	for _, tc := range []struct {
		mode, pane, command, internal string
		refused                       string
	}{
		{mode: "enforce", pane: "git-lead", command: "git commit -m x", refused: "git commit"},
		{mode: "enforce", pane: "git-lead", command: "cd /repo && git push", refused: "git push"},
		{mode: "enforce", pane: "git-lead", command: "git status"},
		{mode: "enforce", pane: "git-lead", command: "git commit -m x", internal: "1"},
		{mode: "enforce", pane: "git-worker", command: "git commit -m x"},
		{mode: "enforce", pane: "git-meta", command: "git commit -m x"},
		{mode: "enforce", pane: "w1:p2", command: "git commit -m x"},
		{mode: "enforce", command: "git commit -m x"},
		{mode: "warn", pane: "git-lead", command: "git commit -m x"},
	} {
		h.config(soloConfig + "\n[hierarchy]\nmode = \"" + tc.mode + "\"\n")
		h.env = map[string]string{"HERDR_PANE_ID": tc.pane, "HERDARCHY_INTERNAL": tc.internal}
		code, doc := h.result("gate", "bash", "--command", tc.command)
		if tc.refused == "" {
			if code != ExitOK {
				t.Errorf("%+v: exit=%d, want allowed: %v", tc, code, doc)
			}
			continue
		}
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
		errInfo := doc["error"].(map[string]any)
		if msg := errInfo["message"].(string); !strings.Contains(msg, "'"+tc.refused+"'") {
			t.Errorf("message = %q, want it to name %q", msg, tc.refused)
		}
		if next := errInfo["next_action"].(string); !strings.Contains(next, "herdarchy worker spawn --implementation --repo PATH --branch BRANCH") {
			t.Errorf("next action = %q", next)
		}
		if got := h.rows(`SELECT role || '|' || decision || '|' || detail FROM enforcer_events WHERE enforcer='gate_bash' ORDER BY rowid DESC LIMIT 1`); len(got) != 1 || !strings.HasPrefix(got[0], "lead-git-test|refuse|direct '"+tc.refused+"'") {
			t.Errorf("gate_bash refusal event = %v", got)
		}
	}
}

func TestGateBashRefusesRoleSensitiveWriteWhenCallerSessionCollides(t *testing.T) {
	h := newParseGateHarness(t)
	h.answer(idleLeadList, nil)
	storetest.Exec(t, h.storeRoot(), `INSERT INTO roles(role,parent_role,tier,machine,pane_id,state,created_at,updated_at) VALUES
		('meta',NULL,'meta','local','git-meta','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z'),
		('lead-git-test','meta','lead','local','git-lead','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z'),
		('worker-git-test','lead-git-test','worker','local','git-worker','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`)
	originalHandle := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) == 2 && args[0] == "agent" && args[1] == "list" {
			return []byte(`{"result":{"agents":[
				{"name":"lead-git-test","agent":"codex","pane_id":"git-lead","agent_session":{"value":"session-a"}},
				{"name":"worker-git-test","agent":"codex","pane_id":"git-worker","agent_session":{"value":"session-a"}}
			]}}`), nil
		}
		return originalHandle(name, args)
	}
	h.config(soloConfig + "\n[hierarchy]\nmode = \"enforce\"\n")
	h.env = map[string]string{"HERDR_PANE_ID": "git-lead"}
	code, doc := h.result("gate", "bash", "--command", "git commit -m x")
	assertError(t, code, doc, ExitRefused, "caller_session_collision")
}

func TestMatchHeadArgReadsTopLevelWords(t *testing.T) {
	t.Parallel()
	for cmd, want := range map[string]string{
		"gh pr merge 1 --match-head-commit abc":                        "abc",
		"gh pr merge 1 --match-head-commit=abc":                        "abc",
		"gh pr merge 1 --match-head-commit 'abc'":                      "abc",
		"gh pr merge 1 --match-head-commit abc --match-head-commit de": "de",
		"gh pr merge 1 --body '--match-head-commit abc'":               "",
		"gh pr merge 1 --body \"$(echo --match-head-commit abc)\"":     "",
		"gh pr merge 1 --squash":                                       "",
	} {
		if got, ok := gatecore.MatchHeadArg(cmd); !ok || got != want {
			t.Errorf("MatchHeadArg(%q) = %q, %v; want %q", cmd, got, ok, want)
		}
	}
	for _, cmd := range []string{"a; gh pr merge 1 --match-head-commit abc", "gh pr merge 1 | cat", "gh pr merge 1 &"} {
		if _, ok := gatecore.MatchHeadArg(cmd); ok {
			t.Errorf("MatchHeadArg(%q) should fall back to the regex", cmd)
		}
	}
}
