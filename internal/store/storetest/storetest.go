// Package storetest seeds deliberate fixture rows into a store for tests.
// Only tests import it; the herdarchy command never does.
package storetest

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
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

// Init initializes a store fixture in root with seed.
func Init(t *testing.T, root string, seed store.Seed) store.Identity {
	t.Helper()
	id, err := InitWithTemplate(context.Background(), root, seed, time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	if err != nil {
		t.Fatalf("store.InitForTest: %v", err)
	}
	return id
}

// InitWithTemplate initializes a store fixture using the cached migrated
// empty database template.
func InitWithTemplate(ctx context.Context, root string, seed store.Seed, now time.Time) (store.Identity, error) {
	created := false
	if _, err := os.Lstat(filepath.Join(root, store.FileName)); os.IsNotExist(err) {
		created = true
	}
	id, err := store.InitForTest(ctx, root, seed, now)
	if err != nil {
		return store.Identity{}, err
	}
	if created {
		for _, suffix := range []string{"-wal", "-shm", "-journal"} {
			if err := os.Remove(filepath.Join(root, store.FileName+suffix)); err != nil && !os.IsNotExist(err) {
				return store.Identity{}, err
			}
		}
	}
	return id, nil
}

// InitReal initializes a store through store.Init, including its migrations.
func InitReal(t *testing.T, root string, seed store.Seed) store.Identity {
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

// UndoV20 returns a current store to the columns of schema 19.
const UndoV20 = `ALTER TABLE evidence DROP COLUMN deps_fingerprint; ALTER TABLE reviews DROP COLUMN deps_fingerprint;
	ALTER TABLE decisions DROP COLUMN deps_fingerprint; ALTER TABLE roles DROP COLUMN workflow; ALTER TABLE roles DROP COLUMN max_rework;
	ALTER TABLE roles DROP COLUMN spawn_profile`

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

// RecordNewerSchema records a schema version above store.SchemaVersion in
// the store in root.
func RecordNewerSchema(t *testing.T, root string) {
	t.Helper()
	q := fmt.Sprintf(
		`INSERT INTO goose_db_version (version_id, is_applied) VALUES (%d, 1)`,
		store.SchemaVersion+1)
	Exec(t, root, q)
}

// Rows returns the rows that query selects from the store in root, each as
// its columns joined by "|", with NULL shown as "NULL". It waits for a lock
// as the store does, so that a hook that runs meanwhile, such as a waiter,
// does not fail the read.
func Rows(t *testing.T, root, query string, args ...any) []string {
	t.Helper()
	path := filepath.Join(root, store.FileName)
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query(query, args...)
	if err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for rows.Next() {
		values := make([]sql.NullString, len(cols))
		ptrs := make([]any, len(cols))
		for i := range values {
			ptrs[i] = &values[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		cells := make([]string, len(cols))
		for i, v := range values {
			cells[i] = "NULL"
			if v.Valid {
				cells[i] = v.String
			}
		}
		out = append(out, strings.Join(cells, "|"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// LockExclusive holds an exclusive lock on the store in root until the
// returned function is called.
func LockExclusive(t *testing.T, root string) func() {
	t.Helper()
	path := filepath.Join(root, store.FileName)
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?mode=rw&_pragma=locking_mode(EXCLUSIVE)"
	db, err := sql.Open("sqlite", dsn)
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
