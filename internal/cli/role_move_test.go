package cli

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestRoleMoveWorkspaceAndParent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	wtDir := realTempDir(t)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, rec := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude"},
			{Role: "lead-alpha", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w3:p1", TabID: "w3:t1", WorkspaceID: "w3", AgentKind: "claude"},
			{Role: "lead-beta", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w4:p1", TabID: "w4:t1", WorkspaceID: "w4", AgentKind: "claude"},
			{Role: "worker-codex-impl", ParentRole: "lead-alpha", Tier: store.TierWorker, Machine: "local", PaneID: "w5:p1", TabID: "w5:t1", WorkspaceID: "w5", WorktreePath: wtDir, RepoRoot: "/repo/alpha", AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(rec); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var moves []string
	moved, hideAfterMove := false, false
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected command: " + name)
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			agents := []map[string]any{
				{"name": "meta", "agent": "claude", "pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "agent_status": "idle"},
				{"name": "lead-beta", "agent": "claude", "pane_id": "w4:p1", "tab_id": "w4:t1", "workspace_id": "w4", "agent_status": "idle"},
				{"name": "worker-codex-impl", "agent": "codex", "pane_id": "w5:p1", "tab_id": "w5:t1", "workspace_id": "w5", "agent_status": "idle"},
			}
			if !hideAfterMove {
				p, ws, tab := "w3:p1", "w3", "w3:t1"
				if moved {
					p, ws, tab = "w2:p4", "w2", "w2:t9"
				}
				agents = append(agents, map[string]any{"name": "lead-alpha", "agent": "claude", "pane_id": p, "tab_id": tab, "workspace_id": ws, "agent_status": "idle"})
			}
			return json.Marshal(map[string]any{"result": map[string]any{"agents": agents}})
		case "workspace list":
			return json.Marshal(map[string]any{"result": map[string]any{"workspaces": []map[string]any{
				{"workspace_id": "w1", "label": "meta"}, {"workspace_id": "w2", "label": "repo-alpha"}, {"workspace_id": "w3", "label": "scratch"}, {"workspace_id": "w4", "label": "repo-beta"},
				{"workspace_id": "w5", "label": "worker-codex-impl", "worktree": map[string]any{"checkout_path": wtDir, "is_linked_worktree": true}},
			}}})
		case "pane move":
			moves, moved = append(moves, strings.Join(args, " ")), true
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected herdr command: " + strings.Join(args, " "))
		}
	}
	for _, tc := range []struct {
		args []string
		exit int
		code string
	}{
		{[]string{"role", "move", "lead-alpha"}, ExitError, "invalid_invocation"},
		{[]string{"role", "move", "lead-alpha", "--workspace", ""}, ExitError, "invalid_invocation"},
		{[]string{"role", "move", "lead-alpha", "--parent", ""}, ExitError, "invalid_invocation"},
		{[]string{"role", "move", "lead-alpha", "--workspace", "w1"}, ExitRefused, store.CodeHierarchyRefused},
		{[]string{"role", "move", "worker-codex-impl", "--workspace", "w2"}, ExitRefused, store.CodeHierarchyRefused},
		{[]string{"role", "move", "lead-alpha", "--workspace", "w99"}, ExitRefused, "workspace_not_found"},
		{[]string{"role", "move", "lead-alpha", "--workspace", "w2", "--parent", "lead-beta"}, ExitRefused, store.CodeHierarchyRefused},
		{[]string{"role", "move", "meta", "--parent", "lead-alpha"}, ExitRefused, store.CodeHierarchyRefused},
		{[]string{"role", "move", "worker-codex-impl", "--parent", "worker-codex-impl"}, ExitRefused, store.CodeHierarchyRefused},
		{[]string{"role", "move", "worker-codex-impl", "--parent", "missing-role"}, ExitRefused, store.CodeHierarchyRefused},
	} {
		code, doc := h.result(tc.args...)
		assertError(t, code, doc, tc.exit, tc.code)
	}
	if len(moves) != 0 {
		t.Fatalf("refused moves called pane move: %v", moves)
	}
	code, doc := h.result("role", "move", "lead-alpha", "--workspace", "w2", "--parent", "meta")
	data := doc["data"].(map[string]any)
	if code != ExitOK || !slices.Equal(moves, []string{"pane move w3:p1 --workspace w2 --new-tab --no-focus"}) || data["pane_id"] != "w2:p4" || data["workspace_id"] != "w2" || data["tab_id"] != "w2:t9" || data["moved_workspace"] != true || data["parent_role"] != "meta" {
		t.Fatalf("role move exit=%d doc=%v moves=%v", code, doc, moves)
	}
	if code := h.run("role", "move", "lead-alpha", "--workspace", "w2"); code != ExitOK || !strings.Contains(h.stdout.String(), "moved lead-alpha workspace=w2 tab=w2:t9 parent=meta") || len(moves) != 1 {
		t.Fatalf("same-workspace move exit=%d moves=%v out=%q", code, moves, h.stdout.String())
	}
	if code, doc := h.result("role", "move", "worker-codex-impl", "--parent", "lead-beta"); code != ExitOK || doc["data"].(map[string]any)["parent_role"] != "lead-beta" {
		t.Fatalf("worker reparent exit=%d doc=%v", code, doc)
	}
	var gotLead, gotWorker store.RoleRecord
	_ = store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
		gotLead, _, _ = s.Role("lead-alpha")
		gotWorker, _, _ = s.Role("worker-codex-impl")
		return nil
	})
	if gotLead.PaneID != "w2:p4" || gotLead.WorkspaceID != "w2" || gotLead.TabID != "w2:t9" || gotWorker.ParentRole != "lead-beta" {
		t.Fatalf("store mismatch: lead=%+v worker=%+v", gotLead, gotWorker)
	}
	moved = false
	origHandle, listCalls := h.runner.Handle, 0
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
			listCalls++
			hideAfterMove = listCalls == 2
		}
		return origHandle(name, args)
	}
	if code, doc := h.result("role", "move", "lead-alpha", "--workspace", "w4"); code != ExitTempFail || doc["error"].(map[string]any)["code"] != "herdr_move_unverified" {
		t.Fatalf("unverified move exit=%d doc=%v", code, doc)
	}
}
