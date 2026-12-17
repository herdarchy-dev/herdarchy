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
