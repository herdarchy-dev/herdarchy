package store_test

import (
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func traceRun(tx *store.Tx, target, status string) store.EvidenceRecord {
	return depValue(tx.RecordEvidence(store.EvidenceRecord{Role: "meta", Kind: store.EvidenceRun, Target: target, HeadSHA: "sha", Status: status, OutputHash: "out"}))
}

func TestProviderFingerprints(t *testing.T) {
	root := mailStore(t)
	a, run := store.Message{}, ""
	verify := func(tx *store.Tx, want map[string]string) {
		for ref, fp := range want {
			ok, got, err := tx.ProviderFingerprint(depValue(store.ParseDepRef(ref)))
			depCheck(t, err == nil && ok == (fp != "") && got == fp, []any{ref, ok, got, fp, err})
		}
	}
	depDo(t, root, mailClock, func(tx *store.Tx) {
		a = depValue(tx.Send(depTask(ask("meta", "worker", "root"), "t1"), "test"))
		run = traceRun(tx, "build", store.EvidenceFail).EvidenceID
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "denied"}))
		verify(tx, map[string]string{"ask:" + a.ID: "", "task:t1": "", "decision:gate": "", "evidence:run:build": "", "evidence:" + run: "", "pr:owner/repo#1": ""})
		_ = depValue(tx.Reply("worker", a.ID, "done", "test"))
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", HeadSHA: "sha", Answer: "approved"}))
		run = traceRun(tx, "build", store.EvidenceWaived).EvidenceID
		depCheck(t, tx.UpsertDepObservation("pr:owner/repo#1", true, "merge-sha", "state=OPEN") == nil && depValue(tx.Send(depWait("pr:owner/repo#1"), "test")).State == store.StateWaiting, "unmerged pull request released its consumer")
	})
	event := storetest.Rows(t, root, `SELECT event_id FROM message_events WHERE message_id=? AND state='answered'`, a.ID)[0]
	depDo(t, root, mailClock, func(tx *store.Tx) {
		verify(tx, map[string]string{"ask:" + a.ID: event, "task:t1": a.ID + "|" + event, "pr:owner/repo#1": "merge-sha",
			"decision:gate":      "sha|" + store.Stamp(mailClock) + "|2687f86ed678", // sha256("approved")
			"evidence:run:build": run + "|sha|out", "evidence:" + run: run + "|sha|out"})
	})
}

func TestTaskProviderFingerprintRequiresEveryOpenRootAsk(t *testing.T) {
	root := mailStore(t)
	var waiting store.Message
	var taskFingerprint string
	depDo(t, root, mailClock, func(tx *store.Tx) {
		first := depValue(tx.Send(depTask(ask("meta", "worker", "first"), "multi"), "test"))
		second := depValue(tx.Send(depTask(ask("meta", "worker", "second"), "multi"), "test"))
		newer := depValue(tx.Send(depTask(ask("meta", "worker", "newer"), "multi"), "test"))
		_ = depValue(tx.Reply("worker", newer.ID, "done", "test"))
		waiting = depValue(tx.Send(depWait("task:multi"), "test"))
		ok, _, err := tx.ProviderFingerprint(depValue(store.ParseDepRef("task:multi")))
		depCheck(t, err == nil && !ok && waiting.State == store.StateWaiting, []any{ok, waiting, err})
		_, err = tx.TransitiveDepsFingerprint("ask:" + waiting.ID)
		depCheck(t, code(err) == store.CodeDepUnsatisfied, err)
		_ = depValue(tx.Reply("worker", first.ID, "done", "test"))
		depCheck(t, depValue(tx.Message(waiting.ID)).State == store.StateWaiting, waiting.ID)
		_ = depValue(tx.Reply("worker", second.ID, "done", "test"))
		m := depValue(tx.Message(waiting.ID))
		depCheck(t, m.State == store.StateSent && len(tx.UnblockedAsks()) == 1, m)
		ok, taskFingerprint, err = tx.ProviderFingerprint(depValue(store.ParseDepRef("task:multi")))
		depCheck(t, err == nil && ok, []any{ok, taskFingerprint, err})
	})
	want := storetest.Rows(t, root, `SELECT m.message_id||'|'||(SELECT max(event_id) FROM message_events WHERE message_id=m.message_id AND state='answered')
		FROM messages m WHERE m.task_id='multi' AND m.kind='ask' AND m.re IS NULL AND m.state='answered' ORDER BY m.seq`)
	depCheck(t, taskFingerprint == strings.Join(want, "\n") && len(want) == 3, taskFingerprint)
}

