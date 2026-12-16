package store

import (
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Cause is why the mail sweep reports a message.
type Cause string

// The causes the sweep reports.
const (
	// CauseGone: the recipient of an open ask is not in the herdr agent
	// list.
	CauseGone Cause = "gone"
	// CauseSilent: a role waits for input and has filed nothing that the
	// asker can act on.
	CauseSilent Cause = "silent"
	// CausePastDue: an open message is past its due time.
	CausePastDue Cause = "past_due"
	// CauseUnread: waking mail stays unread.
	CauseUnread Cause = "unread"
)

// Finding is a cause that holds for one message in a sweep pass.
type Finding struct {
	MessageID string
	Cause     Cause
}

// Watched is a finding with the passes in a row in which it has held.
type Watched struct {
	Finding
	// FirstSeen is the time of the first of these passes.
	FirstSeen time.Time
	// Passes counts the passes in a row, this one included.
	Passes int
}

// Watch records one sweep pass at the transaction's time. Each finding in
// holding gains a pass, and one that did not hold in the last recorded pass
// starts at 1. A finding left out of holding is forgotten, so it starts
// again at 1 when it next holds. Watch returns the findings of holding with
// their counts, in the order of holding.
//
// Call it once a pass with every finding that holds: a pass recorded twice
// counts twice. A finding listed twice is an error.
func (t *Tx) Watch(holding []Finding) ([]Watched, error) {
	keep := map[Finding]bool{}
	for _, f := range holding {
		if keep[f] {
			return nil, fmt.Errorf("the finding %s on %s is listed twice", f.Cause, f.MessageID)
		}
		keep[f] = true
	}
	stale, err := t.watchedFindings()
	if err != nil {
		return nil, err
	}
	for _, f := range stale {
		if keep[f] {
			continue
		}
		if _, err := t.tx.ExecContext(t.ctx,
			`DELETE FROM mail_watch WHERE message_id = ? AND cause = ?`, f.MessageID, string(f.Cause)); err != nil {
			return nil, err
		}
	}
	out := make([]Watched, 0, len(holding))
	for _, f := range holding {
		w := Watched{Finding: f}
		var first string
		err := t.tx.QueryRowContext(t.ctx, `
			INSERT INTO mail_watch (message_id, cause, first_seen, passes) VALUES (?, ?, ?, 1)
			ON CONFLICT (message_id, cause) DO UPDATE SET passes = passes + 1
			RETURNING first_seen, passes`,
			f.MessageID, string(f.Cause), stampOf(t.now)).Scan(&first, &w.Passes)
		if err != nil {
			return nil, err
		}
		if w.FirstSeen, err = parseTime(first); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}

func (t *Tx) watchedFindings() ([]Finding, error) {
	rows, err := t.tx.QueryContext(t.ctx, `SELECT message_id, cause FROM mail_watch`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Finding
	for rows.Next() {
		var f Finding
		if err := rows.Scan(&f.MessageID, &f.Cause); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// SweepMessages returns the messages the sweep looks at, oldest first:
// every open message with a due time, which includes every open ask, and all unread mail that wakes.
func (s *Snapshot) SweepMessages() ([]Message, error) {
	return s.messages(`WHERE state IN ('sent', 'delivered') AND (due IS NOT NULL OR state = 'sent' AND wakes = 1) ORDER BY seq`)
}

// Shown returns when the ask id was last shown, and whether a
// reply or an ask on it has been sent since and is not closed. A note on it
// does not count, nor does an ask on it that its sender withdrew: neither
// leaves the asker anything to act on. The message must have been shown.
func (s *Snapshot) Shown(id string) (at time.Time, filed bool, err error) {
	var event int64
	var stamp string
	if err := s.tx.QueryRowContext(s.ctx, `
		SELECT event_id, at FROM message_events WHERE message_id = ? AND state = 'delivered'
		ORDER BY event_id DESC LIMIT 1`, id).Scan(&event, &stamp); err != nil {
		return time.Time{}, false, err
	}
	if at, err = parseTime(stamp); err != nil {
		return time.Time{}, false, err
	}
	err = s.tx.QueryRowContext(s.ctx, `
		SELECT EXISTS (SELECT 1 FROM messages m JOIN message_events e ON e.message_id = m.message_id
		               WHERE m.re = ? AND m.kind IN ('reply', 'ask') AND m.state <> 'closed'
		                 AND e.state = 'sent' AND e.event_id > ?)`,
		id, event).Scan(&filed)
	return at, filed, err
}

// LastAsk returns the last ask sent to role, or nil.
func (s *Snapshot) LastAsk(role string) (*Message, error) {
	return s.last(`WHERE recipient = ? AND kind = 'ask' ORDER BY seq DESC LIMIT 1`, role)
}

// LastNote returns the last note that role sent, or nil.
func (s *Snapshot) LastNote(role string) (*Message, error) {
	return s.last(`WHERE sender = ? AND kind = 'note' ORDER BY seq DESC LIMIT 1`, role)
}

func (s *Snapshot) last(where string, args ...any) (*Message, error) {
	msgs, err := s.messages(where, args...)
	if err != nil || len(msgs) == 0 {
		return nil, err
	}
	return &msgs[0], nil
}

// TurnChange returns when the hooks last recorded a change of role's turn,
// or nil when no hook has run for role, and whether no turn runs since.
func (s *Snapshot) TurnChange(role string) (at *time.Time, idle bool, err error) {
	var turn, stamp string
	err = s.tx.QueryRowContext(s.ctx, `SELECT turn, changed_at FROM role_turns WHERE role = ?`, role).Scan(&turn, &stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	t, err := parseTime(stamp)
	if err != nil {
		return nil, false, err
	}
	return &t, turn == TurnIdle, nil
}
