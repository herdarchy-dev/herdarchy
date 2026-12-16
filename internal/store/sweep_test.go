package store_test

import (
	"slices"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// pass runs Watch at now and returns "id cause passes first-seen" for each
// finding.
func pass(t *testing.T, root string, now time.Time, holding ...store.Finding) []watched {
	t.Helper()
	var out []watched
	err := write(root, now, func(tx *store.Tx) error {
		got, err := tx.Watch(holding)
		for _, w := range got {
			out = append(out, watched{w.MessageID, w.Cause, w.Passes, w.FirstSeen})
		}
		return err
	})
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	return out
}

type watched struct {
	id        string
	cause     store.Cause
	passes    int
	firstSeen time.Time
}

func TestWatchCountsPassesInARow(t *testing.T) {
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
		{t1, []store.Finding{aSilent, bGone}, []watched{{a, store.CauseSilent, 1, t1}, {b, store.CauseGone, 1, t1}}},
		// b's role is back: b is forgotten. a holds a second pass in a row,
		// and a new cause on a starts its own count.
		{t2, []store.Finding{aPastDue, aSilent}, []watched{{a, store.CausePastDue, 1, t2}, {a, store.CauseSilent, 2, t1}}},
		// b's role is gone again: its count starts over.
		{t3, []store.Finding{bGone, aSilent, aPastDue}, []watched{{b, store.CauseGone, 1, t3}, {a, store.CauseSilent, 3, t1}, {a, store.CausePastDue, 2, t2}}},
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
	if got := pass(t, root, t4.Add(time.Minute), aSilent); !slices.Equal(got, []watched{{a, store.CauseSilent, 1, t4.Add(time.Minute)}}) {
		t.Fatalf("pass after an empty pass = %+v, want a silent at 1", got)
	}
}

func TestWatchRefusesAFindingListedTwice(t *testing.T) {
	root := mailStore(t)
	a := send(t, root, ask("meta", "w1", "build the parser"))[0].ID
	f := store.Finding{MessageID: a, Cause: store.CauseGone}
	pass(t, root, mailClock, f)
	err := write(root, mailClock.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.Watch([]store.Finding{f, f})
		return err
	})
	if err == nil {
		t.Fatal("Watch with a finding listed twice succeeded")
	}
	if rows := storetest.Rows(t, root, `SELECT passes FROM mail_watch`); !slices.Equal(rows, []string{"1"}) {
		t.Fatalf("passes = %v, want 1: the refused pass must change nothing", rows)
	}
}

func TestMailWatchSchemaRejects(t *testing.T) {
	root := mailStore(t)
	a := send(t, root, ask("meta", "w1", "build the parser"))[0].ID
	insert := func(id, cause, passes string) string {
		return `INSERT INTO mail_watch (message_id, cause, first_seen, passes) VALUES ('` + id + `', '` + cause + `', 't', ` + passes + `)`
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
