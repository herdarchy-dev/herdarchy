package store

import (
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
