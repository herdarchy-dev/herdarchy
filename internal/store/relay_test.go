package store

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestCrossHostRelayRoundTripAndIdempotency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	macRoot := filepath.Join(base, "mac-state")
	remoteRoot := filepath.Join(base, "remote-state")
	macSeed := Seed{Target: "mac", MachineID: "mac"}
	remoteSeed := Seed{Target: "linux", MachineID: "worker-host"}
	t0 := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)

	if _, err := Init(ctx, macRoot, macSeed, t0); err != nil {
		t.Fatalf("Init mac: %v", err)
	}
	if _, err := Init(ctx, remoteRoot, remoteSeed, t0); err != nil {
		t.Fatalf("Init remote: %v", err)
	}

	// 1. Mac records outbound ask from meta -> lead-remote on worker-host.
	due := t0.Add(30 * time.Minute)
	var macAsk Message
	var outRelay RelayRecord
	if err := Write(ctx, macRoot, macSeed, t0, func(tx *Tx) error {
		var err error
		macAsk, err = tx.Send(Message{
			From: Meta, To: "lead-remote", Kind: KindAsk, TaskID: "T-42",
			Body: "Run benchmark suite", Due: &due,
		}, "mail send")
		if err != nil {
			return err
		}
		outRelay, err = tx.RecordOutboundRelay("worker-host", "lead-remote", macAsk.ID)
		return err
	}); err != nil {
		t.Fatalf("mac outbound: %v", err)
	}

	// 2. Remote receives the ask idempotently (twice -> second is duplicate).
	var remoteAsk Message
	if err := Write(ctx, remoteRoot, remoteSeed, t0.Add(time.Second), func(tx *Tx) error {
		var dup bool
		var err error
		remoteAsk, dup, err = tx.ReceiveInboundRelay(InboundRelayInput{
			RemoteMachine:   "mac",
			RemoteMessageID: macAsk.ID,
			From:            Meta,
			To:              "lead-remote",
			Kind:            KindAsk,
			TaskID:          "T-42",
			Body:            "Run benchmark suite",
			Due:             &due,
		}, "mail receive-relay")
		if err != nil || dup {
			t.Fatalf("first receive = (%+v, dup=%v, err=%v)", remoteAsk, dup, err)
		}
		dupMsg, dup2, err := tx.ReceiveInboundRelay(InboundRelayInput{
			RemoteMachine:   "mac",
			RemoteMessageID: macAsk.ID,
			From:            Meta,
			To:              "lead-remote",
			Kind:            KindAsk,
			TaskID:          "T-42",
			Body:            "Run benchmark suite",
			Due:             &due,
		}, "mail receive-relay")
		if err != nil || !dup2 || dupMsg.ID != remoteAsk.ID {
			t.Fatalf("second receive = (%+v, dup=%v, err=%v)", dupMsg, dup2, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("remote receive: %v", err)
	}

	// 3. Mac marks outbound relay delivered with remoteAsk.ID.
	if err := Write(ctx, macRoot, macSeed, t0.Add(2*time.Second), func(tx *Tx) error {
		if err := tx.MarkOutboundRelayDelivered(outRelay.RelayID, remoteAsk.ID, "mail send"); err != nil {
			return err
		}
		m, err := tx.Message(macAsk.ID)
		if err != nil || m.State != StateDelivered {
			t.Fatalf("macAsk after delivery = %+v, %v", m, err)
		}
		outMap, err := tx.OutboundRelayMessageIDs()
		if err != nil || outMap[macAsk.ID] != "worker-host" {
			t.Fatalf("OutboundRelayMessageIDs = %v, %v", outMap, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("mark delivered: %v", err)
	}

	// 4. Remote lead delivers and replies DONE to meta, plus sends an unsolicited ask to meta.
	if err := Write(ctx, remoteRoot, remoteSeed, t0.Add(5*time.Minute), func(tx *Tx) error {
		if _, err := tx.Deliver("lead-remote", "hook"); err != nil {
			return err
		}
		if _, err := tx.Reply("lead-remote", remoteAsk.ID, "DONE benchmark passed", "mail reply"); err != nil {
			return err
		}
		askDue := t0.Add(20 * time.Minute)
		if _, err := tx.Send(Message{
			From: "lead-remote", To: Meta, Kind: KindAsk, Body: "Need decision on batch size", Due: &askDue,
		}, "mail send"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("remote reply/ask: %v", err)
	}

	// 5. Remote exports 2 pending messages for meta.
	var exported []ExportedRelayMessage
	if err := Read(ctx, remoteRoot, func(s *Snapshot) error {
		var err error
		exported, err = s.ExportPendingForMeta()
		return err
	}); err != nil {
		t.Fatalf("export: %v", err)
	}
	if len(exported) != 2 {
		t.Fatalf("exported len = %d, want 2: %+v", len(exported), exported)
	}

	// 6. Mac imports both exported messages (even past-due asks are clamped cleanly).
	macSyncTime := t0.Add(25 * time.Minute)
	var ackIDs []string
	if err := Write(ctx, macRoot, macSeed, macSyncTime, func(tx *Tx) error {
		for _, em := range exported {
			var d *time.Time
			if em.Due != nil {
				parsed, err := time.Parse(time.RFC3339Nano, *em.Due)
				if err != nil {
					return err
				}
				d = &parsed
			}
			msg, dup, err := tx.ReceiveInboundRelay(InboundRelayInput{
				RemoteMachine:   "worker-host",
				RemoteMessageID: em.RemoteMessageID,
				From:            em.From,
				To:              em.To,
				Kind:            em.Kind,
				ReRemoteID:      em.ReRemoteID,
				TaskID:          em.TaskID,
				Body:            em.Body,
				Due:             d,
			}, "mail sync-remotes")
			if err != nil || dup {
				t.Fatalf("mac import %+v -> (%+v, dup=%v, err=%v)", em, msg, dup, err)
			}
			ackIDs = append(ackIDs, em.RemoteMessageID)
		}
		// Original macAsk must now be answered!
		orig, err := tx.Message(macAsk.ID)
		if err != nil || orig.State != StateAnswered {
			t.Fatalf("macAsk after inbound reply = %+v, %v (want answered)", orig, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("mac import: %v", err)
	}

	// 7. Remote acks exported messages -> subsequent export returns 0 messages.
	if err := Write(ctx, remoteRoot, remoteSeed, macSyncTime.Add(time.Second), func(tx *Tx) error {
		n, err := tx.AckExportedToMeta("mac", ackIDs, "mail ack-relay")
		if err != nil || n != 2 {
			t.Fatalf("AckExportedToMeta = (%d, %v), want 2", n, err)
		}
		rem, err := tx.ExportPendingForMeta()
		if err != nil || len(rem) != 0 {
			t.Fatalf("remaining exports = %+v, %v (want 0)", rem, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("remote ack: %v", err)
	}
}

func TestReceiveInboundRelayAcceptsOnlyPatrolMetaNotes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "state")
	seed := Seed{Target: "mac", MachineID: "mac"}
	t0 := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	if _, err := Init(ctx, root, seed, t0); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		id   string
		from string
		to   string
		kind string
	}{
		{name: "patrol ask", id: "patrol-ask", from: Patrol, to: Meta, kind: KindAsk},
		{name: "patrol forward", id: "patrol-forward", from: Patrol, to: Meta, kind: KindForward},
		{name: "patrol reply", id: "patrol-reply", from: Patrol, to: Meta, kind: KindReply},
		{name: "patrol note to another role", id: "patrol-other-note", from: Patrol, to: "worker", kind: KindNote},
		{name: "user note", id: "user-note", from: User, to: Meta, kind: KindNote},
		{name: "user ask", id: "user-ask", from: User, to: Meta, kind: KindAsk},
		{name: "user reply", id: "user-reply", from: User, to: Meta, kind: KindReply},
	} {
		err := Write(ctx, root, seed, t0, func(tx *Tx) error {
			_, _, err := tx.ReceiveInboundRelay(InboundRelayInput{
				RemoteMachine: "remote-a", RemoteMessageID: "rejected-" + tc.id,
				From: tc.from, To: tc.to, Kind: tc.kind, Body: "Rejected relay fixture.",
			}, "mail sync-remotes")
			return err
		})
		var storeErr *Error
		if !errors.As(err, &storeErr) || storeErr.Code != CodeMailRole {
			t.Errorf("%s error = %v, want %s", tc.name, err, CodeMailRole)
		}
	}

	in := InboundRelayInput{
		RemoteMachine: "remote-a", RemoteMessageID: "patrol-note-1",
		From: Patrol, To: Meta, Kind: KindNote, Body: "Patrol relay note fixture.",
	}
	var accepted, duplicate Message
	var firstDuplicate, redeliveredDuplicate bool
	if err := Write(ctx, root, seed, t0.Add(time.Second), func(tx *Tx) error {
		var err error
		accepted, firstDuplicate, err = tx.ReceiveInboundRelay(in, "mail sync-remotes")
		if err != nil {
			return err
		}
		duplicate, redeliveredDuplicate, err = tx.ReceiveInboundRelay(in, "mail sync-remotes")
		return err
	}); err != nil {
		t.Fatalf("receive patrol note: %v", err)
	}
	if firstDuplicate || accepted.Wakes || accepted.From != Patrol || accepted.To != Meta || accepted.Kind != KindNote {
		t.Fatalf("first patrol note = %+v, duplicate=%v; want accepted non-waking patrol note", accepted, firstDuplicate)
	}
	if !redeliveredDuplicate || duplicate.ID != accepted.ID || duplicate.Wakes {
		t.Fatalf("redelivered patrol note = %+v, duplicate=%v; want same stored non-waking note", duplicate, redeliveredDuplicate)
	}
	var remoteRole string
	if err := Read(ctx, root, func(s *Snapshot) error {
		return s.tx.QueryRowContext(s.ctx, `
			SELECT remote_role FROM remote_relays
			WHERE direction = ? AND remote_machine = ? AND remote_message_id = ?`,
			RelayInbound, in.RemoteMachine, in.RemoteMessageID,
		).Scan(&remoteRole)
	}); err != nil {
		t.Fatalf("read inbound relay role: %v", err)
	}
	if remoteRole != Patrol {
		t.Fatalf("remote_role = %q, want %q", remoteRole, Patrol)
	}
}

func TestRelaySafetyMismatchedReplyDedupAndOrphanFallback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "state")
	seed := Seed{Target: "mac", MachineID: "mac"}
	t0 := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	if _, err := Init(ctx, root, seed, t0); err != nil {
		t.Fatal(err)
	}

	due := t0.Add(30 * time.Minute)
	var ask1, ask2 Message
	var r1, r2 RelayRecord
	if err := Write(ctx, root, seed, t0, func(tx *Tx) error {
		var err error
		ask1, err = tx.Send(Message{From: Meta, To: "lead-a", Kind: KindAsk, Body: "Task A", Due: &due}, "test")
		if err != nil {
			return err
		}
		r1, err = tx.RecordOutboundRelay("box1", "lead-a", ask1.ID)
		if err != nil {
			return err
		}
		if err := tx.MarkOutboundRelayDelivered(r1.RelayID, "rem-1", "test"); err != nil {
			return err
		}
		ask2, err = tx.Send(Message{From: Meta, To: "lead-b", Kind: KindAsk, Body: "Task B", Due: &due}, "test")
		if err != nil {
			return err
		}
		r2, err = tx.RecordOutboundRelay("box1", "lead-b", ask2.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Duplicate remote_message_id on MarkOutboundRelayDelivered returns CodeMailRe, NOT CodeCorrupt.
	err = Write(ctx, root, seed, t0.Add(time.Second), func(tx *Tx) error {
		return tx.MarkOutboundRelayDelivered(r2.RelayID, "rem-1", "test")
	})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeMailRe {
		t.Fatalf("duplicate remote_message_id err = %v, want CodeMailRe", err)
	}

	// 2. Mismatched sender (lead-b trying to reply to lead-a's ask rem-1) MUST NOT answer ask1!
	if err := Write(ctx, root, seed, t0.Add(2*time.Second), func(tx *Tx) error {
		msg, dup, err := tx.ReceiveInboundRelay(InboundRelayInput{
			RemoteMachine: "box1", RemoteMessageID: "spoof-reply-1",
			From: "lead-b", To: Meta, Kind: KindReply, ReRemoteID: "rem-1",
			Body: "Spoofed DONE",
		}, "test")
		if err != nil || dup {
			t.Fatalf("mismatched reply = (%+v, %v, %v)", msg, dup, err)
		}
		if msg.Kind != KindNote || !msg.Wakes || msg.Re != nil {
			t.Fatalf("mismatched reply should fall back to waking note with Re=nil, got %+v", msg)
		}
		a1, err := tx.Message(ask1.ID)
		if err != nil || a1.State != StateDelivered {
			t.Fatalf("ask1 should remain delivered (unanswered), got %+v, %v", a1, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Orphan reply (unknown ReRemoteID) falls back to waking KindNote without violating SQLite CHECK.
	if err := Write(ctx, root, seed, t0.Add(3*time.Second), func(tx *Tx) error {
		msg, dup, err := tx.ReceiveInboundRelay(InboundRelayInput{
			RemoteMachine: "box1", RemoteMessageID: "orphan-reply-1",
			From: "lead-a", To: Meta, Kind: KindReply, ReRemoteID: "unknown-id",
			Body: "Orphan DONE",
		}, "test")
		if err != nil || dup || msg.Kind != KindNote || !msg.Wakes {
			t.Fatalf("orphan reply = (%+v, dup=%v, err=%v)", msg, dup, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// Mail meta sends back on mail it pulled from a remote machine is queued for
// relay to the sender, however it is filed; mail that stays here is not.
func TestMailBackOnPulledMailIsQueuedForRelay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root, seed := filepath.Join(base, "state"), Seed{Target: "mac", MachineID: "mac"}
	t0 := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	if _, err := Init(ctx, root, seed, t0); err != nil {
		t.Fatal(err)
	}
	due := t0.Add(time.Hour)
	pull := func(tx *Tx, remoteID string) *Message {
		m, _, err := tx.ReceiveInboundRelay(InboundRelayInput{RemoteMachine: "gpu-box", RemoteMessageID: remoteID,
			From: "orch", To: Meta, Kind: KindAsk, Body: "Which dataset?", Due: &due}, "mail sync-remotes")
		if err != nil {
			t.Fatal(err)
		}
		return &m
	}
	if err := Write(ctx, root, seed, t0, func(tx *Tx) error {
		// A turn of meta that ends on QUESTION asks orch back.
		if _, err := tx.FileTurnEnd(Meta, pull(tx, "r-1"), VerdictQuestion, "A or B?", "hook:stop"); err != nil {
			return err
		}
		// An answer the user gives on a forward goes down the chain to orch.
		fwd, err := tx.Forward(Meta, pull(tx, "r-2").ID, User, "", "mail forward")
		if err != nil {
			return err
		}
		if _, err := tx.Reply(Meta, fwd.ID, "Use B.", "mail reply"); err != nil {
			return err
		}
		// Mail that meta pushed here, answered here, stays here.
		pushed, _, err := tx.ReceiveInboundRelay(InboundRelayInput{RemoteMachine: "coordinator", RemoteMessageID: "c-1",
			From: Meta, To: "orch", Kind: KindAsk, Body: "Run it", Due: &due}, "mail receive-relay")
		if err != nil {
			return err
		}
		_, err = tx.Reply("orch", pushed.ID, "Done.", "mail reply")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var pending, back []PendingOutboundRelay
	if err := Read(ctx, root, func(s *Snapshot) error {
		if back, err = s.PendingOutboundRelays("coordinator"); err != nil {
			return err
		}
		pending, err = s.PendingOutboundRelays("gpu-box")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(back) != 0 {
		t.Fatalf("pending relays to coordinator = %+v, want none", back)
	}
	var got []string
	for _, p := range pending {
		got = append(got, p.Message.Kind+" "+p.Message.From+">"+p.Relay.RemoteRole+" re "+p.ReRemoteID+": "+p.Message.Body)
	}
	want := []string{"ask meta>orch re r-1: A or B?", "reply meta>orch re r-2: Use B."}
	if !slices.Equal(got, want) {
		t.Fatalf("pending relays to gpu-box = %q, want %q", got, want)
	}
}

// A relayed ask or forward whose due time is more than MaxAskDue ahead is
// refused as a local send is, and nothing is stored. The sender keeps it
// and relays it again: once its due time is within MaxAskDue, it is stored
// with that due time.
func TestRelayedAskOverTheDueCapIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "remote-state")
	seed := Seed{Target: "linux", MachineID: "worker-host"}
	t0 := time.Date(2026, 12, 19, 1, 0, 0, 0, time.UTC)
	if _, err := Init(ctx, root, seed, t0); err != nil {
		t.Fatal(err)
	}
	over := t0.Add(MaxAskDue + time.Minute)
	for _, kind := range []string{KindAsk, KindForward} {
		in := InboundRelayInput{
			RemoteMachine: "mac", RemoteMessageID: "remote-" + kind,
			From: Meta, To: "lead-remote", Kind: kind, Body: "Run the benchmark suite", Due: &over,
		}
		receive := func(at time.Time) (Message, error) {
			var m Message
			err := Write(ctx, root, seed, at, func(tx *Tx) error {
				var err error
				m, _, err = tx.ReceiveInboundRelay(in, "mail receive-relay")
				return err
			})
			return m, err
		}
		_, err := receive(t0)
		var se *Error
		if !errors.As(err, &se) || se.Code != CodeMailDue {
			t.Fatalf("%s due %s ahead: err = %v, want %s", kind, MaxAskDue+time.Minute, err, CodeMailDue)
		}
		m, err := receive(t0.Add(time.Minute))
		if err != nil || m.Due == nil || !m.Due.Equal(over) {
			t.Fatalf("%s relayed again at the cap: %+v, %v; want due %s", kind, m, err, over)
		}
	}
}
