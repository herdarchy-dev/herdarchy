package store

import (
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Remote relay directions and states (D-2 SSH relay ledger).
const (
	RelayOutbound = "outbound"
	RelayInbound  = "inbound"

	RelayPending   = "pending"
	RelayDelivered = "delivered"
	RelayAcked     = "acked"
)

// RelayRecord tracks one cross-host mail delivery or sync ledger entry.
type RelayRecord struct {
	RelayID         string `json:"relay_id"`
	Direction       string `json:"direction"`
	RemoteMachine   string `json:"remote_machine"`
	RemoteRole      string `json:"remote_role"`
	LocalMessageID  string `json:"local_message_id"`
	RemoteMessageID string `json:"remote_message_id,omitempty"`
	State           string `json:"state"`
	UpdatedAt       string `json:"updated_at"`
}

// ExportedRelayMessage is one meta-bound message exported from a remote host
// for Mac to pull over SSH.
type ExportedRelayMessage struct {
	RemoteMessageID string  `json:"remote_message_id"`
	From            string  `json:"from"`
	To              string  `json:"to"`
	Kind            string  `json:"kind"`
	ReRemoteID      string  `json:"re_remote_id,omitempty"`
	TaskID          string  `json:"task_id,omitempty"`
	Body            string  `json:"body"`
	Due             *string `json:"due,omitempty"`
	SentAt          string  `json:"sent_at"`
}

// InboundRelayInput describes a message arriving over SSH from a remote host.
type InboundRelayInput struct {
	RemoteMachine   string
	RemoteMessageID string
	From            string
	To              string
	Kind            string
	ReRemoteID      string
	TaskID          string
	Body            string
	Due             *time.Time
}

// RecordOutboundRelay logs a pending cross-host outbound message in remote_relays.
func (t *Tx) RecordOutboundRelay(remoteMachine, remoteRole, localMessageID string) (RelayRecord, error) {
	remoteMachine = strings.TrimSpace(remoteMachine)
	remoteRole = strings.TrimSpace(remoteRole)
	if remoteMachine == "" {
		return RelayRecord{}, newError(CodeMailRole, "remote machine must not be empty")
	}
	if err := ValidRole(remoteRole); err != nil {
		return RelayRecord{}, err
	}
	if strings.TrimSpace(localMessageID) == "" {
		return RelayRecord{}, newError(CodeMailRe, "local message ID must not be empty")
	}
	rec := RelayRecord{
		RelayID:        uuid.NewString(),
		Direction:      RelayOutbound,
		RemoteMachine:  remoteMachine,
		RemoteRole:     remoteRole,
		LocalMessageID: localMessageID,
		State:          RelayPending,
		UpdatedAt:      Stamp(t.now),
	}
	if _, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO remote_relays (
			relay_id, direction, remote_machine, remote_role,
			local_message_id, remote_message_id, state, updated_at
		) VALUES (?, ?, ?, ?, ?, '', ?, ?)`,
		rec.RelayID, rec.Direction, rec.RemoteMachine, rec.RemoteRole,
		rec.LocalMessageID, rec.State, rec.UpdatedAt,
	); err != nil {
		return RelayRecord{}, classify(err)
	}
	return rec, nil
}

// relayBack records m for outbound relay when it goes back to the sender of
// mail that meta pulled from a remote machine, on that mail: the reply that
// answers it, the note that closes it, or the ask filed on it. Mail sync
// then delivers it as it delivers an ask sent with mail send --machine.
func (t *Tx) relayBack(m Message) error {
	if m.Re == nil {
		return nil
	}
	var machine, role string
	err := t.tx.QueryRowContext(t.ctx, `
		SELECT rr.remote_machine, rr.remote_role FROM remote_relays rr
		JOIN messages pulled ON pulled.message_id = rr.local_message_id
		WHERE rr.direction = ? AND rr.local_message_id = ? AND pulled.recipient = ?`,
		RelayInbound, *m.Re, Meta,
	).Scan(&machine, &role)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return nil
	case err != nil:
		return classify(err)
	case role != m.To:
		return nil
	}
	_, err = t.RecordOutboundRelay(machine, role, m.ID)
	return err
}

// MarkOutboundRelayDelivered records the remote message ID returned by SSH
// delivery and advances the local outbound message from sent to delivered.
// A reply is closed: its recipient acts on it on the remote machine.
func (t *Tx) MarkOutboundRelayDelivered(relayID, remoteMessageID, actor string) error {
	if strings.TrimSpace(relayID) == "" || strings.TrimSpace(remoteMessageID) == "" {
		return newError(CodeMailRe, "relay_id and remote_message_id are required")
	}
	var localID, remoteMachine string
	err := t.tx.QueryRowContext(t.ctx,
		`SELECT local_message_id, remote_machine FROM remote_relays WHERE relay_id = ? AND direction = ?`,
		relayID, RelayOutbound,
	).Scan(&localID, &remoteMachine)
	if errors.Is(err, sql.ErrNoRows) {
		return newError(CodeMailRe, "outbound relay %q not found", relayID)
	}
	if err != nil {
		return classify(err)
	}
	// Check for dedup collision explicitly so untrusted remote IDs never surface as store_corrupt.
	var conflictRelayID string
	cerr := t.tx.QueryRowContext(t.ctx, `
		SELECT relay_id FROM remote_relays
		WHERE direction = ? AND remote_machine = ? AND remote_message_id = ? AND relay_id <> ?`,
		RelayOutbound, remoteMachine, remoteMessageID, relayID,
	).Scan(&conflictRelayID)
	if cerr == nil {
		return newError(CodeMailRe, "remote_message_id %q on %q is already mapped to outbound relay %s",
			remoteMessageID, remoteMachine, conflictRelayID)
	}
	if !errors.Is(cerr, sql.ErrNoRows) {
		return classify(cerr)
	}
	if _, err := t.tx.ExecContext(t.ctx, `
		UPDATE remote_relays
		SET remote_message_id = ?, state = ?, updated_at = ?
		WHERE relay_id = ?`,
		remoteMessageID, RelayDelivered, Stamp(t.now), relayID,
	); err != nil {
		return classify(err)
	}
	msg, err := t.Message(localID)
	if err != nil {
		return err
	}
	if msg != nil && msg.State == StateSent {
		if err := t.setState(msg, StateDelivered, actor); err != nil {
			return err
		}
	}
	if msg != nil && msg.Kind == KindReply && msg.State == StateDelivered {
		return t.setState(msg, StateClosed, actor)
	}
	return nil
}

// ReceiveInboundRelay idempotently inserts a message delivered over SSH from
// in.RemoteMachine. Duplicate deliveries of the same (remote_machine,
// remote_message_id) return the previously stored message with duplicate=true.
func (t *Tx) ReceiveInboundRelay(in InboundRelayInput, actor string) (Message, bool, error) {
	in.RemoteMachine = strings.TrimSpace(in.RemoteMachine)
	in.RemoteMessageID = strings.TrimSpace(in.RemoteMessageID)
	in.Body = strings.TrimSpace(in.Body)
	if in.RemoteMachine == "" {
		return Message{}, false, newError(CodeMailRole, "remote machine must not be empty")
	}
	if in.RemoteMessageID == "" {
		return Message{}, false, newError(CodeMailRe, "remote_message_id must not be empty")
	}
	patrolNote := in.From == Patrol && in.To == Meta && in.Kind == KindNote
	if !patrolNote {
		if err := ValidRole(in.From); err != nil {
			return Message{}, false, err
		}
	}
	if err := ValidRole(in.To); err != nil {
		return Message{}, false, err
	}
	if in.Body == "" {
		return Message{}, false, newError(CodeMailBody, "the message has no body")
	}

	// Idempotent deduplication via remote_relays_dedup key.
	var existingLocalID string
	err := t.tx.QueryRowContext(t.ctx, `
		SELECT local_message_id FROM remote_relays
		WHERE direction = ? AND remote_machine = ? AND remote_message_id = ?`,
		RelayInbound, in.RemoteMachine, in.RemoteMessageID,
	).Scan(&existingLocalID)
	if err == nil {
		existing, merr := t.Message(existingLocalID)
		if merr != nil {
			return Message{}, false, merr
		}
		if existing != nil {
			return *existing, true, nil
		}
	} else if !errors.Is(err, sql.ErrNoRows) {
		return Message{}, false, classify(err)
	}

	var stored Message
	switch in.Kind {
	case KindReply:
		var localAsk *Message
		if in.ReRemoteID != "" {
			// ReRemoteID is the sender's ID of an ask relayed to it from
			// here, or our ID of an ask that the sender pulled and acked.
			var localAskID string
			qerr := t.tx.QueryRowContext(t.ctx, `
				SELECT local_message_id FROM remote_relays
				WHERE direction = ? AND remote_machine = ?
				  AND (remote_message_id = ? OR state = ? AND local_message_id = ?)`,
				RelayOutbound, in.RemoteMachine, in.ReRemoteID, RelayAcked, in.ReRemoteID,
			).Scan(&localAskID)
			if qerr == nil {
				localAsk, err = t.Message(localAskID)
				if err != nil {
					return Message{}, false, err
				}
			} else if !errors.Is(qerr, sql.ErrNoRows) {
				return Message{}, false, classify(qerr)
			}
		}
		if localAsk != nil &&
			isAskKind(localAsk.Kind) &&
			(localAsk.State == StateSent || localAsk.State == StateDelivered) &&
			localAsk.To == in.From && localAsk.From == in.To {
			if localAsk.State == StateSent {
				if err := t.setState(localAsk, StateDelivered, actor); err != nil {
					return Message{}, false, err
				}
			}
			if err := t.setState(localAsk, StateAnswered, actor); err != nil {
				return Message{}, false, err
			}
			askID := localAsk.ID
			replyDue := in.Due
			if replyDue == nil || !replyDue.After(t.now) {
				clamped := t.now.Add(FiledDue)
				replyDue = &clamped
			}
			stored, err = t.Send(Message{
				From:   in.From,
				To:     in.To,
				Kind:   KindReply,
				Re:     &askID,
				TaskID: in.TaskID,
				Body:   in.Body,
				Due:    replyDue,
				Wakes:  true,
			}, actor)
		} else {
			// No matching open local ask (or sender/recipient mismatch): store as a
			// waking note so the recipient is notified and SQLite constraints hold
			// without falsely answering an unrelated ask.
			var rePtr *string
			if localAsk != nil && localAsk.To == in.From && localAsk.From == in.To {
				id := localAsk.ID
				rePtr = &id
			}
			stored, err = t.Send(Message{
				From:   in.From,
				To:     in.To,
				Kind:   KindNote,
				Re:     rePtr,
				TaskID: in.TaskID,
				Body:   in.Body,
				Wakes:  true,
			}, actor)
		}
	case KindAsk, KindForward:
		due := in.Due
		if due == nil || !due.After(t.now) {
			clamped := t.now.Add(FiledDue)
			due = &clamped
		}
		stored, err = t.Send(Message{
			From:   in.From,
			To:     in.To,
			Kind:   KindAsk,
			TaskID: in.TaskID,
			Body:   in.Body,
			Due:    due,
			Wakes:  true,
		}, actor)
	case KindNote:
		noteActor := actor
		if patrolNote {
			noteActor = Patrol
		}
		stored, err = t.Send(Message{
			From:   in.From,
			To:     in.To,
			Kind:   KindNote,
			TaskID: in.TaskID,
			Body:   in.Body,
			Wakes:  false,
		}, noteActor)
	default:
		return Message{}, false, newError(CodeMailBody, "unsupported relay message kind %q", in.Kind)
	}
	if err != nil {
		return Message{}, false, err
	}

	if _, err := t.tx.ExecContext(t.ctx, `
		INSERT INTO remote_relays (
			relay_id, direction, remote_machine, remote_role,
			local_message_id, remote_message_id, state, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		uuid.NewString(), RelayInbound, in.RemoteMachine, in.From,
		stored.ID, in.RemoteMessageID, RelayDelivered, Stamp(t.now),
	); err != nil {
		return Message{}, false, classify(err)
	}
	return stored, false, nil
}

// OutboundRelayMessageIDs returns local message IDs that were sent to a remote
// machine via outbound relay, mapped to their remote machine label.
func (s *Snapshot) OutboundRelayMessageIDs(pendingOnly ...bool) (map[string]string, error) {
	rows, err := s.tx.QueryContext(s.ctx, `SELECT local_message_id, remote_machine FROM remote_relays
		WHERE direction=? AND (?=0 OR (state=? AND EXISTS (SELECT 1 FROM messages m
		WHERE m.message_id=remote_relays.local_message_id AND `+deliverableMessageStatePredicate("m.state")+`)))`,
		RelayOutbound, len(pendingOnly) > 0 && pendingOnly[0], RelayPending)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id, machine string
		if err := rows.Scan(&id, &machine); err != nil {
			return nil, classify(err)
		}
		out[id] = machine
	}
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}
	return out, nil
}

