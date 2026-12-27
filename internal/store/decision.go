package store

import (
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// Decision kinds.
const (
	DecisionQuestion = "question"
	DecisionApproval = "approval"
	DecisionRuling   = "ruling"
)

// Decision statuses.
const (
	DecisionOpen       = "open"
	DecisionAnswered   = "answered"
	DecisionSuperseded = "superseded"
)

// DecisionRecord is one persisted user question, approval, or ruling.
type DecisionRecord struct {
	DecisionKey               string    `json:"decision_key"`
	Kind                      string    `json:"kind"`
	RepoRef                   string    `json:"repo_ref,omitempty"`
	Operation                 string    `json:"operation,omitempty"`
	HeadSHA                   string    `json:"head_sha,omitempty"`
	Prompt                    string    `json:"prompt,omitempty"`
	Answer                    string    `json:"answer,omitempty"`
	Status                    string    `json:"status"`
	SupersedeReason           string    `json:"supersede_reason,omitempty"`
	MessageID                 string    `json:"message_id,omitempty"`
	GitCommonDir              string    `json:"-"` // transient repo scope for merge review verification
	ReviewVerifiedByRangeDiff bool      `json:"-"` // transient: CLI verified range-diff carry-over from prior ACCEPT
	CreatedAt                 time.Time `json:"created_at"`
	UpdatedAt                 time.Time `json:"updated_at"`
	// DepsFingerprint is the TransitiveDepsFingerprint when this was recorded.
	DepsFingerprint string `json:"deps_fingerprint,omitempty"`
}

func validDecisionKind(k string) bool {
	switch k {
	case DecisionQuestion, DecisionApproval, DecisionRuling:
		return true
	default:
		return false
	}
}

// decisionRefs returns the ref of the decision key, or none for a key that no
// ref can name, such as one with a space: no edge can start at it.
func decisionRefs(key string) []string {
	if ValidTaskID(key) != nil {
		return nil
	}
	return []string{"decision:" + key}
}

// GetDecision returns the decision row for key, if present.
func (s *Snapshot) GetDecision(key string) (DecisionRecord, bool, error) {
	row := s.tx.QueryRowContext(s.ctx, `
		SELECT decision_key, kind, repo_ref, operation, head_sha, prompt, answer, status, supersede_reason, message_id, created_at, updated_at, deps_fingerprint
		FROM decisions WHERE decision_key = ?`, key)
	rec, err := scanDecisionRow(row)
	if err == sql.ErrNoRows {
		return DecisionRecord{}, false, nil
	}
	if err != nil {
		return DecisionRecord{}, false, err
	}
	return rec, true, nil
}

// ListDecisions returns stored decisions, newest updated first.
func (s *Snapshot) ListDecisions(status string, limit int) ([]DecisionRecord, error) {
	if limit <= 0 {
		limit = 50
	}
	var args []any
	q := `SELECT decision_key, kind, repo_ref, operation, head_sha, prompt, answer, status, supersede_reason, message_id, created_at, updated_at, deps_fingerprint FROM decisions`
	if status != "" {
		q += ` WHERE status = ?`
		args = append(args, status)
	}
	q += ` ORDER BY updated_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.tx.QueryContext(s.ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("query decisions: %w", err)
	}
	defer rows.Close()
	var list []DecisionRecord
	for rows.Next() {
		rec, err := scanDecision(rows)
		if err != nil {
			return nil, err
		}
		list = append(list, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate decisions: %w", err)
	}
	return list, nil
}

// askHasPreconditions reports whether AskDecision enforces preconditions for
// operation. RecordDecision refuses to answer such operations without a prior
// successful ask, so an answered approval can never exist for an ask that was
// refused.
func askHasPreconditions(operation string) bool {
	return strings.EqualFold(strings.TrimSpace(operation), "merge")
}

// AskDecision registers a question or approval request.
//
// Rules enforced deterministically:
//  1. If operation == "merge", fresh green PR evidence bound to in.HeadSHA must
//     already exist in the store; otherwise CodeEvidenceMissing is returned.
//  2. If decision_key is already answered and in.SupersedeReason is empty,
//     CodeDecisionDuplicate is returned with the prior answer so the same
//     question is never asked twice.
//  3. When in.SupersedeReason is non-empty, the answered decision is reopened
//     explicitly with the recorded supersede reason.
func (t *Tx) AskDecision(in DecisionRecord) (DecisionRecord, error) {
	in.DecisionKey = strings.TrimSpace(in.DecisionKey)
	in.RepoRef = strings.TrimSpace(in.RepoRef)
	in.Operation = strings.TrimSpace(in.Operation)
	in.HeadSHA = strings.TrimSpace(in.HeadSHA)
	in.SupersedeReason = strings.TrimSpace(in.SupersedeReason)
	if in.DecisionKey == "" {
		return DecisionRecord{}, newError(CodePolicyRefused, "decision key must not be empty")
	}
	if in.Kind == "" {
		in.Kind = DecisionQuestion
	}
	if !validDecisionKind(in.Kind) {
		return DecisionRecord{}, newError(CodePolicyRefused, "invalid decision kind %q", in.Kind)
	}
	in.Prompt = strings.TrimSpace(in.Prompt)
	if in.Prompt == "" {
		return DecisionRecord{}, newError(CodePolicyRefused, "decision prompt must not be empty")
	}

	if askHasPreconditions(in.Operation) {
		if strings.TrimSpace(in.HeadSHA) == "" {
			return DecisionRecord{}, newError(CodeEvidenceMissing,
				"merge approval %q requires --head SHA, fresh green PR evidence, and an ACCEPT review", in.DecisionKey)
		}
		ok, _, err := t.HasFreshPREvidence("", in.HeadSHA)
		if err != nil {
			return DecisionRecord{}, err
		}
		if !ok {
			return DecisionRecord{}, newError(CodeEvidenceMissing,
				"merge approval %q refused: no fresh green PR evidence recorded for HEAD %s", in.DecisionKey, shortSHA(in.HeadSHA))
		}
		if !in.ReviewVerifiedByRangeDiff {
			revOK, revRec, err := t.HasAcceptedReview(in.GitCommonDir, in.HeadSHA)
			if err != nil {
				return DecisionRecord{}, err
			}
			if !revOK {
				if revRec.ReviewID != "" && revRec.Verdict == VerdictReject {
					return DecisionRecord{}, newError(CodeReviewRejected,
						"merge approval %q refused: latest independent review for HEAD %s is REJECT (%s)",
						in.DecisionKey, shortSHA(in.HeadSHA), revRec.ReviewID)
				}
				return DecisionRecord{}, newError(CodeReviewRequired,
					"merge approval %q refused: no ACCEPT independent review recorded for HEAD %s",
					in.DecisionKey, shortSHA(in.HeadSHA))
			}
		}
	}

	existing, found, err := t.GetDecision(in.DecisionKey)
	if err != nil {
		return DecisionRecord{}, err
	}
	if in.DepsFingerprint, err = t.TransitiveDepsFingerprint(decisionRefs(in.DecisionKey)...); err != nil {
		return DecisionRecord{}, err
	}
	nowStamp := Stamp(t.now)
	if found && existing.Status == DecisionAnswered {
		if strings.TrimSpace(in.SupersedeReason) == "" {
			return DecisionRecord{}, newError(CodeDecisionDuplicate,
				"decision %q was already answered at %s: %q",
				existing.DecisionKey, existing.UpdatedAt.UTC().Format(time.RFC3339), existing.Answer)
		}
		if _, err := t.tx.ExecContext(t.ctx, `
			UPDATE decisions
			SET kind = ?, repo_ref = ?, operation = ?, head_sha = ?, prompt = ?, answer = '',
			    status = ?, supersede_reason = ?, message_id = ?, updated_at = ?, deps_fingerprint = ?
			WHERE decision_key = ?`,
			in.Kind, in.RepoRef, in.Operation, in.HeadSHA, in.Prompt,
			DecisionOpen, strings.TrimSpace(in.SupersedeReason), in.MessageID, nowStamp, in.DepsFingerprint, in.DecisionKey); err != nil {
			return DecisionRecord{}, fmt.Errorf("reopen decision %s: %w", in.DecisionKey, err)
		}
		in.Status = DecisionOpen
		in.Answer = ""
		in.CreatedAt = existing.CreatedAt
		in.UpdatedAt = t.now.UTC()
		if err := t.evaluateLocalProvider("decision:"+in.DecisionKey, "decision"); err != nil {
			return DecisionRecord{}, err
		}
		return in, nil
	}

	if found {
		if in.SupersedeReason == "" {
			in.SupersedeReason = existing.SupersedeReason
		}
		if _, err := t.tx.ExecContext(t.ctx, `
			UPDATE decisions
			SET kind = ?, repo_ref = ?, operation = ?, head_sha = ?, prompt = ?,
			    status = ?, supersede_reason = ?, message_id = ?, updated_at = ?, deps_fingerprint = ?
			WHERE decision_key = ?`,
			in.Kind, in.RepoRef, in.Operation, in.HeadSHA, in.Prompt,
			DecisionOpen, in.SupersedeReason, in.MessageID, nowStamp, in.DepsFingerprint, in.DecisionKey); err != nil {
			return DecisionRecord{}, fmt.Errorf("update open decision %s: %w", in.DecisionKey, err)
		}
		in.Status = DecisionOpen
		in.CreatedAt = existing.CreatedAt
		in.UpdatedAt = t.now.UTC()
		return in, nil
	}

	if _, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO decisions (decision_key, kind, repo_ref, operation, head_sha, prompt, answer, status, supersede_reason, message_id, created_at, updated_at, deps_fingerprint)
		VALUES (?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?, ?, ?)`,
		in.DecisionKey, in.Kind, in.RepoRef, in.Operation, in.HeadSHA, in.Prompt,
		DecisionOpen, strings.TrimSpace(in.SupersedeReason), in.MessageID, nowStamp, nowStamp, in.DepsFingerprint); err != nil {
		return DecisionRecord{}, fmt.Errorf("insert decision %s: %w", in.DecisionKey, err)
	}
	in.Status = DecisionOpen
	in.CreatedAt = t.now.UTC()
	in.UpdatedAt = t.now.UTC()
	return in, nil
}

