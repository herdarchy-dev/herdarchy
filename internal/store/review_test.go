package store_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestReviewsRecordRejectSupersedesAcceptAndList(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := filepath.Join(realTempDir(t), "state")
	seed := store.Seed{Target: "local", MachineID: "local"}
	storetest.Init(t, root, seed)
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	// 1. Record ACCEPT for (repo, head1).
	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		rec, err := tx.RecordReview(store.ReviewRecord{
			GitCommonDir:        "/repos/app/.git",
			Branch:              "feat/x",
			BaseSHA:             "aaaa1111",
			HeadSHA:             "bbbb2222",
			PRBodyHash:          "sha256:body1",
			Backend:             "agy",
			Model:               "test-model",
			Verdict:             store.VerdictAccept,
			DeletionOpportunity: "None",
			CriteriaHash:        "sha256:crit1",
		})
		if err != nil {
			return err
		}
		if rec.ReviewID == "" {
			t.Fatal("expected generated review_id")
		}
		ok, latest, err := tx.HasAcceptedReview("/repos/app/.git", "bbbb2222")
		if err != nil || !ok || latest.Verdict != store.VerdictAccept {
			t.Fatalf("expected ACCEPT review, got ok=%v latest=%+v err=%v", ok, latest, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 2. A newer REJECT on the exact same (repo, head1) supersedes the earlier ACCEPT.
	if err := store.Write(ctx, root, seed, base.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.RecordReview(store.ReviewRecord{
			GitCommonDir:        "/repos/app/.git",
			Branch:              "feat/x",
			BaseSHA:             "aaaa1111",
			HeadSHA:             "bbbb2222",
			Backend:             "codex",
			Verdict:             store.VerdictReject,
			DeletionOpportunity: "Drop unused helper foo()",
			Findings: []store.ReviewFinding{
				{Severity: "blocker", Location: "foo.go:10", Impact: "leak", Evidence: "internal host"},
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		ok, latest, err := s.HasAcceptedReview("/repos/app/.git", "bbbb2222")
		if err != nil {
			return err
		}
		if ok || latest.Verdict != store.VerdictReject {
			t.Fatalf("expected newer REJECT to invalidate earlier ACCEPT, got ok=%v verdict=%s", ok, latest.Verdict)
		}
		if len(latest.Findings) != 1 || latest.Findings[0].Severity != "blocker" {
			t.Fatalf("expected 1 blocker finding, got %+v", latest.Findings)
		}
		list, err := s.ListReviews("/repos/app/.git", "bbbb2222", 10)
		if err != nil {
			return err
		}
		if len(list) != 2 {
			t.Fatalf("expected 2 review rows, got %d", len(list))
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStoreMigratePreservesDataAndCreatesBackup(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := filepath.Join(realTempDir(t), "state")
	seed := store.Seed{Target: "local", MachineID: "local"}
	storetest.InitReal(t, root, seed)
	base := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

	// Write a decision so we verify data survives migration.
	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		_, err := tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "keep:me",
			Kind:        store.DecisionRuling,
			Answer:      "preserved",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	storetest.Exec(t, root, storetest.UndoV20,
		`DELETE FROM goose_db_version WHERE version_id >= 13`,
		`DROP TABLE policy_override_events`,
		`DROP TABLE policy_overrides`,
		`DROP TRIGGER messages_role_rename`,
		`DROP TRIGGER messages_fixed_fields`,
		`CREATE TRIGGER messages_fixed_fields BEFORE UPDATE OF seq,message_id,sender,recipient,kind,re,body,wakes,sent_at,task_id ON messages BEGIN SELECT RAISE(ABORT,'only the state and due time of a message change'); END`,
		`DROP TABLE role_renames`,
		`ALTER TABLE roles DROP COLUMN project`,
		`ALTER TABLE roles DROP COLUMN paused_until`,
		`ALTER TABLE roles DROP COLUMN pause_reason`,
		`ALTER TABLE role_turns DROP COLUMN retry_after`,
		`ALTER TABLE role_turns DROP COLUMN retry_count`,
		`DROP TABLE dep_edges`,
		`DROP TABLE dep_observations`)

	// Read must refuse schema 12 until the explicit migration runs.
	var se *store.Error
	err := store.Read(ctx, root, func(*store.Snapshot) error { return nil })
	if !errors.As(err, &se) || se.Code != store.CodeSchemaUnsupported {
		t.Fatalf("expected CodeSchemaUnsupported on schema 12, got %v", err)
	}

	res, err := store.Migrate(ctx, root, seed, base.Add(time.Minute))
	if err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	if res.FromVersion != 12 || res.ToVersion != store.SchemaVersion || res.AlreadyUp {
		t.Fatalf("unexpected MigrateResult: %+v", res)
	}
	fi, err := os.Stat(res.BackupPath)
	if err != nil {
		t.Fatalf("backup missing: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("backup mode = %#o, want 0600", fi.Mode().Perm())
	}

	// Migrated store preserves existing rows and accepts new v9 reviews.
	if err := store.Write(ctx, root, seed, base.Add(2*time.Minute), func(tx *store.Tx) error {
		dec, found, err := tx.GetDecision("keep:me")
		if err != nil || !found || dec.Answer != "preserved" {
			t.Fatalf("decision lost during migration: found=%v dec=%+v err=%v", found, dec, err)
		}
		_, err = tx.RecordReview(store.ReviewRecord{
			GitCommonDir: "/repo/.git",
			HeadSHA:      "11112222",
			Backend:      "agy",
			Verdict:      store.VerdictAccept,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Second Migrate call is idempotent.
	res2, err := store.Migrate(ctx, root, seed, base.Add(3*time.Minute))
	if err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	if !res2.AlreadyUp || res2.BackupPath != "" {
		t.Fatalf("expected AlreadyUp=true on second Migrate, got %+v", res2)
	}
}
