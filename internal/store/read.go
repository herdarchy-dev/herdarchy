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
		return classify(err)
	}
	defer tx.Rollback()
	if err := checkVersion(ctx, tx); err != nil {
		return classify(err)
	}
	return classify(fn(&Snapshot{ctx: ctx, tx: tx}))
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
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT r.route_id, r.source_machine_id, r.source_store_id, k.kind
		FROM peer_routes r JOIN peer_route_kinds k ON k.route_id = r.route_id
		ORDER BY r.route_id`)
	if err != nil {
		return Identity{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Route
		var kind string
		if err := rows.Scan(&r.ID, &r.MachineID, &r.StoreID, &kind); err != nil {
			return Identity{}, err
		}
		if n := len(id.Routes); n > 0 && id.Routes[n-1].ID == r.ID {
			id.Routes[n-1].Kinds = append(id.Routes[n-1].Kinds, kind)
			continue
		}
		r.Kinds = []string{kind}
		id.Routes = append(id.Routes, r)
	}
	if err := rows.Err(); err != nil {
		return Identity{}, err
	}
	id.Routes = normalize(id.Routes)
	if !id.Matches(seed) {
		return Identity{}, newError(CodeEnrollmentMismatch,
			"the store is enrolled for a different machine, target or set of expected routes")
	}
	return id, nil
}

// RouteStatus returns the last recorded coverage status of each peer route
// that has one.
func (s *Snapshot) RouteStatus() (map[string]string, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT route_id, status FROM peer_route_status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = status
	}
	return out, rows.Err()
}
