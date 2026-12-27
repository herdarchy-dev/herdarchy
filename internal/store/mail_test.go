package store_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

var mailClock = time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

func write(root string, now time.Time, fn func(*store.Tx) error) error {
	return store.Write(context.Background(), root, seed(), now, fn)
}

// mailStore returns a new store.
func mailStore(t *testing.T) string {
	t.Helper()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	return root
}

func ask(from, to, body string) store.Message {
	due := mailClock.Add(time.Hour)
	return store.Message{From: from, To: to, Kind: store.KindAsk, Body: body, Due: &due}
}

func note(from, to, body string, wakes bool) store.Message {
	return store.Message{From: from, To: to, Kind: store.KindNote, Body: body, Wakes: wakes}
}

// send stores each message at mailClock and returns them as stored.
func send(t *testing.T, root string, msgs ...store.Message) []store.Message {
	t.Helper()
	var out []store.Message
	err := write(root, mailClock, func(tx *store.Tx) error {
		for _, m := range msgs {
			sent, err := tx.Send(m, "test")
			if err != nil {
				return err
			}
			out = append(out, sent)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Send: %v", err)
	}
	return out
}

func deliver(t *testing.T, root, role string) []store.Message {
	t.Helper()
	var out []store.Message
	err := write(root, mailClock, func(tx *store.Tx) error {
		var err error
		out, err = tx.Deliver(role, "hook:test")
		return err
	})
	if err != nil {
		t.Fatalf("Deliver: %v", err)
	}
	return out
}

func bodies(msgs []store.Message) []string {
	out := []string{}
	for _, m := range msgs {
		out = append(out, m.Body)
	}
	return out
}

func TestWriteCommitsAndRollsBack(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	send(t, root, note("meta", "w1", "kept", false))
	errAbort := errors.New("abort")
	err := write(root, mailClock, func(tx *store.Tx) error {
		if _, err := tx.Send(note("meta", "w1", "dropped", false), "test"); err != nil {
			return err
		}
		return errAbort
	})
	if !errors.Is(err, errAbort) {
		t.Fatalf("Write = %v, want the error of fn", err)
	}
	if got := storetest.Rows(t, root, `SELECT body FROM messages`); !reflect.DeepEqual(got, []string{"kept"}) {
		t.Fatalf("messages = %v, want only the committed one", got)
	}
	if got := storetest.Rows(t, root, `SELECT count(*) FROM message_events`); got[0] != "1" {
		t.Fatalf("events = %v, want 1", got)
	}
}

func TestWriteRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		setup func(t *testing.T, root string)
		code  string
	}{
		"no store": {func(t *testing.T, root string) {}, store.CodeMissing},
		"newer schema": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			storetest.RecordNewerSchema(t, root)
		}, store.CodeSchemaTooNew},
		"other enrollment": {func(t *testing.T, root string) {
			s := seed()
			s.MachineID = "other"
			storetest.Init(t, root, s)
		}, store.CodeEnrollmentMismatch},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := storetest.Root(t)
			tc.setup(t, root)
			called := false
			err := write(root, mailClock, func(*store.Tx) error { called = true; return nil })
			if code(err) != tc.code || called {
				t.Fatalf("Write = %v (fn called %v), want %s before fn", err, called, tc.code)
			}
		})
	}
}

func TestWriteWaitsForASecondWriter(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	holding, release := make(chan struct{}), make(chan struct{})
	first := make(chan error)
	go func() {
		first <- write(root, mailClock, func(tx *store.Tx) error {
			close(holding)
			<-release
			_, err := tx.Send(note("meta", "w1", "first", false), "test")
			return err
		})
	}()
	<-holding
	start := time.Now()
	err := write(root, mailClock, func(tx *store.Tx) error {
		_, err := tx.Send(note("meta", "w1", "second", false), "test")
		return err
	})
	if code(err) != store.CodeBusy {
		t.Fatalf("second Write = %v, want %s", err, store.CodeBusy)
	}
	if d := time.Since(start); d < store.BusyTimeout/2 || d > 5*store.BusyTimeout {
		t.Fatalf("second Write returned after %v, want about %v", d, store.BusyTimeout)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatalf("first Write: %v", err)
	}
	if got := storetest.Rows(t, root, `SELECT body FROM messages`); !reflect.DeepEqual(got, []string{"first"}) {
		t.Fatalf("messages = %v", got)
	}
}

