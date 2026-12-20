package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func hooksPathHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" && strings.Contains(strings.Join(args, " "), "rev-parse HEAD") {
			return []byte("aaaa111122223333\n"), nil
		}
		return nil, errors.New("unexpected command: " + name)
	}
	return h
}

func TestGateBashHooksPathReadForms(t *testing.T) {
	allowed := []string{
		"git config core.hooksPath",
		"git config CORE.HOOKSPATH",
		"git config --get core.hooksPath",
		"git config --get-all core.hooksPath",
		"git config --get-regexp core.hooksPath",
		"git config --list",
		"git config -l",
		"git config --global --list",
		"git config --show-origin core.hooksPath",
		"git config --show-origin --get core.hooksPath",
		"git config --show-scope --get core.hooksPath",
		"git config --show-scope --show-origin --list",
		"git config --global --get core.hooksPath",
		"git config --local --get core.hooksPath",
		"git config --system --get core.hooksPath",
		"git config --worktree --get core.hooksPath",
		"git config --null --get core.hooksPath",
		"git config -z --get core.hooksPath",
		"git config --type=path --get core.hooksPath",
		"git config --default=none --get core.hooksPath",
		"git config get core.hooksPath",
		"git config get --global core.hooksPath",
		"git config get --show-origin core.hooksPath",
		"git config list",
		"git config list --global --show-origin",
	}
	for _, cmd := range allowed {
		h := hooksPathHarness(t)
		code, doc := h.result("gate", "bash", "--command", cmd)
		if code != ExitOK {
			t.Errorf("%q: exit %d, result %v; want it to pass", cmd, code, doc)
		}
	}
}

