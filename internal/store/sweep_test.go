package store_test

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// pass runs Watch at now and returns each finding with its passes.
func pass(t *testing.T, root string, now time.Time, holding ...store.Finding) []watched {
	t.Helper()
	var out []watched
	err := write(root, now, func(tx *store.Tx) error {
		got, err := tx.Watch(store.Causes, holding)
		for _, w := range got {
			out = append(out, watched{w.MessageID, w.Cause, w.Passes})
		}
		return err
	})
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	return out
}

type watched struct {
	id     string
	cause  store.Cause
	passes int
}

func TestWatchCountsPassesInARow(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	msgs := send(t, root, ask("meta", "w1", "build the parser"), ask("meta", "w2", "build the lexer"))
	a, b := msgs[0].ID, msgs[1].ID
	aSilent := store.Finding{MessageID: a, Cause: store.CauseSilent}
	aPastDue := store.Finding{MessageID: a, Cause: store.CausePastDue}
	bGone := store.Finding{MessageID: b, Cause: store.CauseGone}
	t1, t2, t3, t4 := mailClock.Add(2*time.Minute), mailClock.Add(4*time.Minute), mailClock.Add(6*time.Minute), mailClock.Add(8*time.Minute)

	steps := []struct {
		now     time.Time
		holding []store.Finding
		want    []watched
	}{
		{t1, []store.Finding{aSilent, bGone}, []watched{{a, store.CauseSilent, 1}, {b, store.CauseGone, 1}}},
		// b's role is back: b is forgotten. a holds a second pass in a row,
		// and a new cause on a starts its own count.
		{t2, []store.Finding{aPastDue, aSilent}, []watched{{a, store.CausePastDue, 1}, {a, store.CauseSilent, 2}}},
		// b's role is gone again: its count starts over.
		{t3, []store.Finding{bGone, aSilent, aPastDue}, []watched{{b, store.CauseGone, 1}, {a, store.CauseSilent, 3}, {a, store.CausePastDue, 2}}},
		// Nothing holds, such as when both asks are answered.
		{t4, nil, nil},
	}
	for i, s := range steps {
		if got := pass(t, root, s.now, s.holding...); !slices.Equal(got, s.want) {
			t.Fatalf("pass %d = %+v, want %+v", i+1, got, s.want)
		}
	}
	if rows := storetest.Rows(t, root, `SELECT message_id FROM mail_watch`); len(rows) != 0 {
		t.Fatalf("mail_watch = %v after a pass with no findings, want empty", rows)
	}
	// After an empty pass, a finding starts at 1.
	if got := pass(t, root, t4.Add(time.Minute), aSilent); !slices.Equal(got, []watched{{a, store.CauseSilent, 1}}) {
		t.Fatalf("pass after an empty pass = %+v, want a silent at 1", got)
	}
}

func TestWatchRefusesAFindingListedTwice(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	a := send(t, root, ask("meta", "w1", "build the parser"))[0].ID
	f := store.Finding{MessageID: a, Cause: store.CauseGone}
	pass(t, root, mailClock, f)
	err := write(root, mailClock.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.Watch(store.Causes, []store.Finding{f, f})
		return err
	})
	if err == nil {
		t.Fatal("Watch with a finding listed twice succeeded")
	}
	if rows := storetest.Rows(t, root, `SELECT passes FROM mail_watch`); !slices.Equal(rows, []string{"1"}) {
		t.Fatalf("passes = %v, want 1: the refused pass must change nothing", rows)
	}
}

