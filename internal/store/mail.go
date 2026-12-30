package store

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
)

// Mail is addressed by role name: the herdr agent name of the role's pane.

// Meta is the top role. It is the parent of a role that holds no open ask.
const Meta = "meta"

// User is the person. Only Meta may send or forward asks to User, and Meta
// files User's answers with Reply.
const User = "user"

// Patrol is the automated patrol/sweep sender for notice mail.
const Patrol = "patrol"

// ReservedRoles name no agent: user is the person and patrol the sweep.
var ReservedRoles = []string{User, Patrol}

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

// ValidTaskID returns mail_invalid_task unless id is 1 to 128 non-whitespace,
// non-control runes.
func ValidTaskID(id string) error {
	n := utf8.RuneCountInString(id)
	if n == 0 || n > 128 {
		return newError(CodeMailTask, "%q is not a task ID: use 1 to 128 characters with no whitespace", id)
	}
	for _, r := range id {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return newError(CodeMailTask, "%q is not a task ID: use 1 to 128 characters with no whitespace", id)
		}
	}
	return nil
}

// Message kinds.
const (
	// KindAsk needs an answer by its due time.
	KindAsk = "ask"
	// KindForward forwards an open ask up the chain; answering it relays the
	// answer back down to every open ancestor in the chain.
	KindForward = "forward"
	// KindReply answers an ask or forward.
	KindReply = "reply"
	// KindNote needs no answer.
	KindNote = "note"
)

func isAskKind(kind string) bool { return kind == KindAsk || kind == KindForward }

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
	Re *string
	// TaskID optionally links the message (and its thread) to an external task ID.
	TaskID string
	Body   string
	// Wakes says whether an idle recipient is woken for the message. Asks
	// and replies always wake.
	Wakes bool
	// Due is nil while waiting or when no deadline applies.
	Due *time.Time
	// DueAfterSec and Prerequisites configure a dependency-gated ask.
	DueAfterSec   int64
	Prerequisites []string
	State         string
	SentAt        time.Time
}

// MaxAskDue is the maximum duration ahead of now permitted on an ask or forward.
const MaxAskDue = 4 * time.Hour

// CheckAskDue returns the error that Send gives an ask or a forward due at
// due and sent at now: a due time that is not after now, or that is more
// than MaxAskDue ahead of it.
func CheckAskDue(due, now time.Time) error {
	if !due.After(now) {
		return newError(CodeMailDue, "the due time %s is not in the future", Stamp(due))
	}
	if due.Sub(now) > MaxAskDue {
		return newError(CodeMailDue, "the due time %s exceeds the maximum %s ahead of now", Stamp(due), MaxAskDue)
	}
	return nil
}

// Send stores m from m.From to m.To and returns it with a new ID, SentAt
// now, and state sent or waiting. Gated asks get a due time once prerequisites are satisfied.
func (t *Tx) Send(m Message, actor string) (Message, error) {
	return t.send(m, actor, true)
}

