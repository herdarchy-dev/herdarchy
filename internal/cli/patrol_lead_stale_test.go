package cli

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestPatrolLeadStaleUsesLiveRolesAndHandoffAge(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(strings.Replace(soloConfig, `machine_id = "local"`, `machine_id = "test-machine"`, 1))
	h.init("solo")
	seed := store.Seed{Target: "solo", MachineID: "test-machine"}
	write := func(at time.Time, fn func(*store.Tx) error) {
		h.at = at
		if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), fn); err != nil {
			t.Fatal(err)
		}
	}
	write(clock.Add(-10*24*time.Hour), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "test:p-meta", AgentKind: "codex"}); err != nil {
			return err
		}
		for _, role := range []store.RoleRecord{
			{Role: "lead-handoff", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-handoff", AgentKind: "agy"},
			{Role: "lead-target", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-target-old", AgentKind: "agy"},
			{Role: "lead-closed", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-closed", AgentKind: "agy"},
			{Role: "lead-gone", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-gone", AgentKind: "agy"},
			{Role: "lead-adopted", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-adopt-old", AgentKind: "agy"},
			{Role: "worker-codex-old", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "test:p-worker", AgentKind: "codex"},
		} {
			if _, err := tx.RegisterRole(role); err != nil {
				return err
			}
		}
		for role, closed := range map[string]bool{"lead-closed": true, "lead-gone": false, "lead-adopted": true} {
			if _, err := tx.CollectRole(role, closed, true); err != nil {
				return err
			}
		}
		return nil
	})
	register := func(at time.Time, role store.RoleRecord) {
		write(at, func(tx *store.Tx) error { _, err := tx.RegisterRole(role); return err })
	}
	register(clock.Add(-72*time.Hour), store.RoleRecord{Role: "lead-stale", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-stale", AgentKind: "agy"})
	register(clock.Add(-71*time.Hour), store.RoleRecord{Role: "lead-young", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-young", AgentKind: "agy"})
	bind := func(tx *store.Tx, id, role, from, to string) error {
		if _, err := tx.PrepareHandoff(id, role, from, "agy", ""); err != nil {
			return err
		}
		if _, err := tx.StageHandoff(id, to); err != nil {
			return err
		}
		_, err := tx.CommitHandoff(id, "test:tab", "test", "")
		return err
	}
	write(clock.Add(-48*time.Hour), func(tx *store.Tx) error {
		return bind(tx, "handoff-fixture", "lead-handoff", "test:p-handoff", "test:p-new")
	})
	write(clock.Add(-time.Hour), func(tx *store.Tx) error {
		if err := bind(tx, "target-history", "lead-target", "test:p-target-old", "test:p-target-new"); err != nil {
			return err
		}
		_, err := tx.CollectRole("lead-target", true, true)
		return err
	})
	write(clock.Add(-24*time.Hour), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: "lead-stale", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-stale", AgentKind: "agy"}); err != nil {
			return err
		}
		_, err := tx.AdoptRole(store.RoleRecord{Role: "lead-adopted", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-adopt-new", AgentKind: "agy"})
		return err
	})
	if err := store.RenameRole(context.Background(), h.storeRoot(), seed, clock.Add(-30*time.Minute), "lead-handoff", "lead-fresh"); err != nil {
		t.Fatal(err)
	}
	if err := store.RenameRole(context.Background(), h.storeRoot(), seed, clock.Add(-30*time.Minute), "lead-stale", "lead-target"); err != nil {
		t.Fatal(err)
	}
	h.at = clock
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "agent list" {
			return []byte(`{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"test:p-meta","agent_status":"idle"},{"name":"lead-target","agent":"agy","pane_id":"test:p-stale","agent_status":"idle"},{"name":"lead-fresh","agent":"agy","pane_id":"test:p-new","agent_status":"idle"},{"name":"lead-young","agent":"agy","pane_id":"test:p-young","agent_status":"idle"},{"name":"lead-closed","agent":"agy","pane_id":"test:p-closed","agent_status":"idle"},{"name":"lead-adopted","agent":"agy","pane_id":"test:p-adopt-new","agent_status":"idle"},{"name":"worker-codex-old","agent":"codex","pane_id":"test:p-worker","agent_status":"idle"}]}}`), nil
		}
		return nil, nil
	}
	run := func() remotePatrolReport {
		t.Helper()
		if h.run("patrol", "--local-only", "--json") != ExitOK {
			t.Fatalf("patrol exit with stderr %s", h.stderr.String())
		}
		var report remotePatrolReport
		if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	first := run()
	var stale []patrolIssue
	for _, issue := range first.Issues {
		if issue.Kind == "lead_stale" {
			stale = append(stale, issue)
		}
	}
	if len(stale) != 1 || stale[0].Subject != "lead-target" || !strings.Contains(stale[0].Detail, "session age=3d 0h") || !strings.Contains(stale[0].Detail, "handoff or re-spawn") {
		t.Fatalf("lead_stale findings = %+v", stale)
	}
	write(clock.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{Role: "lead-target", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "test:p-stale", AgentKind: "agy"})
		return err
	})
	second := run()
	if second.MetaNotified != 0 || !strings.Contains(h.stdout.String(), `"kind":"lead_stale"`) {
		t.Fatalf("repeat patrol report = %+v, want the same open finding and no new notice", second)
	}
	if got := h.rows(`SELECT count(*) FROM messages m JOIN patrol_notices n ON n.message_id=m.message_id WHERE n.kind='lead_stale' AND n.subject='lead-target' AND m.recipient='meta'`); len(got) != 1 || got[0] != "1" {
		t.Fatalf("lead_stale Meta notices = %v, want one", got)
	}
}
