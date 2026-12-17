package store

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/google/uuid"
)

// Mail is addressed by role name: the herdr agent name of the role's pane.

// Meta is the top role. It is the parent of a role that holds no open ask.
const Meta = "meta"

// ReservedRoles name no agent: user is the person and patrol the sweep.
var ReservedRoles = []string{"user", "patrol"}

var roleName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ValidRole returns mail_invalid_role unless name can address a role: 1 to
// 64 letters, digits, '.', '_' or '-', starting with a letter or digit, and
// not a reserved name.
func ValidRole(name string) error {
	if !roleName.MatchString(name) {
		return newError(CodeMailRole,
			"%q is not a role name: use 1 to 64 letters, digits, '.', '_' or '-', starting with a letter or digit",
			name)
	}
	if slices.Contains(ReservedRoles, name) {
		return newError(CodeMailRole, "%q is a reserved name", name)
	}
	return nil
}

// Message kinds.
const (
	// KindAsk needs an answer by its due time.
	KindAsk = "ask"
	// KindReply answers an ask.
	KindReply = "reply"
	// KindNote needs no answer.
	KindNote = "note"
)

// Message states.
const (
	StateSent      = "sent"
	StateDelivered = "delivered"
	StateAnswered  = "answered"
	StateClosed    = "closed"
)

// Message is one stored message.
type Message struct {
	ID   string
	From string
	To   string
	Kind string
	// Re is the message this one answers or is about, or nil.
	Re   *string
	Body string
	// Wakes says whether an idle recipient is woken for the message. Asks
	// and replies always wake.
	Wakes bool
	// Due is set for asks, may be set for replies, and is nil for notes.
	Due    *time.Time
	State  string
	SentAt time.Time
}

// Send stores m as a new message from m.From to m.To, sent now by actor,
// and returns it as stored: with a new ID, state sent and SentAt now. An
// ask needs a due time after now, a reply may have one, and a note has
// none. Asks and replies always wake.
func (t *Tx) Send(m Message, actor string) (Message, error) {
	if err := ValidRole(m.From); err != nil {
		return Message{}, err
	}
	if err := ValidRole(m.To); err != nil {
		return Message{}, err
	}
	if m.From == m.To {
		return Message{}, newError(CodeMailToSelf, "%s cannot send mail to itself", m.From)
	}
	if m.Body == "" {
		return Message{}, newError(CodeMailBody, "the message has no body")
	}
	switch {
	case m.Kind == KindAsk && m.Due == nil:
		return Message{}, newError(CodeMailDue, "an %s needs a due time", m.Kind)
	case m.Kind == KindNote && m.Due != nil:
		return Message{}, newError(CodeMailDue, "a %s has no due time", m.Kind)
	case m.Due != nil && !m.Due.After(t.now):
		return Message{}, newError(CodeMailDue, "the due time %s is not in the future", Stamp(*m.Due))
	}
	m.ID = uuid.NewString()
	m.State = StateSent
	m.SentAt = t.now.UTC()
	m.Wakes = m.Wakes || m.Kind != KindNote
	var due *string
	if m.Due != nil {
		utc := m.Due.UTC()
		m.Due = &utc
		s := Stamp(utc)
		due = &s
	}
	_, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO messages (message_id, sender, recipient, kind, re, body, wakes, due, state, sent_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.From, m.To, m.Kind, m.Re, m.Body, m.Wakes, due, m.State, Stamp(m.SentAt))
	if err != nil {
		return Message{}, err
	}
	return m, t.event(m.ID, m.State, actor)
}

// Deliver returns the unread mail of role, oldest first, and marks it
// delivered by actor.
func (t *Tx) Deliver(role, actor string) ([]Message, error) {
	return t.deliver(`WHERE recipient = ? AND state = 'sent' ORDER BY seq`, role, actor)
}

// DeliverNotes is Deliver for replies and notes only: asks stay unread.
func (t *Tx) DeliverNotes(role, actor string) ([]Message, error) {
	return t.deliver(`WHERE recipient = ? AND state = 'sent' AND kind IN ('reply', 'note') ORDER BY seq`, role, actor)
}

func (t *Tx) deliver(where, role, actor string) ([]Message, error) {
	msgs, err := t.messages(where, role)
	if err != nil {
		return nil, err
	}
	for i := range msgs {
		if err := t.setState(&msgs[i], StateDelivered, actor); err != nil {
			return nil, err
		}
	}
	return msgs, nil
}