func TestTransitiveDepsFingerprint(t *testing.T) {
	root := mailStore(t)
	var ref, recorded string
	depDo(t, root, mailClock, func(tx *store.Tx) {
		mid := depValue(tx.Send(depTask(depWait("decision:gate", "evidence:run:build"), "mid"), "test"))
		ref = "ask:" + depValue(tx.Send(depWait("task:mid"), "test")).ID
		depCheck(t, depValue(tx.TransitiveDepsFingerprint("task:none")) == "" && tx.VerifyDepsSnapshot("", "task:none") == nil, "no upstream edges")
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "yes"}))
		depCheck(t, code(tx.VerifyDepsSnapshot("", ref)) == store.CodeDepUnsatisfied, "evidence missing")
		ev := traceRun(tx, "build", store.EvidencePass)
		_ = depValue(tx.Reply("worker", mid.ID, "done", "test"))
		recorded = depValue(tx.TransitiveDepsFingerprint(ref))
		traceRun(tx, "build", store.EvidenceFail) // Leaves the passing outcome, and so the fingerprint, unchanged.
		depCheck(t, len(recorded) == 64 && tx.VerifyDepsSnapshot(recorded, ref, "task:mid") == nil, recorded)
		_ = depValue(tx.RecordReview(store.ReviewRecord{GitCommonDir: "/repo/.git", HeadSHA: "sha", Backend: "agy", Verdict: store.VerdictAccept, DepsFingerprint: recorded}))
		d, _, err := tx.GetDecision("gate")
		depCheck(t, err == nil && d.DepsFingerprint == "" && depValue(tx.ListEvidence(store.EvidenceFilter{}))[1] == ev, ev)
	})
	depDo(t, root, mailClock.Add(time.Second), func(tx *store.Tx) {
		// A reopened and repeated answer binds its edge again, so only the snapshot is stale.
		_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "gate", Prompt: "Proceed?", SupersedeReason: "recheck"}))
		depCheck(t, code(tx.VerifyDepsSnapshot(recorded, ref)) == store.CodeDepUnsatisfied, "reopened")
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "yes"}))
		depCheck(t, depValue(tx.TransitiveDepsFingerprint(ref)) != recorded && code(tx.VerifyDepsSnapshot(recorded, ref)) == store.CodeDepStale, "answered again")
		traceRun(tx, "build", store.EvidencePass)
		_, err := tx.TransitiveDepsFingerprint(ref)
		depCheck(t, code(err) == store.CodeDepStale, err)
		saved, _, err := tx.LatestReviewForHead("", "sha")
		depCheck(t, err == nil && saved.DepsFingerprint == recorded, saved)
		traceRun(tx, "a", store.EvidencePass)
		traceRun(tx, "b", store.EvidencePass)
	})
	storetest.Exec(t, root, `INSERT INTO dep_edges SELECT 'edge-'||target,'evidence','evidence:run:'||iif(target='a','b','a'),'evidence','evidence:run:'||target,
		'complete','satisfied',evidence_id||'|sha|out','test',created_at,created_at FROM evidence WHERE target IN ('a','b')`)
	depDo(t, root, mailClock, func(tx *store.Tx) {
		depCheck(t, len(depValue(tx.TransitiveDepsFingerprint("evidence:run:a"))) == 64, "cycle")
	})
}

const dependencyWalkLimit = 2 * time.Second // Allows slow CI runs while still catching the multi-second query.