// RecordDecision stores a user's answer or approval bound to in.HeadSHA.
func (t *Tx) RecordDecision(in DecisionRecord) (DecisionRecord, error) {
	in.DecisionKey = strings.TrimSpace(in.DecisionKey)
	in.RepoRef = strings.TrimSpace(in.RepoRef)
	in.Operation = strings.TrimSpace(in.Operation)
	in.HeadSHA = strings.TrimSpace(in.HeadSHA)
	if in.DecisionKey == "" {
		return DecisionRecord{}, newError(CodePolicyRefused, "decision key must not be empty")
	}
	in.Answer = strings.TrimSpace(in.Answer)
	if in.Answer == "" {
		return DecisionRecord{}, newError(CodePolicyRefused, "decision answer must not be empty")
	}
	existing, found, err := t.GetDecision(in.DecisionKey)
	if err != nil {
		return DecisionRecord{}, err
	}
	if in.Kind == "" {
		if found && existing.Kind != "" {
			in.Kind = existing.Kind
		} else {
			in.Kind = DecisionApproval
		}
	}
	if !validDecisionKind(in.Kind) {
		return DecisionRecord{}, newError(CodePolicyRefused, "invalid decision kind %q", in.Kind)
	}
	if found {
		if in.RepoRef == "" {
			in.RepoRef = existing.RepoRef
		}
		if in.Operation == "" {
			in.Operation = existing.Operation
		}
		if in.HeadSHA == "" {
			in.HeadSHA = existing.HeadSHA
		}
		if in.Prompt == "" {
			in.Prompt = existing.Prompt
		}
		if in.MessageID == "" {
			in.MessageID = existing.MessageID
		}
		if in.SupersedeReason == "" {
			in.SupersedeReason = existing.SupersedeReason
		}
	}
	// A denying answer is always recorded so it can revoke an earlier approval.
	refs := decisionRefs(in.DecisionKey)
	if isDeniedAnswer(in.Answer) {
		in.DepsFingerprint, err = t.recordableDeps(refs, nil)
	} else if in.DepsFingerprint, err = t.TransitiveDepsFingerprint(refs...); err == nil && found && existing.Status == DecisionOpen {
		err = t.VerifyDepsSnapshot(existing.DepsFingerprint, refs...) // The answer is to what was asked.
	}
	if err != nil {
		return DecisionRecord{}, err
	}
	if askHasPreconditions(in.Operation) && !isDeniedAnswer(in.Answer) {
		if !found || existing.Status != DecisionOpen || !askHasPreconditions(existing.Operation) {
			return DecisionRecord{}, newError(CodeApprovalRequired,
				"decision %q cannot be recorded: no open ask exists for this %s approval; run 'herdarchy decision ask' first",
				in.DecisionKey, in.Operation)
		}
		if in.HeadSHA != existing.HeadSHA {
			return DecisionRecord{}, newError(CodeApprovalStaleHead,
				"decision %q was asked for HEAD %s, not %s; run 'herdarchy decision ask' again for the new HEAD",
				in.DecisionKey, shortSHA(existing.HeadSHA), shortSHA(in.HeadSHA))
		}
	}
	nowStamp := Stamp(t.now)
	if found {
		if _, err := t.tx.ExecContext(t.ctx, `
			UPDATE decisions
			SET kind = ?, repo_ref = ?, operation = ?, head_sha = ?, prompt = ?, answer = ?,
			    status = ?, message_id = ?, updated_at = ?, deps_fingerprint = ?
			WHERE decision_key = ?`,
			in.Kind, in.RepoRef, in.Operation, in.HeadSHA, in.Prompt, in.Answer,
			DecisionAnswered, in.MessageID, nowStamp, in.DepsFingerprint, in.DecisionKey); err != nil {
			return DecisionRecord{}, fmt.Errorf("record decision %s: %w", in.DecisionKey, err)
		}
		in.CreatedAt = existing.CreatedAt
		in.UpdatedAt = t.now.UTC()
	} else {
		if _, err := t.tx.ExecContext(t.ctx, `
			INSERT INTO decisions (decision_key, kind, repo_ref, operation, head_sha, prompt, answer, status, supersede_reason, message_id, created_at, updated_at, deps_fingerprint)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, ?, ?)`,
			in.DecisionKey, in.Kind, in.RepoRef, in.Operation, in.HeadSHA, in.Prompt, in.Answer,
			DecisionAnswered, in.MessageID, nowStamp, nowStamp, in.DepsFingerprint); err != nil {
			return DecisionRecord{}, fmt.Errorf("insert answered decision %s: %w", in.DecisionKey, err)
		}
		in.CreatedAt = t.now.UTC()
		in.UpdatedAt = t.now.UTC()
	}
	in.Status = DecisionAnswered
	if err := t.evaluateLocalProvider("decision:"+in.DecisionKey, "decision"); err != nil {
		return DecisionRecord{}, err
	}
	return in, nil
}

