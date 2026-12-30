package store_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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
	t.Helper()
	if err := store.Write(ctx, root, seed, now, fn); err != nil {
		t.Fatal(err)
	}
}
func requirePolicy(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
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
		{store.OverrideMaxConcurrentPrefix + "claude", "0", time.Second},
		{store.OverrideMaxConcurrentPrefix + "agy", "1", 500 * time.Millisecond},
		{store.OverrideMaxConcurrentPrefix + "profile:profile-a", "2", time.Hour},
	}
	invalid := []struct {
		key, value string
		exp        time.Time
	}{
		{"unknown", "codex", now.Add(time.Hour)}, {store.OverrideWorkerKind, "other", now.Add(time.Hour)},
		{store.OverrideMaxConcurrentPrefix + "codex", "-1", now.Add(time.Hour)}, {store.OverrideMaxConcurrentPrefix + "agy", "1", now},
		{store.OverrideMaxConcurrentPrefix + "profile:", "1", now.Add(time.Hour)},
		{store.OverrideMaxConcurrentPrefix + "profile:profile/a", "1", now.Add(time.Hour)},
		{store.OverrideMaxConcurrentPrefix + "profile:" + strings.Repeat("a", 65), "1", now.Add(time.Hour)},
		{store.OverrideMaxConcurrentPrefix + "profile:profile-a", "-1", now.Add(time.Hour)},
		{store.OverrideMaxConcurrentPrefix + "claude", "99999999999999999999", now.Add(time.Hour)},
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
	policyWrite(t, ctx, root, seed, now.Add(1500*time.Millisecond), func(tx *store.Tx) error {
		active, err := tx.ActivePolicyOverrides(now)
		requirePolicy(t, err == nil && len(active) == 5, "active before fractional expiry = %d, %v", len(active), err)
		active, err = tx.ActivePolicyOverrides(now.Add(1500 * time.Millisecond))
		requirePolicy(t, err == nil && len(active) == 3, "active after whole-second expiry = %d, %v", len(active), err)
		expired, err := tx.ClearExpiredPolicyOverrides(now.Add(1500*time.Millisecond), "sweeper-test")
		requirePolicy(t, err == nil && len(expired) == 2, "expired = %+v, %v", expired, err)
		events, err := tx.ListPolicyOverrideEvents(20)
		requirePolicy(t, err == nil && len(events) == 7 && events[0].Action == "expired" && events[0].Actor == "sweeper-test", "events = %+v, %v", events, err)
		return nil
	})
}

func TestPolicyOverrideClearAndAppendOnlyLedger(t *testing.T) {
	ctx, root, seed, now := policyFixture(t)
	policyWrite(t, ctx, root, seed, now, func(tx *store.Tx) error {
		for _, k := range []string{store.OverrideWorkerKind, store.OverrideReviewBackend} {
			if _, err := tx.SetPolicyOverride(k, "codex", now.Add(time.Hour), "", "test"); err != nil {
				return err
			}
		}
		ok, err := tx.ClearPolicyOverride(store.OverrideWorkerKind, "one", "clearer")
		requirePolicy(t, err == nil && ok, "clear = %v, %v", ok, err)
		n, err := tx.ClearAllPolicyOverrides("all", "clearer")
		requirePolicy(t, err == nil && n == 1, "clear all = %d, %v", n, err)
		return nil
	})
	got := storetest.Rows(t, root, `SELECT action||'|'||count(*) FROM policy_override_events GROUP BY action ORDER BY action`)
	requirePolicy(t, len(got) == 2 && got[0] == "clear|2" && got[1] == "set|2", "event totals = %v", got)
	for _, q := range []string{`UPDATE policy_override_events SET reason='changed'`, `DELETE FROM policy_override_events`} {
		if err := storetest.TryExec(root, q); err == nil {
			t.Errorf("append-only ledger accepted %q", q)
		}
	}
}