func TestSendValidation(t *testing.T) {
	t.Parallel()
	past := mailClock.Add(-time.Minute)
	atMax := mailClock.Add(store.MaxAskDue)
	overMax := mailClock.Add(store.MaxAskDue + time.Second)
	cases := map[string]struct {
		m    store.Message
		code string
	}{
		"ask":                       {ask("meta", "w1", "do it"), ""},
		"quiet note":                {note("meta", "w1", "fyi", false), ""},
		"waking note":               {note("w1", "meta", "stuck", true), ""},
		"empty sender":              {ask("", "w1", "x"), store.CodeMailRole},
		"bad recipient":             {ask("meta", "w 1", "x"), store.CodeMailRole},
		"leading dash":              {ask("meta", "-w1", "x"), store.CodeMailRole},
		"too long":                  {ask("meta", strings.Repeat("a", 65), "x"), store.CodeMailRole},
		"ask to user from non-meta": {ask("w1", "user", "x"), store.CodeMailRole},
		"note to user":              {note("meta", "user", "x", false), store.CodeMailRole},
		"ask to user with due":      {ask("meta", "user", "x"), store.CodeMailDue},
		"ask to user from meta":     {store.Message{From: "meta", To: "user", Kind: store.KindAsk, Body: "A or B?"}, ""},
		"from patrol":               {note("patrol", "meta", "x", false), store.CodeMailRole},
		"to self":                   {ask("w1", "w1", "x"), store.CodeMailToSelf},
		"empty body":                {ask("meta", "w1", ""), store.CodeMailBody},
		"ask without due":           {store.Message{From: "meta", To: "w1", Kind: store.KindAsk, Body: "x"}, store.CodeMailDue},
		"ask due now":               {store.Message{From: "meta", To: "w1", Kind: store.KindAsk, Body: "x", Due: &mailClock}, store.CodeMailDue},
		"ask due in the past":       {store.Message{From: "meta", To: "w1", Kind: store.KindAsk, Body: "x", Due: &past}, store.CodeMailDue},
		"ask due at max 4h":         {store.Message{From: "meta", To: "w1", Kind: store.KindAsk, Body: "x", Due: &atMax}, ""},
		"ask due exceeds max 4h":    {store.Message{From: "meta", To: "w1", Kind: store.KindAsk, Body: "x", Due: &overMax}, store.CodeMailDue},
		"note with a due time":      {store.Message{From: "meta", To: "w1", Kind: store.KindNote, Body: "x", Due: &past}, store.CodeMailDue},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := mailStore(t)
			var sent store.Message
			err := write(root, mailClock, func(tx *store.Tx) error {
				var err error
				sent, err = tx.Send(tc.m, "mail send")
				return err
			})
			if code(err) != tc.code {
				t.Fatalf("Send = %v, want code %q", err, tc.code)
			}
			if tc.code != "" {
				if got := storetest.Rows(t, root, `SELECT count(*) FROM messages`); got[0] != "0" {
					t.Fatalf("a refused message was stored")
				}
				return
			}
			want := tc.m
			want.ID, want.State, want.SentAt = sent.ID, store.StateSent, mailClock
			want.Wakes = tc.m.Wakes || tc.m.Kind == store.KindAsk
			if !reflect.DeepEqual(sent, want) {
				t.Fatalf("Send = %+v, want %+v", sent, want)
			}
			events := storetest.Rows(t, root, `SELECT message_id, state, at, actor FROM message_events`)
			if want := []string{sent.ID + "|sent|2030-01-01T09:00:00Z|mail send"}; !reflect.DeepEqual(events, want) {
				t.Fatalf("events = %v, want %v", events, want)
			}
		})
	}
}

func TestDeliverReturnsUnreadMailOldestFirst(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	msgs := send(t, root,
		ask("meta", "w1", "first"),
		note("lead", "w1", "second", false),
		note("meta", "w2", "other recipient", false),
		ask("lead", "w1", "closed"),
	)
	storetest.Exec(t, root, `UPDATE messages SET state = 'closed' WHERE message_id = '`+msgs[3].ID+`'`)
	got := deliver(t, root, "w1")
	if want := []string{"first", "second"}; !reflect.DeepEqual(bodies(got), want) {
		t.Fatalf("Deliver = %v, want %v", bodies(got), want)
	}
	for _, m := range got {
		if m.State != store.StateDelivered {
			t.Fatalf("delivered message in state %s", m.State)
		}
	}
	if again := deliver(t, root, "w1"); len(again) != 0 {
		t.Fatalf("second Deliver = %v, want nothing", bodies(again))
	}
	events := storetest.Rows(t, root, `SELECT message_id, state, actor FROM message_events WHERE state = 'delivered' ORDER BY event_id`)
	want := []string{msgs[0].ID + "|delivered|hook:test", msgs[1].ID + "|delivered|hook:test"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events = %v, want %v", events, want)
	}
}

