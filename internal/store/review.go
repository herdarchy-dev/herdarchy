package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Review verdicts.
const (
	VerdictAccept = "ACCEPT"
	VerdictReject = "REJECT"
)

// ReviewFinding is one structured item returned by the independent reviewer.
type ReviewFinding struct {
	Severity string `json:"severity"` // "blocker" or "advisory"
	Location string `json:"location"`
	Impact   string `json:"impact"`
	Evidence string `json:"evidence"`
}

// ReviewRecord is one persisted independent review bound to (git_common_dir, head_sha).
type ReviewRecord struct {
	ReviewID            string          `json:"review_id"`
	GitCommonDir        string          `json:"git_common_dir"`
	Branch              string          `json:"branch,omitempty"`
	BaseSHA             string          `json:"base_sha,omitempty"`
	HeadSHA             string          `json:"head_sha"`
	PRRef               string          `json:"pr_ref,omitempty"`
	PRBodyHash          string          `json:"pr_body_hash,omitempty"`
	Backend             string          `json:"backend"`
	Model               string          `json:"model,omitempty"`
	Verdict             string          `json:"verdict"`
	DeletionOpportunity string          `json:"deletion_opportunity,omitempty"`
	Findings            []ReviewFinding `json:"findings"`
	CriteriaHash        string          `json:"criteria_hash,omitempty"`
	CreatedAt           time.Time       `json:"created_at"`
	// DepsFingerprint is the TransitiveDepsFingerprint when this was recorded.
	DepsFingerprint string `json:"deps_fingerprint,omitempty"`
	CallerPane      string `json:"-"` // transient: its worker's open ask sets DepsFingerprint
}

func validReviewVerdict(v string) bool {
	return v == VerdictAccept || v == VerdictReject
}

// RecordReview persists one independent review verdict. A newer REJECT for the
// same (git_common_dir, head_sha) naturally supersedes any prior ACCEPT because
// all checks read the newest row ordered by created_at DESC, rowid DESC.
func (t *Tx) RecordReview(in ReviewRecord) (ReviewRecord, error) {
	in.GitCommonDir = strings.TrimSpace(in.GitCommonDir)
	in.Branch = strings.TrimSpace(in.Branch)
	in.BaseSHA = strings.TrimSpace(in.BaseSHA)
	in.HeadSHA = strings.TrimSpace(in.HeadSHA)
	in.PRRef = strings.TrimSpace(in.PRRef)
	in.PRBodyHash = strings.TrimSpace(in.PRBodyHash)
	in.Backend = strings.TrimSpace(in.Backend)
	in.Model = strings.TrimSpace(in.Model)
	in.Verdict = strings.ToUpper(strings.TrimSpace(in.Verdict))
	in.DeletionOpportunity = strings.TrimSpace(in.DeletionOpportunity)
	in.CriteriaHash = strings.TrimSpace(in.CriteriaHash)

	if in.GitCommonDir == "" {
		return ReviewRecord{}, newError(CodePolicyRefused, "review git_common_dir must not be empty")
	}
	if in.HeadSHA == "" {
		return ReviewRecord{}, newError(CodePolicyRefused, "review head_sha must not be empty")
	}
	if in.Backend == "" {
		return ReviewRecord{}, newError(CodePolicyRefused, "review backend must not be empty")
	}
	if !validReviewVerdict(in.Verdict) {
		return ReviewRecord{}, newError(CodePolicyRefused, "invalid review verdict %q", in.Verdict)
	}
	if in.Findings == nil {
		in.Findings = []ReviewFinding{}
	}
	findingsRaw, err := json.Marshal(in.Findings)
	if err != nil {
		return ReviewRecord{}, fmt.Errorf("marshal review findings: %w", err)
	}
	if in.CallerPane != "" {
		if in.DepsFingerprint, err = t.recordableDeps(t.reviewRefs(in.CallerPane)); err != nil {
			return ReviewRecord{}, err
		}
	}
	if in.ReviewID == "" {
		in.ReviewID = uuid.NewString()
	}
	in.CreatedAt = t.now.UTC()
	if _, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO reviews (
			review_id, git_common_dir, branch, base_sha, head_sha,
			pr_ref, pr_body_hash, backend, model, verdict,
			deletion_opportunity, findings_json, criteria_hash, created_at, deps_fingerprint
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		in.ReviewID, in.GitCommonDir, in.Branch, in.BaseSHA, in.HeadSHA,
		in.PRRef, in.PRBodyHash, in.Backend, in.Model, in.Verdict,
		in.DeletionOpportunity, string(findingsRaw), in.CriteriaHash, Stamp(in.CreatedAt), in.DepsFingerprint,
	); err != nil {
		return ReviewRecord{}, fmt.Errorf("insert review: %w", err)
	}
	return in, nil
}

// LatestReviewForHead returns the most recent review for (gitCommonDir, headSHA).
// When gitCommonDir is empty, it matches the newest review for headSHA across
// the store (used by decision ask when --cwd is not supplied).
func (s *Snapshot) LatestReviewForHead(gitCommonDir, headSHA string) (ReviewRecord, bool, error) {
	gitCommonDir = strings.TrimSpace(gitCommonDir)
	headSHA = strings.TrimSpace(headSHA)
	if headSHA == "" {
		return ReviewRecord{}, false, nil
	}
	var row *sql.Row
	if gitCommonDir != "" {
		row = s.tx.QueryRowContext(s.ctx, `
			SELECT review_id, git_common_dir, branch, base_sha, head_sha,
			       pr_ref, pr_body_hash, backend, model, verdict,
			       deletion_opportunity, findings_json, criteria_hash, created_at, deps_fingerprint
			FROM reviews
			WHERE git_common_dir = ? AND head_sha = ?
			ORDER BY created_at DESC, rowid DESC
			LIMIT 1`, gitCommonDir, headSHA)
	} else {
		row = s.tx.QueryRowContext(s.ctx, `
			SELECT review_id, git_common_dir, branch, base_sha, head_sha,
			       pr_ref, pr_body_hash, backend, model, verdict,
			       deletion_opportunity, findings_json, criteria_hash, created_at, deps_fingerprint
			FROM reviews
			WHERE head_sha = ?
			ORDER BY created_at DESC, rowid DESC
			LIMIT 1`, headSHA)
	}
	rec, err := scanReviewRow(row)
	if err == sql.ErrNoRows {
		return ReviewRecord{}, false, nil
	}
	if err != nil {
		return ReviewRecord{}, false, err
	}
	return rec, true, nil
}

// LatestReviewForBranch returns the newest review recorded for (gitCommonDir, branch).
// Callers use this for rebase carry-over checks: if the newest review on the
// branch is REJECT, rebase carry-over must refuse fail-closed.
func (s *Snapshot) LatestReviewForBranch(gitCommonDir, branch string) (ReviewRecord, bool, error) {
	gitCommonDir = strings.TrimSpace(gitCommonDir)
	branch = strings.TrimSpace(branch)
	if gitCommonDir == "" || branch == "" {
		return ReviewRecord{}, false, nil
	}
	row := s.tx.QueryRowContext(s.ctx, `
		SELECT review_id, git_common_dir, branch, base_sha, head_sha,
		       pr_ref, pr_body_hash, backend, model, verdict,
		       deletion_opportunity, findings_json, criteria_hash, created_at, deps_fingerprint
		FROM reviews
		WHERE git_common_dir = ? AND branch = ?
		ORDER BY created_at DESC, rowid DESC
		LIMIT 1`, gitCommonDir, branch)
	rec, err := scanReviewRow(row)
	if err == sql.ErrNoRows {
		return ReviewRecord{}, false, nil
	}
	if err != nil {
		return ReviewRecord{}, false, err
	}
	return rec, true, nil
}

