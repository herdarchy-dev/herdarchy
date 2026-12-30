package store

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// answeredEvent selects the latest answered event of the message m.
const answeredEvent = `coalesce((SELECT max(event_id) FROM message_events WHERE message_id=m.message_id AND state='answered'),0)`

// ProviderFingerprint reports whether the provider that ref names is satisfied
// now, and a fingerprint of the outcome that satisfies it. A pull request is
// satisfied here once it was observed; its edges record whether it merged.
func (s *Snapshot) ProviderFingerprint(ref DepRef) (satisfied bool, fp string, err error) {
	// Each query returns a row only for a satisfied provider.
	q, args := "", []any{ref.Value}
	switch ref.Kind {
	case "ask":
		q = `SELECT ` + answeredEvent + ` FROM messages m WHERE message_id=? AND kind IN ('ask','forward') AND state='answered'`
	case "task":
		var roots, unsettled, answered int
		if err := s.tx.QueryRowContext(s.ctx, `SELECT count(*),
			coalesce(sum(state IN ('sent','delivered','waiting')),0),
			coalesce(sum(state='answered'),0)
			FROM messages WHERE task_id=? AND kind='ask' AND re IS NULL`, ref.Value).
			Scan(&roots, &unsettled, &answered); err != nil {
			return false, "", err
		}
		if roots == 0 || unsettled != 0 || answered == 0 {
			return false, "", nil
		}
		rows, err := s.tx.QueryContext(s.ctx, `SELECT m.message_id||'|'||`+answeredEvent+`
			FROM messages m WHERE m.task_id=? AND m.kind='ask' AND m.re IS NULL AND m.state='answered' ORDER BY m.seq`, ref.Value)
		if err != nil {
			return false, "", err
		}
		var outcomes []string
		for rows.Next() {
			var outcome string
			if err := rows.Scan(&outcome); err != nil {
				rows.Close()
				return false, "", err
			}
			outcomes = append(outcomes, outcome)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, "", err
		}
		if err := rows.Close(); err != nil {
			return false, "", err
		}
		return true, strings.Join(outcomes, "\n"), nil
	case "decision":
		rec, found, err := s.GetDecision(ref.Value)
		if err != nil || !found || rec.Status != DecisionAnswered || isDeniedAnswer(rec.Answer) {
			return false, "", err
		}
		return true, strings.Join([]string{rec.HeadSHA, Stamp(rec.UpdatedAt), sha256Hex(rec.Answer)[:12]}, "|"), nil
	case "evidence":
		where := `evidence_id=?`
		if kind, target, ok := strings.Cut(ref.Value, ":"); ok {
			where, args = `kind=? AND target=?`, []any{kind, target}
		}
		q = `SELECT evidence_id||'|'||head_sha||'|'||output_hash FROM evidence WHERE ` + where +
			` AND status IN ('pass','waived') ORDER BY created_at DESC, rowid DESC LIMIT 1`
	case "pr":
		q, args = `SELECT fingerprint FROM dep_observations WHERE provider_ref=? AND observed=1 AND fingerprint<>''`, []any{ref.String()}
	case "slot":
		q, args = `SELECT provider_ref FROM dep_edges WHERE provider_ref=? AND state='satisfied' LIMIT 1`, []any{ref.String()}
	default:
		return false, "", newError(CodeDepInvalid, "invalid dependency reference %q", ref)
	}
	err = s.tx.QueryRowContext(s.ctx, q, args...).Scan(&fp)
	if errors.Is(err, sql.ErrNoRows) {
		return false, "", nil
	}
	return err == nil, fp, err
}

// TransitiveDepsFingerprint hashes the fingerprints of all providers upstream of
// refs; with none it returns "". It returns dep_unsatisfied when one is not
// satisfied, and dep_stale when one changed after its edge was satisfied.
func (s *Snapshot) TransitiveDepsFingerprint(refs ...string) (string, error) {
	for _, ref := range refs {
		if _, err := ParseDepRef(ref); err != nil {
			return "", err
		}
	}
	start, _ := json.Marshal(refs) // Strings always marshal.
	// UNION drops refs already reached, so a cycle ends the walk. A task
	// depends on what its latest root ask waits for.
	edges, err := s.depEdges(`WITH RECURSIVE upstream(ref) AS (
		SELECT value FROM json_each(?)
		UNION SELECT e.provider_ref FROM dep_edges e JOIN upstream u ON e.consumer_ref=u.ref
		UNION SELECT 'ask:'||m.message_id FROM upstream u JOIN messages m ON m.message_id=(
			SELECT message_id FROM messages WHERE task_id=substr(u.ref,6) AND kind='ask' AND re IS NULL ORDER BY seq DESC LIMIT 1)
			WHERE substr(u.ref,1,5)='task:'
	)`, `WHERE consumer_ref IN (SELECT ref FROM upstream)`, string(start))
	if err != nil || len(edges) == 0 {
		return "", err
	}
	var lines []string
	var stale error
	for _, e := range edges {
		satisfied, fp, err := s.ProviderFingerprint(e.Provider)
		if err != nil {
			return "", err
		}
		if e.State != "satisfied" || !satisfied {
			return "", newError(CodeDepUnsatisfied, "prerequisite %s is not satisfied", e.Provider)
		}
		if e.BoundFingerprint != "" && e.BoundFingerprint != fp { // Edges satisfied before schema 20 have none.
			stale = newError(CodeDepStale, "prerequisite %s changed after it was satisfied; remove and add its edge to accept the new outcome", e.Provider)
		}
		lines = append(lines, e.Provider.String()+"="+fp)
	}
	if stale != nil {
		return "", stale
	}
	slices.Sort(lines)
	return sha256Hex(strings.Join(slices.Compact(lines), "\n")), nil
}