// A pass that could not decide a cause, such as one with no herdr list,
// leaves the counts of that cause as they are.
func TestWatchLeavesTheCausesItDidNotDecide(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	msgs := send(t, root, ask("meta", "w1", "build the parser"), ask("meta", "w2", "build the lexer"))
	a, b := msgs[0].ID, msgs[1].ID
	aSilent := store.Finding{MessageID: a, Cause: store.CauseSilent}
	bGone := store.Finding{MessageID: b, Cause: store.CauseGone}
	bPastDue := store.Finding{MessageID: b, Cause: store.CausePastDue}
	aPastDue := store.Finding{MessageID: a, Cause: store.CausePastDue}
	pass(t, root, mailClock, aSilent, bGone, bPastDue)
	pastDueOnly := func(now time.Time, holding ...store.Finding) []watched {
		t.Helper()
		var out []watched
		if err := write(root, now, func(tx *store.Tx) error {
			got, err := tx.Watch([]store.Cause{store.CausePastDue}, holding)
			for _, w := range got {
				out = append(out, watched{w.MessageID, w.Cause, w.Passes})
			}
			return err
		}); err != nil {
			t.Fatalf("Watch: %v", err)
		}
		return out
	}
	// b's past due is forgotten, a's starts, and silent and gone keep their
	// counts.
	if got := pastDueOnly(mailClock.Add(time.Minute), aPastDue); !slices.Equal(got, []watched{{a, store.CausePastDue, 1}}) {
		t.Fatalf("past-due pass = %+v", got)
	}
	var counts map[store.Finding]int
	snapshot(t, root, func(s *store.Snapshot) (err error) {
		counts, err = s.Watching([]store.Cause{store.CauseGone, store.CauseSilent, store.CauseUnread})
		return err
	})
	if want := map[store.Finding]int{aSilent: 1, bGone: 1}; !maps.Equal(counts, want) {
		t.Fatalf("Watching = %v, want %v", counts, want)
	}
	// The next pass that decides every cause counts on from there.
	if got := pass(t, root, mailClock.Add(2*time.Minute), aSilent); !slices.Equal(got, []watched{{a, store.CauseSilent, 2}}) {
		t.Fatalf("full pass = %+v, want a silent at 2", got)
	}
	// A finding of a cause the pass did not decide is refused.
	if err := write(root, mailClock.Add(3*time.Minute), func(tx *store.Tx) error {
		_, err := tx.Watch([]store.Cause{store.CausePastDue}, []store.Finding{aSilent})
		return err
	}); err == nil {
		t.Fatal("Watch took a finding of a cause it did not decide")
	}
}

func TestMailWatchSchemaRejects(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	a := send(t, root, ask("meta", "w1", "build the parser"))[0].ID
	insert := func(id, cause, passes string) string {
		return `INSERT INTO mail_watch (message_id, cause, passes) VALUES ('` + id + `', '` + cause + `', ` + passes + `)`
	}
	for _, s := range []string{
		insert("missing", "gone", "1"),
		insert(a, "stuck", "1"),
		insert(a, "gone", "0"),
		insert(a, "gone", "'once'"),
	} {
		if err := storetest.TryExec(root, s); err == nil {
			t.Errorf("accepted: %s", s)
		}
	}
	for _, c := range []store.Cause{store.CauseGone, store.CauseSilent, store.CausePastDue, store.CauseUnread} {
		if err := storetest.TryExec(root, insert(a, string(c), "1")); err != nil {
			t.Errorf("refused cause %s: %v", c, err)
		}
	}
}

// at writes fn at now and fails the test on an error.
func at(t *testing.T, root string, now time.Time, fn func(tx *store.Tx) error) {
	t.Helper()
	if err := write(root, now, fn); err != nil {
		t.Fatal(err)
	}
}

// snapshot reads fn and fails the test on an error.
func snapshot(t *testing.T, root string, fn func(s *store.Snapshot) error) {
	t.Helper()
	if err := store.Read(context.Background(), root, fn); err != nil {
		t.Fatal(err)
	}
}