// Verdicts that open the last message of a turn.
const (
	VerdictDone     = "DONE"
	VerdictBlocked  = "BLOCKED"
	VerdictQuestion = "QUESTION"
)

// FiledDue is how long the asker has to act on the reply or the ask that
// FileTurnEnd files.
const FiledDue = 15 * time.Minute

// FileTurnEnd files text, the last message of a turn of role, on ask, the
// ask that the turn was shown, and returns the filed message, due FiledDue
// after now when it is a reply or an ask:
//   - With VerdictDone the text is the reply and the ask is answered. The
//     reply stays open until it is closed. It has no due time when the ask
//     was itself filed on VerdictBlocked or VerdictQuestion: its asker is
//     the role that waits for the answer.
//   - With VerdictBlocked or VerdictQuestion it is an ask to the asker,
//     once for each ask. When an ask was filed on ask already, or ask was
//     itself filed so, it is a note that wakes nobody: otherwise two roles
//     could trade asks and replies without end.
//   - With no verdict it is a note. It wakes the asker when the Stop hook
//     already asked for a verdict on ask, as RequestVerdict records: this
//     end then sets ask aside and nothing asks again, so the asker must
//     hear of it. Before that it wakes nobody, since the hook asks for a
//     verdict next. No word of text decides it.
func (t *Tx) FileTurnEnd(role string, ask *Message, verdict, text, actor string) (*Message, error) {
	m := Message{From: role, To: ask.From, Kind: KindNote, Re: &ask.ID, Body: text}
	if verdict == VerdictDone {
		return t.answer(role, ask, text, actor)
	}
	if verdict != VerdictBlocked && verdict != VerdictQuestion {
		var requested int
		if err := t.tx.QueryRowContext(t.ctx,
			`SELECT count(*) FROM verdict_requests WHERE message_id = ?`, ask.ID).Scan(&requested); err != nil {
			return nil, err
		}
		m.Wakes = requested > 0
	}
	if (verdict == VerdictBlocked || verdict == VerdictQuestion) && !filedOnVerdict(ask) {
		var filed int
		if err := t.tx.QueryRowContext(t.ctx,
			`SELECT count(*) FROM messages WHERE re = ? AND kind = 'ask'`, ask.ID).Scan(&filed); err != nil {
			return nil, err
		}
		if filed == 0 {
			due := t.now.Add(FiledDue)
			m.Kind, m.Due = KindAsk, &due
		}
	}
	sent, err := t.Send(m, actor)
	if err != nil {
		return nil, err
	}
	return &sent, nil
}

// answer sends text from role as the reply to ask, which it marks answered.
// The reply is due FiledDue after now unless ask was filed on
// VerdictBlocked or VerdictQuestion. Then the ask that it was filed on
// becomes unread again, unless a running turn holds it, so that the next
// Stop of the role that asked shows it, after the answer.
func (t *Tx) answer(role string, ask *Message, text, actor string) (*Message, error) {
	m := Message{From: role, To: ask.From, Kind: KindReply, Re: &ask.ID, Body: text}
	if !filedOnVerdict(ask) {
		due := t.now.Add(FiledDue)
		m.Due = &due
	}
	if ask.State == StateSent {
		if err := t.setState(ask, StateDelivered, actor); err != nil {
			return nil, err
		}
	}
	if err := t.setState(ask, StateAnswered, actor); err != nil {
		return nil, err
	}
	if filedOnVerdict(ask) {
		if err := t.returnFiledOn(ask, actor); err != nil {
			return nil, err
		}
	}
	sent, err := t.Send(m, actor)
	if err != nil {
		return nil, err
	}
	return &sent, nil
}

// returnFiledOn makes the ask that ask was filed on unread again when it
// is set aside: delivered, and held by no running turn.
func (t *Tx) returnFiledOn(ask *Message, actor string) error {
	on, err := t.Message(*ask.Re)
	if err != nil || on == nil || on.State != StateDelivered {
		return err
	}
	var held int
	if err := t.tx.QueryRowContext(t.ctx,
		`SELECT count(*) FROM role_turns WHERE ask = ?`, on.ID).Scan(&held); err != nil {
		return err
	}
	if held > 0 {
		return nil
	}
	return t.ReturnAsk(on, actor)
}

