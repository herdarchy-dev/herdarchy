package cli

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// A lead is resident: cleanup, auto-cleanup and patrol must keep a finished,
// idle lead, while the same state on a worker is still cleaned. Only an
// explicit `worker collect` closes a lead.
func TestCleanupKeepsResidentLeadButCleansWorker(t *testing.T) {
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")

	seed := store.Seed{Target: "solo", MachineID: "local"}
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now().Add(-30*time.Minute), func(tx *store.Tx) error {
		for _, rec := range []store.RoleRecord{
			{Role: "lead-done", Tier: store.TierLead, Machine: "local", PaneID: "w1:p2", TabID: "w1:t2", AgentKind: "claude"},
			{Role: "lead-idle", Tier: store.TierLead, Machine: "local", PaneID: "w1:p3", TabID: "w1:t3", AgentKind: "claude"},
			{Role: "w-done", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p4", TabID: "w1:t4", AgentKind: "codex"},
		} {
			if _, err := tx.RegisterRole(rec); err != nil {
				return err
			}
		}
		_, err := tx.Send(store.Message{From: store.Meta, To: "w-done", Kind: store.KindNote, Body: "task assigned"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var closedTabs []string
	open := map[string]bool{"w1:t2": true, "w1:t3": true, "w1:t4": true}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "agent list":
				list := []string{`{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"}`}
				if open["w1:t2"] {
					list = append(list, `{"name":"lead-done","agent":"claude","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"done"}`)
				}
				if open["w1:t3"] {
					list = append(list, `{"name":"lead-idle","agent":"claude","pane_id":"w1:p3","tab_id":"w1:t3","agent_status":"idle"}`)
				}
				if open["w1:t4"] {
					list = append(list, `{"name":"w-done","agent":"codex","pane_id":"w1:p4","tab_id":"w1:t4","agent_status":"done"}`)
				}
				return []byte(`{"result":{"agents":[` + strings.Join(list, ",") + `]}}`), nil
			case "pane list":
				return []byte(`{"result":{"panes":[]}}`), nil
			case "pane read":
				return []byte("ok\n"), nil
			case "tab close":
				tid := args[len(args)-1]
				open[tid] = false
				closedTabs = append(closedTabs, tid)
				return []byte(`{"result":{"ok":true}}`), nil
			}
		}
		return nil, errors.New("unexpected command: " + name)
	}

	roleState := func(role string) string {
		t.Helper()
		var st string
		if err := store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
			rec, _, err := s.Role(role)
			st = rec.State
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return st
	}

	// Dry run lists each finished lead as kept with the resident reason.
	code, doc := h.result("cleanup", "--json")
	if code != ExitOK {
		t.Fatalf("cleanup dry-run exit=%d doc=%v", code, doc)
	}
	kept := map[string]bool{}
	for _, raw := range doc["data"].(map[string]any)["items"].([]any) {
		it := raw.(map[string]any)
		if strings.HasPrefix(it["role"].(string), "lead-") {
			if it["action"] != "keep" || it["reason"] != "lead (resident)" || it["applied"] != false {
				t.Fatalf("lead item=%v, want action=keep reason=%q", it, "lead (resident)")
			}
			kept[it["role"].(string)] = true
		}
	}
	if !kept["lead-done"] || !kept["lead-idle"] {
		t.Fatalf("dry run must list both leads as kept, got %v", kept)
	}

	// Auto-cleanup keeps both leads.
	if code := h.run("mail", "sweep", "--auto-cleanup"); code != ExitOK {
		t.Fatalf("mail sweep --auto-cleanup exit=%d stderr=%s", code, h.stderr.String())
	}
	if !slices.Equal(closedTabs, []string{"w1:t4"}) {
		t.Fatalf("auto-cleanup closed=%v, want [w1:t4] only", closedTabs)
	}
	if got := roleState("w-done"); got != store.RoleClosed {
		t.Fatalf("worker state=%q, want closed", got)
	}

	// cleanup --apply --force keeps both leads.
	closedTabs = nil
	if code, doc := h.result("cleanup", "--apply", "--force"); code != ExitOK {
		t.Fatalf("cleanup --apply --force exit=%d doc=%v", code, doc)
	}
	if len(closedTabs) != 0 {
		t.Fatalf("cleanup --apply --force closed lead tabs %v", closedTabs)
	}
	for _, lead := range []string{"lead-done", "lead-idle"} {
		if got := roleState(lead); got != store.RoleActive {
			t.Fatalf("%s state=%q after cleanup, want active", lead, got)
		}
	}

	// Patrol never reports a finished lead as leftover_tab.
	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode patrol report: %v", err)
	}
	var leftovers []string
	for _, iss := range rep.Issues {
		if iss.Kind == "leftover_tab" {
			leftovers = append(leftovers, iss.Subject)
		}
	}
	if !slices.Equal(leftovers, []string(nil)) {
		t.Fatalf("leftover_tab subjects=%v, want none", leftovers)
	}

	// Explicit collect still closes a lead.
	if code := h.run("worker", "collect", "lead-done"); code != ExitOK {
		t.Fatalf("worker collect lead-done exit=%d stderr=%s", code, h.stderr.String())
	}
	if !slices.Equal(closedTabs, []string{"w1:t2"}) {
		t.Fatalf("collect closed=%v, want [w1:t2]", closedTabs)
	}
	if got := roleState("lead-done"); got != store.RoleClosed {
		t.Fatalf("lead-done state=%q after collect, want closed", got)
	}
}
