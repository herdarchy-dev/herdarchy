package cli

import (
	"path/filepath"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestGateBashHookSkipParity(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")

	refused := []string{
		// ANSI-C and boolean-cluster short hook-skip flags on git commit.
		"git commit -sn -m demo",
		"git commit -on -m demo",
		"git commit $'-n' -m demo",
		"git commit $'-an' -m demo",
		"git commit $'-sn' -m demo",
		"git commit $'-nmfix: demo'",
		`git commit $'\x2dnmfix: demo'`,
		`git commit $'\x2dn' -m demo`,
		`git commit "-n" -m demo`,
		"git commit '--no-verif' -m demo",
		"git commit \\\n  --no-verif -m demo",
		"git commit \\\n  -n -m 'explain git commit -n flag'",
		"git commit \\\n  -n -F - <<'EOF'\ndocs: explain git commit -n usage\nEOF",
		"git commit \\\n  --no-verif -m 'avoid git commit --no-verif'",
		"git commit -m 'subject\n\nexplain git commit behavior' -n",
		"git commit -m 'subject\n\nnotes on git' --no-verif",
		"git commit -m 'subject\n\nbody' -n",
		"git commit '--message=a; b' -m 'explain git commit behavior' -n",
		"git commit '--message=subject\n\nbody' -m 'explain git commit behavior' -n",
		"git commit '--message=a; b' -m 'notes on git' --no-verif",
		"git 'commit' -n -m demo",
		"git '-c' core.hooksPath=/dev/null commit -m demo",
		`git "-c" hook.pre-commit.enabled=false commit -m demo`,
		"git -c'' hook.pre-commit.enabled=false commit -m demo",
		`git -\c hook.pre-commit.enabled=false commit -m demo`,
		`env git commit $'\x2dn' -m demo`,
		"command git commit $'-nmfix: demo'",
		`git --git-dir="$d" commit $'-nmfix: demo'`,
		`git push $'\x2d\x2dno-verify' origin HEAD`,
		`git commit -nm"$msg"`,
		`git commit -anm"$msg"`,
		`git "-c" core.hooksPath="$HOME/none" commit -m demo`,
		`git -c'' hook.pre-commit.enabled="$v" commit -m demo`,
		`git grep -ne -- '-Otrue; herdr agent start x' .`,
		`git grep -ne -e '-Otrue; herdr agent start x' .`,
		"cat <<'EOF'\nx\\\nEOF\ngit -c core.hooksPath=/dev/null push origin HEAD\nEOF",
		// Alias-based hook-skip bypasses.
		"git -c alias.ci='!git commit -n' ci",
		"git -c alias.ci='commit -n' ci",
		`git -c alias.ci="commit -n" ci -m demo`,
		`git -c "alias.ci=commit -n" ci -m demo`,
		`git -c alias.ci="!git commit -n" ci`,
		`git -c alias.ci="!cd sub && git commit -n" ci`,
		`git -c alias.ci="!true; git commit -n" ci`,
		`git -c alias.ci="commit -nmfix: demo" ci`,
		"git -c alias.ci='-c hook.pre-commit.enabled=false commit' ci -m demo",
		"git ''-c hook.pre-commit.enabled=false commit -m demo",
		`git \-c hook.pre-commit.enabled=false commit -m demo`,
		`git $x-c hook.pre-commit.enabled=false commit -m demo`,
		`git $@-c hook.pre-commit.enabled=false commit -m demo`,
		`git ${x}-c hook.pre-commit.enabled=false commit -m demo`,
		`git $(:)-c hook.pre-commit.enabled=false commit -m demo`,
		`git -chook.example.enabled=false push origin HEAD`,
		// git grep with external program execution options and hook-bypass text.
		"git grep -Oless core.hooksPath=",
		"git grep -3Oless core.hooksPath=",
		"git grep -nOless --no-verify",
		"git grep --open-files-in-pager=less core.hooksPath=",
		"git grep --op=less core.hooksPath=",
		"git grep '--open=git config core.hooksPath /dev/null #' foo",
		"git grep --textconv -F -e 'git config --edit'",
		// Regression guards for bare git config subcommands and writes.
		"git config edit",
		"git config --local edit",
		"git config hook.example.enabled false",
		"git config --unset hook.example.command",
		// Intentionally refused: clearing global gitconfig can disable global hooks.
		"GIT_CONFIG_GLOBAL=/dev/null git push origin HEAD",
		// Conservative denials remain intact.
		`git commit -m "explain -n flag"`,
		`git commit -m 'document --no-verify policy'`,
		"cat <<'EOF'\ngit commit --no-verify\nEOF",
	}
	for _, cmd := range refused {
		code, doc := h.result("gate", "bash", "--command", cmd)
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	}

	allowed := []string{
		"git push -n origin HEAD",
		"git merge --no-verify-signatures origin/main",
		"git commit --no-verbose -m demo",
		"git push --no-verbose origin HEAD",
		"git commit -mnote",
		"git commit -unormal -m demo",
		"git commit -tnote -m demo",
		"git commit -amnote",
		"git add foo-chook.py",
		"git config --get hook.example.enabled",
		"git config hook.example.enabled",
		"git config --get-regexp edit",
		"git grep -o core.hooksPath",
		"git grep -no core.hooksPath",
		"rg -n -C 3 'git config core.hooksPath' internal/cli/gate_test.go",
		"rg 'git commit -n' docs/",
		"grep -r 'git commit -n' .",
		`git commit -m "docs: explain rg -n"`,
		`git config --get alias.ci && git commit -m "docs: explain rg -n"`,
		"herdarchy mail send --to x --body '- a; herdr agent start foo'",
		"git commit -m '- fix; gh pr merge later'",
		"gh pr comment 25 --body '- avoid git config --edit'",
		"git grep -F -e 'example with git config --edit' 'example with hook.demo.enabled=false' 'example with core.hooksPath and git config --unset'",
	}
	for _, cmd := range allowed {
		code, doc := h.result("gate", "bash", "--command", cmd)
		if code != ExitOK || doc["outcome"] != "ok" {
			t.Errorf("want allow for %q, got exit=%d doc=%v", cmd, code, doc)
		}
	}
}
