package store

import (
	"context"
	"database/sql"
	"maps"
	"path/filepath"
	"slices"
	"time"
)

// Tx is one write transaction on the store. Its reads see its own writes.
type Tx struct {
	*Snapshot
	now              time.Time
	unblockedAsks    []Message
	wakingRecipients map[string]bool
	slotProfileCaps  map[string]int
	slotReservations map[string]int
}

// SetSlotProfileCaps sets the static profile limits used by slot promotion.
func (t *Tx) SetSlotProfileCaps(caps map[string]int) { t.slotProfileCaps = maps.Clone(caps) }
func (t *Tx) evaluateSlots(actor string) error {
	return t.EvaluateSlots(actor)
}

// recordWake notes that role got unread mail that wakes it.
func (t *Tx) recordWake(role string) {
	if role == "" || role == User {
		return
	}
	if t.wakingRecipients == nil {
		t.wakingRecipients = map[string]bool{}
	}
	t.wakingRecipients[role] = true
}

// WakingRecipients returns, sorted, the roles for which this transaction
// made waking mail unread. They may be woken only once it has committed.
func (t *Tx) WakingRecipients() []string {
	return slices.Sorted(maps.Keys(t.wakingRecipients))
}

// Write calls fn in one IMMEDIATE transaction on the store in root, and
// commits when fn returns nil and rolls back otherwise. It first reads the
// store as Read does, and refuses a store not at SchemaVersion or not
// enrolled as seed says before it opens the store read-write: closing a
// read-write connection would checkpoint the -wal file and remove it and
// the -shm file. Inside the transaction it checks both again. A second
// writer waits at most BusyTimeout for the lock, then fails with
// store_busy. Write never creates the store. Every error it returns is an
// *Error.
func Write(ctx context.Context, root string, seed Seed, now time.Time, fn func(*Tx) error) error {
	if err := Read(ctx, root, func(s *Snapshot) error {
		_, err := s.Enrollment(seed)
		return err
	}); err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn(filepath.Join(root, FileName), false))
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
	s := &Snapshot{ctx: ctx, tx: tx}
	if _, err := s.Enrollment(seed); err != nil {
		return interrupted(ctx, err)
	}
	if err := fn(&Tx{Snapshot: s, now: now, slotReservations: make(map[string]int)}); err != nil {
		return interrupted(ctx, err)
	}
	return commit(ctx, tx)
}
