package store_test

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func depWait(refs ...string) store.Message {
	return store.Message{From: "meta", To: "worker", Kind: store.KindAsk, Body: "work", Prerequisites: refs, DueAfterSec: 60}
}
func depTask(m store.Message, id string) store.Message { m.TaskID = id; return m }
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
		later := depValue(tx.Send(depWait("evidence:run:after"), "test"))
		depCheck(t, later.State == store.StateWaiting, later)
		_ = depValue(tx.RecordEvidence(store.EvidenceRecord{Role: "meta", Kind: store.EvidenceRun, Target: "after", Status: store.EvidencePass}))
		depCheck(t, depValue(tx.Message(later.ID)).State == store.StateSent, later.ID)
	})
}

func TestLocalDependenciesWaitForLatestRootAndLastPrerequisite(t *testing.T) {
	root := mailStore(t)
	var first, latest, rootOnly, waiting store.Message
	depDo(t, root, mailClock, func(tx *store.Tx) {
		_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "gate", Prompt: "Proceed?"}))
		rootOnly = depValue(tx.Send(depWait("task:task-x"), "test"))
		for i, verdict := range []string{store.VerdictBlocked, store.VerdictQuestion} {
			m := ask("meta", "worker", "root")
			m.TaskID = "task-x"
			latest = depValue(tx.Send(m, "test"))
			if i == 0 {
				first = latest
			}
			child := depValue(tx.FileTurnEnd("worker", &latest, verdict, verdict, "test"))
			_ = depValue(tx.Reply("meta", child.ID, "resolved", "test"))
		}
		depCheck(t, depValue(tx.Message(rootOnly.ID)).State == store.StateWaiting, rootOnly.ID)
		_ = depValue(tx.Close("meta", first.ID, "withdrawn", "test"))
		waiting = depValue(tx.Send(depWait("task:task-x", "decision:gate"), "test"))
		_ = depValue(tx.Reply("worker", latest.ID, "done", "test"))
		depCheck(t, depValue(tx.Message(rootOnly.ID)).State == store.StateSent, rootOnly.ID)
	})
	if err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
		n, e := s.NextAsk("worker")
		depCheck(t, e == nil && n != nil && n.ID == rootOnly.ID, n)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	at := mailClock.Add(25 * time.Second)
	depDo(t, root, at, func(tx *store.Tx) {
		depCheck(t, depValue(tx.Message(waiting.ID)).State == store.StateWaiting && len(tx.UnblockedAsks()) == 0, waiting.ID)
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "yes"}))
		m := depValue(tx.Message(waiting.ID))
		depCheck(t, m.State == store.StateSent && len(tx.UnblockedAsks()) == 1 && m.Due.Equal(at.Add(time.Minute)), m)
	})
}

func TestLocalDependencyCycleOnSend(t *testing.T) {
	m := depTask(depWait("task:self"), "self")
	err := write(mailStore(t), mailClock, func(tx *store.Tx) error { _, e := tx.Send(m, "test"); return e })
	var se *store.Error
	depCheck(t, errors.As(err, &se) && se.Code == store.CodeDepCycle, err)
}
func TestLocalDecisionDependencyCanChangeWhileWaiting(t *testing.T) {
	for _, tc := range []struct {
		from, to, want, notes string
		reopen                bool
	}{{"approved", "rejected", "failed", "1", false}, {"rejected", "approved", "satisfied", "1", false}, {"approved", "approved", "satisfied", "0", true}} {
		t.Run(tc.from+"-to-"+tc.to, func(t *testing.T) {
			root := mailStore(t)
			var p, waiting store.Message
			depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
				p = depValue(tx.Send(ask("meta", "worker", "root"), "test"))
				_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: tc.from}))
				waiting = depValue(tx.Send(depWait("ask:"+p.ID, "decision:gate"), "test"))
				if tc.reopen {
					_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "gate", Prompt: "Proceed?", SupersedeReason: "reopen"}))
					_ = depValue(tx.Reply("worker", p.ID, "done", "test"))
					depCheck(t, depValue(tx.Message(waiting.ID)).State == store.StateWaiting && len(tx.UnblockedAsks()) == 0, waiting.ID)
				}
				_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: tc.to}))
				if tc.want == "satisfied" && !tc.reopen {
					_ = depValue(tx.Reply("worker", p.ID, "done", "test"))
				}
				m := depValue(tx.Message(waiting.ID))
				state, recipients := store.StateWaiting, 0
				if tc.want == "satisfied" {
					state, recipients = store.StateSent, 1
				}
				depCheck(t, m.State == state && len(tx.UnblockedAsks()) == recipients, m)
			})
			depCheck(t, storetest.Rows(t, root, `SELECT state FROM dep_edges WHERE consumer_ref=? AND provider_ref='decision:gate'`, "ask:"+waiting.ID)[0] == tc.want && storetest.Rows(t, root, `SELECT count(*) FROM messages WHERE re=? AND sender='worker' AND recipient='meta' AND kind='note' AND wakes=1`, waiting.ID)[0] == tc.notes, tc)
		})
	}
}