// SendOn sends body from role on the message id, by actor, and returns
// what it sent:
//   - When id is an open ask to role, body is the reply, which answers the
//     ask, as at a DONE.
//   - When id is an open reply to role, body is a note to the reply's sender
//     that wakes nobody, and the reply is closed.
//
// Any other id is refused with mail_invalid_re, and an empty body, as Send
// refuses it, with mail_empty_body.
func (t *Tx) SendOn(role, id, body, actor string) (Message, error) {
	on, err := t.Message(id)
	switch {
	case err != nil:
		return Message{}, err
	case on == nil:
		return Message{}, newError(CodeMailRe, "there is no message %s", id)
	case on.To != role:
		return Message{}, newError(CodeMailRe, "message %s is to %s, not to %s", id, on.To, role)
	case on.State != StateSent && on.State != StateDelivered:
		return Message{}, newError(CodeMailRe, "%s %s is %s already", on.Kind, id, on.State)
	}
	switch on.Kind {
	case KindAsk:
		sent, err := t.answer(role, on, body, actor)
		if err != nil {
			return Message{}, err
		}
		return *sent, nil
	case KindReply:
		if err := t.setState(on, StateClosed, actor); err != nil {
			return Message{}, err
		}
		return t.Send(Message{From: role, To: on.From, Kind: KindNote, Re: &on.ID, Body: body}, actor)
	}
	return Message{}, newError(CodeMailRe, "%s is a %s: only an ask or a reply can be answered or closed", id, on.Kind)
}

// Close closes the open message id for role, by actor, and sends reason to
// the other role in a note on it, which it returns:
//   - Only the sender closes an ask, which withdraws it. The
//     note wakes the recipient, who answers an ask with SendOn instead.
//   - Only the recipient closes a reply or a note. The note wakes nobody.
//
// Anything else is refused with mail_cannot_close.
func (t *Tx) Close(role, id, reason, actor string) (Message, error) {
	if reason == "" {
		return Message{}, newError(CodeMailBody, "the close has no reason")
	}
	m, err := t.Message(id)
	switch {
	case err != nil:
		return Message{}, err
	case m == nil:
		return Message{}, newError(CodeMailClose, "there is no message %s", id)
	case m.State != StateSent && m.State != StateDelivered:
		return Message{}, newError(CodeMailClose, "%s %s is %s already", m.Kind, id, m.State)
	}
	note := Message{From: role, Kind: KindNote, Re: &m.ID, Body: reason}
	switch {
	case m.Kind == KindAsk && m.From == role:
		note.To, note.Wakes = m.To, true
	case m.Kind == KindAsk:
		e := newError(CodeMailClose, "%s %s is from %s to %s: only its sender can close it", m.Kind, id, m.From, m.To)
		if m.To == role {
			e.Next = "Answer it with 'herdarchy mail send --re " + id + " BODY'."
		}
		return Message{}, e
	case m.To == role:
		note.To = m.From
	default:
		return Message{}, newError(CodeMailClose,
			"%s %s is from %s to %s: only its recipient can close it", m.Kind, id, m.From, m.To)
	}
	if err := t.setState(m, StateClosed, actor); err != nil {
		return Message{}, err
	}
	return t.Send(note, actor)
}

// filedOnVerdict reports whether FileTurnEnd filed the ask m on
// VerdictBlocked or VerdictQuestion: an ask with re set. An ask from mail
// send has none.
func filedOnVerdict(m *Message) bool { return m.Kind == KindAsk && m.Re != nil }

// ShowAsk records that actor shows role the ask m: an unread ask becomes
// delivered, and showing again an ask that was set aside is appended to its
// events.
func (t *Tx) ShowAsk(m *Message, actor string) error {
	if m.State == StateSent {
		return t.setState(m, StateDelivered, actor)
	}
	return t.event(m.ID, StateDelivered, actor)
}

// ReturnAsk puts the delivered ask m back as unread mail of its recipient.
func (t *Tx) ReturnAsk(m *Message, actor string) error {
	return t.setState(m, StateSent, actor)
}

func (t *Tx) setState(m *Message, state, actor string) error {
	_, err := t.tx.ExecContext(t.ctx,
		`UPDATE messages SET state = ? WHERE message_id = ?`, state, m.ID)
	if err != nil {
		return err
	}
	m.State = state
	return t.event(m.ID, state, actor)
}