// PendingOutboundRelay joins a pending outbound relay record with its local
// message. ReRemoteID is the remote machine's ID of the mail that Message
// goes back on, when it goes back on mail pulled from there.
type PendingOutboundRelay struct {
	Relay      RelayRecord
	Message    Message
	ReRemoteID string
}

// PendingOutboundRelays returns still-open outbound messages for remoteMachine
// whose SSH delivery has not yet been confirmed.
func (s *Snapshot) PendingOutboundRelays(remoteMachine string) ([]PendingOutboundRelay, error) {
	rows, err := s.tx.QueryContext(s.ctx, `
		SELECT rr.relay_id, rr.direction, rr.remote_machine, rr.remote_role,
		       rr.local_message_id, rr.remote_message_id, rr.state, rr.updated_at
		FROM remote_relays rr
		JOIN messages m ON m.message_id = rr.local_message_id
		WHERE rr.direction = ? AND rr.state = ? AND rr.remote_machine = ? AND `+deliverableMessageStatePredicate("m.state")+`
		ORDER BY m.seq`,
		RelayOutbound, RelayPending, remoteMachine,
	)
	if err != nil {
		return nil, classify(err)
	}
	defer rows.Close()
	var recs []RelayRecord
	for rows.Next() {
		var r RelayRecord
		if err := rows.Scan(
			&r.RelayID, &r.Direction, &r.RemoteMachine, &r.RemoteRole,
			&r.LocalMessageID, &r.RemoteMessageID, &r.State, &r.UpdatedAt,
		); err != nil {
			return nil, classify(err)
		}
		recs = append(recs, r)
	}
	if err := rows.Err(); err != nil {
		return nil, classify(err)
	}
	out := make([]PendingOutboundRelay, 0, len(recs))
	for _, r := range recs {
		m, err := s.Message(r.LocalMessageID)
		if err != nil {
			return nil, err
		}
		if m == nil {
			continue
		}
		p := PendingOutboundRelay{Relay: r, Message: *m}
		if m.Re != nil {
			err := s.tx.QueryRowContext(s.ctx, `
				SELECT remote_message_id FROM remote_relays
				WHERE direction = ? AND remote_machine = ? AND local_message_id = ?`,
				RelayInbound, remoteMachine, *m.Re,
			).Scan(&p.ReRemoteID)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return nil, classify(err)
			}
		}
		out = append(out, p)
	}
	return out, nil
}

