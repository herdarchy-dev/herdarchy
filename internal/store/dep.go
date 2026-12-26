package store

import (
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	StateWaiting   = "waiting"
	CodeDepCycle   = "dep_cycle"
	CodeDepInvalid = "dep_invalid"
)

var depPR = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)
var depEvidenceKind = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// DepRef is a validated reference to a dependency provider or consumer.
type DepRef struct{ Kind, Value string }

func (r DepRef) String() string { return r.Kind + ":" + r.Value }

// ParseDepRef validates ask, task, PR, decision, and evidence references.
func ParseDepRef(s string) (DepRef, error) {
	parts := strings.SplitN(s, ":", 2)
	bad := func() (DepRef, error) {
		return DepRef{}, newError(CodeDepInvalid, "invalid dependency reference %q", s)
	}
	if len(parts) != 2 || parts[1] == "" {
		return bad()
	}
	r := DepRef{Kind: parts[0], Value: parts[1]}
	switch r.Kind {
	case "ask", "task", "decision":
		if ValidTaskID(r.Value) != nil {
			return bad()
		}
	case "pr":
		if !depPR.MatchString(r.Value) {
			return bad()
		}
	case "evidence":
		p := strings.SplitN(r.Value, ":", 2)
		if len(p) == 1 {
			if ValidTaskID(p[0]) != nil {
				return bad()
			}
		} else if !depEvidenceKind.MatchString(p[0]) || ValidTaskID(p[1]) != nil {
			return bad()
		}
	default:
		return bad()
	}
	return r, nil
}

// DepEdge is a directed prerequisite edge from Consumer to Provider.
type DepEdge struct {
	ID, Condition, State, BoundFingerprint, CreatedBy string
	Consumer, Provider                                DepRef
	CreatedAt, UpdatedAt                              time.Time
}

// AddDepEdge inserts an edge and rejects any edge that would close a cycle.
// Tx transactions use BEGIN IMMEDIATE, so the check and insert are serialized.
func (t *Tx) AddDepEdge(e DepEdge) (DepEdge, error) {
	c, err := ParseDepRef(e.Consumer.String())
	if err != nil {
		return DepEdge{}, err
	}
	p, err := ParseDepRef(e.Provider.String())
	if err != nil {
		return DepEdge{}, err
	}
	if ValidTaskID(e.Condition) != nil || strings.TrimSpace(e.CreatedBy) == "" {
		return DepEdge{}, newError(CodeDepInvalid, "dependency condition and creator must be non-empty")
	}
	var cycle bool
	err = t.tx.QueryRowContext(t.ctx, `WITH RECURSIVE reachable(ref) AS (
		SELECT ? UNION SELECT e.provider_ref FROM dep_edges e JOIN reachable r ON e.consumer_ref = r.ref
		UNION SELECT 'ask:' || m.message_id FROM messages m JOIN reachable r ON r.ref = 'task:' || m.task_id
			WHERE m.kind='ask' AND m.re IS NULL AND m.task_id IS NOT NULL
	) SELECT EXISTS (SELECT 1 FROM reachable WHERE ref = ?)`, p.String(), c.String()).Scan(&cycle)
	if err != nil {
		return DepEdge{}, err
	}
	if cycle {
		return DepEdge{}, newError(CodeDepCycle, "dependency %s -> %s would create a cycle", c, p)
	}
	now := t.now.UTC()
	e.ID, e.Consumer, e.Provider, e.State, e.CreatedAt, e.UpdatedAt = uuid.NewString(), c, p, "pending", now, now
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO dep_edges
		(edge_id, consumer_kind, consumer_ref, provider_kind, provider_ref, condition, state, bound_fingerprint, created_by, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, e.ID, c.Kind, c.String(), p.Kind, p.String(),
		e.Condition, e.State, nullIfEmpty(e.BoundFingerprint), e.CreatedBy, Stamp(now), Stamp(now))
	if err != nil {
		return DepEdge{}, newError(CodeDepInvalid, "dependency edge already exists or is invalid: %v", err)
	}
	return e, nil
}

// RemoveDepEdge removes an edge by ID and reports whether it existed.
func (t *Tx) RemoveDepEdge(id string) (bool, error) {
	r, err := t.tx.ExecContext(t.ctx, `DELETE FROM dep_edges WHERE edge_id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	return n != 0, err
}

// ListDepEdges returns all dependency edges in creation order.
func (s *Snapshot) ListDepEdges() ([]DepEdge, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT edge_id, consumer_ref, provider_ref, condition, state,
		coalesce(bound_fingerprint, ''), created_by, created_at, updated_at FROM dep_edges ORDER BY created_at, edge_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DepEdge
	for rows.Next() {
		var e DepEdge
		var c, p, created, updated string
		if err := rows.Scan(&e.ID, &c, &p, &e.Condition, &e.State, &e.BoundFingerprint, &e.CreatedBy, &created, &updated); err != nil {
			return nil, err
		}
		if e.Consumer, err = ParseDepRef(c); err != nil {
			return nil, err
		}
		if e.Provider, err = ParseDepRef(p); err != nil {
			return nil, err
		}
		if e.CreatedAt, err = parseTime(created); err != nil {
			return nil, err
		}
		if e.UpdatedAt, err = parseTime(updated); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

// UpsertDepObservation replaces the current observation for a validated provider.
func (t *Tx) UpsertDepObservation(ref string, observed bool, fingerprint, detail string) error {
	p, err := ParseDepRef(ref)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO dep_observations
		(provider_ref, observed, fingerprint, detail, checked_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(provider_ref) DO UPDATE SET observed=excluded.observed, fingerprint=excluded.fingerprint,
		detail=excluded.detail, checked_at=excluded.checked_at`, p.String(), observed, nullIfEmpty(fingerprint), detail, Stamp(t.now))
	if err != nil {
		return fmt.Errorf("upsert dependency observation: %w", err)
	}
	return nil
}