// ReviewRejectionStreakForBranch returns the newest consecutive REJECT count
// and the newest review time for (gitCommonDir, branch).
func (s *Snapshot) ReviewRejectionStreakForBranch(gitCommonDir, branch string) (int, time.Time, error) {
	gitCommonDir = strings.TrimSpace(gitCommonDir)
	branch = strings.TrimSpace(branch)
	if gitCommonDir == "" || branch == "" {
		return 0, time.Time{}, nil
	}
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT verdict, created_at
		FROM reviews
		WHERE git_common_dir = ? AND branch = ?
		ORDER BY created_at DESC, rowid DESC`, gitCommonDir, branch)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("query review rejection streak: %w", err)
	}
	defer rows.Close()
	streak := 0
	var newest time.Time
	for rows.Next() {
		var verdict, createdAt string
		if err := rows.Scan(&verdict, &createdAt); err != nil {
			return 0, time.Time{}, fmt.Errorf("scan review rejection streak: %w", err)
		}
		created, err := time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			return 0, time.Time{}, fmt.Errorf("parse review created_at %q: %w", createdAt, err)
		}
		if streak == 0 {
			newest = created.UTC()
		}
		if verdict != VerdictReject {
			break
		}
		streak++
	}
	if err := rows.Err(); err != nil {
		return 0, time.Time{}, fmt.Errorf("iterate review rejection streak: %w", err)
	}
	return streak, newest, nil
}

func (s *Snapshot) HasReviewRetryApprovalAfter(gitCommonDir, branch, head string, after time.Time) (bool, error) {
	if gitCommonDir == "" || branch == "" || head == "" || after.IsZero() {
		return false, nil
	}
	row := s.tx.QueryRowContext(s.ctx, `
		SELECT decision_key, kind, repo_ref, operation, head_sha, prompt, answer, status, supersede_reason, message_id, created_at, updated_at, deps_fingerprint
		FROM decisions WHERE kind = ? AND repo_ref = ? AND operation = ? AND head_sha = ?
		ORDER BY rtrim(updated_at, 'Z') DESC, rowid DESC LIMIT 1`, DecisionApproval, gitCommonDir, "review-retry:"+branch, head)
	rec, err := scanDecisionRow(row)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil || rec.Status != DecisionAnswered || !rec.UpdatedAt.After(after) || !workflowApprovalAnswer(rec.Answer) {
		return false, err
	}
	return workflowDepsValid(s.VerifyDepsSnapshot(rec.DepsFingerprint, decisionRefs(rec.DecisionKey)...))
}

// HasParentAskOrReplyAfter reports whether parent sent role an ask or reply strictly after after.
func (s *Snapshot) HasParentAskOrReplyAfter(role, parent string, after time.Time) (bool, error) {
	role = strings.TrimSpace(role)
	parent = strings.TrimSpace(parent)
	if role == "" || parent == "" || after.IsZero() {
		return false, nil
	}
	msgs, err := s.messages(`WHERE sender = ? AND recipient = ? AND kind IN ('ask', 'reply') AND state <> 'waiting'`, parent, role)
	if err != nil {
		return false, fmt.Errorf("query parent review decisions: %w", err)
	}
	for _, msg := range msgs {
		if msg.SentAt.After(after) {
			return true, nil
		}
	}
	return false, nil
}

// HasAcceptedReview reports whether the latest review for (gitCommonDir, headSHA)
// exists and has verdict ACCEPT.
func (s *Snapshot) HasAcceptedReview(gitCommonDir, headSHA string) (bool, ReviewRecord, error) {
	rec, found, err := s.LatestReviewForHead(gitCommonDir, headSHA)
	if err != nil || !found {
		return false, ReviewRecord{}, err
	}
	return rec.Verdict == VerdictAccept, rec, nil
}

// ListReviews returns stored reviews filtered optionally by gitCommonDir and/or headSHA.
func (s *Snapshot) ListReviews(gitCommonDir, headSHA string, limit int) ([]ReviewRecord, error) {
	if limit <= 0 {
		limit = 30
	}
	var conds []string
	var args []any
	if v := strings.TrimSpace(gitCommonDir); v != "" {
		conds = append(conds, "git_common_dir = ?")
		args = append(args, v)
	}
	if v := strings.TrimSpace(headSHA); v != "" {
		conds = append(conds, "head_sha = ?")
		args = append(args, v)
	}
	q := `SELECT review_id, git_common_dir, branch, base_sha, head_sha,
	             pr_ref, pr_body_hash, backend, model, verdict,
	             deletion_opportunity, findings_json, criteria_hash, created_at, deps_fingerprint
	      FROM reviews`
	if len(conds) > 0 {
		q += " WHERE " + strings.Join(conds, " AND ")
	}
	q += " ORDER BY created_at DESC, rowid DESC LIMIT ?"
	args = append(args, limit)

	rows, err := s.tx.QueryContext(s.ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query reviews: %w", err)
	}
	defer rows.Close()
	var list []ReviewRecord
	for rows.Next() {
		rec, err := scanReview(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate reviews: %w", err)
	}
	return list, nil
}

// ActiveAskForRole returns the newest open ask addressed to role, if any.
// Used by `herdarchy review` to lock acceptance criteria to the parent ask
// when invoked from a Herdarchy-managed Worker.
func (s *Snapshot) ActiveAskForRole(role string) (Message, bool, error) {
	role = strings.TrimSpace(role)
	if role == "" {
		return Message{}, false, nil
	}
	msgs, err := s.messages(
		`WHERE recipient = ? AND kind IN ('ask', 'forward') AND `+deliverableMessageStatePredicate("state")+` ORDER BY seq DESC LIMIT 1`,
		role,
	)
	if err != nil || len(msgs) == 0 {
		return Message{}, false, err
	}
	return msgs[0], true, nil
}

func scanReviewRow(row *sql.Row) (ReviewRecord, error) {
	var rec ReviewRecord
	var findingsJSON, createdAt string
	if err := row.Scan(
		&rec.ReviewID, &rec.GitCommonDir, &rec.Branch, &rec.BaseSHA, &rec.HeadSHA,
		&rec.PRRef, &rec.PRBodyHash, &rec.Backend, &rec.Model, &rec.Verdict,
		&rec.DeletionOpportunity, &findingsJSON, &rec.CriteriaHash, &createdAt, &rec.DepsFingerprint,
	); err != nil {
		return ReviewRecord{}, err
	}
	return finishReviewScan(rec, findingsJSON, createdAt)
}

func scanReview(rows *sql.Rows) (ReviewRecord, error) {
	var rec ReviewRecord
	var findingsJSON, createdAt string
	if err := rows.Scan(
		&rec.ReviewID, &rec.GitCommonDir, &rec.Branch, &rec.BaseSHA, &rec.HeadSHA,
		&rec.PRRef, &rec.PRBodyHash, &rec.Backend, &rec.Model, &rec.Verdict,
		&rec.DeletionOpportunity, &findingsJSON, &rec.CriteriaHash, &createdAt, &rec.DepsFingerprint,
	); err != nil {
		return ReviewRecord{}, fmt.Errorf("scan review: %w", err)
	}
	return finishReviewScan(rec, findingsJSON, createdAt)
}

func finishReviewScan(rec ReviewRecord, findingsJSON, createdAt string) (ReviewRecord, error) {
	if strings.TrimSpace(findingsJSON) != "" {
		if err := json.Unmarshal([]byte(findingsJSON), &rec.Findings); err != nil {
			return ReviewRecord{}, fmt.Errorf("unmarshal review findings: %w", err)
		}
	}
	if rec.Findings == nil {
		rec.Findings = []ReviewFinding{}
	}
	if createdAt != "" {
		t, err := time.Parse(time.RFC3339Nano, createdAt)
		if err != nil {
			return ReviewRecord{}, fmt.Errorf("parse review created_at %q: %w", createdAt, err)
		}
		rec.CreatedAt = t
	}
	return rec, nil
}
