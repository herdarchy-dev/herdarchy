package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Capture candidate statuses.
const (
	CaptureOpen      = "open"
	CaptureLinked    = "linked"
	CaptureDismissed = "dismissed"
)

// CaptureCandidate is an unrecorded commitment or deferred question extracted
// from a transcript at compaction or handoff prepare (R2).
type CaptureCandidate struct {
	CandidateID       string    `json:"candidate_id"`
	Role              string    `json:"role"`
	SourceSpan        string    `json:"source_span,omitempty"`
	Summary           string    `json:"summary"`
	Status            string    `json:"status"`
	DispositionReason string    `json:"disposition_reason,omitempty"`
	LinkedID          string    `json:"linked_id,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// UpsertCaptureCandidate inserts c into capture_candidates unless an entry
// with the same (role, source_span) already exists (when source_span != "").
// It reports whether a new row was created.
func (t *Tx) UpsertCaptureCandidate(c CaptureCandidate) (CaptureCandidate, bool, error) {
	c.Role = strings.TrimSpace(c.Role)
	c.SourceSpan = strings.TrimSpace(c.SourceSpan)
	c.Summary = strings.TrimSpace(c.Summary)
	if c.Role == "" {
		return CaptureCandidate{}, false, newError(CodePolicyRefused, "capture candidate role must not be empty")
	}
	if c.Summary == "" {
		return CaptureCandidate{}, false, newError(CodePolicyRefused, "capture candidate summary must not be empty")
	}
	if c.SourceSpan != "" {
		row := t.tx.QueryRowContext(t.ctx, `
			SELECT candidate_id, role, source_span, summary, status, disposition_reason, linked_id, created_at, updated_at
			FROM capture_candidates WHERE role = ? AND source_span = ?`, c.Role, c.SourceSpan)
		existing, err := scanCaptureRow(row)
		if err == nil {
			return existing, false, nil
		}
		if err != sql.ErrNoRows {
			return CaptureCandidate{}, false, err
		}
	}
	c.CandidateID = uuid.NewString()
	c.Status = CaptureOpen
	c.CreatedAt = t.now.UTC()
	c.UpdatedAt = t.now.UTC()
	stamp := Stamp(c.CreatedAt)
	if _, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO capture_candidates (candidate_id, role, source_span, summary, status, disposition_reason, linked_id, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, '', '', ?, ?)`,
		c.CandidateID, c.Role, c.SourceSpan, c.Summary, c.Status, stamp, stamp); err != nil {
		return CaptureCandidate{}, false, fmt.Errorf("insert capture_candidate: %w", err)
	}
	return c, true, nil
}