func TestWakingAndNextAsk(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	check := func(role string, wantWaking bool, wantNext string) {
		t.Helper()
		err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
			waking, err := s.Waking(role, 0)
			if err != nil {
				return err
			}
			next, err := s.NextAsk(role)
			if err != nil {
				return err
			}
			got := ""
			if next != nil {
				got = next.Body
			}
			if waking != wantWaking || got != wantNext {
				t.Errorf("%s: Waking %v, NextAsk %q; want %v, %q", role, waking, got, wantWaking, wantNext)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	send(t, root, note("meta", "w1", "quiet", false))
	check("w1", false, "")
	send(t, root, ask("meta", "w1", "older ask"))
	check("w1", true, "older ask")
	deliver(t, root, "w1")
	check("w1", false, "older ask")
	send(t, root, ask("lead", "w1", "newer ask"))
	check("w1", true, "newer ask")
	send(t, root, note("meta", "w1", "loud", true))
	check("w1", true, "newer ask")
	check("w2", false, "")
	// A set-aside ask that waits on an open ask filed on it is skipped until
	// that ask is answered.
	deliver(t, root, "w1")
	check("w1", false, "older ask")
	var q *store.Message
	if err := write(root, mailClock, func(tx *store.Tx) error {
		shown, err := tx.ShownAsks("w1")
		if err != nil {
			return err
		}
		q, err = tx.FileTurnEnd("w1", &shown[0], store.VerdictQuestion, "QUESTION: which one?", "hook:stop")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("w1", false, "newer ask")
	if err := write(root, mailClock, func(tx *store.Tx) error {
		_, err := tx.SendOn("meta", q.ID, "this one", "mail send")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("w1", true, "older ask")
}

// Waking with an event counts only the mail that became unread after it:
// sent after it, or put back as unread after it.
func TestWakingAfterAnEvent(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	waking := func(after int64) bool {
		t.Helper()
		var got bool
		if err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
			var err error
			got, err = s.Waking("w1", after)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	last := func() int64 {
		t.Helper()
		var id int64
		if err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
			var err error
			id, err = s.LastEvent()
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id
	}
	if got := last(); got != 0 {
		t.Fatalf("LastEvent of an empty store = %d, want 0", got)
	}
	a := send(t, root, ask("meta", "w1", "the task"))[0]
	mark := last()
	if !waking(0) || waking(mark) {
		t.Fatalf("Waking(0) %v, Waking(%d) %v: want the ask to count only with no mark", waking(0), mark, waking(mark))
	}
	send(t, root, note("meta", "w1", "quiet", false))
	if waking(mark) {
		t.Fatal("a note that wakes nobody counted")
	}
	send(t, root, note("meta", "w1", "loud", true))
	if !waking(mark) {
		t.Fatal("a note that wakes, sent after the mark, did not count")
	}
	deliver(t, root, "w1")
	mark = last()
	if err := write(root, mailClock, func(tx *store.Tx) error { return tx.ReturnAsk(&a, "hook:test") }); err != nil {
		t.Fatal(err)
	}
	if !waking(mark) {
		t.Fatal("an ask put back as unread after the mark did not count")
	}
	if waking(last()) {
		t.Fatal("mail counted at the last event")
	}
}

func TestFileTurnEnd(t *testing.T) {
	t.Parallel()
	due := mailClock.Add(store.FiledDue)
	cases := map[string]struct {
		verdict string
		// filedAsk: the ask was itself filed on BLOCKED or QUESTION.
		filedAsk bool
		// asked: an ask was filed on the ask before and answered, which made
		// the ask unread, and a Stop showed it again.
		asked     bool
		kind      string
		wakes     bool
		due       *time.Time
		askStatus string
	}{
		"DONE":                      {store.VerdictDone, false, false, store.KindReply, true, &due, store.StateAnswered},
		"DONE on a filed ask":       {store.VerdictDone, true, false, store.KindReply, true, nil, store.StateAnswered},
		"BLOCKED":                   {store.VerdictBlocked, false, false, store.KindAsk, true, &due, store.StateDelivered},
		"QUESTION":                  {store.VerdictQuestion, false, false, store.KindAsk, true, &due, store.StateDelivered},
		"QUESTION on a filed ask":   {store.VerdictQuestion, true, false, store.KindNote, false, nil, store.StateDelivered},
		"BLOCKED on a filed ask":    {store.VerdictBlocked, true, false, store.KindNote, false, nil, store.StateDelivered},
		"QUESTION asked before":     {store.VerdictQuestion, false, true, store.KindNote, true, nil, store.StateDelivered},
		"BLOCKED asked before":      {store.VerdictBlocked, false, true, store.KindNote, true, nil, store.StateDelivered},
		"DONE asked before":         {store.VerdictDone, false, true, store.KindReply, true, &due, store.StateAnswered},
		"no verdict":                {"", false, false, store.KindNote, false, nil, store.StateDelivered},
		"no verdict on a filed ask": {"", true, false, store.KindNote, false, nil, store.StateDelivered},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := mailStore(t)
			m := ask("lead", "w1", "the task")
			if tc.filedAsk {
				first := send(t, root, ask("meta", "lead", "the first task"))[0]
				m.Re = &first.ID
			}
			send(t, root, m)
			a := deliver(t, root, "w1")[0]
			if tc.asked {
				err := write(root, mailClock, func(tx *store.Tx) error {
					q, err := tx.FileTurnEnd("w1", &a, store.VerdictQuestion, "QUESTION: which one?", "hook:stop")
					if err != nil {
						return err
					}
					if _, err := tx.SendOn("lead", q.ID, "this one", "mail send"); err != nil {
						return err
					}
					again, err := tx.Message(a.ID)
					if err != nil {
						return err
					}
					a = *again
					return tx.ShowAsk(&a, "hook:stop")
				})
				if err != nil {
					t.Fatal(err)
				}
				events := storetest.Rows(t, root, `SELECT state, actor FROM message_events WHERE message_id = ? ORDER BY event_id`, a.ID)
				want := []string{"sent|test", "delivered|hook:test", "sent|mail send", "delivered|hook:stop"}
				if !reflect.DeepEqual(events, want) {
					t.Fatalf("events of the ask %q, want %q", events, want)
				}
			}
			var filed *store.Message
			err := write(root, mailClock, func(tx *store.Tx) error {
				var err error
				filed, err = tx.FileTurnEnd("w1", &a, tc.verdict, "the report", "hook:stop")
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if filed == nil || filed.From != "w1" || filed.To != "lead" || filed.Kind != tc.kind ||
				filed.Wakes != tc.wakes || filed.Re == nil || *filed.Re != a.ID || filed.Body != "the report" ||
				!reflect.DeepEqual(filed.Due, tc.due) || filed.State != store.StateSent {
				t.Fatalf("filed %+v, want a %s due %v", filed, tc.kind, tc.due)
			}
			state := storetest.Rows(t, root, `SELECT state FROM messages WHERE message_id = ?`, a.ID)
			if state[0] != tc.askStatus {
				t.Fatalf("the ask is %s, want %s", state[0], tc.askStatus)
			}
		})
	}
}

// An end without a verdict after the Stop hook asked for one on the same
// ask sets the ask aside, and nothing asks again: its note wakes the asker.
// Before that request, or after one on another ask, the note wakes nobody.
// The rule is about text with no verdict: a BLOCKED that is filed as a
// note stays quiet.
func TestFileTurnEndAfterAVerdictRequest(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		verdict string
		// filedAsk: the ask was itself filed on BLOCKED or QUESTION.
		filedAsk bool
		// requested: the ask whose verdict the Stop hook asked for before,
		// "this", "other" or "".
		requested string
		wakes     bool
	}{
		"no verdict":                                {"", false, "", false},
		"no verdict after a request":                {"", false, "this", true},
		"no verdict after a request on another ask": {"", false, "other", false},
		"no verdict on a filed ask after a request": {"", true, "this", true},
		"BLOCKED on a filed ask after a request":    {store.VerdictBlocked, true, "this", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := mailStore(t)
			m := ask("lead", "w1", "the task")
			if tc.filedAsk {
				first := send(t, root, ask("meta", "lead", "the first task"))[0]
				m.Re = &first.ID
			}
			send(t, root, m)
			other := send(t, root, ask("meta", "w1", "another task"))[0]
			a := deliver(t, root, "w1")[0]
			if a.Body != "the task" {
				t.Fatalf("delivered %q first, want the task", a.Body)
			}
			var filed *store.Message
			err := write(root, mailClock, func(tx *store.Tx) error {
				switch tc.requested {
				case "this":
					if _, err := tx.RequestVerdict(a.ID); err != nil {
						return err
					}
				case "other":
					if _, err := tx.RequestVerdict(other.ID); err != nil {
						return err
					}
				}
				var err error
				filed, err = tx.FileTurnEnd("w1", &a, tc.verdict, "the report", "hook:stop")
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if filed == nil || filed.Kind != store.KindNote || filed.To != "lead" || filed.Wakes != tc.wakes {
				t.Fatalf("filed %+v, want a note to lead that wakes it: %v", filed, tc.wakes)
			}
			want := "0"
			if tc.wakes {
				want = "1"
			}
			if got := storetest.Rows(t, root, `SELECT wakes FROM messages WHERE message_id = ?`, filed.ID); got[0] != want {
				t.Fatalf("stored wakes %s, want %s", got[0], want)
			}
		})
	}
}

func TestShowAndReturnAsk(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	msgs := send(t, root, ask("meta", "w1", "the task"))
	a := &msgs[0]
	shownAsks := func() []string {
		t.Helper()
		var got []store.Message
		err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
			var err error
			got, err = s.ShownAsks("w1")
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return bodies(got)
	}
	steps := []struct {
		do    func(*store.Tx) error
		state string
		shown []string
	}{
		{func(tx *store.Tx) error { return tx.ShowAsk(a, "hook:stop") }, store.StateDelivered, []string{"the task"}},
		{func(tx *store.Tx) error { return tx.ShowAsk(a, "hook:stop") }, store.StateDelivered, []string{"the task"}},
		{func(tx *store.Tx) error { return tx.ReturnAsk(a, "hook:start") }, store.StateSent, []string{}},
	}
	for i, step := range steps {
		if err := write(root, mailClock, step.do); err != nil {
			t.Fatalf("step %d: %v", i, err)
		}
		if state := storetest.Rows(t, root, `SELECT state FROM messages WHERE message_id = ?`, a.ID); state[0] != step.state || a.State != step.state {
			t.Fatalf("step %d: state %s (%s), want %s", i, state[0], a.State, step.state)
		}
		if got := shownAsks(); len(got) != len(step.shown) || len(got) > 0 && !reflect.DeepEqual(got, step.shown) {
			t.Fatalf("step %d: ShownAsks %v, want %v", i, got, step.shown)
		}
	}
	events := storetest.Rows(t, root, `SELECT state, actor FROM message_events ORDER BY event_id`)
	want := []string{"sent|test", "delivered|hook:stop", "delivered|hook:stop", "sent|hook:start"}
	if !reflect.DeepEqual(events, want) {
		t.Fatalf("events %v, want %v", events, want)
	}
}

func TestRequestVerdictOnce(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	msgs := send(t, root, ask("meta", "w1", "first"), ask("meta", "w1", "second"))
	request := func(id string) bool {
		t.Helper()
		var first bool
		if err := write(root, mailClock, func(tx *store.Tx) error {
			var err error
			first, err = tx.RequestVerdict(id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return first
	}
	if !request(msgs[0].ID) || request(msgs[0].ID) || !request(msgs[1].ID) {
		t.Fatal("RequestVerdict is not true exactly once per ask")
	}
}

func TestTurn(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	a := send(t, root, ask("meta", "w1", "the task"))[0]
	turn := func(role string) store.RoleTurn {
		t.Helper()
		var rt store.RoleTurn
		if err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
			var err error
			rt, err = s.Turn(role)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return rt
	}
	set := func(role string, rt store.RoleTurn) error {
		return write(root, mailClock, func(tx *store.Tx) error { return tx.SetTurn(role, rt) })
	}
	if rt := turn("w1"); rt != (store.RoleTurn{}) {
		t.Fatalf("Turn before any record = %+v", rt)
	}
	for _, rt := range []store.RoleTurn{
		{Session: "s1", Turn: store.TurnBusy},
		{Session: "s1", Turn: store.TurnIdle},
		{Session: "s1", Turn: store.TurnIdle, Prompt: "p1", Stops: 3},
		{Session: "s2", Turn: store.TurnBusy, Ask: a.ID, Prompt: "p2", Stops: 1},
		{Session: "s2", Turn: store.TurnIdle, Prompt: "p2", Stops: 2, Filed: a.ID},
		{Session: "s2", Turn: store.TurnBusy, Prompt: "p2", Stops: 3, Filed: a.ID},
		{Session: "s2", Turn: store.TurnIdle, WakeAfterEvent: 7},
		{Session: "s2", Turn: store.TurnBusy, WakeAfterEvent: 7, APIError: true},
		{Session: "s2", Turn: store.TurnBusy, WakeAfterEvent: 7, APIError: true, StartEvent: 9},
		{Session: "s2", Turn: store.TurnBusy, WakeAfterEvent: 7, APIError: true, StartEvent: 9, TurnID: "p3"},
		{Session: "s2", Turn: store.TurnIdle, WakeAfterEvent: 8, Interrupted: true},
		{Session: "s2", Turn: store.TurnBusy, WakeAfterEvent: 8, Interrupted: true, Rearm: true, StartEvent: 8},
		{Session: "s2", Turn: store.TurnIdle, Prompt: "p4", Stops: 2, WakeAfterEvent: 8, Interrupted: true, Rearm: true},
		{Session: "s2", Turn: store.TurnIdle, RetryCount: 3, RetryAfter: "2030-01-01T09:00:05Z"},
	} {
		if err := set("w1", rt); err != nil {
			t.Fatal(err)
		}
		got := turn("w1")
		if got.ChangedAt == "" {
			t.Fatalf("Turn ChangedAt empty: %+v", got)
		}
		got.ChangedAt = ""
		if got != rt {
			t.Fatalf("Turn = %+v, want %+v", got, rt)
		}
	}
	if rt := turn("w2"); rt != (store.RoleTurn{}) {
		t.Fatalf("another role = %+v", rt)
	}
	for _, rt := range []store.RoleTurn{
		{Session: "", Turn: store.TurnIdle},
		{Session: "s1", Turn: "woken"},
		{Session: "s1", Turn: store.TurnIdle, Ask: a.ID, Prompt: "p1"},
		{Session: "s1", Turn: store.TurnBusy, Ask: "missing", Prompt: "p1"},
		{Session: "s1", Turn: store.TurnBusy, Ask: a.ID},
		{Session: "s1", Turn: store.TurnIdle, Stops: 1},
		{Session: "s1", Turn: store.TurnIdle, Prompt: "p1", Stops: -1},
		{Session: "s1", Turn: store.TurnIdle, Filed: a.ID},
		{Session: "s1", Turn: store.TurnBusy, Ask: a.ID, Prompt: "p1", Filed: a.ID},
		{Session: "s1", Turn: store.TurnIdle, Prompt: "p1", Filed: "missing"},
		{Session: "s1", Turn: store.TurnIdle, WakeAfterEvent: -1},
	} {
		if err := set("w1", rt); err == nil {
			t.Errorf("SetTurn accepted %+v", rt)
		}
	}
}

func TestDueTransientRetriesAndAtomicClaim(t *testing.T) {
	root := mailStore(t)
	now := mailClock
	storetest.Exec(t, root,
		`INSERT INTO role_turns(role,session,turn,changed_at,retry_count,retry_after) VALUES('w1','s1','idle','2030-01-01T09:00:00Z',1,'2030-01-01T08:59:59Z')`,
		`INSERT INTO role_turns(role,session,turn,changed_at,retry_after) VALUES('w2','s2','idle','2030-01-01T09:00:00Z','2030-01-01T09:00:01Z')`,
		`INSERT INTO role_turns(role,session,turn,changed_at,retry_after) VALUES('w3','s3','busy','2030-01-01T09:00:00Z','2030-01-01T08:59:59Z')`,
		`INSERT INTO role_turns(role,session,turn,changed_at,retry_after,api_error) VALUES('w4','s4','idle','2030-01-01T09:00:00Z','2030-01-01T08:59:59Z',1)`,
		`INSERT INTO role_turns(role,session,turn,changed_at,retry_after,interrupted) VALUES('w5','s5','idle','2030-01-01T09:00:00Z','2030-01-01T08:59:59Z',1)`)
	var due []store.RoleTurn
	if err := store.Read(context.Background(), root, func(s *store.Snapshot) error { var err error; due, err = s.DueTransientRetries(now); return err }); err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].Role != "w1" || due[0].Session != "s1" || due[0].RetryCount != 1 {
		t.Fatalf("due retries = %+v, want only w1/s1 retry 1", due)
	}
	var claimed bool
	if err := write(root, now, func(tx *store.Tx) error { var err error; claimed, err = tx.ClaimTransientRetry("w1", "s1"); return err }); err != nil || !claimed {
		t.Fatalf("claim = %v, %v", claimed, err)
	}
}

func TestDeliverNotesLeavesAsksUnread(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	a := send(t, root, ask("meta", "w1", "the task"))[0]
	send(t, root, note("lead", "w1", "a note", false))
	reply := store.Message{From: "w2", To: "w1", Kind: store.KindReply, Re: &a.ID, Body: "an answer"}
	send(t, root, reply)
	var got []store.Message
	if err := write(root, mailClock, func(tx *store.Tx) error {
		var err error
		got, err = tx.DeliverNotes("w1", "hook:test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if b := bodies(got); !reflect.DeepEqual(b, []string{"a note", "an answer"}) {
		t.Fatalf("DeliverNotes = %v", b)
	}
	if b := bodies(deliver(t, root, "w1")); !reflect.DeepEqual(b, []string{"the task"}) {
		t.Fatalf("left unread: %v, want the ask", b)
	}
}

func TestParentOf(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	parent := func(role string) string {
		t.Helper()
		var p string
		err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
			var err error
			p, err = s.ParentOf(role)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := parent("w1"); p != store.Meta {
		t.Fatalf("ParentOf with no ask = %s, want meta", p)
	}
	// An ask filed on QUESTION comes from a role that reports to w1.
	filed := ask("w2", "w1", "QUESTION: which one?")
	filed.Re = &send(t, root, ask("w1", "w2", "a task for w2"))[0].ID
	send(t, root, filed)
	if p := parent("w1"); p != store.Meta {
		t.Fatalf("ParentOf with only a filed ask = %s, want meta", p)
	}
	send(t, root, note("lead-b", "w1", "a note", true), ask("lead-a", "w1", "first"), ask("lead-b", "w1", "second"))
	if p := parent("w1"); p != "lead-a" {
		t.Fatalf("ParentOf = %s, want the sender of the oldest open ask", p)
	}
	first := deliver(t, root, "w1")[2]
	err := write(root, mailClock, func(tx *store.Tx) error {
		_, err := tx.FileTurnEnd("w1", &first, store.VerdictDone, "done", "hook:stop")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if p := parent("w1"); p != "lead-b" {
		t.Fatalf("ParentOf after the first ask is answered = %s, want lead-b", p)
	}
}

func TestMailSchemaRejects(t *testing.T) {
	t.Parallel()
	root := mailStore(t)
	msgs := send(t, root, ask("meta", "w1", "the task"), note("meta", "w1", "a note", false), note("meta", "w1", "another", false))
	a, n, n2 := msgs[0].ID, msgs[1].ID, msgs[2].ID
	insert := func(values string) string {
		return `INSERT INTO messages (message_id, sender, recipient, kind, re, body, wakes, due, state, sent_at) VALUES ` + values
	}
	bad := []string{
		insert(`('m1', 'meta', 'w1', 'order', NULL, 'x', 1, NULL, 'sent', 't')`),
		insert(`('m1', 'meta', 'w1', 'note', NULL, 'x', 0, NULL, 'read', 't')`),
		insert(`('m1', 'meta', 'w1', 'note', NULL, 'x', 2, NULL, 'sent', 't')`),
		insert(`('m1', 'meta', 'meta', 'note', NULL, 'x', 0, NULL, 'sent', 't')`),
		insert(`('m1', 'meta', 'w1', 'note', NULL, '', 0, NULL, 'sent', 't')`),
		insert(`('m1', 'meta', 'w1', 'ask', NULL, 'x', 1, NULL, 'sent', 't')`),
		insert(`('m1', 'meta', 'w1', 'note', NULL, 'x', 0, 't', 'sent', 't')`),
		insert(`('m1', 'meta', 'w1', 'ask', NULL, 'x', 0, 't', 'sent', 't')`),
		insert(`('m1', 'meta', 'w1', 'reply', NULL, 'x', 1, NULL, 'sent', 't')`),
		insert(`('m1', 'meta', 'w1', 'reply', 'missing', 'x', 1, NULL, 'sent', 't')`),
		insert(`('m1', 'meta', 'w1', 'note', NULL, 'x', 0, NULL, 'answered', 't')`),
		`UPDATE messages SET body = 'changed' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET recipient = 'w2' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET state = 'answered' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET state = 'sent' WHERE message_id = '` + a + `'`,
		`DELETE FROM messages WHERE message_id = '` + n + `'`,
		`UPDATE message_events SET actor = 'someone' WHERE message_id = '` + a + `'`,
		`DELETE FROM message_events WHERE message_id = '` + a + `'`,
		`INSERT INTO message_events (message_id, state, at, actor) VALUES ('` + a + `', 'read', 't', 'x')`,
		`INSERT INTO message_events (message_id, state, at, actor) VALUES ('` + a + `', 'sent', 't', '')`,
		`INSERT INTO verdict_requests (message_id, at) VALUES ('missing', 't')`,
		`UPDATE verdict_requests SET at = 'later'`,
		`DELETE FROM verdict_requests`,
		`INSERT INTO role_turns (role, session, turn, ask, changed_at) VALUES ('w1', 's1', 'idle', '` + a + `', 't')`,
		`INSERT INTO role_turns (role, session, turn, ask, changed_at) VALUES ('w1', 's1', 'busy', 'missing', 't')`,
		`INSERT INTO role_turns (role, session, turn, ask, changed_at) VALUES ('w1', 's1', 'woken', NULL, 't')`,
		`INSERT INTO role_turns (role, session, turn, ask, changed_at) VALUES ('w1', 's1', 'busy', '` + a + `', 't')`,
		`INSERT INTO role_turns (role, session, turn, prompt_id, stops, changed_at) VALUES ('w1', 's1', 'idle', '', 0, 't')`,
		`INSERT INTO role_turns (role, session, turn, stops, changed_at) VALUES ('w1', 's1', 'idle', 2, 't')`,
		`INSERT INTO role_turns (role, session, turn, prompt_id, stops, changed_at) VALUES ('w1', 's1', 'idle', 'p1', -1, 't')`,
		`INSERT INTO role_turns (role, session, turn, filed, changed_at) VALUES ('w1', 's1', 'idle', '` + a + `', 't')`,
		`INSERT INTO role_turns (role, session, turn, ask, prompt_id, filed, changed_at) VALUES ('w1', 's1', 'busy', '` + a + `', 'p1', '` + a + `', 't')`,
		`INSERT INTO role_turns (role, session, turn, prompt_id, filed, changed_at) VALUES ('w1', 's1', 'idle', 'p1', 'missing', 't')`,
	}
	if err := storetest.TryExec(root, `INSERT INTO verdict_requests (message_id, at) VALUES ('`+a+`', 't')`); err != nil {
		t.Fatal(err)
	}
	for _, s := range bad {
		if err := storetest.TryExec(root, s); err == nil {
			t.Errorf("accepted: %s", s)
		}
	}
	good := []string{
		`UPDATE messages SET due = '2030-01-01T11:00:00Z' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET state = 'delivered' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET state = 'sent' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET state = 'delivered' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET state = 'answered' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET state = 'closed' WHERE message_id = '` + n + `'`,
		`UPDATE messages SET state = 'delivered' WHERE message_id = '` + n2 + `'`,
		insert(`('m2', 'w1', 'meta', 'reply', '` + a + `', 'x', 1, '2030-01-01T09:15:00Z', 'sent', 't')`),
		insert(`('m3', 'w1', 'meta', 'reply', '` + a + `', 'x', 1, NULL, 'sent', 't')`),
	}
	for _, s := range good {
		if err := storetest.TryExec(root, s); err != nil {
			t.Errorf("refused %s: %v", s, err)
		}
	}
	for _, s := range []string{
		`UPDATE messages SET state = 'closed' WHERE message_id = '` + a + `'`,
		`UPDATE messages SET state = 'delivered' WHERE message_id = '` + n + `'`,
		`UPDATE messages SET state = 'sent' WHERE message_id = '` + n2 + `'`,
	} {
		if err := storetest.TryExec(root, s); err == nil {
			t.Errorf("accepted a move back: %s", s)
		}
	}
}

func TestSendOn(t *testing.T) {
	t.Parallel()
	due := mailClock.Add(store.FiledDue)
	type sentOn struct {
		to, kind string
		wakes    bool
		due      *time.Time
		// state is the state of the message sent on, and events its states
		// in the order the events record them.
		state, events string
	}
	cases := map[string]struct {
		// setup sends what the case needs and returns the ID to send on.
		setup func(t *testing.T, root string) string
		body  string
		want  *sentOn
		code  string
	}{
		"an unread ask": {
			setup: func(t *testing.T, root string) string { return send(t, root, ask("meta", "w1", "x"))[0].ID },
			body:  "the answer",
			want:  &sentOn{"meta", store.KindReply, true, &due, store.StateAnswered, "sent,delivered,answered"},
		},
		"a shown ask": {
			setup: func(t *testing.T, root string) string {
				send(t, root, ask("meta", "w1", "x"))
				return deliver(t, root, "w1")[0].ID
			},
			body: "the answer",
			want: &sentOn{"meta", store.KindReply, true, &due, store.StateAnswered, "sent,delivered,answered"},
		},
		"an ask filed on a verdict": {
			setup: func(t *testing.T, root string) string {
				first := send(t, root, ask("w1", "w2", "a task"))[0]
				filed := ask("w2", "w1", "QUESTION: which one?")
				filed.Re = &first.ID
				return send(t, root, filed)[0].ID
			},
			body: "the answer",
			want: &sentOn{"w2", store.KindReply, true, nil, store.StateAnswered, "sent,delivered,answered"},
		},
		"an open reply": {
			setup: func(t *testing.T, root string) string {
				a := send(t, root, ask("w1", "w2", "a task"))[0]
				due := mailClock.Add(time.Minute)
				return send(t, root, store.Message{From: "w2", To: "w1", Kind: store.KindReply, Re: &a.ID, Body: "done", Due: &due})[0].ID
			},
			body: "thanks",
			want: &sentOn{"w2", store.KindNote, false, nil, store.StateClosed, "sent,closed"},
		},
		"no such message": {
			setup: func(*testing.T, string) string { return "missing" },
			body:  "x", code: store.CodeMailRe,
		},
		"an ask to another role": {
			setup: func(t *testing.T, root string) string { return send(t, root, ask("meta", "w2", "x"))[0].ID },
			body:  "x", code: store.CodeMailRe,
		},
		"an answered ask": {
			setup: func(t *testing.T, root string) string {
				id := send(t, root, ask("meta", "w1", "x"))[0].ID
				if err := write(root, mailClock, func(tx *store.Tx) error {
					_, err := tx.SendOn("w1", id, "first", "test")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return id
			},
			body: "second", code: store.CodeMailRe,
		},
		"a note": {
			setup: func(t *testing.T, root string) string { return send(t, root, note("meta", "w1", "x", true))[0].ID },
			body:  "x", code: store.CodeMailRe,
		},
		"an empty body": {
			setup: func(t *testing.T, root string) string { return send(t, root, ask("meta", "w1", "x"))[0].ID },
			body:  "", code: store.CodeMailBody,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := mailStore(t)
			id := tc.setup(t, root)
			count := storetest.Rows(t, root, `SELECT count(*) FROM messages`)
			onBefore := storetest.Rows(t, root, `SELECT state, (SELECT count(*) FROM message_events e
				WHERE e.message_id = m.message_id) FROM messages m WHERE message_id = ?`, id)
			var sent store.Message
			err := write(root, mailClock, func(tx *store.Tx) error {
				var err error
				sent, err = tx.SendOn("w1", id, tc.body, "mail send")
				return err
			})
			if code(err) != tc.code {
				t.Fatalf("SendOn = %v, want code %q", err, tc.code)
			}
			if tc.want == nil {
				if got := storetest.Rows(t, root, `SELECT count(*) FROM messages`); !reflect.DeepEqual(got, count) {
					t.Fatalf("a refused message was stored")
				}
				if got := storetest.Rows(t, root, `SELECT state, (SELECT count(*) FROM message_events e
					WHERE e.message_id = m.message_id) FROM messages m WHERE message_id = ?`, id); !reflect.DeepEqual(got, onBefore) {
					t.Fatalf("the message sent on changed to %q from %q", got, onBefore)
				}
				return
			}
			w := tc.want
			if sent.From != "w1" || sent.To != w.to || sent.Kind != w.kind || sent.Wakes != w.wakes ||
				sent.Re == nil || *sent.Re != id || sent.Body != tc.body || !reflect.DeepEqual(sent.Due, w.due) {
				t.Fatalf("sent %+v, want a %s to %s due %v", sent, w.kind, w.to, w.due)
			}
			got := storetest.Rows(t, root, `SELECT state, (SELECT group_concat(state) FROM (SELECT state FROM message_events
				WHERE message_id = m.message_id ORDER BY event_id)) FROM messages m WHERE message_id = ?`, id)
			if want := []string{w.state + "|" + w.events}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the message sent on: %q, want %q", got, want)
			}
		})
	}
}

func TestClose(t *testing.T) {
	t.Parallel()
	type closed struct {
		// to and wakes describe the note with the reason; events are the
		// states of the closed message in the order the events record them.
		to     string
		wakes  bool
		events string
	}
	reply := func(from, to string) store.Message {
		due := mailClock.Add(store.FiledDue)
		return store.Message{From: from, To: to, Kind: store.KindReply, Body: "done", Due: &due}
	}
	// replyOn sends an ask from to to from, then from's reply to it.
	replyOn := func(t *testing.T, root, from, to string) string {
		a := send(t, root, ask(to, from, "a task"))[0]
		r := reply(from, to)
		r.Re = &a.ID
		return send(t, root, r)[0].ID
	}
	cases := map[string]struct {
		// setup sends what the case needs and returns the ID that w1 closes.
		setup  func(t *testing.T, root string) string
		reason string
		want   *closed
		code   string
		// next is a part of the refusal's next action.
		next string
	}{
		"an unread ask w1 sent": {
			setup:  func(t *testing.T, root string) string { return send(t, root, ask("w1", "w2", "x"))[0].ID },
			reason: "not needed any more",
			want:   &closed{"w2", true, "sent,closed"},
		},
		"a shown ask w1 sent": {
			setup: func(t *testing.T, root string) string {
				send(t, root, ask("w1", "w2", "x"))
				return deliver(t, root, "w2")[0].ID
			},
			reason: "not needed any more",
			want:   &closed{"w2", true, "sent,delivered,closed"},
		},
		"a reply to w1": {
			setup:  func(t *testing.T, root string) string { return replyOn(t, root, "w2", "w1") },
			reason: "merged",
			want:   &closed{"w2", false, "sent,closed"},
		},
		"a note to w1": {
			setup:  func(t *testing.T, root string) string { return send(t, root, note("w2", "w1", "x", true))[0].ID },
			reason: "seen",
			want:   &closed{"w2", false, "sent,closed"},
		},
		"an unread ask to w1": {
			setup:  func(t *testing.T, root string) string { return send(t, root, ask("meta", "w1", "x"))[0].ID },
			reason: "parked", code: store.CodeMailClose, next: "mail send --re",
		},
		"a shown ask to w1": {
			setup: func(t *testing.T, root string) string {
				send(t, root, ask("meta", "w1", "x"))
				return deliver(t, root, "w1")[0].ID
			},
			reason: "parked", code: store.CodeMailClose, next: "mail send --re",
		},
		"an ask filed on a verdict to w1": {
			setup: func(t *testing.T, root string) string {
				first := send(t, root, ask("w1", "w2", "a task"))[0]
				filed := ask("w2", "w1", "BLOCKED: the reviewer refuses long lines")
				filed.Re = &first.ID
				return send(t, root, filed)[0].ID
			},
			reason: "parked", code: store.CodeMailClose, next: "mail send --re",
		},
		"an ask between other roles": {
			setup:  func(t *testing.T, root string) string { return send(t, root, ask("meta", "w2", "x"))[0].ID },
			reason: "x", code: store.CodeMailClose,
		},
		"a reply w1 sent": {
			setup:  func(t *testing.T, root string) string { return replyOn(t, root, "w1", "meta") },
			reason: "x", code: store.CodeMailClose,
		},
		"a note w1 sent": {
			setup:  func(t *testing.T, root string) string { return send(t, root, note("w1", "w2", "x", true))[0].ID },
			reason: "x", code: store.CodeMailClose,
		},
		"an answered ask w1 sent": {
			setup: func(t *testing.T, root string) string {
				id := send(t, root, ask("w1", "w2", "x"))[0].ID
				if err := write(root, mailClock, func(tx *store.Tx) error {
					_, err := tx.SendOn("w2", id, "the answer", "test")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return id
			},
			reason: "x", code: store.CodeMailClose,
		},
		"a closed ask w1 sent": {
			setup: func(t *testing.T, root string) string {
				id := send(t, root, ask("w1", "w2", "x"))[0].ID
				if err := write(root, mailClock, func(tx *store.Tx) error {
					_, err := tx.Close("w1", id, "first", "test")
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return id
			},
			reason: "second", code: store.CodeMailClose,
		},
		"no such message": {
			setup:  func(*testing.T, string) string { return "missing" },
			reason: "x", code: store.CodeMailClose,
		},
		"an empty reason": {
			setup:  func(t *testing.T, root string) string { return send(t, root, ask("w1", "w2", "x"))[0].ID },
			reason: "", code: store.CodeMailBody,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := mailStore(t)
			id := tc.setup(t, root)
			before := storetest.Rows(t, root, `SELECT message_id, state FROM messages ORDER BY seq`)
			var sent store.Message
			err := write(root, mailClock, func(tx *store.Tx) error {
				var err error
				sent, err = tx.Close("w1", id, tc.reason, "mail close")
				return err
			})
			if code(err) != tc.code {
				t.Fatalf("Close = %v, want code %q", err, tc.code)
			}
			if tc.want == nil {
				var e *store.Error
				if errors.As(err, &e); !strings.Contains(e.Next, tc.next) || tc.next == "" && e.Next != "" {
					t.Errorf("next = %q, want %q", e.Next, tc.next)
				}
				if got := storetest.Rows(t, root, `SELECT message_id, state FROM messages ORDER BY seq`); !reflect.DeepEqual(got, before) {
					t.Fatalf("a refused close changed the messages: %q, want %q", got, before)
				}
				return
			}
			w := tc.want
			if sent.From != "w1" || sent.To != w.to || sent.Kind != store.KindNote || sent.Wakes != w.wakes ||
				sent.Re == nil || *sent.Re != id || sent.Body != tc.reason || sent.Due != nil {
				t.Fatalf("sent %+v, want a note to %s that wakes: %v", sent, w.to, w.wakes)
			}
			got := storetest.Rows(t, root, `SELECT state, (SELECT group_concat(state) FROM (SELECT state FROM message_events
				WHERE message_id = m.message_id ORDER BY event_id)) FROM messages m WHERE message_id = ?`, id)
			if want := []string{"closed|" + w.events}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the closed message: %q, want %q", got, want)
			}
		})
	}
}

func TestWakingRecipients(t *testing.T) {
	root := mailStore(t)
	// step runs fn in its own transaction and checks whom it is to wake.
	step := func(name string, want []string, fn func(*store.Tx)) {
		t.Helper()
		depDo(t, root, mailClock, func(tx *store.Tx) {
			fn(tx)
			if got := tx.WakingRecipients(); !slices.Equal(got, want) {
				t.Fatalf("%s wakes %q, want %q", name, got, want)
			}
		})
	}
	var a, provider, asked, gated store.Message
	step("quiet note", nil, func(tx *store.Tx) {
		_ = depValue(tx.Send(note("meta", "w1", "fyi", false), "test"))
	})
	step("sends", []string{"w1", "w2"}, func(tx *store.Tx) {
		_ = depValue(tx.Send(note("meta", "w2", "look", true), "test"))
		a = depValue(tx.Send(ask("meta", "w1", "one"), "test"))
		_ = depValue(tx.Send(ask("meta", "w1", "two"), "test"))
	})
	step("mail to user", nil, func(tx *store.Tx) {
		_ = depValue(tx.Send(store.Message{From: "meta", To: store.User, Kind: store.KindAsk, Body: "ok?"}, "test"))
	})
	step("ShowAsk", nil, func(tx *store.Tx) { depCheck(t, tx.ShowAsk(&a, "test") == nil, a) })
	step("ReturnAsk", []string{"w1"}, func(tx *store.Tx) { depCheck(t, tx.ReturnAsk(&a, "test") == nil, a) })
	step("FileTurnEnd", []string{"meta"}, func(tx *store.Tx) {
		asked = depValue(tx.Send(ask("w2", "meta", "three"), "test"))
		depCheck(t, tx.ShowAsk(&a, "test") == nil, a)
		_ = depValue(tx.FileTurnEnd("w1", &a, store.VerdictDone, "DONE", "test"))
	})
	step("Reply", []string{"w2"}, func(tx *store.Tx) { _ = depValue(tx.Reply("meta", asked.ID, "yes", "test")) })
	step("waiting ask", []string{"w2"}, func(tx *store.Tx) {
		provider = depValue(tx.Send(ask("meta", "w2", "first"), "test"))
		gated = depWait("ask:"+provider.ID, "decision:gate")
		gated = depValue(tx.Send(gated, "test"))
	})
	step("failed prerequisite", []string{"meta"}, func(tx *store.Tx) {
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "rejected"}))
	})
	step("one prerequisite left", nil, func(tx *store.Tx) {
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "approved"}))
	})
	step("last prerequisite", []string{"meta", "worker"}, func(tx *store.Tx) {
		_ = depValue(tx.Reply("w2", provider.ID, "done", "test"))
		depCheck(t, depValue(tx.Message(gated.ID)).State == store.StateSent, gated.ID)
	})
}
