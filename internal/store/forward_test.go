package store_test

import (
	"slices"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestForwardAndRelayChain(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	// Foreign key integrity check after migration 00005.
	if rows := storetest.Rows(t, root, `PRAGMA foreign_key_check`); len(rows) != 0 {
		t.Fatalf("PRAGMA foreign_key_check = %v, want empty", rows)
	}

	var m1, q1, f2, f3 store.Message
	// 1. Lead assigns m1 to w1; w1 receives it and ends turn with BLOCKED (q1 -> lead).
	if err := write(root, mailClock, func(tx *store.Tx) error {
		var err error
		m1, err = tx.Send(ask("lead", "w1", "Implement parser"), "mail send")
		if err != nil {
			return err
		}
		if err := tx.ShowAsk(&m1, "hook:stop"); err != nil {
			return err
		}
		filed, err := tx.FileTurnEnd("w1", &m1, store.VerdictBlocked, "BLOCKED: A or B?", "hook:stop")
		if err != nil {
			return err
		}
		q1 = *filed
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Lead forwards q1 to meta (f2); meta forwards f2 to user (f3).
	t1 := mailClock.Add(2 * time.Minute)
	if err := write(root, t1, func(tx *store.Tx) error {
		var err error
		// Duplicate/invalid forward checks.
		if _, err = tx.Forward("w1", q1.ID, "meta", "", "mail forward"); code(err) != store.CodeMailRe {
			t.Fatalf("non-recipient forward = %v, want %s", err, store.CodeMailRe)
		}
		if _, err = tx.Forward("lead", q1.ID, "user", "", "mail forward"); code(err) != store.CodeMailRole {
			t.Fatalf("lead forward to user = %v, want %s", err, store.CodeMailRole)
		}
		if _, err = tx.Forward("lead", q1.ID, "w1", "", "mail forward"); code(err) != store.CodeMailRe {
			t.Fatalf("forward back to sender = %v, want %s", err, store.CodeMailRe)
		}
		f2, err = tx.Forward("lead", q1.ID, "meta", "", "mail forward")
		if err != nil {
			return err
		}
		if f2.Kind != store.KindForward || f2.Body != q1.Body || f2.Due == nil || !f2.Wakes {
			t.Fatalf("f2 = %+v", f2)
		}
		// Duplicate open forward is refused.
		if _, err = tx.Forward("lead", q1.ID, "meta", "again", "mail forward"); code(err) != store.CodeMailRe {
			t.Fatalf("duplicate forward = %v, want %s", err, store.CodeMailRe)
		}
		// q1 now waits on f2 so NextAsk(lead) skips q1.
		if next, err := tx.NextAsk("lead"); err != nil || next != nil {
			t.Fatalf("NextAsk(lead) while forwarded = %v, %v; want nil", next, err)
		}
		// 3-hop cycle back to original sender w1 is refused.
		if _, err = tx.Forward("meta", f2.ID, "w1", "", "mail forward"); code(err) != store.CodeMailRe {
			t.Fatalf("3-hop cycle forward to w1 = %v, want %s", err, store.CodeMailRe)
		}
		f3, err = tx.Forward("meta", f2.ID, store.User, "Worker asks: A or B?", "mail forward")
		if err != nil {
			return err
		}
		if f3.To != store.User || f3.Due != nil || f3.Kind != store.KindForward {
			t.Fatalf("f3 = %+v", f3)
		}
		origin, err := tx.OriginOf(&f3)
		if err != nil || origin != "w1" {
			t.Fatalf("OriginOf(f3) = %q, %v; want w1", origin, err)
		}
		openUser, err := tx.OpenUserAsks()
		if err != nil || len(openUser) != 1 || openUser[0].ID != f3.ID {
			t.Fatalf("OpenUserAsks = %+v, %v", openUser, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 3. Meta files the user's answer on f3: relays r2 -> lead and r1 -> w1, and returns m1 to sent.
	var replies []store.Message
	var beforeReply int64
	t2 := mailClock.Add(5 * time.Minute)
	if err := write(root, t2, func(tx *store.Tx) error {
		var err error
		beforeReply, err = tx.LastEvent()
		if err != nil {
			return err
		}
		// Non-meta cannot reply to user ask.
		if _, err = tx.Reply("lead", f3.ID, "Use B", "mail reply"); code(err) != store.CodeMailRe {
			t.Fatalf("lead reply to user ask = %v, want %s", err, store.CodeMailRe)
		}
		replies, err = tx.Reply("meta", f3.ID, "Use option B.", "mail reply")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(replies) != 3 {
		t.Fatalf("got %d replies (%+v), want 3 (user->meta, meta->lead, lead->w1)", len(replies), replies)
	}
	r3, r2, r1 := replies[0], replies[1], replies[2]
	if r3.From != store.User || r3.To != store.Meta || r3.State != store.StateClosed {
		t.Fatalf("r3 = %+v, want closed reply from user to meta", r3)
	}
	if r2.From != store.Meta || r2.To != "lead" || r2.State != store.StateSent || r2.Due != nil || !r2.Wakes {
		t.Fatalf("r2 = %+v, want sent waking reply with no due from meta to lead", r2)
	}
	if r1.From != "lead" || r1.To != "w1" || r1.State != store.StateSent || r1.Due != nil || !r1.Wakes {
		t.Fatalf("r1 = %+v, want sent waking reply with no due from lead to w1", r1)
	}

	// Verify states: f3/f2/q1 answered, m1 returned to sent, meta NOT woken by r3, w1 woken by r1+m1, actedSince true.
	if err := store.Read(t.Context(), root, func(s *store.Snapshot) error {
		for _, id := range []string{f3.ID, f2.ID, q1.ID} {
			m, err := s.Message(id)
			if err != nil || m.State != store.StateAnswered {
				t.Fatalf("message %s state = %v, %v; want answered", id, m, err)
			}
		}
		m1Now, err := s.Message(m1.ID)
		if err != nil || m1Now.State != store.StateSent {
			t.Fatalf("m1 state = %v, %v; want sent (returned)", m1Now, err)
		}
		if waking, err := s.Waking("meta", 0); err != nil || waking {
			t.Fatalf("meta waking = %v, %v; want false", waking, err)
		}
		if waking, err := s.Waking("w1", 0); err != nil || !waking {
			t.Fatalf("w1 waking = %v, %v; want true", waking, err)
		}
		if acted, err := s.UserAskActedSince(beforeReply); err != nil || !acted {
			t.Fatalf("UserAskActedSince = %v, %v; want true", acted, err)
		}
		if openUser, err := s.OpenUserAsks(); err != nil || len(openUser) != 0 {
			t.Fatalf("OpenUserAsks after reply = %+v, %v; want none", openUser, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCloseUserAskLeavesNoUnreadMail(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	var uAsk, closeNote store.Message
	if err := write(root, mailClock, func(tx *store.Tx) error {
		var err error
		uAsk, err = tx.Send(store.Message{From: store.Meta, To: store.User, Kind: store.KindAsk, Body: "Deploy?"}, "mail send")
		if err != nil {
			return err
		}
		closeNote, err = tx.Close(store.Meta, uAsk.ID, "Resolved without asking", "mail close")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if closeNote.To != store.User || closeNote.State != store.StateClosed || closeNote.Wakes {
		t.Fatalf("closeNote = %+v, want closed non-waking note to user", closeNote)
	}
	if rows := storetest.Rows(t, root, `SELECT state FROM messages ORDER BY seq`); !slices.Equal(rows, []string{"closed", "closed"}) {
		t.Fatalf("states = %v, want [closed closed]", rows)
	}
}
