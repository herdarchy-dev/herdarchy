package store_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func policyFixture(t *testing.T) (context.Context, string, store.Seed, time.Time) {
	t.Helper()
	ctx, root, seed := context.Background(), filepath.Join(storetest.Root(t), "state"), store.Seed{Target: "test", MachineID: "test-machine"}
	storetest.InitReal(t, root, seed)
	return ctx, root, seed, time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
}
func policyWrite(t *testing.T, ctx context.Context, root string, seed store.Seed, now time.Time, fn func(*store.Tx) error) {
	if err := store.Write(ctx, root, seed, now, fn); err != nil {
		t.Fatal(err)
	}
}
func requirePolicy(t *testing.T, ok bool, format string, args ...any) {
	if !ok {
		t.Fatalf(format, args...)
	}
}

func TestPolicyOverrideSetValidationExpiryAndEvents(t *testing.T) {
	ctx, root, seed, now := policyFixture(t)
	valid := []struct {
		key, value string
		ttl        time.Duration
	}{
		{store.OverrideWorkerKind, "codex", time.Hour}, {store.OverrideReviewBackend, "claude", time.Hour},
		{store.OverrideMaxConcurrentPrefix + "claude", "0", time.Hour}, {store.OverrideMaxConcurrentPrefix + "codex", "4", time.Hour},
		{store.OverrideMaxConcurrentPrefix + "agy", "1", time.Second},
	}
	invalid := []struct {
		key, value string
		exp        time.Time
	}{
		{"unknown", "codex", now.Add(time.Hour)}, {store.OverrideWorkerKind, "other", now.Add(time.Hour)},
		{store.OverrideReviewBackend, "other", now.Add(time.Hour)}, {store.OverrideMaxConcurrentPrefix + "claude", "-1", now.Add(time.Hour)},
		{store.OverrideMaxConcurrentPrefix + "codex", "1.2", now.Add(time.Hour)}, {store.OverrideMaxConcurrentPrefix + "agy", "1", now},
		{store.OverrideWorkerKind, "claude", now.Add(store.MaxPolicyOverrideTTL + time.Nanosecond)},
	}
	policyWrite(t, ctx, root, seed, now, func(tx *store.Tx) error {
		for _, v := range valid {
			if _, err := tx.SetPolicyOverride(v.key, v.value, now.Add(v.ttl), "test reason", "worker-test"); err != nil {
				return err
			}
		}
		for _, v := range invalid {
			if _, err := tx.SetPolicyOverride(v.key, v.value, v.exp, "", "test"); err == nil {
				t.Errorf("accepted %s=%q", v.key, v.value)
			}
		}
		return nil
	})
	policyWrite(t, ctx, root, seed, now.Add(time.Second), func(tx *store.Tx) error {
		active, err := tx.ActivePolicyOverrides(now.Add(time.Second))
		requirePolicy(t, err == nil && len(active) == 4, "active at expiry = %d, %v", len(active), err)
		expired, err := tx.ClearExpiredPolicyOverrides(now.Add(time.Second), "sweeper-test")
		requirePolicy(t, err == nil && len(expired) == 1 && expired[0].Key == store.OverrideMaxConcurrentPrefix+"agy", "expired = %+v, %v", expired, err)
		return nil
	})
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		events, err := s.ListPolicyOverrideEvents(20)
		if err != nil {
			return err
		}
		requirePolicy(t, len(events) == 6 && events[0].Action == "expired" && events[0].Actor == "sweeper-test", "events = %+v", events)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyOverrideClearAndAppendOnlyLedger(t *testing.T) {
	ctx, root, seed, now := policyFixture(t)
	policyWrite(t, ctx, root, seed, now, func(tx *store.Tx) error {
		for _, k := range []string{store.OverrideWorkerKind, store.OverrideReviewBackend, store.OverrideMaxConcurrentPrefix + "codex"} {
			v := "codex"
			if k == store.OverrideMaxConcurrentPrefix+"codex" {
				v = "2"
			}
			if _, err := tx.SetPolicyOverride(k, v, now.Add(time.Hour), "", "test"); err != nil {
				return err
			}
		}
		ok, err := tx.ClearPolicyOverride(store.OverrideWorkerKind, "one", "clearer")
		requirePolicy(t, err == nil && ok, "clear = %v, %v", ok, err)
		n, err := tx.ClearAllPolicyOverrides("all", "clearer")
		requirePolicy(t, err == nil && n == 2, "clear all = %d, %v", n, err)
		return nil
	})
	got := storetest.Rows(t, root, `SELECT action||'|'||count(*) FROM policy_override_events GROUP BY action ORDER BY action`)
	requirePolicy(t, len(got) == 2 && got[0] == "clear|3" && got[1] == "set|3", "event totals = %v", got)
	for _, q := range []string{`UPDATE policy_override_events SET reason='changed'`, `DELETE FROM policy_override_events`} {
		if err := storetest.TryExec(root, q); err == nil {
			t.Errorf("append-only ledger accepted %q", q)
		}
	}
}

func TestPolicyOverrideSchemaChecksAndLocalWorkerCount(t *testing.T) {
	ctx, root, _, _ := policyFixture(t)
	for _, v := range []string{"'unknown','x'", "'worker_kind','bad'", "'max_concurrent:codex','-1'"} {
		q := `INSERT INTO policy_overrides(override_key,value,expires_at,set_by,created_at,updated_at) VALUES(` + v + `,'2026-12-20T13:00:00Z','test','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`
		if err := storetest.TryExec(root, q); err == nil {
			t.Errorf("schema accepted %s", v)
		}
	}
	storetest.Exec(t, root,
		`INSERT INTO roles(role,tier,machine,agent_kind,state,created_at,updated_at) VALUES('meta','meta','local','claude','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,agent_kind,state,created_at,updated_at) VALUES
		 ('lead-test','meta','lead','local','claude','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z'),
		 ('worker-one','meta','worker','test-machine','claude','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z'),
		 ('worker-two','meta','worker','local','claude','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z'),
		 ('worker-closed','meta','worker','local','claude','closed','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z'),
		 ('worker-remote','meta','worker','machine-remote','claude','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		n, err := s.ActiveLocalWorkerCountByKind("claude")
		if err == nil {
			requirePolicy(t, n == 2, "count = %d, want 2", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStoreMigrateV18PolicyOverridesBackupAndPreservesRows(t *testing.T) {
	ctx, root, seed, now := policyFixture(t)
	policyWrite(t, ctx, root, seed, now, func(tx *store.Tx) error {
		_, err := tx.RecordDecision(store.DecisionRecord{DecisionKey: "keep:row", Kind: store.DecisionRuling, Answer: "preserved"})
		return err
	})
	storetest.Exec(t, root, `DROP TABLE policy_override_events`, `DROP TABLE policy_overrides`, `DELETE FROM goose_db_version WHERE version_id=19`)
	result, err := store.Migrate(ctx, root, seed, now.Add(time.Minute))
	requirePolicy(t, err == nil && result.FromVersion == 18 && result.ToVersion == 19 && !result.AlreadyUp, "migration = %+v, %v", result, err)
	info, err := os.Stat(result.BackupPath)
	requirePolicy(t, err == nil && info.Mode().Perm() == 0o600, "backup = %v, %v", info, err)
	got := storetest.Rows(t, root, `SELECT answer FROM decisions WHERE decision_key='keep:row'`)
	requirePolicy(t, len(got) == 1 && got[0] == "preserved", "preserved decision = %v", got)
}
