package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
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
	PaneID     string
	Body       string
}

// PatrolNoticeScope records inspected machines and whether the remote list is complete.
type PatrolNoticeScope struct {
	InspectedMachines   []string
	ListedMachines      []string
	MachineListComplete bool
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

// PatrolEpisodeKind maps related finding kinds to their shared episode kind.
func PatrolEpisodeKind(kind string) string {
	if kind == "ssh_timeout" || kind == "ssh_unreachable" || kind == "ssh_auth_failed" || kind == "ssh_error" {
		return "ssh_connection"
	}
	if kind == "orphan_worktree" || kind == "dirty_orphan_worktree" {
		return "orphan_workspace"
	}
	return kind
}

type patrolNoticeRow struct {
	resolved  string
	machine   string
	kind      string
	subject   string
	notified  string
	recipient string
}

const patrolNoticeLeadEscalationAfter = 60 * time.Minute

// SyncPatrolNotices reconciles the active set of patrol/sweep episodes with
// patrol_notices and files notices for newly opened (or reopened after
// resolution) episodes. Local blocked and leftover_tab episodes for a Worker
// with an active Lead parent go to that Lead first; unresolved episodes then
// escalate to meta. Episodes that disappear from active (matching keyPrefix
// when non-empty) are marked resolved so a later recurrence starts again.
// A nil scope resolves every inactive episode; a non-nil scope limits resolution
// to inspected machines, removed hosts, or cleared host issues. New SSH connection episodes share one waking note per pass.
func (t *Tx) SyncPatrolNotices(keyPrefix string, active []PatrolNoticeInput, scope *PatrolNoticeScope) ([]Message, error) {
	nowStamp := Stamp(t.now)
	activeMap := make(map[string]PatrolNoticeInput, len(active))
	activeKeys := make([]string, 0, len(active))
	type episodeID struct{ machine, subject, kind string }
	activeEpisodes := make(map[episodeID]string)
	hostIssues := make(map[string]bool)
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
		activeEpisodes[episodeID{in.Machine, in.Subject, PatrolEpisodeKind(in.Kind)}] = key
		if in.Subject == in.Machine && in.PaneID == "" {
			hostIssues[in.Machine] = true
		}
	}

	// Load existing rows under keyPrefix.
	rows, err := t.tx.QueryContext(t.ctx,
		`SELECT n.episode_key, n.resolved_at, n.machine, n.kind, n.subject,
		       n.notified_at, COALESCE(m.recipient, '')
		 FROM patrol_notices n LEFT JOIN messages m ON m.message_id = n.message_id
		 WHERE ? = '' OR substr(n.episode_key, 1, ?) = ?`,
		keyPrefix, utf8.RuneCountInString(keyPrefix), keyPrefix)
	if err != nil {
		return nil, fmt.Errorf("read patrol_notices: %w", err)
	}
	existing := make(map[string]patrolNoticeRow)
	for rows.Next() {
		var k string
		var row patrolNoticeRow
		if err := rows.Scan(&k, &row.resolved, &row.machine, &row.kind, &row.subject,
			&row.notified, &row.recipient); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan patrol_notices: %w", err)
		}
		existing[k] = row
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterate patrol_notices: %w", err)
	}
	_ = rows.Close()

	for oldKey, row := range existing {
		if row.resolved != "" || PatrolEpisodeKind(row.kind) == row.kind {
			continue
		}
		key := activeEpisodes[episodeID{row.machine, row.subject, PatrolEpisodeKind(row.kind)}]
		if key == "" || key == oldKey {
			continue
		}
		if current, ok := existing[key]; ok {
			if current.resolved == "" {
				if _, err := t.tx.ExecContext(t.ctx, `UPDATE patrol_notices SET resolved_at = ? WHERE episode_key = ?`, nowStamp, oldKey); err != nil {
					return nil, fmt.Errorf("resolve duplicate patrol notice %s: %w", oldKey, err)
				}
				row.resolved = nowStamp
				existing[oldKey] = row
				continue
			}
			if _, err := t.tx.ExecContext(t.ctx, `DELETE FROM patrol_notices WHERE episode_key = ?`, key); err != nil {
				return nil, fmt.Errorf("remove resolved patrol notice %s: %w", key, err)
			}
			delete(existing, key)
		}
		if _, err := t.tx.ExecContext(t.ctx, `UPDATE patrol_notices SET episode_key = ? WHERE episode_key = ?`, key, oldKey); err != nil {
			return nil, fmt.Errorf("re-key patrol notice %s: %w", oldKey, err)
		}
		delete(existing, oldKey)
		existing[key] = row
	}

	// Resolve any open episodes that are no longer active.
	for k, row := range existing {
		if row.resolved != "" {
			continue
		}
		if _, stillActive := activeMap[k]; stillActive {
			continue
		}
		if patrolNoticeCanResolve(row, scope, hostIssues) {
			if _, err := t.tx.ExecContext(t.ctx,
				`UPDATE patrol_notices SET resolved_at = ? WHERE episode_key = ?`,
				nowStamp, k); err != nil {
				return nil, fmt.Errorf("resolve patrol notice %s: %w", k, err)
			}
		}
	}

	// Select newly opened episodes and due escalations, coalescing the same
	// SSH connection group as before.
	type noticeGroup struct {
		to     string
		wakes  bool
		inputs []PatrolNoticeInput
	}
	type noticeGroupKey struct {
		group string
		to    string
		wakes bool
	}
	var pending []noticeGroup
	groupIndexes := map[noticeGroupKey]int{}
	for _, key := range activeKeys {
		in := activeMap[key]
		to, wakes := Meta, true
		if row, ok := existing[key]; ok && row.resolved == "" {
			if row.recipient == Meta || row.recipient == "" {
				continue
			}
			lead, err := patrolNoticeLeadRecipient(t, in)
			if err != nil {
				return nil, err
			}
			notifiedAt, err := time.Parse(time.RFC3339Nano, row.notified)
			if lead != "" && row.recipient == lead && err == nil && t.now.Sub(notifiedAt) < patrolNoticeLeadEscalationAfter {
				continue
			}
		} else {
			lead, err := patrolNoticeLeadRecipient(t, in)
			if err != nil {
				return nil, err
			}
			if lead != "" {
				// A missed deadline wakes the Lead; the other kinds wait for its next turn.
				to, wakes = lead, in.Kind == "past_due"
			}
		}
		groupKey := "episode:" + key
		if PatrolEpisodeKind(in.Kind) == "ssh_connection" {
			groupKey = "ssh_connection"
		}
		groupID := noticeGroupKey{group: groupKey, to: to, wakes: wakes}
		if i, ok := groupIndexes[groupID]; ok {
			pending[i].inputs = append(pending[i].inputs, in)
		} else {
			groupIndexes[groupID] = len(pending)
			pending = append(pending, noticeGroup{to: to, wakes: wakes, inputs: []PatrolNoticeInput{in}})
		}
	}

	var sent []Message
	for _, group := range pending {
		bodies := make([]string, 0, len(group.inputs))
		for _, in := range group.inputs {
			bodies = append(bodies, strings.TrimSpace(in.Body))
		}
		body := strings.Join(bodies, "\n\n")
		msg, err := t.Send(Message{
			From:  Patrol,
			To:    group.to,
			Kind:  KindNote,
			Body:  body,
			Wakes: group.wakes,
		}, Patrol)
		if err != nil {
			return nil, fmt.Errorf("send patrol notice group %s: %w", group.inputs[0].EpisodeKey, err)
		}
		for _, in := range group.inputs {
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
				in.EpisodeKey, in.Machine, in.Kind, in.Subject, msg.ID, nowStamp); err != nil {
				return nil, fmt.Errorf("upsert patrol notice %s: %w", in.EpisodeKey, err)
			}
		}
		sent = append(sent, msg)
	}
	return sent, nil
}

