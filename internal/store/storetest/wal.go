package storetest

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// LeaveWAL switches the store in root to rollback journal mode, as another
// program could.
func LeaveWAL(t *testing.T, root string) {
	t.Helper()
	db := openRW(t, root)
	defer db.Close()
	if _, err := db.Exec(`PRAGMA journal_mode = DELETE`); err != nil {
		t.Fatal(err)
	}
}

// CrashInRollbackMode leaves the store in root as a program would that
// switched it to rollback journal mode and stopped in the middle of a write:
// the database file holds part of the write, and a hot journal beside it
// holds the pages that undo it. It returns the journal.
func CrashInRollbackMode(t *testing.T, root string) []byte {
	t.Helper()
	path := filepath.Join(root, store.FileName)
	db := openRW(t, root)
	defer db.Close()
	ctx := context.Background()
	for _, q := range []string{`PRAGMA journal_mode = DELETE`, `PRAGMA cache_size = 10`} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		if _, err := tx.Exec(`INSERT INTO evidence (evidence_id, scope, locator, digest) VALUES (?, 's', ?, 'd')`,
			fmt.Sprintf("hot-%d", i), strings.Repeat("x", 200)); err != nil {
			t.Fatal(err)
		}
	}
	// The files as they are now are what a crash leaves.
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	journal, err := os.ReadFile(path + "-journal")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("hot-1")) {
		t.Fatal("the write did not reach the database file; the journal would not be needed")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{path: data, path + "-journal": journal} {
		if err := os.WriteFile(name, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if _, err := os.Lstat(path + suffix); err == nil {
			t.Fatalf("%s is left beside the store", suffix)
		}
	}
	return journal
}

// SQLite3 runs a command line of the form sqlite3 'path' 'statement'...,
// quoted as a POSIX shell quotes, as the sqlite3 shell would: one read-write
// connection that runs each statement in turn. It returns the first column
// of each row the statements return.
func SQLite3(t *testing.T, command string) []string {
	t.Helper()
	words := shellWords.FindAllString(strings.TrimPrefix(command, "sqlite3 "), -1)
	if !strings.HasPrefix(command, "sqlite3 ") || len(words) < 2 {
		t.Fatalf("not a sqlite3 command line: %q", command)
	}
	for i, w := range words {
		words[i] = strings.ReplaceAll(w[1:len(w)-1], `'\''`, `'`)
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: words[0]}).EscapedPath()+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	var out []string
	for _, statement := range words[1:] {
		rows, err := db.Query(statement)
		if err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// shellWords matches one shell word in single quotes, in which each quote is
// written as a quote that closes the word, an escaped quote and a quote that
// opens it again.
var shellWords = regexp.MustCompile(`'(?:[^']|'\\'')*'`)

// openRW opens the store in root read-write on one connection.
func openRW(t *testing.T, root string) *sql.DB {
	t.Helper()
	path := filepath.Join(root, store.FileName)
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=rw")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	return db
}