func (t *Tx) send(m Message, actor string, aliases bool) (Message, error) {
	aliased := ""
	if aliases && m.To != User {
		to, redirected, err := t.resolveRoleAlias(m.To)
		if err != nil {
			return Message{}, err
		}
		if redirected {
			aliased, m.To = to, to
		}
	}
	patrolNotice := m.From == Patrol && m.Kind == KindNote && actor == Patrol && m.To != User
	if patrolNotice && m.Wakes && m.To != Meta {
		// Besides meta, patrol wakes only an active Lead.
		lead, ok, err := t.Role(m.To)
		if err != nil {
			return Message{}, err
		}
		patrolNotice = ok && lead.Tier == TierLead && lead.State == RoleActive
	}
	if !(m.From == User && m.To == Meta && m.Kind == KindReply) && !patrolNotice {
		if err := ValidRole(m.From); err != nil {
			return Message{}, err
		}
	}
	if m.To == User {
		if m.From != Meta || (!isAskKind(m.Kind) && !(m.Kind == KindNote && m.Re != nil)) {
			return Message{}, newError(CodeMailRole, "only %s can send asks or forwards to %s", Meta, User)
		}
	} else if err := ValidRole(m.To); err != nil {
		return Message{}, err
	}
	if m.From == m.To {
		return Message{}, newError(CodeMailToSelf, "%s cannot send mail to itself", m.From)
	}
	if m.Body == "" {
		return Message{}, newError(CodeMailBody, "the message has no body")
	}
	if m.TaskID == "" && m.Re != nil {
		parent, err := t.Message(*m.Re)
		if err != nil {
			return Message{}, err
		}
		if parent != nil {
			m.TaskID = parent.TaskID
		}
	}
	if m.TaskID != "" {
		if err := ValidTaskID(m.TaskID); err != nil {
			return Message{}, err
		}
	}
	if len(m.Prerequisites) > 0 {
		if m.Kind != KindAsk || m.To == User || m.Due != nil || m.DueAfterSec <= 0 ||
			m.DueAfterSec > int64(MaxAskDue/time.Second) {
			return Message{}, newError(CodeDepInvalid, "a dependency-gated ask needs a positive due delay no greater than %s", MaxAskDue)
		}
	} else if m.DueAfterSec != 0 {
		return Message{}, newError(CodeDepInvalid, "due-after requires prerequisite references")
	}
	switch {
	case isAskKind(m.Kind) && m.To == User && m.Due != nil:
		return Message{}, newError(CodeMailDue, "mail to %s has no due time", User)
	case isAskKind(m.Kind) && m.To != User && m.Due == nil && len(m.Prerequisites) == 0:
		return Message{}, newError(CodeMailDue, "a %s needs a due time", m.Kind)
	case m.Kind == KindNote && m.Due != nil:
		return Message{}, newError(CodeMailDue, "a %s has no due time", m.Kind)
	case m.Due != nil && !m.Due.After(t.now):
		return Message{}, newError(CodeMailDue, "the due time %s is not in the future", Stamp(*m.Due))
	case isAskKind(m.Kind) && m.Due != nil && CheckAskDue(*m.Due, t.now) != nil:
		return Message{}, CheckAskDue(*m.Due, t.now)
	}
	m.ID = uuid.NewString()
	m.State = StateSent
	if len(m.Prerequisites) > 0 {
		m.State = StateWaiting
	}
	m.SentAt = t.now.UTC()
	m.Wakes = m.Wakes || m.Kind != KindNote
	var due *string
	if m.Due != nil {
		utc := m.Due.UTC()
		m.Due = &utc
		s := Stamp(utc)
		due = &s
	}
	var taskID *string
	if m.TaskID != "" {
		s := m.TaskID
		taskID = &s
	}
	var dueAfterSec any
	if m.DueAfterSec > 0 {
		dueAfterSec = m.DueAfterSec
	}
	_, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO messages (message_id, sender, recipient, kind, re, task_id, body, wakes, due, due_after_sec, state, sent_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.ID, m.From, m.To, m.Kind, m.Re, taskID, m.Body, m.Wakes, due, dueAfterSec, m.State, Stamp(m.SentAt))
	if err != nil {
		return Message{}, err
	}
	if err := t.event(m.ID, m.State, actor); err != nil {
		return m, err
	}
	if m.State == StateSent && m.Wakes {
		t.recordWake(m.To)
	}
	if m.State == StateWaiting {
		consumer := DepRef{Kind: "ask", Value: m.ID}
		for _, ref := range m.Prerequisites {
			provider, err := ParseDepRef(ref)
			if err != nil {
				return m, err
			}
			if _, err := t.addDepEdge(DepEdge{Consumer: consumer, Provider: provider, Condition: "complete", CreatedBy: m.From}, false); err != nil {
				return m, err
			}
		}
		for _, ref := range m.Prerequisites {
			if err := t.evaluateLocalProvider(ref, actor); err != nil {
				return m, err
			}
		}
	}
	if err := t.relayBack(m); err != nil {
		return m, err
	}
	if aliased != "" {
		from := m.To
		if m.From == User {
			from = Meta
		}
		if _, err := t.send(Message{From: from, To: m.From, Kind: KindNote, Re: &m.ID, Body: "redirected to " + aliased}, actor, false); err != nil {
			return m, err
		}
	}
	if m.State == StateWaiting {
		for _, updated := range t.unblockedAsks {
			if updated.ID == m.ID {
				m.State, m.Due = updated.State, updated.Due
				break
			}
		}
	}
	return m, nil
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
//     once for each ask. A later verdict on that same ask is a waking note
//     so the asker hears the update. When ask was itself filed on a verdict,
//     it is a note that wakes nobody: otherwise two roles could trade asks
//     and replies without end.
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
		} else {
			m.Wakes = true
		}
	}
	sent, err := t.Send(m, actor)
	if err != nil {
		return nil, err
	}
	return &sent, nil
}