// VerifyDepsSnapshot returns dep_stale when the prerequisites of refs no longer
// match the fingerprint recorded for them.
func (s *Snapshot) VerifyDepsSnapshot(recorded string, refs ...string) error {
	current, err := s.TransitiveDepsFingerprint(refs...)
	if err == nil && recorded != current {
		return newError(CodeDepStale, "prerequisites of %s changed since this was recorded; record it again", strings.Join(refs, ", "))
	}
	return err
}

// VerifyEvidenceDeps verifies the prerequisites recorded with ev against the
// current work references for its role and task.
func (s *Snapshot) VerifyEvidenceDeps(ev EvidenceRecord) error {
	refs, err := s.workRefs(ev.Role, ev.TaskID)
	if err != nil {
		return err
	}
	return s.VerifyDepsSnapshot(ev.DepsFingerprint, refs...)
}

// DepRefs returns the refs whose prerequisites gate DONE on the ask m. An ask
// filed on a verdict has none, so that a role that was refused can be answered.
// A newer root ask of the task takes the task over: it may wait for m itself.
func (s *Snapshot) DepRefs(m *Message) (refs []string, err error) {
	if filedOnVerdict(m) {
		return nil, nil
	}
	if m.ID != "" {
		refs = append(refs, "ask:"+m.ID)
	}
	if m.TaskID != "" {
		var newer bool
		err = s.tx.QueryRowContext(s.ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE task_id=? AND kind='ask' AND re IS NULL
			AND seq>(SELECT seq FROM messages WHERE message_id=?))`, m.TaskID, m.ID).Scan(&newer)
		if !newer {
			refs = append(refs, "task:"+m.TaskID)
		}
	}
	return refs, err
}

// workRefs returns the DepRefs of the open ask that role works on, the one its
// turn was shown or else the newest. With taskID only an ask of that task
// counts, and the task stands in for a missing one.
func (s *Snapshot) workRefs(role, taskID string) ([]string, error) {
	asks, err := s.messages(`WHERE recipient=?1 AND (kind='forward' OR kind='ask' AND re IS NULL) AND (?2='' OR task_id=?2)
		AND `+deliverableMessageStatePredicate("state")+`
		ORDER BY coalesce(message_id=(SELECT ask FROM role_turns WHERE role=?1), 0) DESC, seq DESC LIMIT 1`, role, taskID)
	if err != nil {
		return nil, err
	}
	if len(asks) > 0 {
		return s.DepRefs(&asks[0])
	}
	return s.DepRefs(&Message{TaskID: taskID})
}

// reviewRefs returns the workRefs of the worker in pane. Other roles review and
// merge the work of others, so their own asks say nothing about it.
func (s *Snapshot) reviewRefs(pane string) ([]string, error) {
	r, ok, err := s.RoleByPane(pane)
	if err != nil || !ok || pane == "" || r.Tier != TierWorker {
		return nil, err
	}
	return s.workRefs(r.Role, "")
}

// VerifyReviewDeps is VerifyDepsSnapshot for a review that the worker in pane
// relies on. Without an open ask there is nothing to verify.
func (s *Snapshot) VerifyReviewDeps(recorded, pane string) error {
	refs, err := s.reviewRefs(pane)
	if err != nil || len(refs) == 0 {
		return err
	}
	return s.VerifyDepsSnapshot(recorded, refs...)
}

// recordableDeps returns the fingerprint to record for work on refs, and err if
// set. Work may precede its prerequisites: it then records "", which no gate
// accepts once they are satisfied.
func (s *Snapshot) recordableDeps(refs []string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	fp, err := s.TransitiveDepsFingerprint(refs...)
	var e *Error
	if errors.As(err, &e) && (e.Code == CodeDepUnsatisfied || e.Code == CodeDepStale) {
		return "", nil
	}
	return fp, err
}

func sha256Hex(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
