package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestCleanupKeepsUnmessagedWorkerUntilForceOrCollect(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")

	seed := store.Seed{Target: "solo", MachineID: "local"}
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now().Add(-30*time.Minute), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{
			Role: "w-adopted-idle", ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: "w1:p2", TabID: "w1:t2", AgentKind: "codex",
		}); err != nil {
			return err
		}
		if _, err := tx.RegisterRole(store.RoleRecord{
			Role: "w-unmessaged-done", ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: "w1:p3", TabID: "w1:t3", AgentKind: "codex",
		}); err != nil {
			return err
		}
		if _, err := tx.RegisterRole(store.RoleRecord{
			Role: "w-messaged-done", ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: "w1:p4", TabID: "w1:t4", AgentKind: "codex",
		}); err != nil {
			return err
		}
		if _, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "mail-hook-start", Role: "w-adopted-idle", Decision: "allow", CreatedAt: h.now(),
		}); err != nil {
			return err
		}
		_, err := tx.Send(store.Message{From: store.Meta, To: "w-messaged-done", Kind: store.KindNote, Body: "task assigned"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	open := map[string]bool{"w1:t2": true, "w1:t3": true, "w1:t4": true}
	var closedTabs []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "agent list":
				list := []string{`{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"}`}
				if open["w1:t2"] {
					list = append(list, `{"name":"w-adopted-idle","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"idle"}`)
				}
				if open["w1:t3"] {
					list = append(list, `{"name":"w-unmessaged-done","agent":"codex","pane_id":"w1:p3","tab_id":"w1:t3","agent_status":"done"}`)
				}
				if open["w1:t4"] {
					list = append(list, `{"name":"w-messaged-done","agent":"codex","pane_id":"w1:p4","tab_id":"w1:t4","agent_status":"done"}`)
				}
				return []byte(`{"result":{"agents":[` + strings.Join(list, ",") + `]}}`), nil
			case "pane list":
				return []byte(`{"result":{"panes":[]}}`), nil
			case "tab close":
				tid := args[len(args)-1]
				open[tid] = false
				closedTabs = append(closedTabs, tid)
				return []byte(`{"result":{"ok":true}}`), nil
			}
		}
		return nil, errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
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

	// 1. Dry run marks unmessaged workers high risk and not applied.
	code, doc := h.result("cleanup", "--dry-run", "--json")
	if code != ExitOK {
		t.Fatalf("cleanup --dry-run exit=%d doc=%v", code, doc)
	}
	byRole := map[string]map[string]any{}
	for _, raw := range doc["data"].(map[string]any)["items"].([]any) {
		it := raw.(map[string]any)
		byRole[it["role"].(string)] = it
	}
	for _, role := range []string{"w-adopted-idle", "w-unmessaged-done"} {
		it := byRole[role]
		if it == nil || it["risk"] != RiskHigh || it["applied"] != false || !strings.Contains(it["reason"].(string), "never received a message") {
			t.Fatalf("%s dry-run item=%v, want high risk unapplied unmessaged reason", role, it)
		}
	}
	if byRole["w-messaged-done"]["risk"] != RiskLow {
		t.Fatalf("w-messaged-done item=%v, want low risk", byRole["w-messaged-done"])
	}

	// 2. Patrol skips healthy unmessaged workers while reporting w-messaged-done
	// and unmessaged enforcer_down w-unmessaged-done.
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
	if !slices.Equal(leftovers, []string{"w-messaged-done", "w-unmessaged-done"}) {
		t.Fatalf("patrol leftover_tab=%v, want [w-messaged-done w-unmessaged-done]", leftovers)
	}

	// 3. mail sweep --auto-cleanup closes only w-messaged-done.
	if code := h.run("mail", "sweep", "--auto-cleanup"); code != ExitOK {
		t.Fatalf("mail sweep --auto-cleanup exit=%d stderr=%s", code, h.stderr.String())
	}
	if !slices.Equal(closedTabs, []string{"w1:t4"}) {
		t.Fatalf("auto-cleanup closed=%v, want [w1:t4]", closedTabs)
	}
	for _, role := range []string{"w-adopted-idle", "w-unmessaged-done"} {
		if got := roleState(role); got != store.RoleActive {
			t.Fatalf("%s state=%q after auto-cleanup, want active", role, got)
		}
	}

	// 4. Bare cleanup --apply still keeps both unmessaged workers.
	closedTabs = nil
	if code, doc := h.result("cleanup", "--apply"); code != ExitOK {
		t.Fatalf("cleanup --apply exit=%d doc=%v", code, doc)
	}
	if len(closedTabs) != 0 {
		t.Fatalf("cleanup --apply closed=%v, want none", closedTabs)
	}

	// 5. Explicit worker collect closes w-adopted-idle.
	if code := h.run("worker", "collect", "w-adopted-idle"); code != ExitOK {
		t.Fatalf("worker collect w-adopted-idle exit=%d stderr=%s", code, h.stderr.String())
	}
	if !slices.Equal(closedTabs, []string{"w1:t2"}) || roleState("w-adopted-idle") != store.RoleClosed {
		t.Fatalf("collect closed=%v state=%q, want [w1:t2] closed", closedTabs, roleState("w-adopted-idle"))
	}

	// 6. cleanup --apply --force closes the remaining unmessaged worker.
	closedTabs = nil
	if code, doc := h.result("cleanup", "--apply", "--force"); code != ExitOK {
		t.Fatalf("cleanup --apply --force exit=%d doc=%v", code, doc)
	}
	if !slices.Equal(closedTabs, []string{"w1:t3"}) || roleState("w-unmessaged-done") != store.RoleClosed {
		t.Fatalf("force cleanup closed=%v state=%q, want [w1:t3] closed", closedTabs, roleState("w-unmessaged-done"))
	}
}

func TestCleanupKeepsUnmessagedWorkerDirtyWorktreeEvenWithForce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")

	wt := filepath.Join(t.TempDir(), "wt")
	if err := os.MkdirAll(wt, 0o755); err != nil {
		t.Fatal(err)
	}
	seed := store.Seed{Target: "solo", MachineID: "local"}
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now().Add(-30*time.Minute), func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{
			Role: "w-dirty-unmessaged", ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: "w1:p2", TabID: "w1:t2", WorkspaceID: "w2",
			WorktreePath: wt, RepoRoot: filepath.Dir(wt), AgentKind: "codex",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var closedPanes []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "agent list":
				return []byte(`{"result":{"agents":[` +
					`{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"},` +
					`{"name":"w-dirty-unmessaged","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"done"}]}}`), nil
			case "pane list":
				return []byte(`{"result":{"panes":[]}}`), nil
			case "pane close":
				closedPanes = append(closedPanes, args[len(args)-1])
				return []byte(`{"result":{"type":"ok"}}`), nil
			}
		}
		if name == "git" {
			return []byte(" M file.txt\n"), nil
		}
		return nil, errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	}

	code, doc := h.result("cleanup", "--apply", "--force", "--json")
	if code != ExitOK {
		t.Fatalf("cleanup --apply --force exit=%d doc=%v", code, doc)
	}
	items := doc["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("items=%v, want 1", items)
	}
	it := items[0].(map[string]any)
	if it["risk"] != RiskHigh || it["action"] != "close_pane_keep_worktree" || it["applied"] != true ||
		!slices.Equal(closedPanes, []string{"w1:p2"}) {
		t.Fatalf("dirty unmessaged item=%v closed_panes=%v, want applied pane-only close", it, closedPanes)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Fatalf("dirty worktree was not preserved: %v", err)
	}
}
