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
	if err := write(root, now, func(tx *store.Tx) error { fn(tx); return nil }); err != nil {
		panic(err)
	}
}

func depValue[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func depCheck(t *testing.T, ok bool, got any) {
	t.Helper()
	if !ok {
		t.Fatalf("dependency assertion: %#v", got)
	}
}

func TestLocalDependenciesSatisfiedAtSend(t *testing.T) {
	root := mailStore(t)
	var p store.Message
	var ev store.EvidenceRecord
	var waiting store.Message
	depDo(t, root, mailClock, func(tx *store.Tx) {
		m := ask("meta", "worker", "root")
		m.TaskID = "task-1"
		p = depValue(tx.Send(m, "test"))
		_ = depValue(tx.Reply("worker", p.ID, "done", "test"))
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "release", Answer: "approved"}))
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "release plan", Answer: "approved"}))
		ev = depValue(tx.RecordEvidence(store.EvidenceRecord{Role: "meta", Kind: store.EvidenceRun, Target: "build", Status: store.EvidencePass}))
		waiting = depValue(tx.Send(depWait("ask:"+p.ID, "task:task-1", "decision:release", "evidence:"+ev.EvidenceID, "evidence:run:build"), "test"))
	})
	depCheck(t, waiting.State == store.StateSent && waiting.Due != nil && waiting.Due.Equal(mailClock.Add(time.Minute)), waiting)
	depCheck(t, storetest.Rows(t, root, `SELECT count(*) FROM dep_edges WHERE consumer_ref=? AND state='satisfied'`, "ask:"+waiting.ID)[0] == "5", waiting.ID)
}

func TestLocalDependenciesWaitForRootAndLastPrerequisite(t *testing.T) {
	root := mailStore(t)
	var first, waiting store.Message
	depDo(t, root, mailClock, func(tx *store.Tx) {
		_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "gate", Prompt: "Proceed?"}))
		for i, verdict := range []string{store.VerdictBlocked, store.VerdictQuestion} {
			m := ask("meta", "worker", "root")
			m.TaskID = "task-x"
			r := depValue(tx.Send(m, "test"))
			child := depValue(tx.FileTurnEnd("worker", &r, verdict, verdict, "test"))
			_ = depValue(tx.Reply("meta", child.ID, "resolved", "test"))
			if i == 0 {
				first = r
			}
		}
		waiting = depValue(tx.Send(depWait("task:task-x", "decision:gate"), "test"))
	})
	depCheck(t, waiting.State == store.StateWaiting && waiting.Due == nil && waiting.DueAfterSec == 60, waiting)
	depCheck(t, storetest.Rows(t, root, `SELECT state FROM message_events WHERE message_id=?`, waiting.ID)[0] == "waiting", waiting.ID)
	if err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
		n, e := s.NextAsk("worker")
		depCheck(t, e == nil && n != nil && n.ID != waiting.ID, n)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	depDo(t, root, mailClock, func(tx *store.Tx) {
		ms := depValue(tx.Deliver("worker", "test"))
		depCheck(t, len(ms) == 4, ms)
	})
	answerAt := mailClock.Add(10 * time.Second)
	depDo(t, root, answerAt, func(tx *store.Tx) {
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "yes"}))
		m := depValue(tx.Message(waiting.ID))
		depCheck(t, m.State == store.StateWaiting && m.Due == nil && len(tx.UnblockedRecipients()) == 0, m)
	})
	unblockedAt := mailClock.Add(25 * time.Second)
	depDo(t, root, unblockedAt, func(tx *store.Tx) {
		_ = depValue(tx.Reply("worker", first.ID, "done", "test"))
		m := depValue(tx.Message(waiting.ID))
		depCheck(t, m.State == store.StateSent && m.Due != nil && m.Due.Equal(unblockedAt.Add(time.Minute)), m)
		depCheck(t, len(tx.UnblockedRecipients()) == 1 && tx.UnblockedRecipients()[0] == "worker", tx.UnblockedRecipients())
	})
}

func TestLocalDependencyTriggersAndFailureNotice(t *testing.T) {
	for _, mode := range []string{"reply", "send-on", "done"} {
		t.Run(mode, func(t *testing.T) {
			root := mailStore(t)
			var p, waiting store.Message
			depDo(t, root, mailClock, func(tx *store.Tx) {
				p = depValue(tx.Send(ask("meta", "worker", "root"), "test"))
				waiting = depValue(tx.Send(depWait("ask:"+p.ID), "test"))
			})
			depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
				switch mode {
				case "reply":
					_ = depValue(tx.Reply("worker", p.ID, "done", "test"))
				case "send-on":
					_ = depValue(tx.SendOn("worker", p.ID, "done", "test"))
				default:
					m := depValue(tx.Message(p.ID))
					_ = depValue(tx.FileTurnEnd("worker", m, store.VerdictDone, "done", "test"))
				}
				m := depValue(tx.Message(waiting.ID))
				depCheck(t, m.State == store.StateSent && m.Due != nil && m.Due.Equal(mailClock.Add(time.Second+time.Minute)), m)
			})
		})
	}
	root := mailStore(t)
	var p, waiting store.Message
	depDo(t, root, mailClock, func(tx *store.Tx) {
		m := ask("meta", "worker", "root")
		m.TaskID = "task-fail"
		p = depValue(tx.Send(m, "test"))
		waiting = depValue(tx.Send(depWait("ask:"+p.ID, "task:task-fail", "decision:reject"), "test"))
	})
	depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
		_ = depValue(tx.Close("meta", p.ID, "withdrawn", "test"))
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "reject", Answer: "rejected"}))
		m := depValue(tx.Message(waiting.ID))
		depCheck(t, m.State == store.StateWaiting && len(tx.UnblockedRecipients()) == 0, m)
	})
	depCheck(t, storetest.Rows(t, root, `SELECT (SELECT count(*) FROM dep_edges WHERE consumer_ref=? AND state='failed'),(SELECT count(*) FROM messages WHERE re=? AND sender='worker' AND recipient='meta' AND kind='note' AND wakes=1)`, "ask:"+waiting.ID, waiting.ID)[0] == "3|1", waiting.ID)
}

func TestLocalDependencyCycleOnSend(t *testing.T) {
	root := mailStore(t)
	err := write(root, mailClock, func(tx *store.Tx) error {
		m := depWait("task:self")
		m.TaskID = "self"
		_, err := tx.Send(m, "test")
		return err
	})
	var se *store.Error
	depCheck(t, errors.As(err, &se) && se.Code == store.CodeDepCycle, err)
}
