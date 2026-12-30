package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Evidence kinds.
const (
	EvidencePR     = "pr"
	EvidenceRun    = "run"
	EvidenceDeploy = "deploy"
	EvidenceRender = "render"
	EvidenceWaiver = "waiver"
)

// Evidence statuses.
const (
	EvidencePass   = "pass"
	EvidenceFail   = "fail"
	EvidenceWaived = "waived"
)

// EvidenceRecord is one verifiable execution, PR, deploy, render, or waiver record.
type EvidenceRecord struct {
	EvidenceID   string    `json:"evidence_id"`
	TaskID       string    `json:"task_id,omitempty"`
	Role         string    `json:"role"`
	Kind         string    `json:"kind"`
	Target       string    `json:"target,omitempty"`
	HeadSHA      string    `json:"head_sha,omitempty"`
	Status       string    `json:"status"`
	Summary      string    `json:"summary,omitempty"`
	OutputHash   string    `json:"output_hash,omitempty"`
	ArtifactPath string    `json:"artifact_path,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	// DepsFingerprint is the TransitiveDepsFingerprint when this was recorded.
	DepsFingerprint string `json:"deps_fingerprint,omitempty"`
}

// EvidenceFilter restricts ListEvidence results.
type EvidenceFilter struct {
	TaskID  string
	Role    string
	Kind    string
	HeadSHA string
	// HeadPrefix matches every row whose head starts with it. HeadSHA stays an
	// exact match.
	HeadPrefix string
	Limit      int
}

// GetEvidence returns the evidence row for id or kind:target, if present.
func (s *Snapshot) GetEvidence(id string) (EvidenceRecord, bool, error) {
	query, args := `SELECT evidence_id,task_id,role,kind,target,head_sha,status,summary,output_hash,artifact_path,created_at,deps_fingerprint FROM evidence WHERE evidence_id=?`, []any{id}
	if kind, target, ok := strings.Cut(id, ":"); ok {
		query = `SELECT evidence_id,task_id,role,kind,target,head_sha,status,summary,output_hash,artifact_path,created_at,deps_fingerprint FROM evidence WHERE kind=? AND target=? AND status IN ('pass','waived') ORDER BY created_at DESC,rowid DESC LIMIT 1`
		args = []any{kind, target}
	}
	ev, err := scanEvidenceRow(s.tx.QueryRowContext(s.ctx, query, args...))
	if err == sql.ErrNoRows {
		err = nil
	}
	return ev, err == nil, err
}

func validEvidenceKind(k string) bool {
	switch k {
	case EvidencePR, EvidenceRun, EvidenceDeploy, EvidenceRender, EvidenceWaiver:
		return true
	default:
		return false
	}
}

func validEvidenceStatus(s string) bool {
	switch s {
	case EvidencePass, EvidenceFail, EvidenceWaived:
		return true
	default:
		return false
	}
}

// RecordEvidence appends one verifiable evidence row to the store.
func (t *Tx) RecordEvidence(ev EvidenceRecord) (EvidenceRecord, error) {
	ev.Role = strings.TrimSpace(ev.Role)
	ev.TaskID = strings.TrimSpace(ev.TaskID)
	ev.Target = strings.TrimSpace(ev.Target)
	ev.HeadSHA = strings.TrimSpace(ev.HeadSHA)
	if ev.Role == "" {
		return EvidenceRecord{}, newError(CodePolicyRefused, "evidence role must not be empty")
	}
	if ev.TaskID != "" {
		if err := ValidTaskID(ev.TaskID); err != nil {
			return EvidenceRecord{}, err
		}
	}
	if !validEvidenceKind(ev.Kind) {
		return EvidenceRecord{}, newError(CodePolicyRefused, "invalid evidence kind %q", ev.Kind)
	}
	if !validEvidenceStatus(ev.Status) {
		return EvidenceRecord{}, newError(CodePolicyRefused, "invalid evidence status %q", ev.Status)
	}
	if ev.Kind == EvidenceWaiver && strings.TrimSpace(ev.Summary) == "" {
		return EvidenceRecord{}, newError(CodePolicyRefused, "evidence waiver requires a non-empty reason")
	}
	var err error
	if ev.DepsFingerprint, err = t.recordableDeps(t.workRefs(ev.Role, ev.TaskID)); err != nil {
		return EvidenceRecord{}, err
	}
	ev.EvidenceID = uuid.NewString()
	ev.CreatedAt = t.now.UTC()
	if _, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO evidence (evidence_id, task_id, role, kind, target, head_sha, status, summary, output_hash, artifact_path, created_at, deps_fingerprint)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.EvidenceID, ev.TaskID, ev.Role, ev.Kind, ev.Target, ev.HeadSHA, ev.Status, ev.Summary, ev.OutputHash, ev.ArtifactPath, Stamp(ev.CreatedAt), ev.DepsFingerprint); err != nil {
		return EvidenceRecord{}, fmt.Errorf("insert evidence: %w", err)
	}
	ref := "evidence:" + ev.Kind + ":" + ev.Target
	if err := t.evaluateLocalProvider(ref, ev.Role); err != nil {
		return EvidenceRecord{}, err
	}
	return ev, nil
}

// ListEvidence returns matching evidence records, newest first.
func (s *Snapshot) ListEvidence(f EvidenceFilter) ([]EvidenceRecord, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	var conds []string
	var args []any
	if f.TaskID != "" {
		conds = append(conds, "task_id = ?")
		args = append(args, f.TaskID)
	}
	if f.Role != "" {
		conds = append(conds, "role = ?")
		args = append(args, f.Role)
	}
	if f.Kind != "" {
		conds = append(conds, "kind = ?")
		args = append(args, f.Kind)
	}
	if f.HeadSHA != "" {
		conds = append(conds, "head_sha = ?")
		args = append(args, f.HeadSHA)
	}
	if f.HeadPrefix != "" {
		conds = append(conds, "substr(head_sha, 1, ?) = ?")
		args = append(args, len(f.HeadPrefix), f.HeadPrefix)
	}
	q := `SELECT evidence_id, task_id, role, kind, target, head_sha, status, summary, output_hash, artifact_path, created_at, deps_fingerprint FROM evidence`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY created_at DESC, rowid DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.tx.QueryContext(s.ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query evidence: %w", err)
	}
	defer rows.Close()
	var list []EvidenceRecord
	for rows.Next() {
		ev, err := scanEvidence(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate evidence: %w", err)
	}
	return list, nil
}

// HasFreshEvidence reports whether a passing or waived evidence record exists
// for the given headSHA and role/taskID combination.
func (s *Snapshot) HasFreshEvidence(role, taskID, headSHA string) (bool, *EvidenceRecord, error) {
	var conds []string
	var args []any
	conds = append(conds, "status IN ('pass', 'waived')")
	if headSHA != "" {
		conds = append(conds, "head_sha = ?")
		args = append(args, headSHA)
	}
	switch {
	case taskID != "" && role != "":
		conds = append(conds, "(task_id = ? OR (task_id = '' AND role = ?))")
		args = append(args, taskID, role)
	case taskID != "":
		conds = append(conds, "task_id = ?")
		args = append(args, taskID)
	case role != "":
		conds = append(conds, "role = ?")
		args = append(args, role)
	}
	q := `SELECT evidence_id, task_id, role, kind, target, head_sha, status, summary, output_hash, artifact_path, created_at, deps_fingerprint
		FROM evidence WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY created_at DESC, rowid DESC LIMIT 1`
	row := s.tx.QueryRowContext(s.ctx, q, args...)
	ev, err := scanEvidenceRow(row)
	if err == sql.ErrNoRows {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	return true, &ev, nil
}

// HasFreshPREvidence reports whether the most recent 'pr' evidence record
// bound to headSHA (and target when non-empty) has status 'pass'. A later
// failing check on the same HEAD invalidates an earlier pass.
func (s *Snapshot) HasFreshPREvidence(target, headSHA string) (bool, *EvidenceRecord, error) {
	headSHA = strings.TrimSpace(headSHA)
	target = strings.TrimSpace(target)
	if headSHA == "" {
		return false, nil, nil
	}
	conds := []string{"kind = 'pr'", "head_sha = ?"}
	args := []any{headSHA}
	if target != "" {
		conds = append(conds, "target = ?")
		args = append(args, target)
	}
	q := `SELECT evidence_id, task_id, role, kind, target, head_sha, status, summary, output_hash, artifact_path, created_at, deps_fingerprint
		FROM evidence WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY created_at DESC, rowid DESC LIMIT 1`
	row := s.tx.QueryRowContext(s.ctx, q, args...)
	ev, err := scanEvidenceRow(row)
	if err == sql.ErrNoRows {
		return false, nil, nil
	}
	if err != nil {
		return false, nil, err
	}
	if ev.Status != EvidencePass {
		return false, &ev, nil
	}
	return true, &ev, nil
}

// HasPassingEvidence reports whether passing evidence of kind exists for this exact HEAD.
func (s *Snapshot) HasPassingEvidence(kind, headSHA string) (bool, error) {
	if strings.TrimSpace(kind) == "" || strings.TrimSpace(headSHA) == "" {
		return false, nil
	}
	var found int
	err := s.tx.QueryRowContext(s.ctx,
		`SELECT 1 FROM evidence WHERE kind = ? AND head_sha = ? AND status = 'pass' LIMIT 1`, kind, headSHA,
	).Scan(&found)
	if err == sql.ErrNoRows {
		return false, nil
	}
	return found == 1, err
}

func scanEvidence(rows *sql.Rows) (EvidenceRecord, error) {
	var ev EvidenceRecord
	var ts string
	if err := rows.Scan(&ev.EvidenceID, &ev.TaskID, &ev.Role, &ev.Kind, &ev.Target, &ev.HeadSHA, &ev.Status, &ev.Summary, &ev.OutputHash, &ev.ArtifactPath, &ts, &ev.DepsFingerprint); err != nil {
		return EvidenceRecord{}, fmt.Errorf("scan evidence: %w", err)
	}
	if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		ev.CreatedAt = parsed
	}
	return ev, nil
}

func scanEvidenceRow(row *sql.Row) (EvidenceRecord, error) {
	var ev EvidenceRecord
	var ts string
	if err := row.Scan(&ev.EvidenceID, &ev.TaskID, &ev.Role, &ev.Kind, &ev.Target, &ev.HeadSHA, &ev.Status, &ev.Summary, &ev.OutputHash, &ev.ArtifactPath, &ts, &ev.DepsFingerprint); err != nil {
		if err == sql.ErrNoRows {
			return EvidenceRecord{}, err
		}
		return EvidenceRecord{}, fmt.Errorf("scan evidence row: %w", err)
	}
	if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		ev.CreatedAt = parsed
	}
	return ev, nil
}