func TestSweepMessages(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	a1 := ask("meta", "w1", "unread ask")
	a2 := ask("meta", "w2", "shown ask")
	send(t, root, a1, note("meta", "w2", "shown waking note", true), note("meta", "w2", "quiet note", false), a2)
	deliver(t, root, "w2")
	send(t, root, note("meta", "w2", "unread waking note", true), note("meta", "w2", "unread quiet note", false))
	a3 := send(t, root, ask("meta", "w3", "withdrawn ask"))[0]
	a4 := send(t, root, ask("w3", "w4", "answered ask"))[0]
	at(t, root, mailClock, func(tx *store.Tx) error {
		if _, err := tx.Close("meta", a3.ID, "withdrawn", "test"); err != nil {
			return err
		}
		_, err := tx.SendOn("w4", a4.ID, "reply with a due", "test")
		return err
	})
	// A reply to an ask filed on a verdict has no due: once shown, the
	// sweep leaves it.
	filed := ask("w4", "w3", "QUESTION: which one?")
	filed.Re = &a4.ID
	q := send(t, root, filed)[0]
	at(t, root, mailClock, func(tx *store.Tx) error {
		if _, err := tx.SendOn("w3", q.ID, "reply with no due", "test"); err != nil {
			return err
		}
		_, err := tx.Deliver("w4", "test")
		return err
	})
	var got []string
	snapshot(t, root, func(s *store.Snapshot) error {
		msgs, err := s.SweepMessages()
		got = bodies(msgs)
		return err
	})
	want := []string{"unread ask", "shown ask", "unread waking note", "withdrawn", "reply with a due"}
	if !slices.Equal(got, want) {
		t.Fatalf("SweepMessages = %q, want %q", got, want)
	}
}

func TestShown(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	a := send(t, root, ask("meta", "w1", "the task"))[0]
	show := func(now time.Time) {
		at(t, root, now, func(tx *store.Tx) error {
			m, err := tx.Message(a.ID)
			if err != nil {
				return err
			}
			return tx.ShowAsk(m, "test")
		})
	}
	file := func(now time.Time, m store.Message) (sent store.Message) {
		m.Re = &a.ID
		at(t, root, now, func(tx *store.Tx) (err error) {
			sent, err = tx.Send(m, "test")
			return err
		})
		return sent
	}
	check := func(wantAt time.Time, wantFiled bool) {
		t.Helper()
		snapshot(t, root, func(s *store.Snapshot) error {
			got, filed, err := s.Shown(a.ID)
			if err == nil && (!got.Equal(wantAt) || filed != wantFiled) {
				t.Fatalf("Shown = %s, %v, want %s, %v", got, filed, wantAt, wantFiled)
			}
			return err
		})
	}
	t1, t2, t3, t4, t5 := mailClock.Add(time.Minute), mailClock.Add(2*time.Minute), mailClock.Add(3*time.Minute),
		mailClock.Add(4*time.Minute), mailClock.Add(5*time.Minute)
	show(t1)
	check(t1, false)
	// A note on the ask, such as the one a StopFailure sends, is not filed.
	file(t2, note("w1", "meta", "w1 stopped on an API error", true))
	check(t1, false)
	show(t3)
	check(t3, false)
	// An ask on it, as BLOCKED files, is.
	due := t4.Add(store.FiledDue)
	q := file(t4, store.Message{From: "w1", To: "meta", Kind: store.KindAsk, Body: "BLOCKED", Due: &due})
	check(t3, true)
	// Withdrawn, it is not: the asker has nothing to act on.
	at(t, root, t4.Add(time.Second), func(tx *store.Tx) error {
		_, err := tx.Close("w1", q.ID, "Found it.", "test")
		return err
	})
	check(t3, false)
	// Shown again after it: nothing is filed since.
	show(t5)
	check(t5, false)
	at(t, root, t5.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.SendOn("w1", a.ID, "DONE", "test")
		return err
	})
	check(t5, true)
}

