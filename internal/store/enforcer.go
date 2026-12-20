package store

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
)

// PatrolNoticeInput describes one active episode observed by patrol or mail sweep.
type PatrolNoticeInput struct {
	EpisodeKey string
	Machine    string
	Kind       string
	Subject    string
	Body       string
}

// PatrolNotice is a persisted episode notification row.
type PatrolNotice struct {
	EpisodeKey string
	Machine    string
	Kind       string
	Subject    string
	MessageID  string
	NotifiedAt time.Time
	ResolvedAt *time.Time
}

// SyncPatrolNotices reconciles the active set of patrol/sweep episodes with
// patrol_notices and files one waking note from patrol to meta for each newly
// opened (or reopened after resolution) episode. Episodes that disappear from
// active (matching keyPrefix when non-empty) are marked resolved so a later
// recurrence will notify once again.
func (t *Tx) SyncPatrolNotices(keyPrefix string, active []PatrolNoticeInput) ([]Message, error) {
	nowStamp := Stamp(t.now)
	activeMap := make(map[string]PatrolNoticeInput, len(active))
	activeKeys := make([]string, 0, len(active))
	for _, in := range active {
		key := strings.TrimSpace(in.EpisodeKey)
		if key == "" || in.Machine == "" || in.Kind == "" || in.Subject == "" || strings.TrimSpace(in.Body) == "" {
			continue
		}
		if keyPrefix != "" && !strings.HasPrefix(key, keyPrefix) {
			continue
		}
		// Never file a patrol notice about meta to meta itself (avoids self-wakeup loops).
		if in.Subject == Meta {
			continue
		}
		if _, dup := activeMap[key]; dup {
			continue
		}
		in.EpisodeKey = key
		activeMap[key] = in
		activeKeys = append(activeKeys, key)
	}

	// Load existing rows under keyPrefix.
	var rows *sql.Rows
	var err error
	if keyPrefix == "" {
		rows, err = t.tx.QueryContext(t.ctx,
			`SELECT episode_key, resolved_at FROM patrol_notices`)
	} else {
		rows, err = t.tx.QueryContext(t.ctx,
			`SELECT episode_key, resolved_at FROM patrol_notices WHERE substr(episode_key, 1, ?) = ?`,
			utf8.RuneCountInString(keyPrefix), keyPrefix)
	}
	if err != nil {
		return nil, fmt.Errorf("read patrol_notices: %w", err)
	}
	existing := make(map[string]string)
	for rows.Next() {
		var k, resolved string
		if err := rows.Scan(&k, &resolved); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan patrol_notices: %w", err)
		}
		existing[k] = resolved
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate patrol_notices: %w", err)
	}
	_ = rows.Close()

	// Resolve any open episodes that are no longer active.
	for k, resolved := range existing {
		if resolved != "" {
			continue
		}
		if _, stillActive := activeMap[k]; !stillActive {
			if _, err := t.tx.ExecContext(t.ctx,
				`UPDATE patrol_notices SET resolved_at = ? WHERE episode_key = ?`,
				nowStamp, k); err != nil {
				return nil, fmt.Errorf("resolve patrol notice %s: %w", k, err)
			}
		}
	}

	// Notify meta once for every new or previously-resolved active episode.
	var sent []Message
	for _, key := range activeKeys {
		in := activeMap[key]
		if resolved, ok := existing[key]; ok && resolved == "" {
			continue
		}
		msg, err := t.Send(Message{
			From:  Patrol,
			To:    Meta,
			Kind:  KindNote,
			Body:  strings.TrimSpace(in.Body),
			Wakes: true,
		}, Patrol)
		if err != nil {
			return nil, fmt.Errorf("send patrol notice %s: %w", key, err)
		}
		if _, err := t.tx.ExecContext(t.ctx, `
			INSERT INTO patrol_notices (episode_key, machine, kind, subject, message_id, notified_at, resolved_at)
			VALUES (?, ?, ?, ?, ?, ?, '')
			ON CONFLICT(episode_key) DO UPDATE SET
				machine = excluded.machine,
				kind = excluded.kind,
				subject = excluded.subject,
				message_id = excluded.message_id,
				notified_at = excluded.notified_at,
				resolved_at = ''`,
			key, in.Machine, in.Kind, in.Subject, msg.ID, nowStamp); err != nil {
			return nil, fmt.Errorf("upsert patrol notice %s: %w", key, err)
		}
		sent = append(sent, msg)
	}
	return sent, nil
}

// EnforcerEvent records one hook or gate execution for R3 liveness verification.
type EnforcerEvent struct {
	EventID   string
	Enforcer  string
	Host      string
	Role      string
	SessionID string
	Decision  string
	Detail    string
	CreatedAt time.Time
}

const (
	// EnforcerHooksStale marks a session whose hooks passed an older hooks
	// revision than the binary's, once per session.
	EnforcerHooksStale = "hooks_stale"
	// EnforcerPatrolSighting is the first time patrol saw an agent's
	// session. It is not a hook call.
	EnforcerPatrolSighting = "patrol_sighting"
)

// RecordEnforcerEventOnce records ev unless an event of the same enforcer,
// role, and session exists, and reports whether it recorded it.
func (t *Tx) RecordEnforcerEventOnce(ev EnforcerEvent) (bool, error) {
	var n int
	if err := t.tx.QueryRowContext(t.ctx, `
		SELECT count(*) FROM enforcer_events WHERE enforcer = ? AND role = ? AND session_id = ?`,
		ev.Enforcer, ev.Role, ev.SessionID).Scan(&n); err != nil || n > 0 {
		return false, err
	}
	_, err := t.RecordEnforcerEvent(ev)
	return err == nil, err
}