func patrolNoticeLeadRecipient(t *Tx, in PatrolNoticeInput) (string, error) {
	if in.Machine != "local" {
		return "", nil
	}
	switch in.Kind {
	case "blocked", "leftover_tab", "past_due":
	default:
		return "", nil
	}
	worker, ok, err := t.Role(in.Subject)
	if err != nil {
		return "", err
	}
	if !ok || worker.Tier != TierWorker || worker.State != RoleActive || worker.ParentRole == "" {
		return "", nil
	}
	lead, ok, err := t.Role(worker.ParentRole)
	if err != nil {
		return "", err
	}
	if !ok || lead.Tier != TierLead || lead.State != RoleActive {
		return "", nil
	}
	return lead.Role, nil
}

func patrolNoticeCanResolve(row patrolNoticeRow, scope *PatrolNoticeScope, hostIssues map[string]bool) bool {
	return scope == nil ||
		slices.Contains(scope.InspectedMachines, row.machine) ||
		(scope.MachineListComplete && row.machine != "local" && !slices.Contains(scope.ListedMachines, row.machine)) ||
		(row.subject == row.machine && hostIssues[row.machine])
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

// RecordEnforcerEventOnce records a matching event only if it is not already present.
func (t *Tx) RecordEnforcerEventOnce(ev EnforcerEvent) (bool, error) {
	var exists bool
	err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM enforcer_events WHERE enforcer = ? AND role = ? AND session_id = ? AND detail = ?)`,
		ev.Enforcer, ev.Role, ev.SessionID, ev.Detail).Scan(&exists)
	if err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}
	_, err = t.RecordEnforcerEvent(ev)
	return err == nil, err
}

// MailNudgeState returns the consecutive nudge count and circuit state.
func (s *Snapshot) MailNudgeState(role, messageID string) (int, bool, error) {
	var open bool
	if err := s.tx.QueryRowContext(s.ctx, `SELECT EXISTS(SELECT 1 FROM enforcer_events
		WHERE enforcer = 'mail_nudge_circuit_open' AND role = ? AND decision = 'refuse' AND detail = ?)`,
		role, messageID).Scan(&open); err != nil {
		return 0, false, err
	}
	if open {
		return 0, true, nil
	}
	rows, err := s.tx.QueryContext(s.ctx, `SELECT enforcer, decision, detail FROM enforcer_events
		WHERE role = ? AND enforcer IN ('mail_nudge', 'mail_nudge_circuit_open') ORDER BY rowid DESC`, role)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var enforcer, decision, detail string
		if err := rows.Scan(&enforcer, &decision, &detail); err != nil {
			return 0, false, err
		}
		if enforcer == "mail_nudge_circuit_open" && detail == messageID {
			continue
		}
		if enforcer != "mail_nudge" || decision != "allow" || detail != messageID {
			break
		}
		count++
	}
	return count, open, rows.Err()
}

// LastEnforcerEvent returns when enforcer last recorded an event for role, or
// the zero time when it has recorded none.
func (s *Snapshot) LastEnforcerEvent(enforcer, role string) (time.Time, error) {
	var stamp string
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT created_at FROM enforcer_events WHERE enforcer = ? AND role = ?
		ORDER BY created_at DESC LIMIT 1`, enforcer, role).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, fmt.Errorf("query last enforcer_event: %w", err)
	}
	return parseTime(stamp)
}

// EnforcerSeenRoles returns the set of roles that have recorded at least one
// enforcer event (any time, or since cutoff when !cutoff.IsZero()).
func (s *Snapshot) EnforcerSeenRoles(cutoff time.Time) (map[string]time.Time, error) {
	var rows *sql.Rows
	var err error
	if cutoff.IsZero() {
		rows, err = s.tx.QueryContext(s.ctx,
			`SELECT role, MAX(created_at) FROM enforcer_events WHERE role <> '' AND enforcer NOT IN ('mail_nudge', 'mail_nudge_circuit_open') GROUP BY role`)
	} else {
		rows, err = s.tx.QueryContext(s.ctx,
			`SELECT role, MAX(created_at) FROM enforcer_events WHERE role <> '' AND enforcer NOT IN ('mail_nudge', 'mail_nudge_circuit_open') AND created_at >= ? GROUP BY role`,
			Stamp(cutoff))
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
