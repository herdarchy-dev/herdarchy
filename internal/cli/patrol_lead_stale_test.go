package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestPatrolLeadStaleUsesCurrentSessionAge(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(strings.Replace(soloConfig, `machine_id = "local"`, `machine_id = "test-machine"`, 1))
	h.init("solo")
	seed := store.Seed{Target: "solo", MachineID: "test-machine"}
	// do applies one "AGE verb role [arg]" operation, dated AGE before clock.
	do := func(op string) {
		t.Helper()
		f := append(strings.Fields(op), "")
		age, _ := time.ParseDuration(f[0])
		verb, role, arg, at := f[1], f[2], f[3], clock.Add(-age)
		tier, _, _ := strings.Cut(role, "-")
		rec := store.RoleRecord{Role: role, ParentRole: store.Meta, Tier: tier, Machine: "local", PaneID: arg, AgentKind: "agy"}
		err := store.Write(context.Background(), h.storeRoot(), seed, at, func(tx *store.Tx) (err error) {
			switch verb {
			case "spawn":
				_, err = tx.RegisterRole(rec)
			case "adopt":
				_, err = tx.AdoptRole(rec)
			case "move":
				_, err = tx.MoveRole(role, arg, "test", "test:tab", "")
			case "collect":
				_, err = tx.CollectRole(role, true, true)
			case "handoff":
				_, prepared := tx.PrepareHandoff(arg, role, "", "agy", "")
				_, staged := tx.StageHandoff(arg, arg)
				_, committed := tx.CommitHandoff(arg, "test:tab", "test", "")
				err = errors.Join(prepared, staged, committed)
			}
			return err
		})
		if verb == "rename" {
			err = store.RenameRole(context.Background(), h.storeRoot(), seed, at, role, arg)
		}
		if err != nil {
			t.Fatalf("%s: %v", op, err)
		}
	}
	var agents, want []string
	for _, tc := range []struct {
		role, pane string
		stale      bool
		ops        string
	}{
		{"lead-rechained", "p18", true, "240h spawn lead-f p16; 4h handoff lead-f p17; 4h collect lead-f; 240h spawn lead-g p18; 3h rename lead-g lead-f; 2h rename lead-f lead-rechained"},
		{"lead-reused", "p15", true, "240h spawn lead-reused p13; 3h handoff lead-reused p14; 3h collect lead-reused; 240h spawn lead-e p15; 2h rename lead-e lead-reused"},
		{"lead-threshold", "p1", true, "72h spawn lead-threshold p1; 24h adopt lead-threshold p1"},
		{"lead-young", "p2", false, "71h spawn lead-young p2"},
		{"lead-readopted", "p4", false, "240h spawn lead-readopted p3; 48h collect lead-readopted; 24h adopt lead-readopted p4"},
		{"lead-moved", "p7", false, "240h spawn lead-a p5; 48h handoff lead-a p6; 30h rename lead-a lead-moved; 1h move lead-moved p7"},
		{"lead-chain", "p10", false, "240h spawn lead-b p8; 48h handoff lead-b p9; 40h rename lead-b lead-c; 30h rename lead-c lead-chain; 1h move lead-chain p10"},
		{"lead-back", "p12", false, "240h spawn lead-back p11; 48h handoff lead-back p12; 40h rename lead-back lead-d; 30h rename lead-d lead-back"},
		{"lead-collected", "p19", false, "240h spawn lead-collected p19; 1h collect lead-collected"},
		{"worker-old", "p20", false, "240h spawn worker-old p20; 48h collect worker-old; 24h adopt worker-old p20"},
	} {
		for op := range strings.SplitSeq(tc.ops, "; ") {
			do(op)
		}
		agents = append(agents, fmt.Sprintf(`{"name":%q,"agent":"agy","pane_id":%q,"agent_status":"idle"}`, tc.role, tc.pane))
		if tc.stale { // listed in name order
			want = append(want, tc.role)
		}
	}
	do("240h spawn lead-gone p21")
	if got := h.rows(`SELECT created_at FROM roles WHERE role='worker-old'`); got[0] != store.Stamp(clock.Add(-240*time.Hour)) {
		t.Fatalf("worker re-adoption changed created_at to %v", got)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "agent list" {
			return []byte(`{"result":{"agents":[` + strings.Join(agents, ",") + `]}}`), nil
		}
		return nil, nil
	}
	for pass := range 2 {
		h.at = clock.Add(time.Duration(pass) * time.Minute)
		if h.run("patrol", "--local-only", "--json") != ExitOK {
			t.Fatalf("patrol exit with stderr %s", h.stderr.String())
		}
		var report remotePatrolReport
		if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, issue := range report.Issues {
			if issue.Kind == "lead_stale" {
				got = append(got, issue.Subject)
				if !strings.Contains(issue.Detail, "consider a handoff or re-spawn") {
					t.Errorf("detail = %q", issue.Detail)
				}
			}
		}
		if slices.Sort(got); !slices.Equal(got, want) {
			t.Fatalf("pass %d: lead_stale = %v, want %v", pass, got, want)
		}
		if n := h.rows(`SELECT count(*) FROM messages m JOIN patrol_notices n ON n.message_id=m.message_id WHERE n.kind='lead_stale' AND m.recipient='meta'`); n[0] != fmt.Sprint(len(want)) {
			t.Fatalf("pass %d: Meta notices = %v, want %d", pass, n, len(want))
		}
	}
}
