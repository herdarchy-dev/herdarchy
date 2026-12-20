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

func TestGateBashHooksPathRule(t *testing.T) {
	allowed := []string{
		"git config core.hooksPath",
		"git config --get core.hooksPath",
		"git config --get-all core.hooksPath",
		"git config --get-regexp core.hooksPath",
		"git config --get-regexp 'core\\.hooksPath'",
		"git config --list",
		"git config -l",
		"git config --show-origin --get core.hooksPath",
		"git config --show-scope --get core.hooksPath",
		"git config --show-origin core.hooksPath",
		"git -C /repo config --global --get core.hooksPath",
		"git config --get core.hooksPath > out.txt",
		"git config --list | grep core.hooksPath",
		"cat > notes.md <<'EOF'\ngit config core.hooksPath /dev/null\nEOF",
		"cat > notes.md <<EOF\nrun git config --unset core.hooksPath\nEOF",
		"echo 'git config core.hooksPath /dev/null' > notes.md",
		"printf 'git -c core.hooksPath=/dev/null push\\n' > notes.md",
	}
	for _, cmd := range allowed {
		h := hooksPathHarness(t)
		code, doc := h.result("gate", "bash", "--command", cmd)
		if code != ExitOK {
			t.Errorf("%q: exit %d, result %v; want it to pass", cmd, code, doc)
		}
	}

	refused := []string{
		"git -c core.hooksPath=/dev/null push origin feat/x",
		`git -c "core.hooksPath=/dev/null" push origin feat/x`,
		"git config core.hooksPath /dev/null",
		"git config --global core.hooksPath /dev/null",
		`git config core.hooksPath ""`,
		"git config --unset core.hooksPath",
		"git config --global --unset-all core.hooksPath",
		"git config --add core.hooksPath /dev/null",
		"git config --replace-all core.hooksPath /dev/null",
		"git config --file /tmp/cfg core.hooksPath /dev/null",
		"git config -f /tmp/cfg --unset core.hooksPath",
		"git config core.hooksPath --unset",
		"git config --get core.hooksPath && git config core.hooksPath /dev/null",
		"cat <<EOF | sh\ngit config core.hooksPath /dev/null\nEOF",
		"echo \"$(git config core.hooksPath /dev/null)\"",
		"GIT_CONFIG_GLOBAL=/dev/null git push",
	}
	for _, cmd := range refused {
		h := hooksPathHarness(t)
		code, doc := h.result("gate", "bash", "--command", cmd)
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	}
}