// ShownSince counts an ask that the role holds and was shown after its own
// message was first sent, whenever the ask was sent, and nothing else.
func TestShownSince(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	msgs := send(t, root, ask("meta", "w1", "the docs"), ask("meta", "w1", "the tests"))
	docs, tests := &msgs[0], &msgs[1]
	t1, t2, t3, t4, t5 := mailClock.Add(time.Minute), mailClock.Add(2*time.Minute), mailClock.Add(3*time.Minute),
		mailClock.Add(4*time.Minute), mailClock.Add(5*time.Minute)
	do := func(now time.Time, fn func(tx *store.Tx) error) {
		t.Helper()
		at(t, root, now, fn)
	}
	var own store.Message
	check := func(step string, want bool) {
		t.Helper()
		snapshot(t, root, func(s *store.Snapshot) error {
			got, err := s.ShownSince("w1", own.ID)
			if err == nil && got != want {
				t.Fatalf("%s: ShownSince = %v, want %v", step, got, want)
			}
			return err
		})
	}
	do(t1, func(tx *store.Tx) error { return tx.ShowAsk(docs, "test") })
	do(t2, func(tx *store.Tx) (err error) {
		own, err = tx.Send(ask("w1", "meta", "Which format?"), "test")
		return err
	})
	check("an ask shown before the own message", false)
	// Shown in the same instant as the send, but after it.
	do(t2, func(tx *store.Tx) error { return tx.ShowAsk(tests, "test") })
	check("an ask sent before the own message and shown after it", true)
	do(t3, func(tx *store.Tx) error { return tx.ReturnAsk(tests, "test") })
	check("an ask shown after the own message and back to unread", false)
	do(t4, func(tx *store.Tx) error { return tx.ShowAsk(docs, "test") })
	check("an older ask shown again", true)
	// The own message counts from its first send, also once it is sent back
	// to its recipient's unread mail.
	do(t4, func(tx *store.Tx) error {
		if err := tx.ShowAsk(&own, "test"); err != nil {
			return err
		}
		return tx.ReturnAsk(&own, "test")
	})
	check("the own message unread again", true)
	do(t5, func(tx *store.Tx) error {
		_, err := tx.SendOn("w1", docs.ID, "DONE", "test")
		return err
	})
	check("that ask answered", false)
	// Another role's ask counts for nothing.
	do(t5, func(tx *store.Tx) error {
		m, err := tx.Send(ask("meta", "w2", "the lexer"), "test")
		if err != nil {
			return err
		}
		return tx.ShowAsk(&m, "test")
	})
	check("w2's ask", false)
}

func TestLastAskAndLastNote(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	last := func(role string) (askBody, noteBody string) {
		snapshot(t, root, func(s *store.Snapshot) error {
			a, err := s.LastAsk(role)
			if err != nil {
				return err
			}
			n, err := s.LastNote(role)
			if a != nil {
				askBody = a.Body
			}
			if n != nil {
				noteBody = n.Body
			}
			return err
		})
		return askBody, noteBody
	}
	if a, n := last("w1"); a != "" || n != "" {
		t.Fatalf("before any mail: %q, %q", a, n)
	}
	send(t, root, ask("meta", "w1", "first ask"), note("w1", "meta", "first note", false), ask("lead", "w1", "last ask"),
		ask("w1", "meta", "an ask w1 sent"), note("w1", "lead", "last note", true), note("meta", "w1", "a note to w1", true))
	if a, n := last("w1"); a != "last ask" || n != "last note" {
		t.Fatalf("LastAsk, LastNote = %q, %q, want the last ask to w1 and the last note w1 sent", a, n)
	}
}

func TestTurnChange(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	check := func(want *time.Time, wantIdle bool) {
		t.Helper()
		snapshot(t, root, func(s *store.Snapshot) error {
			got, idle, err := s.TurnChange("w1")
			if err == nil && (!reflect.DeepEqual(got, want) || idle != wantIdle) {
				t.Fatalf("TurnChange = %v, %v, want %v, %v", got, idle, want, wantIdle)
			}
			return err
		})
	}
	check(nil, false)
	t1, t2 := mailClock.Add(time.Minute), mailClock.Add(2*time.Minute)
	at(t, root, t1, func(tx *store.Tx) error { return tx.SetTurn("w1", store.RoleTurn{Session: "s1", Turn: store.TurnBusy}) })
	check(&t1, false)
	at(t, root, t2, func(tx *store.Tx) error { return tx.SetTurn("w1", store.RoleTurn{Session: "s1", Turn: store.TurnIdle}) })
	check(&t2, true)
}
