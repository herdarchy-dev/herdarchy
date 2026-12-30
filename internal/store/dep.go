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

	CodeDepUnsatisfied = "dep_unsatisfied" // An upstream prerequisite is not satisfied.
	CodeDepStale       = "dep_stale"       // An upstream prerequisite changed since it was recorded.
)

var depPR = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[1-9][0-9]*$`)
var depEvidenceKind = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

// DepRef is a validated reference to a dependency provider or consumer.
type DepRef struct{ Kind, Value string }

func (r DepRef) String() string { return r.Kind + ":" + r.Value }

// ParseDepRef validates dependency references.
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
	case "slot":
		if !ValidOverrideKey(OverrideMaxConcurrentPrefix + r.Value) {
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
	if c.Kind == "slot" {
		return DepEdge{}, newError(CodeDepInvalid, "slot references cannot be dependency consumers")
	}
	if e.Condition != "complete" || strings.TrimSpace(e.CreatedBy) == "" {
		return DepEdge{}, newError(CodeDepInvalid, "dependency condition must be complete and creator must be non-empty")
	}
	var cycle bool
	err = t.tx.QueryRowContext(t.ctx, `WITH RECURSIVE reachable(ref) AS (
		SELECT ? UNION SELECT e.provider_ref FROM dep_edges e JOIN reachable r ON e.consumer_ref = r.ref
			AND NOT EXISTS (SELECT 1 FROM messages WHERE 'ask:'||message_id=e.consumer_ref AND state<>'waiting')
		UNION SELECT 'ask:' || m.message_id FROM reachable r JOIN messages m ON m.message_id=(
			SELECT message_id FROM messages WHERE task_id=substr(r.ref,6) AND kind='ask' AND re IS NULL ORDER BY seq DESC LIMIT 1)
			WHERE substr(r.ref,1,5)='task:' AND m.state='waiting'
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
	if evaluate {
		if p.Kind != "pr" && p.Kind != "slot" {
			if err := t.evaluateLocalProvider(p.String(), e.CreatedBy); err != nil {
				return DepEdge{}, err
			}
		}
		if err := t.tx.QueryRowContext(t.ctx, `SELECT state, coalesce(bound_fingerprint, '') FROM dep_edges WHERE edge_id=?`, e.ID).Scan(&e.State, &e.BoundFingerprint); err != nil {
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
func (s *Snapshot) ListDepEdges() ([]DepEdge, error) { return s.depEdges("", "") }

func (s *Snapshot) RefreshDepEdge(e *DepEdge) error {
	return s.tx.QueryRowContext(s.ctx, `SELECT state,coalesce(bound_fingerprint,'') FROM dep_edges WHERE edge_id=?`, e.ID).
		Scan(&e.State, &e.BoundFingerprint)
}

func (s *Snapshot) depEdges(with, where string, args ...any) ([]DepEdge, error) {
	rows, err := s.tx.QueryContext(s.ctx, with+` SELECT edge_id, consumer_ref, provider_ref, condition, state,
		coalesce(bound_fingerprint, ''), created_by, created_at, updated_at FROM dep_edges `+where+` ORDER BY created_at, edge_id`, args...)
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
// A failed look (observed false) keeps the outcome of an earlier successful one.
func (t *Tx) UpsertDepObservation(ref string, observed bool, fingerprint, detail string) error {
	p, err := ParseDepRef(ref)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(t.ctx, `INSERT INTO dep_observations
		(provider_ref, observed, fingerprint, detail, checked_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(provider_ref) DO UPDATE SET observed=max(observed AND coalesce(fingerprint,'')<>'', excluded.observed),
		fingerprint=iif(observed AND fingerprint<>'' AND NOT excluded.observed, fingerprint, excluded.fingerprint),
		detail=excluded.detail, checked_at=excluded.checked_at`, p.String(), observed, nullIfEmpty(fingerprint), detail, Stamp(t.now))
	if err != nil {
		return fmt.Errorf("upsert dependency observation: %w", err)
	}
	return nil
}

func (t *Tx) ObserveDepProvider(ref, state string, observed bool, fingerprint, detail, actor string) (int, error) {
	if err := t.UpsertDepObservation(ref, observed, fingerprint, detail); err != nil {
		return 0, err
	}
	if state != "satisfied" && state != "failed" {
		return 0, nil
	}
	return t.advanceDepProvider(ref, state, fingerprint, actor, true)
}

// advanceDepProvider moves the edges of ref to state. Only an edge that becomes
// satisfied is bound to fingerprint, so that a later change shows as stale.
func (t *Tx) advanceDepProvider(ref, state, fingerprint, actor string, pendingOnly bool) (int, error) {
	r, err := t.tx.ExecContext(t.ctx, `UPDATE dep_edges SET state=?1,updated_at=?2,bound_fingerprint=CASE ?1 WHEN 'satisfied' THEN ?3 ELSE bound_fingerprint END
		WHERE provider_ref=?4 AND state<>?1 AND (?5=0 OR state='pending')`, state, Stamp(t.now), nullIfEmpty(fingerprint), ref, pendingOnly)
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
	if err != nil || p.Kind == "pr" || p.Kind == "slot" { // Slot edges are released by EvaluateSlots.
		return nil
	}
	satisfied, fingerprint, err := t.ProviderFingerprint(p)
	if err != nil {
		return err
	}
	if satisfied {
		_, err = t.advanceDepProvider(p.String(), "satisfied", fingerprint, actor, false)
		return err
	}
	state := ""
	switch p.Kind {
	case "ask":
		err = t.tx.QueryRowContext(t.ctx, `SELECT state FROM messages WHERE message_id=? AND kind IN ('ask','forward')`, p.Value).Scan(&state)
	case "task":
		var roots, unsettled, answered, closed int
		err = t.tx.QueryRowContext(t.ctx, `SELECT count(*),
			coalesce(sum(state IN ('sent','delivered','waiting')),0),
			coalesce(sum(state='answered'),0),
			coalesce(sum(state='closed'),0)
			FROM messages WHERE task_id=? AND kind='ask' AND re IS NULL`, p.Value).
			Scan(&roots, &unsettled, &answered, &closed)
		if err == nil {
			if unsettled > 0 || answered > 0 || roots == 0 || closed == 0 {
				return nil
			}
			state = StateClosed
		}
	case "decision":
		err = t.tx.QueryRowContext(t.ctx, `SELECT status FROM decisions WHERE decision_key=?`, p.Value).Scan(&state)
	}
	if err != nil && err != sql.ErrNoRows {
		return err
	}
	switch state {
	case StateClosed, DecisionAnswered: // An answered decision that does not satisfy was denied.
		state = "failed"
	case DecisionOpen:
		state = "pending"
	default:
		return nil
	}
	_, err = t.advanceDepProvider(p.String(), state, "", actor, false)
	return err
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
			return nil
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
	t.recordWake(m.To)
	return nil
}