// SightAgent records the first time patrol saw role run session, and
// returns that time and whether a hook of role ran since then or in session.
// Only rows that agent hooks write count; CLI records such as evidence_run do not.
func (t *Tx) SightAgent(role, session string) (time.Time, bool, error) {
	ev := EnforcerEvent{Enforcer: EnforcerPatrolSighting, Role: role, SessionID: session}
	if _, err := t.RecordEnforcerEventOnce(ev); err != nil {
		return time.Time{}, false, err
	}
	var first string
	var hooked bool
	err := t.tx.QueryRowContext(t.ctx, `
		SELECT s.created_at, EXISTS (SELECT 1 FROM enforcer_events e
			WHERE e.role = s.role AND (e.enforcer LIKE 'mail_hook_%' OR e.enforcer IN ('gate_bash', ?))
			AND (e.created_at >= s.created_at OR (s.session_id <> '' AND e.session_id = s.session_id)))
		FROM enforcer_events s WHERE s.enforcer = ? AND s.role = ? AND s.session_id = ?`,
		EnforcerHooksStale, EnforcerPatrolSighting, role, session).Scan(&first, &hooked)
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read patrol sighting: %w", err)
	}
	at, err := time.Parse(time.RFC3339Nano, first)
	return at, hooked, err
}

// HooksRevDetail starts the detail of every mail hook liveness event,
// followed by the hooks revision that the hook passed.
const HooksRevDetail = "hooks_rev="

// LatestHookRevs returns, for each role whose latest mail hook event names
// a hooks revision, that revision.
func (s *Snapshot) LatestHookRevs() (map[string]int, error) {
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT e.role, e.detail FROM enforcer_events e
		WHERE e.role <> '' AND e.enforcer LIKE 'mail_hook_%' AND e.created_at = (
			SELECT MAX(created_at) FROM enforcer_events WHERE role = e.role AND enforcer LIKE 'mail_hook_%')`)
	if err != nil {
		return nil, fmt.Errorf("query latest hook revisions: %w", err)
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var role, detail string
		if err := rows.Scan(&role, &detail); err != nil {
			return nil, fmt.Errorf("scan latest hook revisions: %w", err)
		}
		rest, ok := strings.CutPrefix(detail, HooksRevDetail)
		num, _, _ := strings.Cut(rest, " ")
		if rev, err := strconv.Atoi(num); ok && err == nil {
			out[role] = rev
		}
	}
	return out, rows.Err()
}

// RecordEnforcerEvent appends one entry to enforcer_events.
func (t *Tx) RecordEnforcerEvent(ev EnforcerEvent) (EnforcerEvent, error) {
	if strings.TrimSpace(ev.Enforcer) == "" {
		return EnforcerEvent{}, newError(CodePolicyRefused, "enforcer name must not be empty")
	}
	if ev.Decision == "" {
		ev.Decision = "ok"
	}
	ev.EventID = uuid.NewString()
	ev.CreatedAt = t.now.UTC()
	if _, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO enforcer_events (event_id, enforcer, host, role, session_id, decision, detail, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		ev.EventID, ev.Enforcer, ev.Host, ev.Role, ev.SessionID, ev.Decision, ev.Detail, Stamp(ev.CreatedAt)); err != nil {
		return EnforcerEvent{}, fmt.Errorf("insert enforcer_event: %w", err)
	}
	return ev, nil
}

// EnforcerSeenRoles returns the set of roles that have recorded at least one
// enforcer event (any time, or since cutoff when !cutoff.IsZero()).
func (s *Snapshot) EnforcerSeenRoles(cutoff time.Time) (map[string]time.Time, error) {
	var rows *sql.Rows
	var err error
	if cutoff.IsZero() {
		rows, err = s.tx.QueryContext(s.ctx,
			`SELECT role, MAX(created_at) FROM enforcer_events WHERE role <> '' AND enforcer <> ? GROUP BY role`,
			EnforcerPatrolSighting)
	} else {
		rows, err = s.tx.QueryContext(s.ctx,
			`SELECT role, MAX(created_at) FROM enforcer_events WHERE role <> '' AND enforcer <> ? AND created_at >= ? GROUP BY role`,
			EnforcerPatrolSighting, Stamp(cutoff))
	}
	if err != nil {
		return nil, fmt.Errorf("query enforcer_events by role: %w", err)
	}
	defer rows.Close()
	out := make(map[string]time.Time)
	for rows.Next() {
		var role, ts string
		if err := rows.Scan(&role, &ts); err != nil {
			return nil, fmt.Errorf("scan enforcer_events: %w", err)
		}
		parsed, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			continue
		}
		out[role] = parsed
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate enforcer_events: %w", err)
	}
	return out, nil
}

// RecentEnforcerEvents returns the most recent limit entries from enforcer_events.
func (s *Snapshot) RecentEnforcerEvents(limit int) ([]EnforcerEvent, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT event_id, enforcer, host, role, session_id, decision, detail, created_at
		FROM enforcer_events
		ORDER BY created_at DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, fmt.Errorf("query recent enforcer_events: %w", err)
	}
	defer rows.Close()
	var list []EnforcerEvent
	for rows.Next() {
		var ev EnforcerEvent
		var ts string
		if err := rows.Scan(&ev.EventID, &ev.Enforcer, &ev.Host, &ev.Role, &ev.SessionID, &ev.Decision, &ev.Detail, &ts); err != nil {
			return nil, fmt.Errorf("scan recent enforcer_events: %w", err)
		}
		if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
			ev.CreatedAt = parsed
		}
		list = append(list, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate recent enforcer_events: %w", err)
	}
	return list, nil
}