func TestDependencyWalksScaleWithMessageCount(t *testing.T) {
	root := mailStore(t)
	storetest.Exec(t, root, `WITH RECURSIVE n(i) AS (
		SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<10000
	) INSERT INTO messages(seq,message_id,sender,recipient,kind,task_id,body,wakes,due,due_after_sec,state,sent_at)
	SELECT i,'walk-'||i,'meta','worker','ask','walk-'||i,'work',1,NULL,60,'waiting','2030-01-01T09:00:00Z' FROM n`)
	storetest.Exec(t, root, `INSERT INTO dep_edges
		(edge_id,consumer_kind,consumer_ref,provider_kind,provider_ref,condition,state,created_by,created_at,updated_at)
		VALUES('walk-edge','ask','ask:walk-1','task','task:consumer','complete','pending','test','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)
	depDo(t, root, mailClock, func(tx *store.Tx) {
		start := time.Now()
		_, err := tx.TransitiveDepsFingerprint("task:walk-1")
		elapsed := time.Since(start)
		if got := code(err); got != store.CodeDepUnsatisfied {
			t.Errorf("fingerprint error = %v, want %s", err, store.CodeDepUnsatisfied)
		}
		t.Logf("fingerprint walk took %s", elapsed)
		if elapsed > dependencyWalkLimit {
			t.Errorf("fingerprint walk took %s, want at most %s", elapsed, dependencyWalkLimit)
		}

		start = time.Now()
		_, err = tx.AddDepEdge(store.DepEdge{
			Consumer:  store.DepRef{Kind: "task", Value: "consumer"},
			Provider:  store.DepRef{Kind: "task", Value: "walk-1"},
			Condition: "complete", CreatedBy: "test",
		})
		elapsed = time.Since(start)
		if got := code(err); got != store.CodeDepCycle {
			t.Errorf("cycle error = %v, want %s", err, store.CodeDepCycle)
		}
		t.Logf("cycle walk took %s", elapsed)
		if elapsed > dependencyWalkLimit {
			t.Errorf("cycle walk took %s, want at most %s", elapsed, dependencyWalkLimit)
		}
	})
}

func TestDepObservationKeepsOutcomeAfterFailedLook(t *testing.T) {
	root := mailStore(t)
	const pr = "pr:owner/repo#1"
	depDo(t, root, mailClock, func(tx *store.Tx) {
		first := depValue(tx.Send(depWait(pr), "test"))
		_ = depValue(tx.ObserveDepProvider(pr, "pending", false, "", "gh failed", "test"))
		_ = depValue(tx.ObserveDepProvider(pr, "satisfied", true, "merge-sha", "state=MERGED", "test"))
		_ = depValue(tx.Send(depWait(pr), "test")) // Its pending edge makes dep eval look again.
		recorded := depValue(tx.TransitiveDepsFingerprint("ask:" + first.ID))
		_ = depValue(tx.ObserveDepProvider(pr, "pending", false, "", "gh failed", "test"))
		depCheck(t, recorded != "" && tx.VerifyDepsSnapshot(recorded, "ask:"+first.ID) == nil, "failed look dropped a satisfied edge")
	})
	got := storetest.Rows(t, root, `SELECT observed, fingerprint, detail FROM dep_observations`)
	depCheck(t, len(got) == 1 && got[0] == "1|merge-sha|gh failed", got)
}

func TestDecisionPrerequisites(t *testing.T) {
	root := mailStore(t)
	edge := store.DepEdge{Consumer: store.DepRef{Kind: "decision", Value: "go"}, Provider: store.DepRef{Kind: "evidence", Value: "run:build"}, Condition: "complete", CreatedBy: "meta"}
	depDo(t, root, mailClock, func(tx *store.Tx) {
		askGo := func() error {
			_, err := tx.AskDecision(store.DecisionRecord{DecisionKey: "go", Kind: store.DecisionApproval, Operation: "apply", HeadSHA: "sha", Prompt: "Go?", SupersedeReason: "again"})
			return err
		}
		record := func(answer string) error {
			_, err := tx.RecordDecision(store.DecisionRecord{DecisionKey: "go", Answer: answer})
			return err
		}
		check := func() string {
			_, byKey := tx.CheckApproval("go", "sha")
			_, byOp := tx.CheckApprovalByOperation("apply", "sha")
			depCheck(t, code(byKey) == code(byOp), []error{byKey, byOp})
			return code(byKey)
		}
		depCheck(t, askGo() == nil && record("yes") == nil && check() == "", "no upstream edges")
		_ = depValue(tx.AddDepEdge(edge))
		depCheck(t, check() == store.CodeDepUnsatisfied && code(askGo()) == store.CodeDepUnsatisfied && code(record("yes")) == store.CodeDepUnsatisfied, "pending upstream")
		depCheck(t, record("no") == nil && check() == store.CodeApprovalRequired, "a denial is always recorded")
		traceRun(tx, "build", store.EvidencePass)
		depCheck(t, askGo() == nil && record("yes") == nil && check() == "", "satisfied upstream")
		depCheck(t, askGo() == nil, "asked again")
		traceRun(tx, "build", store.EvidencePass)
		depCheck(t, code(record("yes")) == store.CodeDepStale && code(askGo()) == store.CodeDepStale, "changed upstream")
	})
	storetest.Exec(t, root, `UPDATE dep_edges SET bound_fingerprint=NULL`) // As an edge satisfied before schema 20.
	depDo(t, root, mailClock, func(tx *store.Tx) {
		_, err := tx.RecordDecision(store.DecisionRecord{DecisionKey: "go", Answer: "yes"})
		depCheck(t, code(err) == store.CodeDepStale, "the answer is to an ask that saw another outcome")
		depCheck(t, len(depValue(tx.TransitiveDepsFingerprint("decision:go"))) == 64, "legacy edge is not stale")
	})
}

func TestDepRefsDoNotDeadlockAnAsk(t *testing.T) {
	root := mailStore(t)
	depDo(t, root, mailClock, func(tx *store.Tx) {
		first := depValue(tx.Send(depTask(ask("meta", "worker", "first"), "t"), "test"))
		depCheck(t, len(depValue(tx.DepRefs(&first))) == 2, "ask and task")
		_ = depValue(tx.Send(depTask(depWait("ask:"+first.ID), "t"), "test"))
		refs := depValue(tx.DepRefs(&first))
		depCheck(t, len(refs) == 1 && depValue(tx.TransitiveDepsFingerprint(refs...)) == "", refs)
		question := ask("worker", "meta", "BLOCKED")
		question.Re = &first.ID
		depCheck(t, len(depValue(tx.DepRefs(&question))) == 0, "an answer waits for nothing")
	})
}
