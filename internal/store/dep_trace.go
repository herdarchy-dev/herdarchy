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
		q = `SELECT message_id||'|'||` + answeredEvent + ` FROM messages m WHERE state='answered'
			AND seq=(SELECT max(seq) FROM messages WHERE task_id=? AND kind='ask' AND re IS NULL)`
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
		UNION SELECT 'ask:'||m.message_id FROM messages m JOIN upstream u ON u.ref='task:'||m.task_id
			WHERE m.seq=(SELECT max(seq) FROM messages WHERE task_id=m.task_id AND kind='ask' AND re IS NULL)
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
		if e.BoundFingerprint != fp {
			stale = newError(CodeDepStale, "prerequisite %s changed after it was satisfied", e.Provider)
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
		return newError(CodeDepStale, "prerequisites of %s changed since they were recorded", strings.Join(refs, ", "))
	}
	return err
}

func sha256Hex(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }
