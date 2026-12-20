package store

import (
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Cause is why the mail sweep reports a message.
type Cause string

// The causes the sweep reports.
const (
	// CauseUserAsk: an open ask or forward addressed to the user.
	CauseUserAsk Cause = "user_ask"
	// CauseGone: the recipient of an open ask is not in the herdr agent
	// list.
	CauseGone Cause = "gone"
	// CauseSilent: a role waits for input and has filed nothing that the
	// asker can act on.
	CauseSilent      Cause = "silent"
	CauseBlocked     Cause = "blocked"
	CauseHookFailure Cause = "hook_failure"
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
	// Passes counts the passes in a row, this one included.
	Passes int
}

// Causes is every cause, in the order in which they take a message: a
// message has a finding of the first cause that holds for it.
var Causes = []Cause{CauseUserAsk, CauseBlocked, CauseGone, CausePastDue, CauseUnread, CauseHookFailure, CauseSilent}

// Watch records one sweep pass that decided the causes in decided. Each
// finding in holding gains a pass, and one that did not hold in the last
// recorded pass starts at 1. A finding of a decided cause that is left out
// of holding is forgotten, so it starts again at 1 when it next holds. The
// findings of the other causes keep their counts: the pass could not tell
// whether they hold. Watch returns the findings of holding with their
// counts, in the order of holding.
//
// Call it once a pass with every finding of the decided causes that holds:
// a pass recorded twice counts twice. A finding listed twice, or of a cause
// that is not decided, is an error.
func (t *Tx) Watch(decided []Cause, holding []Finding) ([]Watched, error) {
	keep := map[Finding]bool{}
	for _, f := range holding {
		switch {
		case !slices.Contains(decided, f.Cause):
			return nil, fmt.Errorf("the finding %s on %s is of a cause the pass did not decide", f.Cause, f.MessageID)
		case keep[f]:
			return nil, fmt.Errorf("the finding %s on %s is listed twice", f.Cause, f.MessageID)
		}
		keep[f] = true
	}
	stale, err := t.Watching(decided)
	if err != nil {
		return nil, err
	}
	for f := range stale {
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
		if err := t.tx.QueryRowContext(t.ctx, `
			INSERT INTO mail_watch (message_id, cause, passes) VALUES (?, ?, 1)
			ON CONFLICT (message_id, cause) DO UPDATE SET passes = passes + 1
			RETURNING passes`,
			f.MessageID, string(f.Cause)).Scan(&w.Passes); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, nil
}

// Watching returns the recorded findings of the causes, with the passes in
// a row in which each has held.
func (s *Snapshot) Watching(causes []Cause) (map[Finding]int, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT message_id, cause, passes FROM mail_watch`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[Finding]int{}
	for rows.Next() {
		var f Finding
		var passes int
		if err := rows.Scan(&f.MessageID, &f.Cause, &passes); err != nil {
			return nil, err
		}
		if slices.Contains(causes, f.Cause) {
			out[f] = passes
		}
	}
	return out, rows.Err()
}

// SweepMessages returns the messages the sweep looks at, oldest first:
// every open message with a due time, which includes every open ask, and all unread mail that wakes.
func (s *Snapshot) SweepMessages() ([]Message, error) {
	return s.messages(`WHERE state IN ('sent', 'delivered')
		AND (due IS NOT NULL OR recipient = 'user' OR state = 'sent' AND wakes = 1) ORDER BY seq`)
}

// NotesOnShownAsk returns notes sent after the ask was most recently shown.
func (s *Snapshot) NotesOnShownAsk(askID string) ([]Message, error) {
	return s.messages(`WHERE re = ? AND kind = 'note' AND message_id IN (
		SELECT sent.message_id FROM message_events sent
		WHERE sent.state = 'sent' AND sent.event_id > (
			SELECT shown.event_id FROM message_events shown
			WHERE shown.message_id = ? AND shown.state = 'delivered'
			ORDER BY shown.event_id DESC LIMIT 1
		)
	) ORDER BY seq`, askID, askID)
}

// Shown returns when the ask id was last shown, and whether a
// reply or an ask on it has been sent since and is not closed. A note on it
// does not count, nor does an ask on it that its sender withdrew: neither
// leaves the asker anything to act on. The message must have been shown.
func (s *Snapshot) Shown(id string) (at time.Time, filed bool, err error) {
	event, at, err := s.stateEvent(id, StateDelivered, true)
	if err != nil {
		return time.Time{}, false, err
	}
	err = s.tx.QueryRowContext(s.ctx, `
		SELECT EXISTS (SELECT 1 FROM messages m JOIN message_events e ON e.message_id = m.message_id
		               WHERE m.re = ? AND m.kind IN ('reply', 'ask', 'forward') AND m.state <> 'closed'
		                 AND e.state = 'sent' AND e.event_id > ?)`,
		id, event).Scan(&filed)
	return at, filed, err
}

// ShownSince says whether role holds an ask, one of its ShownAsks, that it was
// shown after the message id was first sent. Events
// are compared in the order they were written, so a display in the same
// instant as the send is still before or after it.
func (s *Snapshot) ShownSince(role, id string) (bool, error) {
	sent, _, err := s.stateEvent(id, StateSent, false)
	if err != nil {
		return false, err
	}
	asks, err := s.ShownAsks(role)
	if err != nil {
		return false, err
	}
	for _, a := range asks {
		shown, _, err := s.stateEvent(a.ID, StateDelivered, true)
		if err != nil || shown > sent {
			return err == nil, err
		}
	}
	return false, nil
}

// UnreadSince returns when the message id became unread: when it was sent,
// or when it was last put back as unread.
func (s *Snapshot) UnreadSince(id string) (time.Time, error) {
	_, at, err := s.stateEvent(id, StateSent, true)
	return at, err
}

// stateEvent returns the order and the time of the first event, or the last
// one, that put the message id in state.
func (s *Snapshot) stateEvent(id, state string, last bool) (event int64, at time.Time, err error) {
	order := "ASC"
	if last {
		order = "DESC"
	}
	var stamp string
	if err := s.tx.QueryRowContext(s.ctx, `
		SELECT event_id, at FROM message_events WHERE message_id = ? AND state = ?
		ORDER BY event_id `+order+` LIMIT 1`, id, state).Scan(&event, &stamp); err != nil {
		return 0, time.Time{}, err
	}
	at, err = parseTime(stamp)
	return event, at, err
}

// LastAsk returns the last ask or forward sent to role, or nil.
func (s *Snapshot) LastAsk(role string) (*Message, error) {
	return s.last(`WHERE recipient = ? AND kind IN ('ask', 'forward') ORDER BY seq DESC LIMIT 1`, role)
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
	q := `SELECT turn, changed_at FROM role_turns WHERE role = ?`
	err = s.tx.QueryRowContext(s.ctx, q, role).Scan(&turn, &stamp)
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
