package store

import (
	"database/sql"
	"fmt"
	"regexp"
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
	return t.addDepEdge(e, true)
}

func (t *Tx) addDepEdge(e DepEdge, evaluate bool) (DepEdge, error) {
	c, err := ParseDepRef(e.Consumer.String())
	if err != nil {
		return DepEdge{}, err
	}
	p, err := ParseDepRef(e.Provider.String())
	if err != nil {
		return DepEdge{}, err
	}
	if e.Condition != "complete" || strings.TrimSpace(e.CreatedBy) == "" {
		return DepEdge{}, newError(CodeDepInvalid, "dependency condition must be complete and creator must be non-empty")
	}
	var cycle bool
	err = t.tx.QueryRowContext(t.ctx, `WITH RECURSIVE reachable(ref) AS (
		SELECT ? UNION SELECT e.provider_ref FROM dep_edges e JOIN reachable r ON e.consumer_ref = r.ref
			AND NOT EXISTS (SELECT 1 FROM messages WHERE 'ask:'||message_id=e.consumer_ref AND state<>'waiting')
		UNION SELECT 'ask:' || m.message_id FROM messages m JOIN reachable r ON r.ref = 'task:' || m.task_id
			WHERE m.kind='ask' AND m.re IS NULL AND m.task_id IS NOT NULL AND m.state='waiting' AND m.seq=(SELECT max(seq) FROM messages WHERE task_id=m.task_id AND kind='ask' AND re IS NULL)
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
	if evaluate && p.Kind != "pr" {
		if err := t.evaluateLocalProvider(p.String(), e.CreatedBy); err != nil {
			return DepEdge{}, err
		}
		if err := t.tx.QueryRowContext(t.ctx, `SELECT state FROM dep_edges WHERE edge_id=?`, e.ID).Scan(&e.State); err != nil {
			return DepEdge{}, err
		}
	}
	return e, nil
}

// RemoveDepEdge removes an edge by ID and reports whether it existed.
func (t *Tx) RemoveDepEdge(id string) (bool, error) {
	var consumer string
	if err := t.tx.QueryRowContext(t.ctx, `SELECT consumer_ref FROM dep_edges WHERE edge_id=?`, id).Scan(&consumer); err == sql.ErrNoRows {
		return false, nil
	} else if err != nil {
		return false, err
	}
	r, err := t.tx.ExecContext(t.ctx, `DELETE FROM dep_edges WHERE edge_id = ?`, id)
	if err != nil {
		return false, err
	}
	n, err := r.RowsAffected()
	if err == nil && strings.HasPrefix(consumer, "ask:") {
		err = t.evaluateConsumer(strings.TrimPrefix(consumer, "ask:"), "dep rm", "")
	}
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

// ObserveDepProvider records an external observation and advances its pending edges.
func (t *Tx) ObserveDepProvider(ref, state string, observed bool, fingerprint, detail, actor string) (int, error) {
	if err := t.UpsertDepObservation(ref, observed, fingerprint, detail); err != nil {
		return 0, err
	}
	if state != "satisfied" && state != "failed" {
		return 0, nil
	}
	r, err := t.tx.ExecContext(t.ctx, `UPDATE dep_edges SET state=?,updated_at=? WHERE provider_ref=? AND state='pending'`, state, Stamp(t.now), ref)
	if err != nil {
		return 0, err
	}
	n, err := r.RowsAffected()
	if err != nil || n == 0 {
		return int(n), err
	}
	rows, err := t.tx.QueryContext(t.ctx, `SELECT DISTINCT m.message_id FROM dep_edges e JOIN messages m ON e.consumer_ref='ask:'||m.message_id WHERE e.provider_ref=? AND e.state=? AND m.state='waiting'`, ref, state)
	if err != nil {
		return int(n), err
	}
	var asks []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return int(n), err
		}
		asks = append(asks, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return int(n), err
	}
	if err := rows.Close(); err != nil {
		return int(n), err
	}
	failedProvider := ""
	if state == "failed" {
		failedProvider = ref
	}
	for _, id := range asks {
		if err := t.evaluateConsumer(id, actor, failedProvider); err != nil {
			return int(n), err
		}
	}
	return int(n), nil
}

func (t *Tx) UnblockedAsks() []Message {
	return append([]Message(nil), t.unblockedAsks...)
}

func (t *Tx) evaluateLocalProvider(ref, actor string) error {
	p, err := ParseDepRef(ref)
	if err != nil {
		return nil
	}
	state := ""
	switch p.Kind {
	case "ask":
		err = t.tx.QueryRowContext(t.ctx, `SELECT state FROM messages WHERE message_id=? AND kind IN ('ask','forward')`, p.Value).Scan(&state)
	case "task":
		err = t.tx.QueryRowContext(t.ctx, `SELECT state FROM messages WHERE task_id=? AND kind='ask' AND re IS NULL ORDER BY seq DESC LIMIT 1`, p.Value).Scan(&state)
	case "decision":
		var status, answer string
		err = t.tx.QueryRowContext(t.ctx, `SELECT status,answer FROM decisions WHERE decision_key=?`, p.Value).Scan(&status, &answer)
		if err == nil && status == DecisionAnswered {
			state = "satisfied"
			if isDeniedAnswer(answer) {
				state = "failed"
			}
		} else if err == nil && status == DecisionOpen {
			state = "pending"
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
	rows, err := t.tx.QueryContext(t.ctx, `SELECT e.edge_id,m.message_id
		FROM dep_edges e JOIN messages m ON e.consumer_ref='ask:'||m.message_id WHERE e.consumer_kind='ask' AND m.state='waiting' AND e.provider_ref=? AND e.state<>? ORDER BY e.consumer_ref,e.edge_id`, p.String(), state)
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
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	failedProvider := ""
	if state == "failed" {
		failedProvider = p.String()
	}
	for i, e := range edges {
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE dep_edges SET state=?,updated_at=? WHERE edge_id=?`, state, Stamp(t.now), e.id); err != nil {
			return err
		}
		if i == len(edges)-1 || edges[i+1].consumer != e.consumer {
			if err := t.evaluateConsumer(e.consumer, actor, failedProvider); err != nil {
				return err
			}
		}
	}
	return nil
}

