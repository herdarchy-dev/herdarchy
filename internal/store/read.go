package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Snapshot is a consistent read-only view of the store.
type Snapshot struct {
	ctx context.Context
	tx  *sql.Tx
}

// Read checks the layout of root, opens the store read-only and calls fn
// with one snapshot at SchemaVersion. It never creates or changes the store.
// Every error it returns is an *Error.
func Read(ctx context.Context, root string, fn func(*Snapshot) error) error {
	path, err := checkLayout(root)
	if err != nil {
		return err
	}
	db, err := sql.Open("sqlite", dsn(path, true))
	if err != nil {
		return classify(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return classify(err)
	}
	defer tx.Rollback()
	if err := checkVersion(ctx, tx); err != nil {
		return classify(err)
	}
	return classify(fn(&Snapshot{ctx: ctx, tx: tx}))
}

// Enrollment returns the persisted enrollment. It returns store_unenrolled
// when there is none and store_enrollment_mismatch when it differs from
// seed.
func (s *Snapshot) Enrollment(seed Seed) (Identity, error) {
	var id Identity
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT s.store_id, s.machine_id, e.target, e.target_revision
		FROM enrollment e JOIN store s ON s.store_id = e.store_id`,
	).Scan(&id.StoreID, &id.MachineID, &id.Target, &id.TargetRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, newError(CodeUnenrolled, "the store has no local enrollment")
	}
	if err != nil {
		return Identity{}, err
	}
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT r.route_id, r.source_machine_id, r.source_store_id, k.kind
		FROM peer_routes r JOIN peer_route_kinds k ON k.route_id = r.route_id
		ORDER BY r.route_id`)
	if err != nil {
		return Identity{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var r Route
		var kind string
		if err := rows.Scan(&r.ID, &r.MachineID, &r.StoreID, &kind); err != nil {
			return Identity{}, err
		}
		if n := len(id.Routes); n > 0 && id.Routes[n-1].ID == r.ID {
			id.Routes[n-1].Kinds = append(id.Routes[n-1].Kinds, kind)
			continue
		}
		r.Kinds = []string{kind}
		id.Routes = append(id.Routes, r)
	}
	if err := rows.Err(); err != nil {
		return Identity{}, err
	}
	id.Routes = normalize(id.Routes)
	if !id.Matches(seed) {
		return Identity{}, newError(CodeEnrollmentMismatch,
			"the store is enrolled for a different machine, target or set of expected routes")
	}
	return id, nil
}

// RouteStatus returns the last recorded coverage status of each peer route
// that has one.
func (s *Snapshot) RouteStatus() (map[string]string, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT route_id, status FROM peer_route_status`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, status string
		if err := rows.Scan(&id, &status); err != nil {
			return nil, err
		}
		out[id] = status
	}
	return out, rows.Err()
}

// Role is one stored role.
type Role struct {
	ID         string
	Kind       string
	ParentID   *string
	ProjectID  *string
	MachineID  string
	Target     *string
	TargetRev  *int64
	Generation int64
	Phase      string
	// EvidenceRefs are ordered by ID.
	EvidenceRefs []string
	// Binding is the current binding when it has a persisted proof.
	Binding *Binding
	// Observation is the last observation of the current binding, if any.
	Observation *Observation
	// Worker is set for a role of kind worker.
	Worker *Worker
}

// Binding is a verified binding.
type Binding struct {
	ServerInstance string
	PaneID         string
	AgentSessionID string
	ProofRef       string
	VerifiedAt     time.Time
}

// Observation is a stored observation.
type Observation struct {
	ExecutionState string
	Complete       bool
	ObservedAt     time.Time
}

// Worker holds the Worker fields of a role.
type Worker struct {
	Mode            string
	TaskID          string
	TaskState       string
	ExecutionState  string
	ReportState     string
	CollectionState string
	ParkReason      *string
}

// Roles returns every stored role, ordered by ID.
func (s *Snapshot) Roles() ([]Role, error) {
	evidence, err := s.evidenceRefs()
	if err != nil {
		return nil, err
	}
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT r.role_id, r.kind, r.parent_id, r.project_id, r.machine_id,
		       r.target, r.target_revision, r.generation, r.phase,
		       w.role_id, w.mode, w.task_id, t.task_state, w.execution_state,
		       w.report_state, w.collection_state, w.park_reason,
		       b.server_instance, b.pane_id, b.agent_session_id, b.proof_ref, b.verified_at,
		       o.execution_state, o.complete, o.observed_at
		FROM roles r
		LEFT JOIN workers w ON w.role_id = r.role_id
		LEFT JOIN tasks t ON t.task_id = w.task_id
		LEFT JOIN bindings b ON b.role_id = r.role_id AND b.current = 1
		LEFT JOIN observations o ON o.binding_id = b.binding_id
		ORDER BY r.role_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var roles []Role
	for rows.Next() {
		var r Role
		var w struct {
			id, mode, task, taskState, execution, report, collection sql.NullString
			park                                                     sql.NullString
		}
		var b struct{ server, pane, session, proof, verified sql.NullString }
		var o struct {
			execution, observed sql.NullString
			complete            sql.NullInt64
		}
		if err := rows.Scan(&r.ID, &r.Kind, &r.ParentID, &r.ProjectID, &r.MachineID,
			&r.Target, &r.TargetRev, &r.Generation, &r.Phase,
			&w.id, &w.mode, &w.task, &w.taskState, &w.execution,
			&w.report, &w.collection, &w.park,
			&b.server, &b.pane, &b.session, &b.proof, &b.verified,
			&o.execution, &o.complete, &o.observed); err != nil {
			return nil, err
		}
		r.EvidenceRefs = evidence[r.ID]
		if r.Kind == "worker" {
			if !w.id.Valid {
				return nil, fmt.Errorf("worker %s has no worker record", r.ID)
			}
			r.Worker = &Worker{
				Mode:            w.mode.String,
				TaskID:          w.task.String,
				TaskState:       w.taskState.String,
				ExecutionState:  w.execution.String,
				ReportState:     w.report.String,
				CollectionState: w.collection.String,
			}
			if w.park.Valid {
				r.Worker.ParkReason = &w.park.String
			}
		}
		if b.proof.Valid {
			at, err := parseTime(b.verified.String)
			if err != nil {
				return nil, err
			}
			r.Binding = &Binding{ServerInstance: b.server.String, PaneID: b.pane.String,
				AgentSessionID: b.session.String, ProofRef: b.proof.String, VerifiedAt: at}
		}
		if o.execution.Valid {
			at, err := parseTime(o.observed.String)
			if err != nil {
				return nil, err
			}
			r.Observation = &Observation{ExecutionState: o.execution.String, Complete: o.complete.Int64 == 1, ObservedAt: at}
		}
		roles = append(roles, r)
	}
	return roles, rows.Err()
}

func (s *Snapshot) evidenceRefs() (map[string][]string, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT role_id, evidence_id FROM role_evidence ORDER BY role_id, evidence_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var role, id string
		if err := rows.Scan(&role, &id); err != nil {
			return nil, err
		}
		out[role] = append(out[role], id)
	}
	return out, rows.Err()
}

// Summary holds the stored counts and health of the store.
type Summary struct {
	Leads, Workers, Tasks, Unread int
	// OldestUnread is the occurrence time of the oldest unread entry, or nil.
	OldestUnread *time.Time
	// OpenBlockers are ordered by ID.
	OpenBlockers []Blocker
	// Health has an entry for each sampled service.
	Health map[string]Health
}

// Blocker is an open blocker.
type Blocker struct {
	ID       string
	Revision int64
}

// Health is a stored health sample.
type Health struct {
	State     string
	SampledAt time.Time
}

// HealthServices are the services with a health sample, in display order.
var HealthServices = []string{"patrol", "wake", "import"}

// Summary returns the counts, open blockers, unread entries and health.
// Unread entries are entries above the acknowledged position of any local
// queue.
func (s *Snapshot) Summary() (Summary, error) {
	var sum Summary
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT (SELECT count(*) FROM roles WHERE kind = 'lead'),
		       (SELECT count(*) FROM roles WHERE kind = 'worker'),
		       (SELECT count(*) FROM tasks),
		       (SELECT count(*) FROM queue_entries e JOIN queues q ON q.queue_id = e.queue_id WHERE e.seq > q.ack_seq)`,
	).Scan(&sum.Leads, &sum.Workers, &sum.Tasks, &sum.Unread)
	if err != nil {
		return Summary{}, err
	}
	if sum.Unread > 0 {
		var oldest string
		// An unparsable time sorts first and fails to parse below.
		err := s.tx.QueryRowContext(s.ctx, `
			SELECT e.occurred_at FROM queue_entries e JOIN queues q ON q.queue_id = e.queue_id
			WHERE e.seq > q.ack_seq ORDER BY julianday(e.occurred_at) LIMIT 1`).Scan(&oldest)
		if err != nil {
			return Summary{}, err
		}
		at, err := parseTime(oldest)
		if err != nil {
			return Summary{}, err
		}
		sum.OldestUnread = &at
	}
	if sum.OpenBlockers, err = s.openBlockers(); err != nil {
		return Summary{}, err
	}
	sum.Health, err = s.health()
	return sum, err
}

func (s *Snapshot) openBlockers() ([]Blocker, error) {
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT decision_id, revision FROM decisions WHERE kind = 'blocker' AND open = 1 ORDER BY decision_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Blocker{}
	for rows.Next() {
		var b Blocker
		if err := rows.Scan(&b.ID, &b.Revision); err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	return out, rows.Err()
}

func (s *Snapshot) health() (map[string]Health, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT component, state, sampled_at FROM health_samples`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Health{}
	for rows.Next() {
		var name, state, sampled string
		if err := rows.Scan(&name, &state, &sampled); err != nil {
			return nil, err
		}
		at, err := parseTime(sampled)
		if err != nil {
			return nil, err
		}
		out[name] = Health{State: state, SampledAt: at}
	}
	return out, rows.Err()
}

func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("stored time is not RFC 3339: %w", err)
	}
	return t.UTC(), nil
}