// CheckApproval verifies that decision key is answered (not denied) and
// strictly bound to currentHeadSHA. Any commit after approval — or an
// unresolved currentHeadSHA when the approval is HEAD-bound — returns
// CodeApprovalStaleHead.
func (s *Snapshot) CheckApproval(key, currentHeadSHA string) (DecisionRecord, error) {
	key = strings.TrimSpace(key)
	currentHeadSHA = strings.TrimSpace(currentHeadSHA)
	rec, found, err := s.GetDecision(key)
	if err != nil {
		return DecisionRecord{}, err
	}
	ans := strings.TrimSpace(rec.Answer)
	if !found || rec.Status != DecisionAnswered || ans == "" || isDeniedAnswer(ans) {
		return DecisionRecord{}, newError(CodeApprovalRequired, "no recorded approval for %q", key)
	}
	if currentHeadSHA != "" {
		if rec.HeadSHA == "" {
			return DecisionRecord{}, newError(CodeApprovalStaleHead,
				"approval %q has no bound HEAD SHA; re-approval for HEAD %s is required",
				key, shortSHA(currentHeadSHA))
		}
		if rec.HeadSHA != currentHeadSHA {
			return DecisionRecord{}, newError(CodeApprovalStaleHead,
				"approval %q was granted for HEAD %s, but current HEAD is %s; re-approval is required",
				key, shortSHA(rec.HeadSHA), shortSHA(currentHeadSHA))
		}
	} else if rec.HeadSHA != "" {
		return DecisionRecord{}, newError(CodeApprovalStaleHead,
			"approval %q is bound to HEAD %s, but no current HEAD SHA was provided or resolved",
			key, shortSHA(rec.HeadSHA))
	}
	return rec, s.VerifyDepsSnapshot(rec.DepsFingerprint, decisionRefs(rec.DecisionKey)...)
}