func (t *Tx) evaluateConsumer(id, actor, failedProvider string) error {
	ref := "ask:" + id
	m, err := t.Message(id)
	if err != nil {
		return err
	}
	if m == nil || m.State != StateWaiting {
		return nil
	}
	var failed, pending int
	if err := t.tx.QueryRowContext(t.ctx, `SELECT coalesce(sum(state='failed'),0),coalesce(sum(state<>'satisfied'),0) FROM dep_edges WHERE consumer_ref=?`, ref).
		Scan(&failed, &pending); err != nil {
		return err
	}
	if failed > 0 {
		if failedProvider == "" {
			if err := t.tx.QueryRowContext(t.ctx, `SELECT provider_ref FROM dep_edges WHERE consumer_ref=? AND state='failed' ORDER BY edge_id LIMIT 1`, ref).Scan(&failedProvider); err != nil {
				return err
			}
		}
		body := "Prerequisite failed: " + failedProvider
		var exists bool
		if err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE kind='note' AND re=? AND sender=? AND recipient=? AND wakes=1 AND body=?)`,
			m.ID, m.To, m.From, body).Scan(&exists); err != nil || exists {
			return err
		}
		_, err = t.Send(Message{From: m.To, To: m.From, Kind: KindNote, Re: &m.ID, Wakes: true, Body: body}, actor)
		return err
	}
	if pending != 0 {
		return nil
	}
	due := t.now.Add(time.Duration(m.DueAfterSec) * time.Second)
	_, err = t.tx.ExecContext(t.ctx, `UPDATE messages SET state='sent',due=? WHERE message_id=?`, Stamp(due), m.ID)
	if err != nil {
		return err
	}
	if err := t.event(m.ID, StateSent, actor); err != nil {
		return err
	}
	m.State, m.Due = StateSent, &due
	t.unblockedAsks = append(t.unblockedAsks, *m)
	return nil
}
