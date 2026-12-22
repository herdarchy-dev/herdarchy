package cli

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestWorkerAdoptRenameReusesInactiveRole(t *testing.T) {
	for _, state := range []string{"closed", "collected", "active"} {
		t.Run(state, func(t *testing.T) {
			h := newHarness(t)
			h.config(soloConfig)
			h.init("solo")
			if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
				_, err := tx.AdoptRole(store.RoleRecord{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", AgentKind: "claude"})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			storetest.Exec(t, h.storeRoot(), `INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('worker-codex-maple','meta','worker','local','`+state+`','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)
			renamed := 0
			h.runner.Handle = func(_ string, args []string) ([]byte, error) {
				if len(args) >= 2 {
					switch args[0] + " " + args[1] {
					case "agent list":
						return []byte(`{"result":{"agents":[{"name":"worker-codex-cedar","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"idle"}]}}`), nil
					case "agent rename":
						renamed++
						return []byte(`{"result":{"ok":true}}`), nil
					case "tab list":
						return []byte(`{"result":{"tabs":[]}}`), nil
					}
				}
				return nil, nil
			}
			code := h.run("worker", "adopt", "worker-codex-cedar", "--as", "worker", "--parent", "meta", "--rename", "worker-codex-maple")
			if state == "active" {
				if code != ExitRefused || renamed != 0 {
					t.Fatalf("active target exit=%d rename calls=%d stderr=%q", code, renamed, h.stderr.String())
				}
				return
			}
			if code != ExitOK || renamed != 1 {
				t.Fatalf("%s target exit=%d rename calls=%d stderr=%q", state, code, renamed, h.stderr.String())
			}
			if got := h.rows(`SELECT role,state FROM roles WHERE role IN ('worker-codex-cedar','worker-codex-maple') ORDER BY role`); len(got) != 1 || got[0] != "worker-codex-maple|active" {
				t.Fatalf("adopted roles: %v", got)
			}
		})
	}
}

func TestWorkerAdoptLeadGuards(t *testing.T) {
	t.Parallel()
	newCase := func(t *testing.T, modeCfg, leadWS string) *harness {
		t.Helper()
		h := newHarness(t)
		h.config(soloConfig + modeCfg)
		h.init("solo")
		if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
			_, err := tx.AdoptRole(store.RoleRecord{
				Role: "meta", Tier: store.TierMeta, Machine: "local",
				PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude",
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		h.runner.Handle = func(name string, args []string) ([]byte, error) {
			if name != "herdr" || len(args) < 2 {
				return nil, errors.New("unexpected command: " + name)
			}
			switch args[0] + " " + args[1] {
			case "agent list":
				return json.Marshal(map[string]any{"result": map[string]any{"agents": []map[string]any{
					{"name": "meta", "agent": "claude", "pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "agent_status": "idle"},
					{"name": "lead-alpha", "agent": "claude", "pane_id": leadWS + ":p2", "tab_id": leadWS + ":t2", "workspace_id": leadWS, "agent_status": "idle"},
				}}})
			case "tab list":
				return []byte(`{"result":{"tabs":[]}}`), nil
			default:
				return nil, errors.New("unexpected herdr command: " + strings.Join(args, " "))
			}
		}
		return h
	}

	hEnforce := newCase(t, "\n[hierarchy]\nmode = \"enforce\"\n", "w1")
	code, doc := hEnforce.result("worker", "adopt", "lead-alpha", "--as", "lead")
	assertError(t, code, doc, ExitRefused, store.CodeHierarchyRefused)
	if !strings.Contains(doc["error"].(map[string]any)["next_action"].(string), "herdarchy role move") {
		t.Fatalf("expected role move hint in next_action: %v", doc)
	}
	code, doc = hEnforce.result("worker", "adopt", "lead-alpha", "--as", "lead", "--parent", "")
	assertError(t, code, doc, ExitRefused, store.CodeHierarchyRefused)
	if !strings.Contains(doc["error"].(map[string]any)["next_action"].(string), "--parent meta") {
		t.Fatalf("expected parent hint in next_action: %v", doc)
	}

	hWarn := newCase(t, "\n[hierarchy]\nmode = \"warn\"\n", "w1")
	code, doc = hWarn.result("worker", "adopt", "lead-alpha", "--as", "lead")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("warn adopt failed: exit=%d doc=%v", code, doc)
	}
	data := doc["data"].(map[string]any)
	if data["parent_role"] != "meta" {
		t.Fatalf("expected default parent_role=meta, got %v", data)
	}
	warns, _ := data["warnings"].([]any)
	if len(warns) != 1 || !strings.Contains(warns[0].(string), "herdarchy role move") {
		t.Fatalf("expected meta co-residence warning, got %v", data)
	}

	hSep := newCase(t, "\n[hierarchy]\nmode = \"enforce\"\n", "w2")
	code, doc = hSep.result("worker", "adopt", "lead-alpha", "--as", "lead")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("separate workspace enforce adopt failed: exit=%d doc=%v", code, doc)
	}
	if d := doc["data"].(map[string]any); d["parent_role"] != "meta" || d["warnings"] != nil {
		t.Fatalf("unexpected data for separate workspace adopt: %v", d)
	}

	hLegacy := newCase(t, "", "w2")
	if err := store.Write(context.Background(), hLegacy.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, hLegacy.now(), func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{
			Role: "lead-alpha", Tier: store.TierLead, Machine: "local",
			PaneID: "w2:p2", TabID: "w2:t2", WorkspaceID: "w2", AgentKind: "claude",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, doc = hLegacy.result("worker", "adopt", "lead-alpha", "--as", "lead")
	if code != ExitOK || doc["data"].(map[string]any)["parent_role"] != nil {
		t.Fatalf("idempotent legacy lead re-adopt must preserve empty parent_role: exit=%d doc=%v", code, doc)
	}

	hFallback := newCase(t, "\n[hierarchy]\nmode = \"enforce\"\n", "w1")
	hFallback.runner.Handle = func(name string, args []string) ([]byte, error) {
		switch args[0] + " " + args[1] {
		case "agent list":
			return json.Marshal(map[string]any{"result": map[string]any{"agents": []map[string]any{
				{"name": "lead-alpha", "agent": "claude", "pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "agent_status": "idle"},
			}}})
		case "tab list":
			return []byte(`{"result":{"tabs":[]}}`), nil
		default:
			return nil, errors.New("unexpected herdr command: " + strings.Join(args, " "))
		}
	}
	code, doc = hFallback.result("worker", "adopt", "lead-alpha", "--as", "lead")
	assertError(t, code, doc, ExitRefused, store.CodeHierarchyRefused)

	hLivePref := newCase(t, "\n[hierarchy]\nmode = \"enforce\"\n", "w1")
	hLivePref.runner.Handle = func(name string, args []string) ([]byte, error) {
		switch args[0] + " " + args[1] {
		case "agent list":
			return json.Marshal(map[string]any{"result": map[string]any{"agents": []map[string]any{
				{"name": "meta", "agent": "claude", "pane_id": "w3:p1", "tab_id": "w3:t1", "workspace_id": "w3", "agent_status": "idle"},
				{"name": "lead-alpha", "agent": "claude", "pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "agent_status": "idle"},
				{"name": "lead-beta", "agent": "claude", "pane_id": "w3:p2", "tab_id": "w3:t2", "workspace_id": "w3", "agent_status": "idle"},
			}}})
		case "tab list":
			return []byte(`{"result":{"tabs":[]}}`), nil
		default:
			return nil, errors.New("unexpected herdr command: " + strings.Join(args, " "))
		}
	}
	code, doc = hLivePref.result("worker", "adopt", "lead-alpha", "--as", "lead")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("live meta in w3 should allow lead in stale store ws w1: exit=%d doc=%v", code, doc)
	}
	code, doc = hLivePref.result("worker", "adopt", "lead-beta", "--as", "lead")
	assertError(t, code, doc, ExitRefused, store.CodeHierarchyRefused)
}
