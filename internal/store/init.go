package store

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/herdarchy-dev/herdarchy/internal/safefs"
)

// initSuffix names the private file a new store is built in before it is
// published under FileName.
const initSuffix = ".init"

// Init creates the store in root and seeds it from seed, or, when root
// already holds a store, returns its identity if it records the same
// enrollment. Missing directories are created owner-only. Initializations of
// one root are serialized; a new store becomes visible only once it is
// complete. Init does not create a store next to SQLite files left by a
// removed one.
func Init(ctx context.Context, root string, seed Seed, now time.Time) (Identity, error) {
	return initStore(ctx, root, seed, now, false)
}

// InitForTest initializes a fixture by copying a migrated empty database
// template. Production callers should use Init.
func InitForTest(ctx context.Context, root string, seed Seed, now time.Time) (Identity, error) {
	return initStore(ctx, root, seed, now, true)
}

func initStore(ctx context.Context, root string, seed Seed, now time.Time, useTemplate bool) (Identity, error) {
	if err := makeRoot(root); err != nil {
		return Identity{}, err
	}
	unlock, err := lockRoot(ctx, root)
	if err != nil {
		return Identity{}, err
	}
	defer unlock()
	path := filepath.Join(root, FileName)
	_, err = os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := refuseLeftovers(root, path); err != nil {
			return Identity{}, err
		}
		if err := create(ctx, root, seed, now, useTemplate); err != nil {
			return Identity{}, interrupted(ctx, err)
		}
	case err != nil:
		return Identity{}, pathError(err)
	}
	var id Identity
	err = Read(ctx, root, func(s *Snapshot) error {
		var err error
		id, err = s.Enrollment(seed)
		return err
	})
	return id, err
}

func makeRoot(root string) error {
	if err := safefs.PrivateDir(root); err != nil {
		return pathError(err)
	}
	return checkRoot(root)
}

// lockRoot takes an exclusive lock on the root directory, waiting at most
// BusyTimeout.
func lockRoot(ctx context.Context, root string) (func(), error) {
	f, err := os.OpenFile(root, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, pathError(err)
	}
	fi, err := f.Stat()
	if err == nil {
		err = safefs.Owned(root, fi, true, ownerOnly)
	}
	if err != nil {
		f.Close()
		return nil, pathError(err)
	}
	deadline := time.Now().Add(BusyTimeout)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			// Closing the directory releases the lock.
			return func() { f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			f.Close()
			return nil, newError(CodeAccessDenied, "lock %s: %v", root, err)
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, newError(CodeBusy, "another initialization holds %s", root)
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, &Error{Code: CodeBusy, Err: ctx.Err()}
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// create builds the store in a private file and renames it to FileName.
// The caller holds the root lock, so a leftover private file is from an
// interrupted initialization.
func create(ctx context.Context, root string, seed Seed, now time.Time, useTemplate bool) (err error) {
	temp := filepath.Join(root, FileName+initSuffix)
	if err := removeDatabase(temp); err != nil {
		return err
	}
	f, err := os.OpenFile(temp, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			removeDatabase(temp)
		}
	}()
	if useTemplate {
		data, err := migratedEmptyDatabase()
		if err != nil {
			f.Close()
			return err
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			return err
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn(temp, false))
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	if !useTemplate {
		if err := migrate(ctx, db); err != nil {
			db.Close()
			return err
		}
	}
	if err := insertSeed(ctx, db, seed, now); err != nil {
		db.Close()
		return err
	}
	// Closing the last connection checkpoints the WAL and removes it.
	if err := db.Close(); err != nil {
		return err
	}
	for _, suffix := range sidecars {
		if _, err := os.Lstat(temp + suffix); !errors.Is(err, fs.ErrNotExist) {
			return newError(CodeCorrupt, "%s%s remains after closing the new store", temp, suffix)
		}
	}
	if err := syncPath(temp); err != nil {
		return err
	}
	if err := os.Rename(temp, filepath.Join(root, FileName)); err != nil {
		return err
	}
	return syncPath(root)
}

var emptyDatabaseTemplate struct {
	once sync.Once
	data []byte
	err  error
}

func migratedEmptyDatabase() ([]byte, error) {
	emptyDatabaseTemplate.once.Do(func() {
		dir, err := os.MkdirTemp("", "herdarchy-store-template-")
		if err != nil {
			emptyDatabaseTemplate.err = err
			return
		}
		defer os.RemoveAll(dir)
		path := filepath.Join(dir, FileName)
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			emptyDatabaseTemplate.err = err
			return
		}
		if err := f.Close(); err != nil {
			emptyDatabaseTemplate.err = err
			return
		}
		db, err := sql.Open("sqlite", dsn(path, false))
		if err != nil {
			emptyDatabaseTemplate.err = err
			return
		}
		db.SetMaxOpenConns(1)
		if err := migrate(context.Background(), db); err != nil {
			db.Close()
			emptyDatabaseTemplate.err = err
			return
		}
		if err := db.Close(); err != nil {
			emptyDatabaseTemplate.err = err
			return
		}
		for _, suffix := range sidecars {
			if _, err := os.Lstat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
				emptyDatabaseTemplate.err = newError(CodeCorrupt,
					"%s%s remains after closing the empty database template", path, suffix)
				return
			}
		}
		emptyDatabaseTemplate.data, emptyDatabaseTemplate.err = os.ReadFile(path)
	})
	return emptyDatabaseTemplate.data, emptyDatabaseTemplate.err
}

func insertSeed(ctx context.Context, db *sql.DB, seed Seed, now time.Time) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	exec := func(query string, args ...any) {
		if err == nil {
			_, err = tx.ExecContext(ctx, query, args...)
		}
	}
	stamp := Stamp(now)
	storeID := uuid.NewString()
	// M1 seeds revision 1 of the target and of every route.
	exec(`INSERT INTO store (singleton, store_id, machine_id, created_at) VALUES (1, ?, ?, ?)`,
		storeID, seed.MachineID, stamp)
	exec(`INSERT INTO targets (name, revision) VALUES (?, 1)`, seed.Target)
	exec(`INSERT INTO enrollment (singleton, store_id, target, target_revision, enrolled_at) VALUES (1, ?, ?, 1, ?)`,
		storeID, seed.Target, stamp)
	for _, r := range normalize(seed.Routes) {
		exec(`INSERT INTO peer_routes (route_id, source_store_id, source_machine_id, enabled_revision)
			VALUES (?, ?, ?, 1)`, r.ID, r.StoreID, r.MachineID)
		for _, kind := range r.Kinds {
			exec(`INSERT INTO peer_route_kinds (route_id, kind) VALUES (?, ?)`, r.ID, kind)
		}
	}
	if err != nil {
		return err
	}
	return commit(ctx, tx)
}

// removeDatabase removes the database at path and its sidecars, if present.
func removeDatabase(path string) error {
	for _, suffix := range append([]string{""}, sidecars...) {
		if err := os.Remove(path + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}
