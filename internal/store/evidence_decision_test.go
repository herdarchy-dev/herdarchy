package store_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestEvidenceRecordFreshAndStaleHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := evalTempDir(t)
	seed := store.Seed{Target: "mac", MachineID: "m1"}
	base := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)

	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}

	// Failed evidence does not satisfy HasFreshEvidence.
	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{
			Role:    "w-1",
			TaskID:  "T-1",
			Kind:    store.EvidenceRun,
			HeadSHA: "aaaa1111",
			Status:  store.EvidenceFail,
			Summary: "tests failed",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		ok, _, err := s.HasFreshEvidence("w-1", "T-1", "aaaa1111")
		if err != nil {
			return err
		}
		if ok {
			t.Fatalf("failed evidence must not satisfy HasFreshEvidence")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Passing evidence for aaaa1111 satisfies aaaa1111, NOT bbbb2222.
	if err := store.Write(ctx, root, seed, base.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{
			Role:    "w-1",
			TaskID:  "T-1",
			Kind:    store.EvidenceRun,
			HeadSHA: "aaaa1111",
			Status:  store.EvidencePass,
			Summary: "go test passed",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		ok, ev, err := s.HasFreshEvidence("w-1", "T-1", "aaaa1111")
		if err != nil || !ok || ev == nil {
			t.Fatalf("expected fresh evidence for aaaa1111, ok=%v err=%v", ok, err)
		}
		ok2, _, err := s.HasFreshEvidence("w-1", "T-1", "bbbb2222")
		if err != nil {
			return err
		}
		if ok2 {
			t.Fatalf("stale evidence from aaaa1111 must not satisfy bbbb2222")
		}
		list, err := s.ListEvidence(store.EvidenceFilter{Role: "w-1"})
		if err != nil || len(list) != 2 {
			t.Fatalf("expected 2 evidence rows, got %d err=%v", len(list), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Waiver requires a reason and satisfies HasFreshEvidence for bbbb2222.
	err := store.Write(ctx, root, seed, base.Add(2*time.Minute), func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{
			Role:    "w-1",
			Kind:    store.EvidenceWaiver,
			HeadSHA: "bbbb2222",
			Status:  store.EvidenceWaived,
			Summary: "",
		})
		return err
	})
	var se *store.Error
	if !errors.As(err, &se) || se.Code != store.CodePolicyRefused {
		t.Fatalf("empty waiver reason must be refused, got %v", err)
	}

	if err := store.Write(ctx, root, seed, base.Add(2*time.Minute), func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{
			Role:    "w-1",
			TaskID:  "T-1",
			Kind:    store.EvidenceWaiver,
			HeadSHA: "bbbb2222",
			Status:  store.EvidenceWaived,
			Summary: "docs only, no runnable target",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		ok, _, err := s.HasFreshEvidence("w-1", "T-1", "bbbb2222")
		if err != nil || !ok {
			t.Fatalf("waived evidence must satisfy HasFreshEvidence, ok=%v err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionDuplicateSupersedeMergeEvidenceAndStrictHeadApproval(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := evalTempDir(t)
	seed := store.Seed{Target: "mac", MachineID: "m1"}
	base := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)

	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}

	// 1. Ask and record a question decision; asking again without supersede fails with CodeDecisionDuplicate.
	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		if _, err := tx.AskDecision(store.DecisionRecord{
			DecisionKey: "topic:ca-policy",
			Kind:        store.DecisionQuestion,
			Prompt:      "Should we include internal CA certs?",
		}); err != nil {
			return err
		}
		_, err := tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "topic:ca-policy",
			Answer:      "No, keep it out of public repo",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	err := store.Write(ctx, root, seed, base.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.AskDecision(store.DecisionRecord{
			DecisionKey: "topic:ca-policy",
			Kind:        store.DecisionQuestion,
			Prompt:      "Asking again about CA certs",
		})
		return err
	})
	var se *store.Error
	if !errors.As(err, &se) || se.Code != store.CodeDecisionDuplicate {
		t.Fatalf("expected CodeDecisionDuplicate, got %v", err)
	}
	if !strings.Contains(err.Error(), "No, keep it out of public repo") {
		t.Fatalf("duplicate refusal should include prior answer, got %q", err.Error())
	}

	// Reopening with explicit SupersedeReason succeeds.
	if err := store.Write(ctx, root, seed, base.Add(2*time.Minute), func(tx *store.Tx) error {
		rec, err := tx.AskDecision(store.DecisionRecord{
			DecisionKey:     "topic:ca-policy",
			Kind:            store.DecisionQuestion,
			Prompt:          "Reconfirming for private dotfiles",
			SupersedeReason: "scope moved to private repo",
		})
		if err != nil {
			return err
		}
		if rec.Status != store.DecisionOpen {
			t.Fatalf("expected open after supersede, got %s", rec.Status)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 2. Merge approval ask without fresh green PR evidence is refused with CodeEvidenceMissing.
	err = store.Write(ctx, root, seed, base.Add(3*time.Minute), func(tx *store.Tx) error {
		_, err := tx.AskDecision(store.DecisionRecord{
			DecisionKey: "repo:pr-24:merge",
			Kind:        store.DecisionApproval,
			RepoRef:     "herdarchy-dev/herdarchy#24",
			Operation:   "merge",
			HeadSHA:     "deadbeef1111",
			Prompt:      "Approve merge of PR #24?",
		})
		return err
	})
	if !errors.As(err, &se) || se.Code != store.CodeEvidenceMissing {
		t.Fatalf("merge ask without PR evidence must return CodeEvidenceMissing, got %v", err)
	}

	// Record fresh green PR evidence -> merge ask succeeds -> record approval bound to deadbeef1111.
	if err := store.Write(ctx, root, seed, base.Add(4*time.Minute), func(tx *store.Tx) error {
		if _, err := tx.RecordEvidence(store.EvidenceRecord{
			Role:    store.Meta,
			Kind:    store.EvidencePR,
			Target:  "https://github.com/herdarchy-dev/herdarchy/pull/24",
			HeadSHA: "deadbeef1111",
			Status:  store.EvidencePass,
			Summary: "PR #24 green",
		}); err != nil {
			return err
		}
		// Still refused before an ACCEPT review exists for HEAD.
		_, err := tx.AskDecision(store.DecisionRecord{
			DecisionKey: "repo:pr-24:merge",
			Kind:        store.DecisionApproval,
			RepoRef:     "herdarchy-dev/herdarchy#24",
			Operation:   "merge",
			HeadSHA:     "deadbeef1111",
			Prompt:      "Approve merge of PR #24?",
		})
		if !errors.As(err, &se) || se.Code != store.CodeReviewRequired {
			t.Fatalf("expected CodeReviewRequired without ACCEPT review, got %v", err)
		}
		if _, err := tx.RecordReview(store.ReviewRecord{
			GitCommonDir: "/repo/.git",
			Branch:       "feat/pr-24",
			HeadSHA:      "deadbeef1111",
			Backend:      "agy",
			Verdict:      store.VerdictAccept,
		}); err != nil {
			return err
		}
		if _, err := tx.AskDecision(store.DecisionRecord{
			DecisionKey: "repo:pr-24:merge",
			Kind:        store.DecisionApproval,
			RepoRef:     "herdarchy-dev/herdarchy#24",
			Operation:   "merge",
			HeadSHA:     "deadbeef1111",
			Prompt:      "Approve merge of PR #24?",
		}); err != nil {
			return err
		}
		_, err = tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "repo:pr-24:merge",
			HeadSHA:     "deadbeef1111",
			Answer:      "approved",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 3. CheckApproval passes for exact HEAD, fails with CodeApprovalStaleHead if 1 commit lands.
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		if _, err := s.CheckApproval("repo:pr-24:merge", "deadbeef1111"); err != nil {
			t.Fatalf("expected approval OK for matching HEAD, got %v", err)
		}
		err := func() error {
			_, err := s.CheckApproval("repo:pr-24:merge", "deadbeef2222")
			return err
		}()
		if !errors.As(err, &se) || se.Code != store.CodeApprovalStaleHead {
			t.Fatalf("expected CodeApprovalStaleHead when HEAD changed, got %v", err)
		}
		_, err = s.CheckApproval("repo:pr-99:merge", "deadbeef1111")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			t.Fatalf("expected CodeApprovalRequired for missing key, got %v", err)
		}
		// Empty currentHeadSHA on a HEAD-bound approval must fail closed.
		_, err = s.CheckApproval("repo:pr-24:merge", "")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalStaleHead {
			t.Fatalf("expected CodeApprovalStaleHead for empty currentHeadSHA, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 4. A later failing PR check on the SAME head invalidates the earlier pass.
	if err := store.Write(ctx, root, seed, base.Add(5*time.Minute), func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{
			Role:    store.Meta,
			Kind:    store.EvidencePR,
			Target:  "https://github.com/herdarchy-dev/herdarchy/pull/24",
			HeadSHA: "deadbeef1111",
			Status:  store.EvidenceFail,
			Summary: "PR #24 check re-run failed",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		ok, _, err := s.HasFreshPREvidence("", "deadbeef1111")
		if err != nil {
			return err
		}
		if ok {
			t.Fatalf("newer failing PR evidence must invalidate earlier pass for same HEAD")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 5. Explicit negative answer ("no") must not pass CheckApproval.
	if err := store.Write(ctx, root, seed, base.Add(6*time.Minute), func(tx *store.Tx) error {
		_, err := tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "repo:pr-25:merge",
			Kind:        store.DecisionApproval,
			HeadSHA:     "cafebabe1111",
			Answer:      "no",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		_, err := s.CheckApproval("repo:pr-25:merge", "cafebabe1111")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			t.Fatalf("expected CodeApprovalRequired for denied answer, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckApprovalByOperation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := evalTempDir(t)
	seed := store.Seed{Target: "mac", MachineID: "m1"}
	base := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)

	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}

	var se *store.Error
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		_, err := s.CheckApprovalByOperation("merge", "aaaa1111")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			t.Fatalf("merge approvals must require a decision key, got %v", err)
		}
		_, err = s.CheckApprovalByOperation("large_diff", "aaaa1111")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			t.Fatalf("expected CodeApprovalRequired, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		if err := seedMergeAsk(tx, "pr-25:merge", "aaaa1111"); err != nil {
			return err
		}
		_, err := tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "pr-25:merge",
			Kind:        store.DecisionApproval,
			Operation:   "large_diff",
			HeadSHA:     "aaaa1111",
			Answer:      "approved",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		if _, err := s.CheckApprovalByOperation("large_diff", "aaaa1111"); err != nil {
			t.Fatalf("expected approval OK for matching HEAD, got %v", err)
		}
		_, err := s.CheckApprovalByOperation("large_diff", "bbbb2222")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalStaleHead {
			t.Fatalf("expected CodeApprovalStaleHead for moved HEAD, got %v", err)
		}
		_, err = s.CheckApprovalByOperation("large_diff", "")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalStaleHead {
			t.Fatalf("expected CodeApprovalStaleHead for empty HEAD, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Non-approval kinds (question/ruling) must NOT satisfy CheckApprovalByOperation.
	if err := store.Write(ctx, root, seed, base.Add(time.Minute), func(tx *store.Tx) error {
		_, err := tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "q:apply",
			Kind:        store.DecisionQuestion,
			Operation:   "apply",
			HeadSHA:     "cccc3333",
			Answer:      "yes",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		_, err := s.CheckApprovalByOperation("apply", "cccc3333")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			t.Fatalf("question kind must not satisfy CheckApprovalByOperation, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// A newer denial for the same (operation, HEAD) invalidates an older approval.
	if err := store.Write(ctx, root, seed, base.Add(2*time.Minute), func(tx *store.Tx) error {
		if err := seedMergeAsk(tx, "pr-25:merge:revoked", "aaaa1111"); err != nil {
			return err
		}
		_, err := tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "pr-25:merge:revoked",
			Kind:        store.DecisionApproval,
			Operation:   "large_diff",
			HeadSHA:     "aaaa1111",
			Answer:      "rejected",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		_, err := s.CheckApprovalByOperation("large_diff", "aaaa1111")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			t.Fatalf("newer denial must override older approval for same HEAD, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
