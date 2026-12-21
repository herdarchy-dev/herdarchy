package cli

import (
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestTreePlanJSONListsLiveRolesAndFixCommands(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	storetest.Exec(t, h.storeRoot(),
		`INSERT INTO roles(role,tier,machine,state,created_at,updated_at) VALUES('meta','meta','local','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,state,created_at,updated_at) VALUES('worker-codex-cedar','meta','worker','local','w9:p2','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)
	h.answer(`{"result":{"agents":[{"name":"worker-codex-cedar","agent":"codex","pane_id":"w9:p2","agent_status":"idle"},{"name":"worker-codex-elm","agent":"codex","pane_id":"w9:p3","agent_status":"done"}]}}`, nil)
	if code := h.run("tree", "plan", "--json"); code != ExitOK || !strings.Contains(h.stdout.String(), `"engine":"unknown"`) || !strings.Contains(h.stdout.String(), "herdarchy worker adopt") {
		t.Fatalf("tree plan exit=%d output=%s stderr=%q", code, h.stdout.String(), h.stderr.String())
	}
}