// answer sends text from role as the reply to ask, marks ask answered, and
// when ask is a KindForward relays the same answer back down to every still-
// open forwarded ancestor in the chain. It returns the direct reply.
func (t *Tx) answer(role string, ask *Message, text, actor string) (*Message, error) {
	replies, err := t.answerChain(role, ask, text, actor)
	if err != nil {
		return nil, err
	}
	return &replies[0], nil
}

func (t *Tx) answerOne(role string, ask *Message, text, actor string) (Message, error) {
	if ask.State == StateSent {
		if err := t.setState(ask, StateDelivered, actor); err != nil {
			return Message{}, err
		}
	}
	if err := t.setState(ask, StateAnswered, actor); err != nil {
		return Message{}, err
	}
	if ask.To == User {
		m := Message{From: User, To: Meta, Kind: KindReply, Re: &ask.ID, Body: text}
		sent, err := t.Send(m, actor)
		if err != nil {
			return Message{}, err
		}
		if err := t.setState(&sent, StateDelivered, actor); err != nil {
			return Message{}, err
		}
		if err := t.setState(&sent, StateClosed, actor); err != nil {
			return Message{}, err
		}
		return sent, nil
	}
	m := Message{From: role, To: ask.From, Kind: KindReply, Re: &ask.ID, Body: text}
	if ask.Kind == KindAsk && !filedOnVerdict(ask) {
		due := t.now.Add(FiledDue)
		m.Due = &due
	}
	if filedOnVerdict(ask) {
		if err := t.returnFiledOn(ask, actor); err != nil {
			return Message{}, err
		}
	}
	return t.Send(m, actor)
}

func (t *Tx) answerChain(role string, ask *Message, text, actor string) ([]Message, error) {
	first, err := t.answerOne(role, ask, text, actor)
	if err != nil {
		return nil, err
	}
	replies := []Message{first}
	cur := ask
	for cur.Kind == KindForward && cur.Re != nil {
		parent, err := t.Message(*cur.Re)
		if err != nil {
			return nil, err
		}
		if parent == nil || !isAskKind(parent.Kind) ||
			(parent.State != StateSent && parent.State != StateDelivered) {
			break
		}
		relayed, err := t.answerOne(parent.To, parent, text, actor)
		if err != nil {
			return nil, err
		}
		replies = append(replies, relayed)
		cur = parent
	}
	return replies, nil
}