// CheckApprovalByOperation verifies that an answered, non-denied approval
// decision (kind='approval') exists for operation strictly bound to
// currentHeadSHA. A newer denial for the same (operation, head) invalidates
// any older approval. An empty currentHeadSHA fails closed.
func (s *Snapshot) CheckApprovalByOperation(operation, currentHeadSHA string) (DecisionRecord, error) {
	op := strings.TrimSpace(operation)
	head := strings.TrimSpace(currentHeadSHA)
	if op == "" {
		return DecisionRecord{}, newError(CodeApprovalRequired, "operation must not be empty")
	}
	if strings.EqualFold(op, "merge") {
		return DecisionRecord{}, newError(CodeApprovalRequired, "merge approvals must be checked by decision key")
	}
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT decision_key, kind, repo_ref, operation, head_sha, prompt, answer, status, supersede_reason, message_id, created_at, updated_at, deps_fingerprint
		FROM decisions
		WHERE lower(operation) = lower(?) AND kind = ? AND status = ?
		ORDER BY updated_at DESC, rowid DESC`, op, DecisionApproval, DecisionAnswered)
	if err != nil {
		return DecisionRecord{}, fmt.Errorf("query approval by operation %s: %w", op, err)
	}
	defer rows.Close()
	var staleCandidate *DecisionRecord
	for rows.Next() {
		rec, err := scanDecision(rows)
		if err != nil {
			return DecisionRecord{}, err
		}
		denied := strings.TrimSpace(rec.Answer) == "" || isDeniedAnswer(rec.Answer)
		if head != "" && rec.HeadSHA == head {
			if denied {
				return DecisionRecord{}, newError(CodeApprovalRequired,
					"latest approval decision %q for operation %q at HEAD %s was denied",
					rec.DecisionKey, op, shortSHA(head))
			}
			rows.Close()
			return rec, s.VerifyDepsSnapshot(rec.DepsFingerprint, decisionRefs(rec.DecisionKey)...)
		}
		if !denied && staleCandidate == nil {
			cp := rec
			staleCandidate = &cp
		}
	}
	if err := rows.Err(); err != nil {
		return DecisionRecord{}, fmt.Errorf("iterate approval by operation %s: %w", op, err)
	}
	if staleCandidate != nil {
		if head == "" {
			if staleCandidate.HeadSHA == "" {
				return DecisionRecord{}, newError(CodeApprovalStaleHead,
					"approval %q for operation %q has no bound HEAD SHA and current HEAD could not be resolved",
					staleCandidate.DecisionKey, op)
			}
			return DecisionRecord{}, newError(CodeApprovalStaleHead,
				"approval %q for operation %q is bound to HEAD %s, but current HEAD could not be resolved",
				staleCandidate.DecisionKey, op, shortSHA(staleCandidate.HeadSHA))
		}
		if staleCandidate.HeadSHA == "" {
			return DecisionRecord{}, newError(CodeApprovalStaleHead,
				"approval %q for operation %q has no bound HEAD SHA; re-approval for HEAD %s is required",
				staleCandidate.DecisionKey, op, shortSHA(head))
		}
		return DecisionRecord{}, newError(CodeApprovalStaleHead,
			"approval %q for operation %q was granted for HEAD %s, but current HEAD is %s; re-approval is required",
			staleCandidate.DecisionKey, op, shortSHA(staleCandidate.HeadSHA), shortSHA(head))
	}
	if head == "" {
		return DecisionRecord{}, newError(CodeApprovalStaleHead,
			"approval for operation %q requires a resolvable git HEAD SHA", op)
	}
	return DecisionRecord{}, newError(CodeApprovalRequired, "no recorded approval for operation %q at HEAD %s", op, shortSHA(head))
}

func isDeniedAnswer(ans string) bool {
	switch strings.ToLower(strings.TrimSpace(ans)) {
	case "no", "deny", "denied", "reject", "rejected", "cancel", "cancelled", "canceled":
		return true
	default:
		return false
	}
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func scanDecision(rows *sql.Rows) (DecisionRecord, error) {
	var rec DecisionRecord
	var cAt, uAt string
	if err := rows.Scan(&rec.DecisionKey, &rec.Kind, &rec.RepoRef, &rec.Operation, &rec.HeadSHA,
		&rec.Prompt, &rec.Answer, &rec.Status, &rec.SupersedeReason, &rec.MessageID, &cAt, &uAt, &rec.DepsFingerprint); err != nil {
		return DecisionRecord{}, fmt.Errorf("scan decision: %w", err)
	}
	if parsed, err := time.Parse(time.RFC3339Nano, cAt); err == nil {
		rec.CreatedAt = parsed
	}
	if parsed, err := time.Parse(time.RFC3339Nano, uAt); err == nil {
		rec.UpdatedAt = parsed
	}
	return rec, nil
}

func scanDecisionRow(row *sql.Row) (DecisionRecord, error) {
	var rec DecisionRecord
	var cAt, uAt string
	if err := row.Scan(&rec.DecisionKey, &rec.Kind, &rec.RepoRef, &rec.Operation, &rec.HeadSHA,
		&rec.Prompt, &rec.Answer, &rec.Status, &rec.SupersedeReason, &rec.MessageID, &cAt, &uAt, &rec.DepsFingerprint); err != nil {
		if err == sql.ErrNoRows {
			return DecisionRecord{}, err
		}
		return DecisionRecord{}, fmt.Errorf("scan decision row: %w", err)
	}
	if parsed, err := time.Parse(time.RFC3339Nano, cAt); err == nil {
		rec.CreatedAt = parsed
	}
	if parsed, err := time.Parse(time.RFC3339Nano, uAt); err == nil {
		rec.UpdatedAt = parsed
	}
	return rec, nil
}
