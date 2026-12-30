package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

func TestDepRefs(t *testing.T) {
	for _, s := range []string{"ask:a", "task:t/1", "pr:owner/repo#12", "decision:key", "evidence:id", "evidence:pr:owner/repo#12", "slot:claude", "slot:codex", "slot:agy", "slot:profile:test-prof"} {
		if _, err := ParseDepRef(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"other:x", "slot:", "slot:bad", "slot:profile:", "slot:profile:bad/name", "slot:profile:" + strings.Repeat("a", 65)} {
		if _, err := ParseDepRef(s); err == nil {
			t.Errorf("accepted invalid ref %q", s)
		}
	}
	consumer, _ := ParseDepRef("slot:codex")
	provider, _ := ParseDepRef("ask:missing")
	_, err := (&Tx{}).AddDepEdge(DepEdge{Consumer: consumer, Provider: provider, Condition: "complete", CreatedBy: "test"})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeDepInvalid {
		t.Fatalf("slot consumer error = %v", err)
	}
}

func TestSlotMigration21To22(t *testing.T) {
	db, provider := openAt(t, filepath.Join(t.TempDir(), FileName), 21)
	defer db.Close()
	_, err := db.Exec(`INSERT INTO dep_edges VALUES('keep','ask','ask:one','ask','ask:two','complete','pending',NULL,'test','t','t')`)
	check(t, err)
	_, err = provider.UpTo(context.Background(), 22)
	check(t, err)
	if got := scalar(t, db, `SELECT count(*) FROM dep_edges WHERE edge_id='keep'`); got != 1 {
		t.Fatalf("migration kept %d old edges", got)
	}
	_, err = db.Exec(`INSERT INTO dep_edges VALUES('slot','ask','ask:one','slot','slot:codex','complete','pending',NULL,'test','t','t')`)
	check(t, err)
	if _, err := db.Exec(`INSERT INTO dep_edges VALUES('bad','slot','slot:codex','ask','ask:two','complete','pending',NULL,'test','t','t')`); err == nil {
		t.Fatal("schema accepted a slot consumer")
	}
	if got := scalar(t, db, `SELECT count(*) FROM sqlite_master WHERE type='index' AND name='dep_edges_provider'`); got != 1 {
		t.Fatalf("provider index count = %d", got)
	}
}
func TestMigrationAndDepStore(t *testing.T) {
	ctx := context.Background()
	db, p := openAt(t, filepath.Join(t.TempDir(), FileName), 17)
	defer db.Close()
	exec := func(q string, a ...any) {
		t.Helper()
		if _, e := db.Exec(q, a...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO messages(message_id,sender,recipient,kind,task_id,body,wakes,due,state,sent_at)
		VALUES('old','worker','lead','ask','task-1','body',1,'2026-01-02T00:00:00Z','closed','2026-01-01T00:00:00Z')`)
	exec(`INSERT INTO message_events(message_id,state,at,actor) VALUES('old','sent','2026-01-01T00:00:00Z','test')`)
	exec(`INSERT INTO mail_watch(message_id,cause,passes) VALUES('old','blocked',2)`)
	_, err := p.UpTo(ctx, 18)
	check(t, err)
	var task, cause string
	if err = db.QueryRow(`SELECT task_id,(SELECT cause FROM mail_watch) FROM messages WHERE message_id='old'`).Scan(&task, &cause); err != nil || task != "task-1" || cause != "blocked" {
		t.Fatalf("preserved %q %q: %v", task, cause, err)
	}
	exec(`INSERT INTO mail_watch(message_id,cause,passes) VALUES('old','dep_failed',1)`)
	for _, q := range []string{`UPDATE messages SET due_after_sec=30 WHERE message_id='old'`, `UPDATE messages SET sender='renamed' WHERE message_id='old'`, `DELETE FROM messages WHERE message_id='old'`} {
		if _, err = db.Exec(q); err == nil {
			t.Fatalf("trigger missing: %s", q)
		}
	}
	exec(`INSERT INTO messages(message_id,sender,recipient,kind,body,wakes,due,due_after_sec,state,sent_at)
		VALUES('wait','lead','worker','ask','body',1,NULL,30,'waiting','2026-01-01T00:00:00Z')`)
	exec(`INSERT INTO message_events(message_id,state,at,actor) VALUES('wait','waiting','2026-01-01T00:00:00Z','test')`)
	now := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	wtx, err := db.BeginTx(ctx, nil)
	check(t, err)
	tx := &Tx{Snapshot: &Snapshot{ctx: ctx, tx: wtx}, now: now}
	c, _ := ParseDepRef("task:a")
	pRef, _ := ParseDepRef("task:b")
	e, err := tx.AddDepEdge(DepEdge{Consumer: c, Provider: pRef, Condition: "complete", CreatedBy: "worker", BoundFingerprint: "f1"})
	check(t, err)
	listed, err := tx.ListDepEdges()
	if err != nil || len(listed) != 1 || listed[0].BoundFingerprint != "f1" {
		t.Fatalf("edges %v: %v", listed, err)
	}
	c, _ = ParseDepRef("task:b")
	pRef, _ = ParseDepRef("task:a")
	_, err = tx.AddDepEdge(DepEdge{Consumer: c, Provider: pRef, Condition: "complete", CreatedBy: "worker"})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeDepCycle {
		t.Fatalf("cycle = %v", err)
	}
	wtx.Rollback()
	if got := scalar(t, db, `SELECT count(*) FROM dep_edges`); got != 0 {
		t.Fatalf("cycle transaction kept %d edges", got)
	}
	wtx, err = db.BeginTx(ctx, nil)
	check(t, err)
	tx = &Tx{Snapshot: &Snapshot{ctx: ctx, tx: wtx}, now: now}
	c, _ = ParseDepRef("task:a")
	pRef, _ = ParseDepRef("ask:b")
	e, err = tx.AddDepEdge(DepEdge{Consumer: c, Provider: pRef, Condition: "complete", CreatedBy: "worker"})
	check(t, err)
	if ok, err := tx.RemoveDepEdge(e.ID); err != nil || !ok {
		t.Fatalf("remove = %v, %v", ok, err)
	}
	if err = tx.UpsertDepObservation("ask:b", false, "f3", "waiting"); err != nil {
		t.Fatal(err)
	}
	mail, err := tx.Deliver("worker", "test")
	if err != nil || len(mail) != 0 {
		t.Fatalf("deliver = %v, %v", mail, err)
	}
	check(t, wtx.Commit())
	if got := scalar(t, db, `SELECT observed FROM dep_observations WHERE provider_ref='ask:b'`); got != 0 {
		t.Fatalf("observation = %d", got)
	}
	rtx, err := db.BeginTx(ctx, nil)
	check(t, err)
	defer rtx.Rollback()
	s := &Snapshot{ctx: ctx, tx: rtx}
	if m, err := s.NextAsk("worker"); err != nil || m != nil {
		t.Fatalf("next ask = %v, %v", m, err)
	}
	if m, err := s.SweepMessages(); err != nil || len(m) != 0 {
		t.Fatalf("sweep = %v, %v", m, err)
	}
	if n, err := s.OpenAsksCount("worker"); err != nil || n != 1 {
		t.Fatalf("open count = %d, %v", n, err)
	}
	if m, err := s.OpenAsksForRole("worker"); err != nil || len(m) != 1 || m[0].State != StateWaiting {
		t.Fatalf("open asks = %v, %v", m, err)
	}
}
func scalar(t *testing.T, db *sql.DB, q string) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// openAt creates a database at path with the schema of version.
func openAt(t *testing.T, path string, version int64) (*sql.DB, *goose.Provider) {
	t.Helper()
	check(t, os.WriteFile(path, nil, 0o600))
	db, err := sql.Open("sqlite", dsn(path, false))
	check(t, err)
	db.SetMaxOpenConns(1)
	fsys, _ := fs.Sub(migrations, "migrations")
	p, err := goose.NewProvider(goose.DialectSQLite3, db, fsys, goose.WithDisableGlobalRegistry(true))
	check(t, err)
	_, err = p.UpTo(context.Background(), version)
	check(t, err)
	return db, p
}

func TestMigrateV19ToCurrentSchema(t *testing.T) {
	ctx, now, seed := context.Background(), time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Seed{Target: "local", MachineID: "mac"}
	root, err := filepath.EvalSymlinks(t.TempDir())
	check(t, err)
	check(t, os.Chmod(root, 0o700))
	db, _ := openAt(t, filepath.Join(root, FileName), 19)
	check(t, insertSeed(ctx, db, seed, now))
	_, err = db.Exec(`INSERT INTO roles(role,tier,machine,state,created_at,updated_at) VALUES('meta','meta','local','active','t','t');
		INSERT INTO evidence(evidence_id,role,kind,status,output_hash,created_at) VALUES('e1','meta','run','pass','out','t');
		INSERT INTO reviews(review_id,git_common_dir,head_sha,backend,verdict,created_at) VALUES('r1','/repo/.git','sha','agy','ACCEPT','2026-01-01T00:00:00Z');
		INSERT INTO decisions(decision_key,kind,answer,status,created_at,updated_at) VALUES('d1','ruling','yes','answered','t','t')`)
	check(t, err)
	check(t, db.Close())
	res, err := Migrate(ctx, root, seed, now)
	check(t, err)
	if fi, err := os.Stat(res.BackupPath); err != nil || fi.Mode().Perm() != 0o600 || res.FromVersion != 19 || res.ToVersion != SchemaVersion {
		t.Fatalf("migration = %+v; backup = %v, %v; want mode 0600", res, fi, err)
	}
	check(t, Write(ctx, root, seed, now, func(tx *Tx) error {
		var kept int
		check(t, tx.tx.QueryRow(`SELECT count(*) FROM roles r, evidence e, reviews v, decisions d WHERE r.role='meta' AND r.workflow='' AND r.max_rework=0 AND e.output_hash='out'
			AND e.deps_fingerprint='' AND v.review_id='r1' AND v.deps_fingerprint='' AND d.answer='yes' AND d.deps_fingerprint=''`).Scan(&kept))
		if kept != 1 {
			t.Errorf("migration kept %d complete rows, want 1", kept)
		}
		for _, set := range []string{`workflow='other'`, `max_rework=-1`} {
			if _, err := tx.tx.Exec(`UPDATE roles SET ` + set); err == nil {
				t.Errorf("roles accepted %s", set)
			}
		}
		saved, err := tx.RegisterRole(RoleRecord{Role: "worker-one", ParentRole: "meta", Tier: TierWorker, Workflow: "impl-review", MaxRework: 2})
		if roles, lerr := tx.Roles(); err != nil || lerr != nil || saved.Workflow != "impl-review" || saved.MaxRework != 2 || len(roles) != 2 || roles[0] != saved {
			t.Errorf("roles = %+v, %v; saved %+v, %v", roles, lerr, saved, err)
		}
		return nil
	}))
}