// Forward forwards the open ask or forward id from its recipient to another
// role (or to User when from is Meta). When body is empty, the original
// message body is kept verbatim. Non-user forwards keep at least FiledDue
// until due; forwards to User have no due time.
func (t *Tx) Forward(from, id, to, body, actor string) (Message, error) {
	orig, err := t.Message(id)
	switch {
	case err != nil:
		return Message{}, err
	case orig == nil:
		return Message{}, newError(CodeMailRe, "there is no message %s", id)
	case !isAskKind(orig.Kind):
		return Message{}, newError(CodeMailRe, "%s is a %s: only an ask or forward can be forwarded", id, orig.Kind)
	case orig.To != from:
		return Message{}, newError(CodeMailRe, "message %s is to %s, not to %s", id, orig.To, from)
	case orig.State != StateSent && orig.State != StateDelivered:
		return Message{}, newError(CodeMailRe, "%s %s is %s already", orig.Kind, id, orig.State)
	}
	if to == User {
		if from != Meta {
			return Message{}, newError(CodeMailRole, "only %s can send asks or forwards to %s", Meta, User)
		}
	} else if err := ValidRole(to); err != nil {
		return Message{}, err
	}
	if to == from {
		return Message{}, newError(CodeMailToSelf, "%s cannot send mail to itself", from)
	}
	// Reject forwarding to any sender already in the chain (prevents role cycles).
	for cur := orig; cur != nil; {
		if cur.From == to {
			return Message{}, newError(CodeMailRe, "cannot forward %s back to %s in its chain", id, to)
		}
		if cur.Kind != KindForward || cur.Re == nil {
			break
		}
		var err error
		cur, err = t.Message(*cur.Re)
		if err != nil {
			return Message{}, err
		}
	}
	var openForwards int
	if err := t.tx.QueryRowContext(t.ctx,
		`SELECT count(*) FROM messages WHERE re = ? AND kind = 'forward' AND `+unsettledMessageStatePredicate("state"),
		orig.ID).Scan(&openForwards); err != nil {
		return Message{}, err
	}
	if openForwards > 0 {
		return Message{}, newError(CodeMailRe, "%s %s already has an open forward", orig.Kind, id)
	}
	if body == "" {
		body = orig.Body
	}
	var due *time.Time
	if to != User {
		minDue := t.now.Add(FiledDue)
		if orig.Due != nil && orig.Due.After(minDue) {
			d := *orig.Due
			due = &d
		} else {
			due = &minDue
		}
	}
	if orig.State == StateSent {
		if err := t.setState(orig, StateDelivered, actor); err != nil {
			return Message{}, err
		}
	}
	return t.Send(Message{
		From: from, To: to, Kind: KindForward, Re: &orig.ID, Body: body, Wakes: true, Due: due,
	}, actor)
}

// Reply answers the open ask or forward id for caller, relaying the answer
// down any forward chain in the same transaction. Meta may also reply to
// an open ask or forward addressed to User to file the person's answer.
func (t *Tx) Reply(caller, id, body, actor string) ([]Message, error) {
	on, err := t.Message(id)
	switch {
	case err != nil:
		return nil, err
	case on == nil:
		return nil, newError(CodeMailRe, "there is no message %s", id)
	case !isAskKind(on.Kind):
		return nil, newError(CodeMailRe, "%s is a %s: only an ask or forward can be replied to", id, on.Kind)
	case on.State != StateSent && on.State != StateDelivered:
		return nil, newError(CodeMailRe, "%s %s is %s already", on.Kind, id, on.State)
	}
	isUserAsk := on.To == User && on.From == Meta && caller == Meta
	if on.To != caller && !isUserAsk {
		return nil, newError(CodeMailRe, "message %s is to %s, not to %s", id, on.To, caller)
	}
	return t.answerChain(caller, on, body, actor)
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
	case on.State != StateSent && on.State != StateDelivered:
		return Message{}, newError(CodeMailRe, "%s %s is %s already", on.Kind, id, on.State)
	}
	isUserAsk := isAskKind(on.Kind) && on.To == User && on.From == Meta && role == Meta
	if on.To != role && !isUserAsk {
		return Message{}, newError(CodeMailRe, "message %s is to %s, not to %s", id, on.To, role)
	}
	switch on.Kind {
	case KindAsk, KindForward:
		replies, err := t.answerChain(role, on, body, actor)
		if err != nil {
			return Message{}, err
		}
		return replies[0], nil
	case KindReply:
		if err := t.setState(on, StateClosed, actor); err != nil {
			return Message{}, err
		}
		return t.Send(Message{From: role, To: on.From, Kind: KindNote, Re: &on.ID, Body: body}, actor)
	}
	return Message{}, newError(CodeMailRe,
		"%s is a %s: only an ask, forward or reply can be answered or closed", id, on.Kind)
}