// UnblockedRecipients returns unique recipients whose dependency-gated asks
// became sent in this transaction, for callers to pass to nudgeWaiting.
func (t *Tx) UnblockedRecipients() []string {
	return append([]string(nil), t.unblockedRecipients...)
}

func (t *Tx) evaluateLocalProvider(ref, actor string) error {
	p, err := ParseDepRef(ref)
	if err != nil {
		if strings.HasPrefix(ref, "decision:") || strings.HasPrefix(ref, "evidence:") {
			return nil
		}
		return err
	}
	if p.Kind == "pr" {
		return err
	}
	state := ""
	switch p.Kind {
	case "ask":
		err = t.tx.QueryRowContext(t.ctx, `SELECT state FROM messages WHERE message_id=? AND kind IN ('ask','forward')`, p.Value).Scan(&state)
	case "task":
		err = t.tx.QueryRowContext(t.ctx, `SELECT state FROM messages WHERE task_id=? AND kind='ask' AND re IS NULL ORDER BY seq LIMIT 1`, p.Value).Scan(&state)
	case "decision":
		var status, answer string
		err = t.tx.QueryRowContext(t.ctx, `SELECT status,answer FROM decisions WHERE decision_key=?`, p.Value).Scan(&status, &answer)
		if err == nil && status == DecisionAnswered {
			state = "satisfied"
			if isDeniedAnswer(answer) {
				state = "failed"
			}
		}
	case "evidence":
		if kind, target, ok := strings.Cut(p.Value, ":"); ok {
			var found bool
			err = t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM evidence WHERE kind=? AND target=? AND status='pass')`, kind, target).Scan(&found)
			if err == nil && found {
				state = "satisfied"
			}
		} else {
			var status string
			err = t.tx.QueryRowContext(t.ctx, `SELECT status FROM evidence WHERE evidence_id=?`, p.Value).Scan(&status)
			if err == nil && status == EvidencePass {
				state = "satisfied"
			}
		}
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	if p.Kind == "ask" || p.Kind == "task" {
		switch state {
		case StateAnswered:
			state = "satisfied"
		case StateClosed:
			state = "failed"
		default:
			return nil
		}
	}
	if state == "" {
		return nil
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT edge_id,consumer_ref FROM dep_edges WHERE provider_ref=? AND state='pending'`, p.String())
	if err != nil {
		return err
	}
	type affected struct{ id, consumer string }
	var edges []affected
	for rows.Next() {
		var e affected
		if err := rows.Scan(&e.id, &e.consumer); err != nil {
			rows.Close()
			return err
		}
		edges = append(edges, e)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	consumers := map[string]bool{}
	for _, e := range edges {
		if state == "failed" {
			var hadFailure bool
			if err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM dep_edges WHERE consumer_ref=? AND state='failed')`, e.consumer).Scan(&hadFailure); err != nil {
				return err
			}
			if !hadFailure {
				consumers[e.consumer] = true
			} else if _, ok := consumers[e.consumer]; !ok {
				consumers[e.consumer] = false
			}
		} else if _, ok := consumers[e.consumer]; !ok {
			consumers[e.consumer] = false
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE dep_edges SET state=?,updated_at=? WHERE edge_id=? AND state='pending'`, state, Stamp(t.now), e.id); err != nil {
			return err
		}
	}
	for consumer, notify := range consumers {
		if err := t.evaluateConsumer(consumer, actor, notify); err != nil {
			return err
		}
	}
	return nil
}

func (t *Tx) evaluateConsumer(ref, actor string, notify bool) error {
	c, err := ParseDepRef(ref)
	if err != nil || c.Kind != "ask" {
		return err
	}
	m, err := t.Message(c.Value)
	if err != nil || m == nil || m.State != StateWaiting {
		return err
	}
	var total, failed, pending int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT count(*),sum(state='failed'),sum(state<>'satisfied') FROM dep_edges WHERE consumer_ref=?`, ref).
		Scan(&total, &failed, &pending); err != nil {
		return err
	}
	if failed > 0 {
		if !notify {
			return nil
		}
		var provider string
		if err := t.tx.QueryRowContext(t.ctx, `SELECT provider_ref FROM dep_edges WHERE consumer_ref=? AND state='failed' ORDER BY created_at,edge_id LIMIT 1`, ref).Scan(&provider); err != nil {
			return err
		}
		_, err = t.Send(Message{From: m.To, To: m.From, Kind: KindNote, Re: &m.ID, Wakes: true,
			Body: "Prerequisite failed: " + provider}, actor)
		return err
	}
	if total == 0 || pending != 0 {
		return nil
	}
	due := t.now.Add(time.Duration(m.DueAfterSec) * time.Second)
	_, err = t.tx.ExecContext(t.ctx, `UPDATE messages SET state='sent',due=? WHERE message_id=? AND state='waiting'`, Stamp(due), m.ID)
	if err != nil {
		return err
	}
	if err := t.event(m.ID, StateSent, actor); err != nil {
		return err
	}
	if !slices.Contains(t.unblockedRecipients, m.To) {
		t.unblockedRecipients = append(t.unblockedRecipients, m.To)
	}
	return nil
}
