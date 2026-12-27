package store_test

import (
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func traceRun(tx *store.Tx, target, status string) store.EvidenceRecord {
	return depValue(tx.RecordEvidence(store.EvidenceRecord{Role: "meta", Kind: store.EvidenceRun, Target: target, HeadSHA: "sha", Status: status, OutputHash: "out", DepsFingerprint: "f"}))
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

func TestTransitiveDepsFingerprint(t *testing.T) {
	root := mailStore(t)
	var ref, recorded string
	depDo(t, root, mailClock, func(tx *store.Tx) {
		mid := depValue(tx.Send(depTask(depWait("decision:gate", "evidence:run:build"), "mid"), "test"))
		ref = "ask:" + depValue(tx.Send(depWait("task:mid"), "test")).ID
		depCheck(t, depValue(tx.TransitiveDepsFingerprint("task:none")) == "" && tx.VerifyDepsSnapshot("", "task:none") == nil, "no upstream edges")
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "yes", DepsFingerprint: "f"}))
		depCheck(t, code(tx.VerifyDepsSnapshot("", ref)) == store.CodeDepUnsatisfied, "evidence missing")
		ev := traceRun(tx, "build", store.EvidencePass)
		_ = depValue(tx.Reply("worker", mid.ID, "done", "test"))
		recorded = depValue(tx.TransitiveDepsFingerprint(ref))
		traceRun(tx, "build", store.EvidenceFail) // Leaves the passing outcome, and so the fingerprint, unchanged.
		depCheck(t, len(recorded) == 64 && tx.VerifyDepsSnapshot(recorded, ref, "task:mid") == nil, recorded)
		_ = depValue(tx.RecordReview(store.ReviewRecord{GitCommonDir: "/repo/.git", HeadSHA: "sha", Backend: "agy", Verdict: store.VerdictAccept, DepsFingerprint: recorded}))
		d, _, err := tx.GetDecision("gate")
		depCheck(t, err == nil && d.DepsFingerprint == "f" && depValue(tx.ListEvidence(store.EvidenceFilter{}))[1] == ev, ev)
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
