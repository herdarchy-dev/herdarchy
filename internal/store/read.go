package store

import (
	"context"
	"database/sql"
	"errors"
)

// Snapshot is a consistent read-only view of the store.
type Snapshot struct {
	ctx context.Context
	tx  *sql.Tx
}

// Read checks the layout of root, opens the store read-only and calls fn
// with one snapshot at SchemaVersion. It never creates or changes the store.
// Every error it returns is an *Error.
func Read(ctx context.Context, root string, fn func(*Snapshot) error) error {
	path, err := checkLayout(root)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return classify(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return interrupted(ctx, err)
	}
	defer tx.Rollback()
	if err := checkVersion(ctx, tx); err != nil {
		return interrupted(ctx, err)
	}
	return interrupted(ctx, fn(&Snapshot{ctx: ctx, tx: tx}))
}

// Enrollment returns the persisted enrollment. It returns store_unenrolled
// when there is none and store_enrollment_mismatch when it differs from
// seed.
func (s *Snapshot) Enrollment(seed Seed) (Identity, error) {
	var id Identity
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT s.store_id, s.machine_id, e.target, e.target_revision
		FROM enrollment e JOIN store s ON s.store_id = e.store_id`,
	).Scan(&id.StoreID, &id.MachineID, &id.Target, &id.TargetRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, newError(CodeUnenrolled, "the store has no local enrollment")
	}
	if err != nil {
		return Identity{}, err
	}
	if !id.Matches(seed) {
		return Identity{}, newError(CodeEnrollmentMismatch,
			"the store is enrolled for a different machine or target")
	}
	return id, nil
}
