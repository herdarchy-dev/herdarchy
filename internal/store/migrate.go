package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/database"
)

// MigrateResult summarizes an explicit schema migration run.
type MigrateResult struct {
	FromVersion int64  `json:"from_version"`
	ToVersion   int64  `json:"to_version"`
	BackupPath  string `json:"backup_path,omitempty"`
	AlreadyUp   bool   `json:"already_up_to_date"`
}

// Migrate upgrades an existing enrolled store in root from an older schema
// version to SchemaVersion after taking an owner-only (0600) backup.
// If the store is already at SchemaVersion, it verifies enrollment and returns
// AlreadyUp=true without modifying the database.
func Migrate(ctx context.Context, root string, seed Seed, now time.Time) (MigrateResult, error) {
	path, err := checkLayout(root)
	if err != nil {
		return MigrateResult{}, err
	}
	unlock, err := lockRoot(ctx, root)
	if err != nil {
		return MigrateResult{}, err
	}
	defer unlock()

	// Inspect current schema version and verify enrollment read-only first.
	currentVersion, err := inspectForMigration(ctx, path, seed)
	if err != nil {
		return MigrateResult{}, err
	}
	if currentVersion == SchemaVersion {
		return MigrateResult{
			FromVersion: currentVersion,
			ToVersion:   SchemaVersion,
			AlreadyUp:   true,
		}, nil
	}
	if currentVersion > SchemaVersion {
		return MigrateResult{}, newError(CodeSchemaUnsupported,
			"the database has schema version %d; this build supports %d", currentVersion, SchemaVersion)
	}

	db, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return MigrateResult{}, classify(err)
	}
	db.SetMaxOpenConns(1)
	defer db.Close()

	// Flush WAL into main database file before creating the backup snapshot.
	// Refuse if a concurrent reader prevented a full checkpoint (busy != 0).
	var busy, logPages, checkpointed int
	if err := db.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logPages, &checkpointed); err != nil {
		return MigrateResult{}, interrupted(ctx, err)
	}
	if busy != 0 {
		return MigrateResult{}, newError(CodeBusy, "cannot checkpoint WAL for migration backup: store has an active reader")
	}
	backupPath, err := backupStoreFile(path, currentVersion, now)
	if err != nil {
		return MigrateResult{}, err
	}
	if err := migrate(ctx, db); err != nil {
		return MigrateResult{}, interrupted(ctx, err)
	}
	if err := db.Close(); err != nil {
		return MigrateResult{}, interrupted(ctx, err)
	}

	// Verify the migrated store opens cleanly at SchemaVersion with matching enrollment.
	if err := Read(ctx, root, func(s *Snapshot) error {
		_, err := s.Enrollment(seed)
		return err
	}); err != nil {
		return MigrateResult{}, err
	}
	return MigrateResult{
		FromVersion: currentVersion,
		ToVersion:   SchemaVersion,
		BackupPath:  backupPath,
	}, nil
}

func inspectForMigration(ctx context.Context, path string, seed Seed) (int64, error) {
	db, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return 0, classify(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, interrupted(ctx, err)
	}
	defer tx.Rollback()

	var tables int
	if err := tx.QueryRowContext(ctx,
		`SELECT count(*) FROM sqlite_schema WHERE type = 'table' AND name = ?`,
		goose.DefaultTablename).Scan(&tables); err != nil {
		return 0, interrupted(ctx, err)
	}
	if tables == 0 {
		return 0, newError(CodeSchemaUnsupported, "the database has no schema version record")
	}
	versions, err := database.NewStore(goose.DialectSQLite3, goose.DefaultTablename)
	if err != nil {
		return 0, classify(err)
	}
	v, err := versions.GetLatestVersion(ctx, tx)
	if err != nil {
		return 0, interrupted(ctx, err)
	}
	if v < 1 {
		return 0, newError(CodeSchemaUnsupported, "the database has invalid schema version %d", v)
	}
	if v <= SchemaVersion {
		s := &Snapshot{ctx: ctx, tx: tx}
		if _, err := s.Enrollment(seed); err != nil {
			return 0, interrupted(ctx, err)
		}
	}
	return v, nil
}

func backupStoreFile(path string, version int64, now time.Time) (string, error) {
	candidate := fmt.Sprintf("%s.bak-v%d", path, version)
	if _, err := os.Lstat(candidate); err == nil {
		candidate = fmt.Sprintf("%s.bak-v%d-%s", path, version, now.UTC().Format("20060102T150405Z"))
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", pathError(err)
	}

	src, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", pathError(err)
	}
	defer src.Close()

	dst, err := os.OpenFile(candidate, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return "", pathError(err)
	}
	if _, err := io.Copy(dst, src); err != nil {
		dst.Close()
		os.Remove(candidate)
		return "", newError(CodeAccessDenied, "copy store backup %s: %v", candidate, err)
	}
	if err := dst.Sync(); err != nil {
		dst.Close()
		os.Remove(candidate)
		return "", newError(CodeAccessDenied, "sync store backup %s: %v", candidate, err)
	}
	if err := dst.Close(); err != nil {
		os.Remove(candidate)
		return "", newError(CodeAccessDenied, "close store backup %s: %v", candidate, err)
	}
	if err := syncPath(filepath.Dir(candidate)); err != nil {
		return "", err
	}
	return candidate, nil
}