// Close closes the open message id for role, by actor, and sends reason to
// the other role in a note on it, which it returns:
//   - Only the sender closes an ask or forward, which withdraws it. The
//     note wakes the recipient unless the ask was waiting or to User.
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
	case m.State != StateSent && m.State != StateDelivered && m.State != StateWaiting:
		return Message{}, newError(CodeMailClose, "%s %s is %s already", m.Kind, id, m.State)
	}
	note := Message{From: role, Kind: KindNote, Re: &m.ID, Body: reason}
	switch {
	case isAskKind(m.Kind) && m.From == role:
		note.To, note.Wakes = m.To, m.To != User && m.State != StateWaiting
	case isAskKind(m.Kind):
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
	sent, err := t.Send(note, actor)
	if err != nil {
		return Message{}, err
	}
	if sent.To == User {
		if err := t.setState(&sent, StateDelivered, actor); err != nil {
			return Message{}, err
		}
		if err := t.setState(&sent, StateClosed, actor); err != nil {
			return Message{}, err
		}
	}
	return sent, nil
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
	var err error
	if m.State == StateWaiting && state == StateClosed {
		_, err = t.tx.ExecContext(t.ctx, `UPDATE messages SET state=?,due=? WHERE message_id=?`, state, Stamp(t.now), m.ID)
	} else {
		_, err = t.tx.ExecContext(t.ctx, `UPDATE messages SET state=? WHERE message_id=?`, state, m.ID)
	}
	if err != nil {
		return err
	}
	m.State = state
	if err := t.event(m.ID, state, actor); err != nil {
		return err
	}
	if m.Wakes && state == StateSent {
		t.recordWake(m.To)
	}
	if state == StateAnswered || state == StateClosed {
		if isAskKind(m.Kind) {
			if err := t.evaluateLocalProvider("ask:"+m.ID, actor); err != nil {
				return err
			}
		}
		if m.Kind == KindAsk && m.Re == nil && m.TaskID != "" {
			if err := t.evaluateLocalProvider("task:"+m.TaskID, actor); err != nil {
				return err
			}
		}
	}
	return nil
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

// OldestWakingID returns the oldest unread waking message for role after event.
func (s *Snapshot) OldestWakingID(role string, after int64) (string, error) {
	var id string
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT m.message_id FROM messages m JOIN message_events e ON e.event_id = (
			SELECT max(event_id) FROM message_events WHERE message_id = m.message_id AND state = 'sent')
		WHERE m.recipient = ? AND m.state = 'sent' AND m.wakes = 1 AND e.event_id > ?
		ORDER BY e.event_id LIMIT 1`, role, after).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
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

// OldestLocalWaking returns when the oldest unread mail that wakes role, that
// became unread after the message event after and that is not relayed to
// another machine, became unread. It returns the zero time when there is none.
func (s *Snapshot) OldestLocalWaking(role string, after int64) (time.Time, error) {
	var stamp string
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT e.at FROM messages m JOIN message_events e ON e.event_id = (
			SELECT max(event_id) FROM message_events
			WHERE message_id = m.message_id AND state = 'sent')
		WHERE m.recipient = ? AND m.state = 'sent' AND m.wakes = 1 AND e.event_id > ?
		AND NOT EXISTS (SELECT 1 FROM remote_relays r
			WHERE r.local_message_id = m.message_id AND r.direction = ?)
		ORDER BY e.event_id LIMIT 1`, role, after, RelayOutbound).Scan(&stamp)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return parseTime(stamp)
}