// ExportPendingForMeta returns unread messages addressed to meta that have not
// yet been acked as exported to a remote coordinator.
func (s *Snapshot) ExportPendingForMeta() ([]ExportedRelayMessage, error) {
	msgs, err := s.messages(`
		WHERE recipient = ? AND state = 'sent'
		  AND NOT EXISTS (
		      SELECT 1 FROM remote_relays rr
		      WHERE rr.local_message_id = messages.message_id
		        AND rr.direction = ?
		        AND rr.state = ?
		  )
		ORDER BY seq`,
		Meta, RelayOutbound, RelayAcked,
	)
	if err != nil {
		return nil, err
	}
	out := make([]ExportedRelayMessage, 0, len(msgs))
	for _, m := range msgs {
		item := ExportedRelayMessage{
			RemoteMessageID: m.ID,
			From:            m.From,
			To:              m.To,
			Kind:            m.Kind,
			TaskID:          m.TaskID,
			Body:            m.Body,
			SentAt:          Stamp(m.SentAt),
		}
		if m.Re != nil {
			item.ReRemoteID = *m.Re
		}
		if m.Due != nil {
			d := Stamp(*m.Due)
			item.Due = &d
		}
		out = append(out, item)
	}
	return out, nil
}

// AckExportedToMeta marks exported meta-bound messages as acked and closes them
// locally so the remote host's sweep does not alert on already-synced messages.
func (t *Tx) AckExportedToMeta(remoteMachine string, localMessageIDs []string, actor string) (int, error) {
	remoteMachine = strings.TrimSpace(remoteMachine)
	if remoteMachine == "" {
		return 0, newError(CodeMailRole, "remote machine must not be empty")
	}
	acked := 0
	for _, id := range localMessageIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			continue
		}
		msg, err := t.Message(id)
		if err != nil {
			return 0, err
		}
		if msg == nil || msg.To != Meta {
			continue
		}
		var existing int
		if err := t.tx.QueryRowContext(t.ctx, `
			SELECT count(*) FROM remote_relays
			WHERE local_message_id = ? AND direction = ? AND state = ?`,
			id, RelayOutbound, RelayAcked,
		).Scan(&existing); err != nil {
			return 0, classify(err)
		}
		if existing == 0 {
			if _, err := t.tx.ExecContext(t.ctx, `
				INSERT INTO remote_relays (
					relay_id, direction, remote_machine, remote_role,
					local_message_id, remote_message_id, state, updated_at
				) VALUES (?, ?, ?, ?, ?, '', ?, ?)`,
				uuid.NewString(), RelayOutbound, remoteMachine, Meta,
				id, RelayAcked, Stamp(t.now),
			); err != nil {
				return 0, classify(err)
			}
			acked++
		}
		if msg.State == StateSent || msg.State == StateDelivered {
			if err := t.setState(msg, StateClosed, actor); err != nil {
				return 0, err
			}
		}
	}
	return acked, nil
}