// ListCaptureCandidates lists capture candidates, newest first.
func (s *Snapshot) ListCaptureCandidates(role string, includeDisposed bool, limit int) ([]CaptureCandidate, error) {
	if limit <= 0 {
		limit = 50
	}
	var conds []string
	var args []any
	if role = strings.TrimSpace(role); role != "" {
		conds = append(conds, "role = ?")
		args = append(args, role)
	}
	if !includeDisposed {
		conds = append(conds, "status = ?")
		args = append(args, CaptureOpen)
	}
	q := `SELECT candidate_id, role, source_span, summary, status, disposition_reason, linked_id, created_at, updated_at FROM capture_candidates`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY created_at DESC, rowid DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.tx.QueryContext(s.ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query capture_candidates: %w", err)
	}
	defer rows.Close()
	var list []CaptureCandidate
	for rows.Next() {
		rec, err := scanCapture(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate capture_candidates: %w", err)
	}
	return list, nil
}

// OpenCaptureCount returns the number of open capture candidates for role.
func (s *Snapshot) OpenCaptureCount(role string) (int, error) {
	var n int
	if err := s.tx.QueryRowContext(s.ctx,
		`SELECT COUNT(*) FROM capture_candidates WHERE role = ? AND status = ?`,
		strings.TrimSpace(role), CaptureOpen).Scan(&n); err != nil {
		return 0, fmt.Errorf("count open capture_candidates: %w", err)
	}
	return n, nil
}

// LinkCaptureCandidate marks a candidate linked to a mail/task/decision ID.
func (t *Tx) LinkCaptureCandidate(id, linkedID string) (CaptureCandidate, error) {
	id = strings.TrimSpace(id)
	linkedID = strings.TrimSpace(linkedID)
	if id == "" || linkedID == "" {
		return CaptureCandidate{}, newError(CodePolicyRefused, "candidate ID and --to target ID must not be empty")
	}
	rec, ok, err := t.captureByID(id)
	if err != nil {
		return CaptureCandidate{}, err
	}
	if !ok {
		return CaptureCandidate{}, newError(CodeCaptureUnresolved, "capture candidate %q not found", id)
	}
	nowStamp := Stamp(t.now)
	if _, err := t.tx.ExecContext(t.ctx, `
		UPDATE capture_candidates
		SET status = ?, linked_id = ?, disposition_reason = '', updated_at = ?
		WHERE candidate_id = ?`,
		CaptureLinked, linkedID, nowStamp, id); err != nil {
		return CaptureCandidate{}, fmt.Errorf("link capture_candidate %s: %w", id, err)
	}
	rec.Status = CaptureLinked
	rec.LinkedID = linkedID
	rec.DispositionReason = ""
	rec.UpdatedAt = t.now.UTC()
	return rec, nil
}

// DismissCaptureCandidate marks a candidate dismissed with an explicit reason.
func (t *Tx) DismissCaptureCandidate(id, reason string) (CaptureCandidate, error) {
	id = strings.TrimSpace(id)
	reason = strings.TrimSpace(reason)
	if id == "" || reason == "" {
		return CaptureCandidate{}, newError(CodePolicyRefused, "candidate ID and --reason must not be empty")
	}
	rec, ok, err := t.captureByID(id)
	if err != nil {
		return CaptureCandidate{}, err
	}
	if !ok {
		return CaptureCandidate{}, newError(CodeCaptureUnresolved, "capture candidate %q not found", id)
	}
	nowStamp := Stamp(t.now)
	if _, err := t.tx.ExecContext(t.ctx, `
		UPDATE capture_candidates
		SET status = ?, disposition_reason = ?, linked_id = '', updated_at = ?
		WHERE candidate_id = ?`,
		CaptureDismissed, reason, nowStamp, id); err != nil {
		return CaptureCandidate{}, fmt.Errorf("dismiss capture_candidate %s: %w", id, err)
	}
	rec.Status = CaptureDismissed
	rec.DispositionReason = reason
	rec.LinkedID = ""
	rec.UpdatedAt = t.now.UTC()
	return rec, nil
}

func (s *Snapshot) captureByID(id string) (CaptureCandidate, bool, error) {
	row := s.tx.QueryRowContext(s.ctx, `
		SELECT candidate_id, role, source_span, summary, status, disposition_reason, linked_id, created_at, updated_at
		FROM capture_candidates WHERE candidate_id = ?`, id)
	rec, err := scanCaptureRow(row)
	if err == sql.ErrNoRows {
		return CaptureCandidate{}, false, nil
	}
	if err != nil {
		return CaptureCandidate{}, false, err
	}
	return rec, true, nil
}

func scanCapture(rows *sql.Rows) (CaptureCandidate, error) {
	var rec CaptureCandidate
	var cAt, uAt string
	if err := rows.Scan(&rec.CandidateID, &rec.Role, &rec.SourceSpan, &rec.Summary, &rec.Status, &rec.DispositionReason, &rec.LinkedID, &cAt, &uAt); err != nil {
		return CaptureCandidate{}, fmt.Errorf("scan capture_candidate: %w", err)
	}
	if parsed, err := time.Parse(time.RFC3339Nano, cAt); err == nil {
		rec.CreatedAt = parsed
	}
	if parsed, err := time.Parse(time.RFC3339Nano, uAt); err == nil {
		rec.UpdatedAt = parsed
	}
	return rec, nil
}

func scanCaptureRow(row *sql.Row) (CaptureCandidate, error) {
	var rec CaptureCandidate
	var cAt, uAt string
	if err := row.Scan(&rec.CandidateID, &rec.Role, &rec.SourceSpan, &rec.Summary, &rec.Status, &rec.DispositionReason, &rec.LinkedID, &cAt, &uAt); err != nil {
		if err == sql.ErrNoRows {
			return CaptureCandidate{}, err
		}
		return CaptureCandidate{}, fmt.Errorf("scan capture_candidate row: %w", err)
	}
	if parsed, err := time.Parse(time.RFC3339Nano, cAt); err == nil {
		rec.CreatedAt = parsed
	}
	if parsed, err := time.Parse(time.RFC3339Nano, uAt); err == nil {
		rec.UpdatedAt = parsed
	}
	return rec, nil
}