func TestLocalTaskDependencyUsesReissuedRoot(t *testing.T) {
	root := mailStore(t)
	var old, waiting, closed store.Message
	depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
		old = depValue(tx.Send(depTask(depWait("task:task-u"), "task-r"), "test"))
		waiting = depValue(tx.Send(depWait("task:task-r"), "test"))
		p := depValue(tx.Send(ask("meta", "worker", "close"), "test"))
		closed = depValue(tx.Send(depWait("ask:"+p.ID), "test"))
		_ = depValue(tx.Close("meta", old.ID, "withdrawn", "test"))
		depCheck(t, !depValue(tx.Close("meta", closed.ID, "withdrawn", "test")).Wakes, closed.ID)
		latest := depValue(tx.Send(depTask(ask("meta", "worker", "reissued"), "task-r"), "test"))
		reverse := depValue(tx.Send(depTask(depWait("task:task-r"), "task-u"), "test"))
		_ = depValue(tx.Reply("worker", latest.ID, "done", "test"))
		got := depValue(tx.Message(waiting.ID))
		depCheck(t, got != nil && got.State == store.StateSent && got.Due.Equal(mailClock.Add(time.Minute+time.Second)), got)
		depCheck(t, depValue(tx.Message(reverse.ID)).State == store.StateSent, reverse.ID)
		a1 := depValue(tx.Send(depTask(ask("meta", "worker", "rework"), "rework-a"), "test"))
		_ = depValue(tx.Reply("worker", a1.ID, "done", "test"))
		r := depValue(tx.Send(depTask(depWait("task:rework-a"), "rework-b"), "test"))
		_ = depValue(tx.Reply("worker", r.ID, "done", "test"))
		a2 := depValue(tx.Send(depTask(depWait("task:rework-b"), "rework-a"), "test"))
		depCheck(t, a2.State == store.StateSent, a2)
		a3 := depValue(tx.Send(depTask(depWait("ask:"+r.ID), "rework-a"), "test"))
		depCheck(t, a3.State == store.StateSent, a3)
	})
	depCheck(t, storetest.Rows(t, root, `SELECT state||'|'||due FROM messages WHERE message_id=?`, closed.ID)[0] == "closed|"+store.Stamp(mailClock.Add(time.Second)), closed.ID)
}

