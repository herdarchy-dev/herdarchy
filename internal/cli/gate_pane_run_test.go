package cli

import (
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestGateBashRefusesDirectAgentLaunchViaHerdrPaneRun(t *testing.T) {
	t.Parallel()
	h := newParseGateHarness(t)
	refused := []string{
		"herdr pane run w1:p1 agy",
		"herdr pane run w1:p1 codex",
		"herdr pane run w1:p1 claude",
		"herdr pane run w1:p1 agy-custom",
		"herdr pane run w1:p1 'agy'",
		`herdr pane run w1:p1 "codex"`,
		"herdr pane run w1:p1 'FOO=bar agy'",
		"herdr pane run w1:p1 FOO=bar agy",
		"herdr pane run w1:p1 'env FOO=bar codex'",
		"herdr pane run w1:p1 env FOO=bar codex",
		"herdr pane run w1:p1 env -- FOO=bar codex",
		"herdr pane run w1:p1 /usr/local/bin/claude",
		"herdr pane run w1:p1 ./agy-wrapper",
		"herdr pane run w1:p1 ~/bin/codex",
		"herdr pane run w1:p1 'cd /tmp && agy'",
		`herdr pane run w1:p1 "sh -c 'codex'"`,
		`herdr pane run w1:p1 'bash -lc "codex"'`,
		`herdr pane run w1:p1 "zsh -c 'agy-custom'"`,
		"/opt/bin/herdr pane run w1:p1 agy",
		"herdr --machine sample pane run w1:p1 agy",
		"herdr pane run w1:p1 -- agy",
		"herdr pane run -- w1:p1 -- agy",
		"herdr pane run w1:p1 'exec -a sample /opt/bin/claude'",
		"herdr pane run w1:p1 'command -p codex'",
		"herdr pane run w1:p1 'nohup agy-custom'",
	}
	for _, command := range refused {
		code, doc := h.result("gate", "bash", "--command", command)
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
		errInfo := doc["error"].(map[string]any)
		if !strings.Contains(errInfo["message"].(string), "direct agent CLI launch via 'herdr pane run'") {
			t.Errorf("refusal message for %q = %v", command, errInfo["message"])
		}
		next := errInfo["next_action"].(string)
		if !strings.Contains(next, "herdarchy worker spawn") || !strings.Contains(next, "herdarchy review") {
			t.Errorf("next action for %q = %q, want worker spawn and review guidance", command, next)
		}
	}
	if got := h.rows(`SELECT decision || '|' || detail FROM enforcer_events WHERE enforcer='gate_bash' ORDER BY rowid DESC LIMIT 1`); len(got) != 1 || !strings.HasPrefix(got[0], "refuse|direct agent CLI launch via 'herdr pane run'") {
		t.Fatalf("gate_bash refusal event = %v", got)
	}
}

func TestGateBashAllowsPaneRunDataAndNonAgentCommands(t *testing.T) {
	t.Parallel()
	h := newParseGateHarness(t)
	allowed := []string{
		"herdr pane run w1:p1 'ls'",
		"herdr pane run w1:p1 pytest",
		"herdr pane run w1:p1 'echo agy'",
		"herdr pane run w1:p1 'grep claude notes.txt'",
		"herdr pane run w1:p1 'grep herdr pane run notes.txt'",
		"herdr pane run w1:p1 'printf codex'",
		`echo "herdr pane run w1:p1 agy"`,
		`grep 'herdr pane run' notes.txt`,
		"claude --version",
		"codex exec --help",
		"herdr pane run w1:p1 agy_helper",
		"herdr pane run w1:p1 claudette",
		"herdr pane send-text w1:p1 'agy'",
		"herdr pane run w1:p1 'env -u'",
		"herdr pane run w1:p1 'env --chdir'",
		"herdr pane run w1:p1 'exec -a'",
	}
	for _, command := range allowed {
		if code, doc := h.result("gate", "bash", "--command", command); code != ExitOK || doc["outcome"] != "ok" {
			t.Errorf("want allow for %q, got exit=%d doc=%v", command, code, doc)
		}
	}
}

func TestGateBashPaneRunAgentKeepsInternalBypass(t *testing.T) {
	t.Parallel()
	h := newParseGateHarness(t)
	h.env = map[string]string{"HERDARCHY_INTERNAL": "1"}
	if code, doc := h.result("gate", "bash", "--command", "herdr pane run w1:p1 agy"); code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("internal pane agent launch should be allowed, got %d: %v", code, doc)
	}
}
