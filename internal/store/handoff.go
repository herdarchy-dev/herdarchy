package store

import (
	"database/sql"
	"errors"
	"strings"

	"github.com/google/uuid"
)

// Handoff lifecycle states (D-4 Option A).
const (
	HandoffPreparing = "preparing"
	HandoffStaged    = "staged"
	HandoffCommitted = "committed"
	HandoffAborted   = "aborted"
)

// HandoffRecord tracks one transactional role handoff (Meta rotation or Lead engine switch).
type HandoffRecord struct {
	HandoffID  string `json:"handoff_id"`
	Role       string `json:"role"`
	FromPaneID string `json:"from_pane_id,omitempty"`
	ToPaneID   string `json:"to_pane_id,omitempty"`
	TargetKind string `json:"target_kind"`
	BundlePath string `json:"bundle_path,omitempty"`
	State      string `json:"state"`
	CreatedAt  string `json:"created_at"`
	UpdatedAt  string `json:"updated_at"`
}

func validTargetKind(kind string) bool {
	return kind == "claude" || kind == "codex" || kind == "agy"
}

// Handoff returns the HandoffRecord for id, or ok=false if absent.
func (s *Snapshot) Handoff(id string) (HandoffRecord, bool, error) {
	var r HandoffRecord
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT handoff_id, role, from_pane_id, to_pane_id, target_kind, bundle_path, state, created_at, updated_at
		FROM handoffs WHERE handoff_id = ?`,
		id,
	).Scan(
		&r.HandoffID, &r.Role, &r.FromPaneID, &r.ToPaneID,
		&r.TargetKind, &r.BundlePath, &r.State, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return HandoffRecord{}, false, nil
	}
	if err != nil {
		return HandoffRecord{}, false, classify(err)
	}
	return r, true, nil
}

// OpenHandoffForRole returns the open (preparing/staged) handoff for role, if any.
func (s *Snapshot) OpenHandoffForRole(role string) (HandoffRecord, bool, error) {
	var r HandoffRecord
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT handoff_id, role, from_pane_id, to_pane_id, target_kind, bundle_path, state, created_at, updated_at
		FROM handoffs WHERE role = ? AND state IN ('preparing', 'staged')`,
		role,
	).Scan(
		&r.HandoffID, &r.Role, &r.FromPaneID, &r.ToPaneID,
		&r.TargetKind, &r.BundlePath, &r.State, &r.CreatedAt, &r.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return HandoffRecord{}, false, nil
	}
	if err != nil {
		return HandoffRecord{}, false, classify(err)
	}
	return r, true, nil
}

