package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// seedMergeAsk files green PR evidence and an ACCEPT review for head, then asks
// a merge approval for key, so a later RecordDecision has a legitimate ask.
func seedMergeAsk(tx *store.Tx, key, head string) error {
	if _, err := tx.RecordEvidence(store.EvidenceRecord{
		Role: store.Meta, Kind: store.EvidencePR, Target: "https://github.com/o/r/pull/1",
		HeadSHA: head, Status: store.EvidencePass, Summary: "green",
	}); err != nil {
		return err
	}
	if _, err := tx.RecordReview(store.ReviewRecord{
		GitCommonDir: "/repo/.git", HeadSHA: head, Backend: "agy", Verdict: store.VerdictAccept,
	}); err != nil {
		return err
	}
	_, err := tx.AskDecision(store.DecisionRecord{
		DecisionKey: key, Kind: store.DecisionApproval, Operation: "merge", HeadSHA: head, Prompt: "Merge?",
	})
	return err
}

func TestRecordDecisionRequiresAskWhereAskHasPreconditions(t *testing.T) {
	ctx := context.Background()
	root := evalTempDir(t)
	seed := store.Seed{Target: "mac", MachineID: "m1"}
	base := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}
	record := func(at time.Duration, key, op, head string, answer ...string) error {
		ans := "approved"
		if len(answer) > 0 {
			ans = answer[0]
		}
		return store.Write(ctx, root, seed, base.Add(at), func(tx *store.Tx) error {
			_, err := tx.RecordDecision(store.DecisionRecord{DecisionKey: key, Operation: op, HeadSHA: head, Answer: ans})
			return err
		})
	}
	count := func() int {
		var n int
		if err := store.Read(ctx, root, func(s *store.Snapshot) error {
			list, err := s.ListDecisions("", 0)
			n = len(list)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	wantCode := func(err error, code string) {
		t.Helper()
		var se *store.Error
		if !errors.As(err, &se) || se.Code != code {
			t.Fatalf("want %s, got %v", code, err)
		}
	}

	// Merge record with no ask is refused and the store is unchanged.
	wantCode(record(time.Minute, "pr-1:merge", "merge", "aaaa1111"), store.CodeApprovalRequired)
	if n := count(); n != 0 {
		t.Fatalf("store changed after refused record: %d decisions", n)
	}

	// Merge record after a refused ask (no evidence/review) is refused too.
	err := store.Write(ctx, root, seed, base.Add(2*time.Minute), func(tx *store.Tx) error {
		_, err := tx.AskDecision(store.DecisionRecord{
			DecisionKey: "pr-1:merge", Kind: store.DecisionApproval, Operation: "merge", HeadSHA: "aaaa1111", Prompt: "Merge?",
		})
		return err
	})
	wantCode(err, store.CodeEvidenceMissing)
	wantCode(record(3*time.Minute, "pr-1:merge", "merge", "aaaa1111"), store.CodeApprovalRequired)
	if n := count(); n != 0 {
		t.Fatalf("store changed after refused ask and record: %d decisions", n)
	}

	// Ask, then record with a different HEAD is refused; the matching HEAD works.
	if err := store.Write(ctx, root, seed, base.Add(4*time.Minute), func(tx *store.Tx) error {
		return seedMergeAsk(tx, "pr-1:merge", "aaaa1111")
	}); err != nil {
		t.Fatal(err)
	}
	wantCode(record(5*time.Minute, "pr-1:merge", "merge", "bbbb2222"), store.CodeApprovalStaleHead)
	if err := record(6*time.Minute, "pr-1:merge", "merge", "aaaa1111"); err != nil {
		t.Fatalf("ask then record: %v", err)
	}
	// An answered key needs a fresh ask before it can be recorded again.
	wantCode(record(7*time.Minute, "pr-1:merge", "merge", "aaaa1111"), store.CodeApprovalRequired)

	// A denial needs no new ask and revokes the earlier approval.
	if err := record(7*time.Minute+time.Second, "pr-1:merge", "merge", "aaaa1111", "denied"); err != nil {
		t.Fatalf("denial after approval: %v", err)
	}
	err = store.Read(ctx, root, func(s *store.Snapshot) error {
		_, err := s.CheckApproval("pr-1:merge", "aaaa1111")
		return err
	})
	if err == nil {
		t.Fatal("approval must be revoked after denial")
	}

	// Operations whose ask checks nothing keep the one-step record.
	if err := record(8*time.Minute, "push:big", "large_diff", "cccc3333"); err != nil {
		t.Fatalf("large_diff record without ask: %v", err)
	}
}
