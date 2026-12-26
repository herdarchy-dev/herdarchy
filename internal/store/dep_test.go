package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
)

func TestDepRefs(t *testing.T) {
	for _, s := range []string{"ask:a", "task:t/1", "pr:owner/repo#12", "decision:key", "evidence:id", "evidence:pr:owner/repo#12"} {
		if _, err := ParseDepRef(s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	if _, err := ParseDepRef("other:x"); err == nil {
		t.Fatal("accepted invalid ref")
	}
}
func TestMigrationAndDepStore(t *testing.T) {
	ctx, path := context.Background(), filepath.Join(t.TempDir(), FileName)
	check(t, os.WriteFile(path, nil, 0o600))
	db, err := sql.Open("sqlite", dsn(path, false))
	check(t, err)
	defer db.Close()
	db.SetMaxOpenConns(1)
	fsys, _ := fs.Sub(migrations, "migrations")
	p, err := goose.NewProvider(goose.DialectSQLite3, db, fsys, goose.WithDisableGlobalRegistry(true))
	check(t, err)
	_, err = p.UpTo(ctx, 17)
	check(t, err)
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
	_, err = p.UpTo(ctx, 18)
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
