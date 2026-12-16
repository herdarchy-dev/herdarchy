// Package storetest seeds deliberate fixture rows into a store for tests.
// Only tests import it; the herdarchy command never does.
package storetest

import (
	"context"
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// Root returns an owner-only state root, not yet created, inside a test
// directory whose path has no symbolic link.
func Root(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "state")
}

// Init initializes a store in root with seed.
func Init(t *testing.T, root string, seed store.Seed) store.Identity {
	t.Helper()
	id, err := store.Init(context.Background(), root, seed, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if err != nil {
		t.Fatalf("store.Init: %v", err)
	}
	return id
}

// Exec runs each statement on the store in root in one transaction, with
// foreign keys enforced.
func Exec(t *testing.T, root string, statements ...string) {
	t.Helper()
	if err := TryExec(root, statements...); err != nil {
		t.Fatalf("fixture: %v", err)
	}
}

// TryExec is Exec that returns the error.
func TryExec(root string, statements ...string) error {
	path := filepath.Join(root, store.FileName)
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=rw&_pragma=foreign_keys(1)")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range statements {
		if _, err := tx.Exec(s); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// LockExclusive holds an exclusive lock on the store in root until the
// returned function is called.
func LockExclusive(t *testing.T, root string) func() {
	t.Helper()
	path := filepath.Join(root, store.FileName)
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=rw&_pragma=locking_mode(EXCLUSIVE)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`UPDATE store SET created_at = created_at`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return func() { db.Close() }
}

// IDs used by Example.
const (
	MetaID    = "00000000-0000-4000-8000-000000000003"
	LeadID    = "00000000-0000-4000-8000-000000000004"
	WorkerID  = "00000000-0000-4000-8000-000000000005"
	TaskID    = "00000000-0000-4000-8000-000000000006"
	QueueID   = "00000000-0000-4000-8000-000000000007"
	BlockerID = "00000000-0000-4000-8000-000000000008"
)

// Example adds a Meta, a Lead under it and a research Worker under the
// Lead, all placed on target at revision 1 of machine, with one open
// blocker and one unread entry that occurred at unreadAt.
func Example(t *testing.T, root, machine, target string, unreadAt time.Time) {
	t.Helper()
	role := func(id, kind, parent, project string) string {
		return `INSERT INTO roles (role_id, kind, parent_id, project_id, machine_id, target, target_revision, generation, revision, phase)
			VALUES ('` + id + `', '` + kind + `', ` + parent + `, ` + project + `, '` + machine + `', '` + target + `', 1, 1, 1, 'active')`
	}
	Exec(t, root,
		role(MetaID, "meta", "NULL", "NULL"),
		role(LeadID, "lead", "'"+MetaID+"'", "'proj-1'"),
		role(WorkerID, "worker", "'"+LeadID+"'", "'proj-1'"),
		`INSERT INTO tasks (task_id, parent_role_id, task_state) VALUES ('`+TaskID+`', '`+LeadID+`', 'open')`,
		`INSERT INTO workers (role_id, mode, task_id, epoch, current, execution_state, report_state, collection_state, park_revision)
			VALUES ('`+WorkerID+`', 'research', '`+TaskID+`', 1, 1, 'unknown', 'none', 'pending', 0)`,
		`INSERT INTO decisions (decision_id, kind, revision, open) VALUES ('`+BlockerID+`', 'blocker', 1, 1)`,
		`INSERT INTO queues (queue_id, receiver_role_id, ack_seq) VALUES ('`+QueueID+`', '`+LeadID+`', 0)`,
		`INSERT INTO queue_entries (queue_id, seq, source_store_id, origin_id, occurred_at)
			VALUES ('`+QueueID+`', 1, 'source', 'origin-1', '`+unreadAt.UTC().Format(time.RFC3339Nano)+`')`,
	)
}
