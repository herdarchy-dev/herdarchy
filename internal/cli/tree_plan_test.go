package cli

import (
	"encoding/json"
	"errors"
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

func TestTreePlanDetectsDedicatedLinkedWorkspaceLabelMismatch(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	storetest.Exec(t, h.storeRoot(),
		`INSERT INTO roles(role,tier,machine,workspace_id,state,created_at,updated_at) VALUES('meta','meta','local','w1','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,workspace_id,worktree_path,state,created_at,updated_at) VALUES('worker-codex-drift','meta','worker','local','w2:p1','w2','/wt/drift','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,workspace_id,worktree_path,state,created_at,updated_at) VALUES('worker-codex-ok','meta','worker','local','w3:p1','w3','/wt/ok','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,workspace_id,worktree_path,state,created_at,updated_at) VALUES('worker-codex-main','meta','worker','local','w4:p1','w4','/repo/main','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,workspace_id,worktree_path,state,created_at,updated_at) VALUES('worker-codex-shared-a','meta','worker','local','w5:p1','w5','/wt/shared','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,workspace_id,worktree_path,state,created_at,updated_at) VALUES('worker-codex-shared-b','meta','worker','local','w5:p2','w5','/wt/shared','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,workspace_id,worktree_path,state,created_at,updated_at) VALUES('worker-codex-moved','meta','worker','local','w6:p1','w6','/wt/moved','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)

	agentsJSON := `{"result":{"agents":[` +
		`{"name":"worker-codex-drift","agent":"codex","pane_id":"w2:p1","workspace_id":"w2","agent_status":"idle"},` +
		`{"name":"worker-codex-ok","agent":"codex","pane_id":"w3:p1","workspace_id":"w3","agent_status":"idle"},` +
		`{"name":"worker-codex-main","agent":"codex","pane_id":"w4:p1","workspace_id":"w4","agent_status":"idle"},` +
		`{"name":"worker-codex-shared-a","agent":"codex","pane_id":"w5:p1","workspace_id":"w5","agent_status":"idle"},` +
		`{"name":"worker-codex-shared-b","agent":"codex","pane_id":"w5:p2","workspace_id":"w5","agent_status":"idle"},` +
		`{"name":"worker-codex-moved","agent":"codex","pane_id":"w6:p1","workspace_id":"w4","agent_status":"idle"}]}}`
	workspacesJSON := `{"result":{"workspaces":[` +
		`{"workspace_id":"w2","label":"custom-topic","worktree":{"checkout_path":"/wt/drift","is_linked_worktree":true}},` +
		`{"workspace_id":"w3","label":"worker-codex-ok","worktree":{"checkout_path":"/wt/ok","is_linked_worktree":true}},` +
		`{"workspace_id":"w4","label":"main-repo","worktree":{"checkout_path":"/repo/main","is_linked_worktree":false}},` +
		`{"workspace_id":"w5","label":"shared-ws","worktree":{"checkout_path":"/wt/shared","is_linked_worktree":true}},` +
		`{"workspace_id":"w6","label":"moved-topic","worktree":{"checkout_path":"/wt/moved","is_linked_worktree":true}}]}}`

	failWS := false
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected command: " + name)
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(agentsJSON), nil
		case "workspace list":
			if failWS {
				return nil, errors.New("workspace list unavailable")
			}
			return []byte(workspacesJSON), nil
		default:
			return nil, errors.New("unexpected herdr command: " + args[0] + " " + args[1])
		}
	}

	code, doc := h.result("tree", "plan", "--json")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("tree plan --json failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	raw, err := json.Marshal(doc["data"].(map[string]any)["agents"])
	if err != nil {
		t.Fatal(err)
	}
	var rows []treePlanRow
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	byName := map[string]treePlanRow{}
	for _, row := range rows {
		byName[row.CurrentName] = row
	}
	if row := byName["worker-codex-drift"]; !row.WorkspaceLabelMismatch || row.WorkspaceLabel != "custom-topic" || row.FixCommand != "" {
		t.Fatalf("drift row = %+v, want mismatch=true label=custom-topic fix=\"\"", row)
	}
	for _, name := range []string{"worker-codex-ok", "worker-codex-main", "worker-codex-shared-a", "worker-codex-shared-b", "worker-codex-moved"} {
		if byName[name].WorkspaceLabelMismatch {
			t.Fatalf("%s should not report workspace_label_mismatch: %+v", name, byName[name])
		}
	}
	if row := byName["worker-codex-moved"]; row.WorkspaceLabel != "main-repo" {
		t.Fatalf("moved row label = %q, want main-repo (live workspace label)", row.WorkspaceLabel)
	}

	if code := h.run("tree", "plan"); code != ExitOK || !strings.Contains(h.stdout.String(), `workspace_label_mismatch=true workspace_label="custom-topic"`) {
		t.Fatalf("human tree plan missing mismatch flag: exit=%d out=%q", code, h.stdout.String())
	}

	failWS = true
	if code, doc = h.result("tree", "plan", "--json"); code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("tree plan should tolerate workspace list failure: exit=%d doc=%v", code, doc)
	}
}