func TestGateBashHooksPathWritesStayRefused(t *testing.T) {
	refused := []string{
		// Writes and overrides named by the rule.
		"git config core.hooksPath /dev/null",
		"git config --global core.hooksPath /dev/null",
		"git config --unset core.hooksPath",
		"git config --global --unset-all core.hooksPath",
		"git config --add core.hooksPath /dev/null",
		"git config --replace-all core.hooksPath /dev/null",
		"git config --file /tmp/cfg core.hooksPath /dev/null",
		"git config -f /tmp/cfg --unset core.hooksPath",
		"git config --blob HEAD:cfg --get core.hooksPath",
		"git config unset core.hooksPath",
		"git config unset --global core.hooksPath",
		"git config set core.hooksPath /dev/null",
		"git config edit core.hooksPath",
		"git -c core.hooksPath=/dev/null push origin feat/x",
		`git -c "core.hooksPath=/dev/null" push origin feat/x`,
		"HP=/dev/null git --config-env=core.hooksPath=HP push origin feat/x",
		"HP=/dev/null git --config-env core.hooksPath=HP push origin feat/x",
		"FOO=1 git config --get core.hooksPath",
		"/usr/bin/git config --get core.hooksPath",
		"git -C /repo config --get core.hooksPath",
		"git --git-dir=/repo/.git config --get core.hooksPath",
		"git config --get core.hooksPath; git config core.hooksPath /dev/null",
		"git config --get core.hooksPath && git config core.hooksPath /dev/null",

		// B1-B7: forms a deny-list missed.
		"git config --global --unset-a core.hooksPath",
		"git config --unset-al core.hooksPath",
		`git config "--unset" core.hooksPath`,
		"git config core.hooksPath -nohooks",
		"git config --global core.HooksPath -nohooks",
		"git config set core.hooksPath -nohooks",
		"git -C /repo config core.hooksPath -nohooks",
		"git config core.hooksPath /dev/null # --get",
		"git config core.hooksPath /dev/null --get",
		"git config core.hooksPath /dev/null > --get",
		"git config core.hooksPath /dev/null $(: --get )",
		"git config core.hooksPath >/dev/null /dev/null",
		"git config core.hooksPath 2>&1 /dev/null",
		"git config core.hooksPath &>/dev/null /dev/null",
		"git config </dev/null core.hooksPath /dev/null",
		"git >/dev/null config --unset core.hooksPath",
		"git config alias.hp 'config core.hooksPath' && git hp /dev/null",

		// B8-B13: text that is run, not only written.
		"printf 'git config core.hooksPath /dev/null\\n' | sh",
		"echo 'git config --unset core.hooksPath' | bash",
		"echo -e 'git config core.hooksPath /dev/null' | sh",
		"echo 'git config core.hooksPath /dev/null' > >(sh)",
		"printf 'git -c core.hooksPath=/dev/null push origin feat/x' | sh",
		"echo 'HUSKY=0 git push origin feat/x' | sh",
		"echo 'GIT_CONFIG_GLOBAL=/dev/null git push' | sh",
		"printf -vc 'git config core.hooksPath /dev/null'; $c",
		"cat <<EOF > >(sh)\ngit config core.hooksPath /dev/null\nEOF",
		"tee >(sh) >/dev/null <<EOF\ngit config core.hooksPath /dev/null\nEOF",
		"cat <<EOF \\\n| sh\ngit config core.hooksPath /dev/null\nEOF",
		"cat > notes.md <<EOF\n$(git config core.hooksPath /dev/null)\nEOF",
		"cat > notes.md <<EOF\n`git config core.hooksPath /dev/null`\nEOF",
		"cat > notes.md <<'EOF-X'\nharmless\nEOF-X\ngit config core.hooksPath /dev/null\nEOF",
		"cat > notes.md <<'E O F'\nx\nE O F\ngit config core.hooksPath /dev/null\nE",
		"cat 'x <<EOF'\ngit config core.hooksPath /dev/null\nEOF",
		"cat /dev/null # <<EOF\ngit config core.hooksPath /dev/null\nEOF",
		`: "|echo "; git config core.hooksPath /dev/null; : ""`,
		`x="; echo "; git config core.hooksPath /dev/null; y=""`,
		"cat > s.sh <<'EOF'\ngit -c core.hooksPath=/dev/null push origin feat/x\nEOF\nsh s.sh",
		"echo 'git config core.hooksPath /dev/null' > x.sh; sh x.sh",

		// Other rules in the same check stay as on main.
		"GIT_CONFIG_GLOBAL=/dev/null git push",
		"HUSKY=0 git push",

		// C1: a flag after the key is stored as the value.
		"git config core.hooksPath --get",
		"git config core.hooksPath --global",
		"git config --global core.hooksPath --local",
		"git config core.hooksPath -z",
		"git config core.hooksPath --default=x",
		"git config core.hooksPath --type=bool",
		"git config --type=path core.hooksPath --get",
		"git config -z core.hooksPath --global",
		"git config core.hooksPath --show-origin",
		"git config core.hooksPath --worktree",
		"git config core.hooksPath --unset",

		// C2: trailing whitespace the gate trims but the shell passes on.
		"git config core.hooksPath \r",
		"git config core.hooksPath \v",
		"git config core.hooksPath \f",
		"git config core.hooksPath  ",
		"git config core.hooksPath 　",
		"git config core.hooksPath \u0085",
		"git config core.hooksPath  ",
		"git config core.hooksPath\t\r",
		"git config core.hooksPath \r\n",
		"git config --global core.hooksPath \r",
		"git config core.hooksPath \n",
		" git config core.hooksPath",
		"git config core.hooksPath ",

		// C3: a glob character in the key word.
		"git config core.hooksPath^y",
		"git config core.hooksPath!x",
		"git config core.hooksPath%x",
		"git config =core.hooksPath",
		"git config --default= core.hooksPath",

		// Values and substitutions that must stay refused.
		`git config core.hooksPath ""`,
		"cat <<EOF | sh\ngit config core.hooksPath /dev/null\nEOF",
		`echo "$(git config core.hooksPath /dev/null)"`,

		// Mixed or doubled read forms and key words.
		"git config --get --get-all core.hooksPath",
		"git config --list core.hooksPath",
		"git config get --get core.hooksPath",
		"git config --get core.hooksPath extra",
		"git config  --get core.hooksPath",
		"git\tconfig --get core.hooksPath",
	}
	for _, cmd := range refused {
		h := hooksPathHarness(t)
		code, doc := h.result("gate", "bash", "--command", cmd)
		if code != ExitRefused {
			t.Errorf("%q: exit %d, result %v; want it refused", cmd, code, doc)
			continue
		}
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	}
}