// LastEvent returns the ID of the last message event, or 0.
func (s *Snapshot) LastEvent() (int64, error) {
	var id int64
	err := s.tx.QueryRowContext(s.ctx, `SELECT coalesce(max(event_id), 0) FROM message_events`).Scan(&id)
	return id, err
}

// HasOpenForward reports whether the ask or forward id has an open forward
// up the chain waiting for an answer.
func (s *Snapshot) HasOpenForward(id string) (bool, error) {
	var has bool
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT EXISTS (
			SELECT 1 FROM messages
			WHERE re = ? AND kind = 'forward' AND `+unsettledMessageStatePredicate("state")+`
		)`, id).Scan(&has)
	return has, err
}

// ShownAsks returns the asks and forwards that role was shown and has not
// answered or closed, oldest first.
func (s *Snapshot) ShownAsks(role string) ([]Message, error) {
	return s.messages(`WHERE recipient = ? AND state = 'delivered' AND kind IN ('ask', 'forward') ORDER BY seq`, role)
}

// NextAsk returns the ask or forward to show role next, or nil: the unread
// one shown least recently, else the one that role was shown and has not
// answered or closed, other than one that waits on an open ask or forward
// filed on it, shown least recently. An ask never shown goes first and ties
// go to the oldest. So an old ask that goes back to unread mail cannot keep
// a newer unread one from a turn.
func (s *Snapshot) NextAsk(role string) (*Message, error) {
	msgs, err := s.messages(`WHERE recipient = ? AND kind IN ('ask', 'forward') AND (state = 'sent'
			OR state = 'delivered' AND NOT EXISTS (SELECT 1 FROM messages f
				WHERE f.re = messages.message_id AND f.kind IN ('ask', 'forward')
					AND `+unsettledMessageStatePredicate("f.state")+`))
			ORDER BY state = 'delivered', coalesce((SELECT max(event_id) FROM message_events e
				WHERE e.message_id = messages.message_id AND e.state = 'delivered'), 0), seq LIMIT 1`, role)
	if err != nil || len(msgs) == 0 {
		return nil, err
	}
	return &msgs[0], nil
}

// OpenUserAsks returns open asks and forwards addressed to User, oldest first.
func (s *Snapshot) OpenUserAsks() ([]Message, error) {
	return s.messages(`WHERE recipient = ? AND kind IN ('ask', 'forward')
		AND `+unsettledMessageStatePredicate("state")+` ORDER BY seq`, User)
}

// OpenUserAsksBefore returns open asks and forwards addressed to User whose
// initial sent event occurred at or before eventID, oldest first.
func (s *Snapshot) OpenUserAsksBefore(eventID int64) ([]Message, error) {
	return s.messages(`WHERE recipient = ? AND kind IN ('ask', 'forward')
		AND `+unsettledMessageStatePredicate("state")+`
		AND (SELECT min(event_id) FROM message_events e
		     WHERE e.message_id = messages.message_id AND e.state = 'sent') <= ?
		ORDER BY seq`, User, eventID)
}

// UserAskActedSince reports whether any ask or forward addressed to User was
// answered or closed after eventID.
func (s *Snapshot) UserAskActedSince(eventID int64) (bool, error) {
	var acted bool
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT EXISTS (
			SELECT 1 FROM message_events e
			JOIN messages m ON m.message_id = e.message_id
			WHERE m.recipient = ? AND m.kind IN ('ask', 'forward')
			  AND e.state IN ('answered', 'closed') AND e.event_id > ?
		)`, User, eventID).Scan(&acted)
	return acted, err
}

