package store

import (
	"context"
	"database/sql"
	"time"
)

// Tx is one write transaction on the store. Its reads see its own writes.
type Tx struct {
	*Snapshot
	now time.Time
}

// Write checks the layout of root, opens the store read-write and calls fn
// in one IMMEDIATE transaction on a store at SchemaVersion that records the
// enrollment in seed. It commits when fn returns nil and rolls back
// otherwise. A second writer waits at most BusyTimeout for the lock, then
// fails with store_busy. Write never creates the store. Every error it
// returns is an *Error.
func Write(ctx context.Context, root string, seed Seed, now time.Time, fn func(*Tx) error) error {
	path, err := checkLayout(root)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn(path, false))
	if err != nil {
		return classify(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return classify(err)
	}
	defer tx.Rollback()
	if err := checkVersion(ctx, tx); err != nil {
		return classify(err)
	}
	s := &Snapshot{ctx: ctx, tx: tx}
	if _, err := s.Enrollment(seed); err != nil {
		return classify(err)
	}
	if err := fn(&Tx{Snapshot: s, now: now}); err != nil {
		return classify(err)
	}
	return classify(tx.Commit())
}