func (t *Tx) event(id, state, actor string) error {
	_, err := t.tx.ExecContext(t.ctx, `INSERT INTO message_events (message_id, state, at, actor) VALUES (?, ?, ?, ?)`,
		id, state, Stamp(t.now), actor)
	return err
}

// Waking reports whether role has unread mail that wakes it and that
// became unread after the message event after: after it was put back as
// unread, if it was. With after 0 all such mail counts.
func (s *Snapshot) Waking(role string, after int64) (bool, error) {
	return s.wakingMail(role, ">", after)
}

// Silenced reports whether role has unread mail that wakes it and that
// became unread at or before the message event mark: the mail that a mark
// keeps from waking it.
func (s *Snapshot) Silenced(role string, mark int64) (bool, error) {
	return s.wakingMail(role, "<=", mark)
}

// wakingMail reports whether role has unread mail that wakes it and whose
// last event that made it unread compares with event as cmp says.
func (s *Snapshot) wakingMail(role, cmp string, event int64) (bool, error) {
	var n int
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT count(*) FROM messages m WHERE recipient = ? AND state = 'sent' AND wakes = 1
		AND (SELECT max(event_id) FROM message_events e
			WHERE e.message_id = m.message_id AND e.state = 'sent') `+cmp+` ?`,
		role, event).Scan(&n)
	return n > 0, err
}

// LastEvent returns the ID of the last message event, or 0.
func (s *Snapshot) LastEvent() (int64, error) {
	var id int64
	err := s.tx.QueryRowContext(s.ctx, `SELECT coalesce(max(event_id), 0) FROM message_events`).Scan(&id)
	return id, err
}

// ShownAsks returns the asks that role was shown and has not answered or
// closed, oldest first.
func (s *Snapshot) ShownAsks(role string) ([]Message, error) {
	return s.messages(`WHERE recipient = ? AND state = 'delivered' AND kind = 'ask' ORDER BY seq`, role)
}

// NextAsk returns the ask to show role next, or nil: the oldest
// unread one, else the oldest one that role was shown and has not answered
// or closed, other than one that waits on an open ask filed on it. Answering
// that filed ask makes it unread again.
func (s *Snapshot) NextAsk(role string) (*Message, error) {
	msgs, err := s.messages(`WHERE recipient = ? AND kind = 'ask' AND (state = 'sent'
		OR state = 'delivered' AND NOT EXISTS (SELECT 1 FROM messages f
			WHERE f.re = messages.message_id AND f.kind = 'ask' AND f.state IN ('sent', 'delivered')))
		ORDER BY state = 'delivered', seq LIMIT 1`, role)
	if err != nil || len(msgs) == 0 {
		return nil, err
	}
	return &msgs[0], nil
}

// RequestVerdict records that the Stop hook asks for a verdict on the ask
// id, and reports whether it had not asked before.
func (t *Tx) RequestVerdict(id string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx,
		`INSERT INTO verdict_requests (message_id, at) VALUES (?, ?) ON CONFLICT DO NOTHING`, id, Stamp(t.now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// Turn states of a role in its session.
const (
	// TurnIdle: no turn runs.
	TurnIdle = "idle"
	// TurnBusy: a turn runs.
	TurnBusy = "busy"
)

// RoleTurn is where the hooks of a role last saw its session.
type RoleTurn struct {
	// Session is the Claude Code session ID.
	Session string
	Turn    string
	// Ask is the ID of the ask that a Stop block showed the running turn,
	// or "". The end of the turn is filed on it.
	Ask string
	// Prompt is the Claude Code prompt ID of the turn of the last Stop, or
	// "" after an Interrupt, a StopFailure or a new session. The turn that
	// holds Ask is the one with this prompt ID.
	Prompt string
	// Stops counts the Stops of the turn with prompt ID Prompt.
	Stops int
	// Filed is the ID of the ask that the turn with prompt ID Prompt filed
	// its end on, or "". It is never Ask.
	Filed string
	// WakeAfterEvent is the mark that the last turn of the session that
	// ended on an API error or an Interrupt set, while no turn of it has
	// ended with a Stop since, or 0: StartEvent of a turn that ended on an
	// API error, and the last message event at an Interrupt or at an API
	// error with no StartEvent recorded. Mail that became unread at or
	// before it does not wake the role.
	WakeAfterEvent int64
	// APIError says that a turn of the session ended on an API error since
	// one last ended with a Stop.
	APIError bool
	// StartEvent is the last message event when the running turn started,
	// or 0 while no turn runs. A turn that ends on an API error sets
	// WakeAfterEvent to it, so that mail sent while it ran still wakes the
	// role. A turn that started with no hook to record it has the last
	// message event of its first Stop that blocked.
	StartEvent int64
	// TurnID is the ID of the running turn (prompt_id in Claude Code,
	// turn_id in Codex), or "" while no turn runs or before a woken turn's
	// prompt hook runs.
	TurnID string
}

// SetTurn records rt for role.
func (t *Tx) SetTurn(role string, rt RoleTurn) error {
	_, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO role_turns (
			role, session, turn, ask, prompt_id, stops, filed,
			wake_after_event, api_error, start_event, turn_id, changed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (role) DO UPDATE SET
			session = excluded.session, turn = excluded.turn, ask = excluded.ask,
			prompt_id = excluded.prompt_id, stops = excluded.stops, filed = excluded.filed,
			wake_after_event = excluded.wake_after_event, api_error = excluded.api_error,
			start_event = excluded.start_event, turn_id = excluded.turn_id,
			changed_at = excluded.changed_at`,
		role, rt.Session, rt.Turn, nullIfEmpty(rt.Ask), nullIfEmpty(rt.Prompt), rt.Stops,
		nullIfEmpty(rt.Filed), rt.WakeAfterEvent, rt.APIError, rt.StartEvent,
		nullIfEmpty(rt.TurnID), Stamp(t.now))
	return err
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// Turn returns what SetTurn last recorded for role, or a zero RoleTurn.
func (s *Snapshot) Turn(role string) (RoleTurn, error) {
	var rt RoleTurn
	var ask, prompt, filed, turnID sql.NullString
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT session, turn, ask, prompt_id, stops, filed,
			wake_after_event, api_error, start_event, turn_id
		FROM role_turns WHERE role = ?`, role).
		Scan(&rt.Session, &rt.Turn, &ask, &prompt, &rt.Stops, &filed,
			&rt.WakeAfterEvent, &rt.APIError, &rt.StartEvent, &turnID)
	if errors.Is(err, sql.ErrNoRows) {
		return RoleTurn{}, nil
	}
	rt.Ask, rt.Prompt, rt.Filed, rt.TurnID = ask.String, prompt.String, filed.String, turnID.String
	return rt, err
}

// ParentOf returns the role that role reports to: the sender of its oldest
// open ask, delivered or not, or Meta when it has none. An ask
// that FileTurnEnd filed on BLOCKED or QUESTION does not count: it comes
// from a role that reports to this one.
func (s *Snapshot) ParentOf(role string) (string, error) {
	var parent string
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT sender FROM messages
		WHERE recipient = ? AND state IN ('sent', 'delivered') AND kind = 'ask' AND re IS NULL
		ORDER BY seq LIMIT 1`, role).Scan(&parent)
	if errors.Is(err, sql.ErrNoRows) {
		return Meta, nil
	}
	return parent, err
}

// Message returns the message with id, or nil.
func (s *Snapshot) Message(id string) (*Message, error) {
	msgs, err := s.messages(`WHERE message_id = ?`, id)
	if err != nil || len(msgs) == 0 {
		return nil, err
	}
	return &msgs[0], nil
}

// messages returns the messages selected by where, which follows FROM.
func (s *Snapshot) messages(where string, args ...any) ([]Message, error) {
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT message_id, sender, recipient, kind, re, body, wakes, due, state, sent_at
		FROM messages `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var due sql.NullString
		var sent string
		if err := rows.Scan(&m.ID, &m.From, &m.To, &m.Kind, &m.Re,
			&m.Body, &m.Wakes, &due, &m.State, &sent); err != nil {
			return nil, err
		}
		if m.SentAt, err = parseTime(sent); err != nil {
			return nil, err
		}
		if due.Valid {
			at, err := parseTime(due.String)
			if err != nil {
				return nil, err
			}
			m.Due = &at
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// Stamp formats t in UTC RFC 3339 format with nanoseconds, as stored in the
// database and printed in mail output.
func Stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

// parseTime reads a time that Stamp wrote.
func parseTime(s string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("stored time is not RFC 3339: %w", err)
	}
	return t.UTC(), nil
}