// OriginOf walks a forward chain back to the original sender role.
func (s *Snapshot) OriginOf(m *Message) (string, error) {
	cur := m
	for cur.Kind == KindForward && cur.Re != nil {
		parent, err := s.Message(*cur.Re)
		if err != nil || parent == nil {
			return cur.From, err
		}
		cur = parent
	}
	return cur.From, nil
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
	Role string
	// Session is the Claude Code session ID.
	Session    string
	Turn       string
	RetryCount int
	RetryAfter string
	// Ask is the ID of the ask that a Stop block showed the running turn,
	// or "". The end of the turn is filed on it.
	Ask string
	// Prompt is the Claude Code prompt ID of the turn of the last Stop, or
	// "" after an Interrupt, a StopFailure, a new session or a wake that
	// sets Rearm. The turn that holds Ask is the one with this prompt ID.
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
	// Interrupted says that a turn of the session ended on an Interrupt
	// since one last ended with a Stop, other than a turn that Rearm names.
	Interrupted bool
	// Rearm says that the waiter woke the session at its limit while
	// Interrupted was set. The turn that this wake started is shown no mail
	// and keeps the mark: the turn with prompt ID Prompt, or, while Prompt
	// is "", the turn with ID TurnID, or the next one while that is "".
	Rearm bool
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
	// UserSpoke records that the user submitted a message in Meta's running
	// turn, so Stop check 4 can remind Meta once if open asks to User were
	// left unfiled.
	UserSpoke bool
	// UserAnswerBlocked records that Stop check 4 already blocked once in
	// Meta's current turn.
	UserAnswerBlocked bool
	// Background says that the last turn ended with background work of the
	// session still running. Claude Code wakes the session when it ends.
	Background bool
	// ChangedAt is the RFC3339Nano UTC timestamp when SetTurn last updated the row.
	ChangedAt string
}

// SetTurn records rt for role.
func (t *Tx) SetTurn(role string, rt RoleTurn) error {
	_, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO role_turns (
			role, session, turn, ask, prompt_id, stops, filed,
			wake_after_event, api_error, interrupted, rearm, start_event, turn_id,
			user_spoke, user_answer_blocked, background, retry_count, retry_after, changed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (role) DO UPDATE SET
			session = excluded.session, turn = excluded.turn, ask = excluded.ask,
			prompt_id = excluded.prompt_id, stops = excluded.stops, filed = excluded.filed,
			wake_after_event = excluded.wake_after_event, api_error = excluded.api_error,
			interrupted = excluded.interrupted, rearm = excluded.rearm,
			start_event = excluded.start_event, turn_id = excluded.turn_id,
			user_spoke = excluded.user_spoke, user_answer_blocked = excluded.user_answer_blocked,
			background = excluded.background, retry_count = excluded.retry_count,
			retry_after = excluded.retry_after, changed_at = excluded.changed_at`,
		role, rt.Session, rt.Turn, nullIfEmpty(rt.Ask), nullIfEmpty(rt.Prompt), rt.Stops,
		nullIfEmpty(rt.Filed), rt.WakeAfterEvent, rt.APIError, rt.Interrupted, rt.Rearm, rt.StartEvent,
		nullIfEmpty(rt.TurnID), rt.UserSpoke, rt.UserAnswerBlocked, rt.Background,
		rt.RetryCount, nullIfEmpty(rt.RetryAfter), Stamp(t.now))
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
	var ask, prompt, filed, turnID, retryAfter sql.NullString
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT session, turn, ask, prompt_id, stops, filed,
			wake_after_event, api_error, interrupted, rearm, start_event, turn_id,
			user_spoke, user_answer_blocked, background, retry_count, retry_after, changed_at
		FROM role_turns WHERE role = ?`, role).
		Scan(&rt.Session, &rt.Turn, &ask, &prompt, &rt.Stops, &filed,
			&rt.WakeAfterEvent, &rt.APIError, &rt.Interrupted, &rt.Rearm, &rt.StartEvent, &turnID,
			&rt.UserSpoke, &rt.UserAnswerBlocked, &rt.Background, &rt.RetryCount, &retryAfter, &rt.ChangedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return RoleTurn{}, nil
	}
	rt.Ask, rt.Prompt, rt.Filed, rt.TurnID = ask.String, prompt.String, filed.String, turnID.String
	rt.RetryAfter = retryAfter.String
	return rt, err
}