func TestPolicyOverrideSchemaChecksAndLocalWorkerCount(t *testing.T) {
	ctx, root, _, _ := policyFixture(t)
	for _, v := range []string{"'unknown','x'", "'worker_kind','bad'", "'max_concurrent:codex','-1'", "'max_concurrent:profile:','1'", "'max_concurrent:profile:bad/name','1'", "'max_concurrent:profile:" + strings.Repeat("a", 65) + "','1'"} {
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
		 ('worker-remote','meta','worker','machine-remote','claude','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z'),
		 ('worker-profile','meta','worker','local','claude','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
	storetest.Exec(t, root, `UPDATE roles SET spawn_profile='profile-a' WHERE role='worker-profile'`)
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		n, err := s.ActiveLocalWorkerCountByKind("claude")
		if err != nil {
			return err
		}
		requirePolicy(t, n == 3, "count = %d, want 3", n)
		profiles, err := s.ActiveLocalRoleCountBySpawnProfile("profile-a")
		if err != nil {
			return err
		}
		requirePolicy(t, profiles == 1, "profile count = %d, want 1", profiles)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStoreMigrateV20ToV21PreservesPolicyRows(t *testing.T) {
	ctx, root, seed, now := policyFixture(t)
	policyWrite(t, ctx, root, seed, now, func(tx *store.Tx) error {
		if _, err := tx.SetPolicyOverride(store.OverrideMaxConcurrentPrefix+"codex", "2", now.Add(time.Hour), "keep", "worker-test"); err != nil {
			return err
		}
		_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-old", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", AgentKind: "codex"})
		return err
	})
	storetest.Exec(t, root,
		`ALTER TABLE roles DROP COLUMN spawn_profile`,
		`DELETE FROM goose_db_version WHERE version_id>=21`)
	result, err := store.Migrate(ctx, root, seed, now.Add(time.Minute))
	requirePolicy(t, err == nil && result.FromVersion == 20 && result.ToVersion == store.SchemaVersion && !result.AlreadyUp, "migration = %+v, %v", result, err)
	info, err := os.Stat(result.BackupPath)
	requirePolicy(t, err == nil && info.Mode().Perm() == 0o600, "backup = %v, %v", info, err)
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		active, err := s.ActivePolicyOverrides(now)
		requirePolicy(t, err == nil && len(active) == 1 && active[0].Key == store.OverrideMaxConcurrentPrefix+"codex", "preserved overrides = %+v, %v", active, err)
		events, err := s.ListPolicyOverrideEvents(10)
		requirePolicy(t, err == nil && len(events) == 1 && events[0].Key == store.OverrideMaxConcurrentPrefix+"codex", "preserved events = %+v, %v", events, err)
		role, ok, err := s.Role("worker-old")
		requirePolicy(t, err == nil && ok && role.SpawnProfile == "", "migrated role = %+v, found=%v, %v", role, ok, err)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := storetest.TryExec(root, `UPDATE policy_override_events SET reason='changed'`); err == nil {
		t.Fatal("migration did not restore the append-only event trigger")
	}
}

func TestStoreMigrateV18PolicyOverridesBackupAndPreservesRows(t *testing.T) {
	ctx, root, seed, now := policyFixture(t)
	policyWrite(t, ctx, root, seed, now, func(tx *store.Tx) error {
		_, err := tx.RecordDecision(store.DecisionRecord{DecisionKey: "keep:row", Kind: store.DecisionRuling, Answer: "preserved"})
		return err
	})
	storetest.Exec(t, root, storetest.UndoV20, `DROP TABLE policy_override_events`, `DROP TABLE policy_overrides`, `DELETE FROM goose_db_version WHERE version_id>=19`)
	result, err := store.Migrate(ctx, root, seed, now.Add(time.Minute))
	requirePolicy(t, err == nil && result.FromVersion == 18 && result.ToVersion == store.SchemaVersion && !result.AlreadyUp, "migration = %+v, %v", result, err)
	info, err := os.Stat(result.BackupPath)
	requirePolicy(t, err == nil && info.Mode().Perm() == 0o600, "backup = %v, %v", info, err)
	got := storetest.Rows(t, root, `SELECT answer FROM decisions WHERE decision_key='keep:row'`)
	requirePolicy(t, len(got) == 1 && got[0] == "preserved", "preserved decision = %v", got)
}
