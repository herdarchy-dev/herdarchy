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
		e.Condition, e.State, nullableString(e.BoundFingerprint), e.CreatedBy, Stamp(now), Stamp(now))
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
		detail=excluded.detail, checked_at=excluded.checked_at`, p.String(), observed, nullableString(fingerprint), detail, Stamp(t.now))
	if err != nil {
		return fmt.Errorf("upsert dependency observation: %w", err)
	}
	return nil
}

func nullableString(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