func TestSlotPromotionWaitsForEverySlotAndHonorsRuntimeProfileCap(t *testing.T) {
	root := mailStore(t)
	var first, second, third store.Message
	key := store.OverrideMaxConcurrentPrefix + "profile:profile-a"
	depDo(t, root, mailClock, func(tx *store.Tx) {
		_ = depValue(tx.RegisterRole(store.RoleRecord{Role: "worker-one", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", AgentKind: "claude", SpawnProfile: "profile-a"}))
		_ = depValue(tx.SetPolicyOverride(store.OverrideMaxConcurrentPrefix+"codex", "1", mailClock.Add(time.Hour), "limit engine", "test"))
		_ = depValue(tx.SetPolicyOverride(key, "0", mailClock.Add(time.Hour), "pause queue", "test"))
		first = depValue(tx.Send(depWait("slot:codex", "slot:profile:profile-a"), "test"))
		second = depValue(tx.Send(depWait("slot:codex"), "test"))
		third = depValue(tx.Send(depWait("slot:codex"), "test"))
		depCheck(t, first.State == store.StateWaiting, first)
		depCheck(t, second.State == store.StateSent && second.Due.Equal(mailClock.Add(time.Minute)), second)
		depCheck(t, third.State == store.StateWaiting, third)
	})
	if got := storetest.Rows(t, root, `SELECT provider_ref||'|'||state||'|'||count(*) FROM dep_edges GROUP BY provider_ref,state ORDER BY provider_ref,state`); !reflect.DeepEqual(got, []string{"slot:codex|pending|2", "slot:codex|satisfied|1", "slot:profile:profile-a|pending|1"}) {
		t.Fatalf("partial slot reservation = %v", got)
	}
	depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
		tx.SetSlotProfileCaps(map[string]int{"profile-a": 2})
		if _, err := tx.ClearPolicyOverride(key, "resume", "test"); err != nil {
			t.Fatal(err)
		}
		edge := depValue(tx.AddDepEdge(store.DepEdge{Consumer: store.DepRef{Kind: "ask", Value: first.ID}, Provider: store.DepRef{Kind: "slot", Value: "agy"}, Condition: "complete", CreatedBy: "test"}))
		depCheck(t, edge.State == "satisfied", edge)
		first, second, third = *depValue(tx.Message(first.ID)), *depValue(tx.Message(second.ID)), *depValue(tx.Message(third.ID))
	})
	if first.State != store.StateSent || second.State != store.StateSent || third.State != store.StateWaiting {
		t.Fatalf("FIFO release after resume = %s, %s, %s", first.State, second.State, third.State)
	}
}

func TestSlotPromotionWaitsForNonSlotPrerequisite(t *testing.T) {
	root := mailStore(t)
	var parents, waiting [2]store.Message
	depDo(t, root, mailClock, func(tx *store.Tx) {
		for i := range parents {
			parents[i] = depValue(tx.Send(ask("meta", "worker", "root"), "test"))
			waiting[i] = depValue(tx.Send(depWait("slot:codex", "ask:"+parents[i].ID), "test"))
			depCheck(t, waiting[i].State == store.StateWaiting, waiting[i])
		}
	})
	depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
		_ = depValue(tx.Reply("worker", parents[0].ID, "done", "test"))
		_ = depValue(tx.SendOn("worker", parents[1].ID, "done", "test"))
		depCheck(t, len(tx.UnblockedAsks()) == 2, tx.UnblockedAsks())
		for _, m := range waiting {
			got := depValue(tx.Message(m.ID))
			depCheck(t, got.State == store.StateSent && got.Due.Equal(mailClock.Add(61*time.Second)), got)
		}
	})
}

func TestLocalTaskDependencyStaysPendingUntilEveryRootAskSettles(t *testing.T) {
	root := mailStore(t)
	var waiting store.Message
	var openID string
	depDo(t, root, mailClock, func(tx *store.Tx) {
		closed := depValue(tx.Send(depTask(ask("meta", "worker", "closed"), "multi"), "test"))
		_ = depValue(tx.Close("meta", closed.ID, "withdrawn", "test"))
		open := depValue(tx.Send(depTask(ask("meta", "worker", "open"), "multi"), "test"))
		openID = open.ID
		waiting = depValue(tx.Send(depWait("task:multi"), "test"))
		depCheck(t, waiting.State == store.StateWaiting, waiting)
	})
	depCheck(t, storetest.Rows(t, root, `SELECT state FROM dep_edges WHERE consumer_ref=?`, "ask:"+waiting.ID)[0] == "pending", waiting.ID)
	depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
		_ = depValue(tx.Close("meta", openID, "withdrawn", "test"))
		depCheck(t, depValue(tx.Message(waiting.ID)).State == store.StateWaiting, waiting.ID)
	})
	depCheck(t, storetest.Rows(t, root, `SELECT state FROM dep_edges WHERE consumer_ref=?`, "ask:"+waiting.ID)[0] == "failed", waiting.ID)
}