func (s *Snapshot) DueTransientRetries(now time.Time) ([]RoleTurn, error) {
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT role, session, retry_count, retry_after FROM role_turns
		WHERE turn = 'idle' AND api_error = 0 AND interrupted = 0 AND retry_after IS NOT NULL AND retry_after <= ?`, Stamp(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var turns []RoleTurn
	for rows.Next() {
		var rt RoleTurn
		if err := rows.Scan(&rt.Role, &rt.Session, &rt.RetryCount, &rt.RetryAfter); err != nil {
			return nil, err
		}
		turns = append(turns, rt)
	}
	return turns, rows.Err()
}

func (t *Tx) ClaimTransientRetry(role, session string) (bool, error) {
	res, err := t.tx.ExecContext(t.ctx, `
		UPDATE role_turns SET retry_after = NULL
		WHERE role = ? AND session = ? AND turn = 'idle' AND api_error = 0
			AND interrupted = 0 AND retry_after IS NOT NULL AND retry_after <= ?`, role, session, Stamp(t.now))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// HasEventActor reports whether message_events already contains an entry
// recorded by actor.
func (s *Snapshot) HasEventActor(actor string) (bool, error) {
	var exists bool
	err := s.tx.QueryRowContext(s.ctx,
		`SELECT EXISTS(SELECT 1 FROM message_events WHERE actor = ?)`, actor).Scan(&exists)
	return exists, err
}

// ParentOf returns the role that role reports to: the sender of its oldest
// open ask, delivered or not, or Meta when it has none. An ask
// that FileTurnEnd filed on BLOCKED or QUESTION does not count: it comes
// from a role that reports to this one.
func (s *Snapshot) ParentOf(role string) (string, error) {
	var parent string
	err := s.tx.QueryRowContext(s.ctx, `
		SELECT sender FROM messages
		WHERE recipient = ? AND `+unsettledMessageStatePredicate("state")+` AND kind = 'ask' AND re IS NULL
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

type PlanMessage struct {
	Message
	Providers []string
}

func (s *Snapshot) PlanMessages(planID string) ([]PlanMessage, error) {
	messages, err := s.messages(`WHERE substr(task_id,1,?)=? AND re IS NULL ORDER BY seq`, utf8.RuneCountInString(planID)+1, planID+"/")
	if err != nil {
		return nil, err
	}
	out := make([]PlanMessage, len(messages))
	byRef := make(map[string]int, len(messages))
	for i, m := range messages {
		out[i].Message = m
		byRef["ask:"+m.ID] = i
	}
	rows, err := s.tx.QueryContext(s.ctx, `SELECT consumer_ref,provider_ref FROM dep_edges WHERE consumer_ref IN (SELECT 'ask:'||message_id FROM messages WHERE substr(task_id,1,?)=? AND re IS NULL) ORDER BY consumer_ref,provider_ref`, utf8.RuneCountInString(planID)+1, planID+"/")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var consumer, provider string
		if err := rows.Scan(&consumer, &provider); err != nil {
			return nil, err
		}
		out[byRef[consumer]].Providers = append(out[byRef[consumer]].Providers, provider)
	}
	return out, rows.Err()
}

// messages returns the messages selected by where, which follows FROM.
func (s *Snapshot) messages(where string, args ...any) ([]Message, error) {
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT message_id, sender, recipient, kind, re, task_id, body, wakes, due, due_after_sec, state, sent_at
		FROM messages `+where, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Message
	for rows.Next() {
		var m Message
		var taskID, due sql.NullString
		var dueAfterSec sql.NullInt64
		var sent string
		if err := rows.Scan(&m.ID, &m.From, &m.To, &m.Kind, &m.Re, &taskID,
			&m.Body, &m.Wakes, &due, &dueAfterSec, &m.State, &sent); err != nil {
			return nil, err
		}
		m.TaskID = taskID.String
		m.DueAfterSec = dueAfterSec.Int64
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
