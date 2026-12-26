package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func depWait(refs ...string) store.Message {
	return store.Message{From: "meta", To: "worker", Kind: store.KindAsk, Body: "work", Prerequisites: refs, DueAfterSec: 60}
}
func depDo(t *testing.T, root string, now time.Time, fn func(*store.Tx)) {
	t.Helper()
	if err := write(root, now, func(tx *store.Tx) error { fn(tx); return nil }); err != nil {
		t.Fatal(err)
	}
}
func depValue[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}
func depCheck(t *testing.T, ok bool, got any) {
	t.Helper()
	if !ok {
		t.Fatalf("dependency assertion: %#v", got)
	}
}

func TestLocalDependenciesSatisfiedAtSend(t *testing.T) {
	root := mailStore(t)
	var p, waiting store.Message
	var ev store.EvidenceRecord
	depDo(t, root, mailClock, func(tx *store.Tx) {
		m := ask("meta", "worker", "root")
		m.TaskID = "task-1"
		p = depValue(tx.Send(m, "test"))
		_ = depValue(tx.Reply("worker", p.ID, "done", "test"))
		for _, key := range []string{"release", "release plan"} {
			_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: key, Answer: "approved"}))
		}
		ev = depValue(tx.RecordEvidence(store.EvidenceRecord{Role: "meta", Kind: store.EvidenceRun, Target: "build", Status: store.EvidencePass}))
		waiting = depValue(tx.Send(depWait("ask:"+p.ID, "task:task-1", "decision:release", "evidence:"+ev.EvidenceID, "evidence:run:build"), "test"))
		depCheck(t, waiting.State == store.StateSent && waiting.Due != nil && waiting.Due.Equal(mailClock.Add(time.Minute)) && len(waiting.Prerequisites) == 5 && waiting.Prerequisites[0] == "ask:"+p.ID, waiting)
	})
	depCheck(t, storetest.Rows(t, root, `SELECT count(*) FROM dep_edges WHERE consumer_ref=? AND state='satisfied'`, "ask:"+waiting.ID)[0] == "5", waiting.ID)
}

func TestLocalDependenciesWaitForLatestRootAndLastPrerequisite(t *testing.T) {
	root := mailStore(t)
	var latest, waiting store.Message
	depDo(t, root, mailClock, func(tx *store.Tx) {
		_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "gate", Prompt: "Proceed?"}))
		for _, verdict := range []string{store.VerdictBlocked, store.VerdictQuestion} {
			m := ask("meta", "worker", "root")
			m.TaskID = "task-x"
			latest = depValue(tx.Send(m, "test"))
			child := depValue(tx.FileTurnEnd("worker", &latest, verdict, verdict, "test"))
			_ = depValue(tx.Reply("meta", child.ID, "resolved", "test"))
		}
		waiting = depValue(tx.Send(depWait("task:task-x", "decision:gate"), "test"))
	})
	if err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
		n, e := s.NextAsk("worker")
		depCheck(t, e == nil && n != nil && n.ID != waiting.ID, n)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	at := mailClock.Add(25 * time.Second)
	depDo(t, root, at, func(tx *store.Tx) {
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "yes"}))
		m := depValue(tx.Message(waiting.ID))
		depCheck(t, m.State == store.StateWaiting && len(tx.UnblockedRecipients()) == 0, m)
		_ = depValue(tx.Reply("worker", latest.ID, "done", "test"))
		m = depValue(tx.Message(waiting.ID))
		depCheck(t, m.State == store.StateSent && m.Due.Equal(at.Add(time.Minute)) && len(tx.UnblockedRecipients()) == 1 && tx.UnblockedRecipients()[0] == "worker", m)
	})
}

func TestLocalDependencyCycleOnSend(t *testing.T) {
	err := write(mailStore(t), mailClock, func(tx *store.Tx) error {
		m := depWait("task:self")
		m.TaskID = "self"
		_, err := tx.Send(m, "test")
		return err
	})
	var se *store.Error
	depCheck(t, errors.As(err, &se) && se.Code == store.CodeDepCycle, err)
}

func TestLocalDecisionDependencyCanChangeWhileWaiting(t *testing.T) {
	for _, tc := range []struct{ from, to, want string }{{"approved", "rejected", "failed"}, {"rejected", "approved", "satisfied"}} {
		t.Run(tc.from+"-to-"+tc.to, func(t *testing.T) {
			root := mailStore(t)
			var p, waiting store.Message
			depDo(t, root, mailClock, func(tx *store.Tx) {
				p = depValue(tx.Send(ask("meta", "worker", "root"), "test"))
				_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: tc.from}))
				waiting = depValue(tx.Send(depWait("ask:"+p.ID, "decision:gate"), "test"))
			})
			depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
				_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: tc.to}))
				m := depValue(tx.Message(waiting.ID))
				depCheck(t, m.State == store.StateWaiting && len(tx.UnblockedRecipients()) == 0, m)
				if tc.want == "satisfied" {
					_ = depValue(tx.Reply("worker", p.ID, "done", "test"))
					m = depValue(tx.Message(waiting.ID))
					depCheck(t, m.State == store.StateSent && len(tx.UnblockedRecipients()) == 1, m)
				}
			})
			depCheck(t, storetest.Rows(t, root, `SELECT state FROM dep_edges WHERE consumer_ref=? AND provider_ref='decision:gate'`, "ask:"+waiting.ID)[0] == tc.want, tc)
			depCheck(t, storetest.Rows(t, root, `SELECT count(*) FROM messages WHERE re=? AND sender='worker' AND recipient='meta' AND kind='note' AND wakes=1`, waiting.ID)[0] == "1", waiting.ID)
		})
	}
}

func TestLocalTaskDependencyUsesReissuedRoot(t *testing.T) {
	root := mailStore(t)
	var old, waiting, closed store.Message
	depDo(t, root, mailClock, func(tx *store.Tx) {
		m := ask("meta", "worker", "old")
		m.TaskID = "task-r"
		old = depValue(tx.Send(m, "test"))
		waiting = depValue(tx.Send(depWait("task:task-r"), "test"))
		p := depValue(tx.Send(ask("meta", "worker", "close"), "test"))
		closed = depValue(tx.Send(depWait("ask:"+p.ID), "test"))
	})
	depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
		_ = depValue(tx.Close("meta", old.ID, "withdrawn", "test"))
		depCheck(t, !depValue(tx.Close("meta", closed.ID, "withdrawn", "test")).Wakes, closed.ID)
		m := ask("meta", "worker", "reissued")
		m.TaskID = "task-r"
		latest := depValue(tx.Send(m, "test"))
		_ = depValue(tx.Reply("worker", latest.ID, "done", "test"))
		got := depValue(tx.Message(waiting.ID))
		depCheck(t, got != nil && got.State == store.StateSent && got.Due.Equal(mailClock.Add(time.Minute+time.Second)), got)
	})
	depCheck(t, storetest.Rows(t, root, `SELECT state||'|'||due FROM messages WHERE message_id=?`, closed.ID)[0] == "closed|"+store.Stamp(mailClock.Add(time.Second)), closed.ID)
}