// Handoffs returns tracked handoffs, optionally filtered by role and open-only state.
func (s *Snapshot) Handoffs(role string, includeClosed bool) ([]HandoffRecord, error) {
	query := `SELECT handoff_id, role, from_pane_id, to_pane_id, target_kind, bundle_path, state, created_at, updated_at FROM handoffs`
	var clauses []string
	var args []any
	if role != "" {
		clauses = append(clauses, "role = ?")
		args = append(args, role)
	}
	if !includeClosed {
		clauses = append(clauses, "state IN ('preparing', 'staged')")
	}
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY created_at DESC, handoff_id"
	rows, err := s.tx.QueryContext(s.ctx, query, args...)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	out := make([]HandoffRecord, 0)
	for rows.Next() {
		var r HandoffRecord
		if err := rows.Scan(
			&r.HandoffID, &r.Role, &r.FromPaneID, &r.ToPaneID,
			&r.TargetKind, &r.BundlePath, &r.State, &r.CreatedAt, &r.UpdatedAt,
		); err != nil {
			return nil, classify(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}
	return out, nil
}

// LastHandoffCommit returns when role's latest handoff was committed, or "" if none was.
// It follows applied renames and skips handoffs that a name's previous owner committed.
func (s *Snapshot) LastHandoffCommit(role, paneID string) (string, error) {
	var at string
	err := s.tx.QueryRowContext(s.ctx, `
		WITH names(name, left_at) AS (
			SELECT old_role, created_at FROM role_renames WHERE new_role = ? AND state = 'applied'
			UNION ALL SELECT ?, '9999')
		SELECT COALESCE(MAX(h.updated_at), '') FROM handoffs h JOIN names n ON n.name = h.role
		WHERE h.state = 'committed' AND (h.to_pane_id = ?
			OR h.updated_at >= COALESCE((SELECT MAX(p.left_at) FROM names p WHERE p.left_at < n.left_at), ''))`,
		role, role, paneID).Scan(&at)
	return at, classify(err)
}

// OpenAsksForRole returns open asks/forwards addressed to role, oldest first.
func (s *Snapshot) OpenAsksForRole(role string) ([]Message, error) {
	return s.messages(`WHERE recipient = ? AND `+unsettledMessageStatePredicate("state")+` AND kind IN ('ask', 'forward') ORDER BY seq`, role)
}

// PrepareHandoff starts a new handoff for role in state preparing.
// Only one open (preparing/staged) handoff per role is permitted.
func (t *Tx) PrepareHandoff(handoffID, role, fromPaneID, targetKind, bundlePath string) (HandoffRecord, error) {
	if err := ValidRole(role); err != nil {
		return HandoffRecord{}, err
	}
	if !validTargetKind(targetKind) {
		return HandoffRecord{}, newError(CodeHandoffInvalid, "target kind must be claude, codex, or agy (got %q)", targetKind)
	}
	if open, ok, err := t.OpenHandoffForRole(role); err != nil {
		return HandoffRecord{}, err
	} else if ok {
		return HandoffRecord{}, newError(CodeHandoffInvalid,
			"role %q already has an open handoff %s (state=%s); commit or abort it first",
			role, open.HandoffID, open.State)
	}
	if strings.TrimSpace(handoffID) == "" {
		handoffID = uuid.NewString()
	}
	ts := Stamp(t.now)
	rec := HandoffRecord{
		HandoffID:  handoffID,
		Role:       role,
		FromPaneID: fromPaneID,
		TargetKind: targetKind,
		BundlePath: bundlePath,
		State:      HandoffPreparing,
		CreatedAt:  ts,
		UpdatedAt:  ts,
	}
	if _, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO handoffs (
			handoff_id, role, from_pane_id, to_pane_id, target_kind, bundle_path, state, created_at, updated_at
		) VALUES (?, ?, ?, '', ?, ?, ?, ?, ?)`,
		rec.HandoffID, rec.Role, rec.FromPaneID, rec.TargetKind, rec.BundlePath, rec.State, rec.CreatedAt, rec.UpdatedAt,
	); err != nil {
		return HandoffRecord{}, classify(err)
	}
	return rec, nil
}

func (s *Snapshot) checkPaneAvailableForHandoff(handoffID, role, paneID string) error {
	var ownerRole string
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT role FROM roles WHERE pane_id = ? AND state = ? AND role <> ?`,
		paneID, RoleActive, role,
	).Scan(&ownerRole)
	if err == nil {
		return newError(CodeHandoffInvalid,
			"pane %s is already bound to active role %q", paneID, ownerRole)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return classify(err)
	}
	var otherID, otherRole string
	err = s.tx.QueryRowContext(s.ctx, `
		SELECT handoff_id, role FROM handoffs
		WHERE to_pane_id = ? AND state = ? AND handoff_id <> ?`,
		paneID, HandoffStaged, handoffID,
	).Scan(&otherID, &otherRole)
	if err == nil {
		return newError(CodeHandoffInvalid,
			"pane %s is already staged by handoff %s for role %q", paneID, otherID, otherRole)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return classify(err)
	}
	return nil
}

// StageHandoff transitions a preparing handoff to staged once the replacement pane is live.
func (t *Tx) StageHandoff(handoffID, toPaneID string) (HandoffRecord, error) {
	toPaneID = strings.TrimSpace(toPaneID)
	if toPaneID == "" {
		return HandoffRecord{}, newError(CodeHandoffInvalid, "to_pane_id must not be empty")
	}
	rec, ok, err := t.Handoff(handoffID)
	if err != nil {
		return HandoffRecord{}, err
	}
	if !ok {
		return HandoffRecord{}, newError(CodeHandoffInvalid, "handoff %q not found", handoffID)
	}
	if rec.State != HandoffPreparing {
		return HandoffRecord{}, newError(CodeHandoffInvalid,
			"handoff %s is %s; only preparing handoffs can be staged", handoffID, rec.State)
	}
	if rec.FromPaneID != "" && toPaneID == rec.FromPaneID {
		return HandoffRecord{}, newError(CodeHandoffInvalid,
			"replacement pane %s must differ from outgoing pane %s", toPaneID, rec.FromPaneID)
	}
	if err := t.checkPaneAvailableForHandoff(handoffID, rec.Role, toPaneID); err != nil {
		return HandoffRecord{}, err
	}
	ts := Stamp(t.now)
	if _, err := t.tx.ExecContext(t.ctx, `
		UPDATE handoffs SET to_pane_id = ?, state = ?, updated_at = ? WHERE handoff_id = ?`,
		toPaneID, HandoffStaged, ts, handoffID,
	); err != nil {
		return HandoffRecord{}, classify(err)
	}
	rec.ToPaneID = toPaneID
	rec.State = HandoffStaged
	rec.UpdatedAt = ts
	return rec, nil
}

// CommitHandoff atomically rebinds the role to the staged pane, clears the
// role's turn tracking of every session but keepSession (the incoming pane's
// session; "" clears all), and marks the handoff committed.
func (t *Tx) CommitHandoff(handoffID, toTabID, toWorkspaceID, keepSession string) (HandoffRecord, error) {
	rec, ok, err := t.Handoff(handoffID)
	if err != nil {
		return HandoffRecord{}, err
	}
	if !ok {
		return HandoffRecord{}, newError(CodeHandoffInvalid, "handoff %q not found", handoffID)
	}
	if rec.State != HandoffStaged || rec.ToPaneID == "" {
		return HandoffRecord{}, newError(CodeHandoffInvalid,
			"handoff %s is %s; stage a replacement pane before committing", handoffID, rec.State)
	}
	if err := t.checkPaneAvailableForHandoff(handoffID, rec.Role, rec.ToPaneID); err != nil {
		return HandoffRecord{}, err
	}
	if err := t.RebindRolePane(rec.Role, rec.ToPaneID, toTabID, toWorkspaceID, rec.TargetKind); err != nil {
		return HandoffRecord{}, err
	}
	if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM role_turns WHERE role = ? AND (? = '' OR session <> ?)`,
		rec.Role, keepSession, keepSession); err != nil {
		return HandoffRecord{}, classify(err)
	}
	ts := Stamp(t.now)
	if _, err := t.tx.ExecContext(t.ctx, `
		UPDATE handoffs SET state = ?, updated_at = ? WHERE handoff_id = ?`,
		HandoffCommitted, ts, handoffID,
	); err != nil {
		return HandoffRecord{}, classify(err)
	}
	rec.State = HandoffCommitted
	rec.UpdatedAt = ts
	return rec, nil
}

// AbortHandoff cancels an open (preparing or staged) handoff without modifying the active role.
func (t *Tx) AbortHandoff(handoffID string) (HandoffRecord, error) {
	rec, ok, err := t.Handoff(handoffID)
	if err != nil {
		return HandoffRecord{}, err
	}
	if !ok {
		return HandoffRecord{}, newError(CodeHandoffInvalid, "handoff %q not found", handoffID)
	}
	if rec.State != HandoffPreparing && rec.State != HandoffStaged {
		return HandoffRecord{}, newError(CodeHandoffInvalid,
			"handoff %s is already %s and cannot be aborted", handoffID, rec.State)
	}
	ts := Stamp(t.now)
	if _, err := t.tx.ExecContext(t.ctx, `
		UPDATE handoffs SET state = ?, updated_at = ? WHERE handoff_id = ?`,
		HandoffAborted, ts, handoffID,
	); err != nil {
		return HandoffRecord{}, classify(err)
	}
	rec.State = HandoffAborted
	rec.UpdatedAt = ts
	return rec, nil
}
