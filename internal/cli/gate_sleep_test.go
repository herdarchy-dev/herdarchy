package cli

import (
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestGateBashSleepRules(t *testing.T) {
	h := newParseGateHarness(t)
	storetest.Exec(t, h.storeRoot(), `INSERT INTO roles(role,parent_role,tier,machine,pane_id,state,created_at,updated_at) VALUES
		('meta',NULL,'meta','local','sleep-meta','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z'),
		('lead-sleep-test','meta','lead','local','sleep-lead','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z'),
		('worker-sleep-test','lead-sleep-test','worker','local','sleep-worker','active','2020-01-01T00:00:00Z','2020-01-01T00:00:00Z')`)
	run := func(pane, command string) int {
		h.env = nil
		if pane != "" {
			h.env = map[string]string{"HERDR_PANE_ID": pane}
		}
		return h.run("gate", "bash", "--command", command)
	}
	for _, pane := range []string{"sleep-meta", "sleep-lead"} {
		for command, want := range map[string]int{
			"sleep 60": ExitRefused, "sleep 120": ExitRefused, "sleep 1m": ExitRefused, "sleep 30 && sleep 30": ExitRefused,
			"sleep 5": ExitOK, "sleep 59": ExitOK, "sleep 20 && sleep 30": ExitOK,
			"sleep 120 &": ExitOK, "echo \"sleep 120\"": ExitOK, "rg \"sleep 60\"": ExitOK,
		} {
			if got := run(pane, command); got != want {
				t.Errorf("pane %s command %q: exit=%d, want %d", pane, command, got, want)
			}
		}
	}
	for _, pane := range []string{"sleep-worker", ""} {
		if got := run(pane, "sleep 120"); got != ExitOK {
			t.Errorf("pane %s: exit=%d, want allowed", pane, got)
		}
	}
	h.env = map[string]string{"HERDR_PANE_ID": "sleep-lead"}
	h.stdin = `{"tool_input":{"command":"sleep 120","run_in_background":true}}`
	if got := h.run("gate", "bash"); got != ExitOK {
		t.Errorf("background hook input exit=%d, want allowed", got)
	}
}
