package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestCaptureCandidatesLifecycleAndDedup(t *testing.T) {
	ctx := context.Background()
	root := evalTempDir(t)
	seed := store.Seed{Target: "mac", MachineID: "m1"}
	base := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)

	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}

	var id1, id2 string
	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		c1, created, err := tx.UpsertCaptureCandidate(store.CaptureCandidate{
			Role:       store.Meta,
			SourceSpan: "turn:10",
			Summary:    "TODO: follow up on VPN check",
		})
		if err != nil || !created {
			t.Fatalf("first insert failed: created=%v err=%v", created, err)
		}
		id1 = c1.CandidateID

		// Duplicate (role, source_span) returns existing row without creating another.
		c1Dup, created, err := tx.UpsertCaptureCandidate(store.CaptureCandidate{
			Role:       store.Meta,
			SourceSpan: "turn:10",
			Summary:    "TODO: follow up on VPN check",
		})
		if err != nil || created || c1Dup.CandidateID != id1 {
			t.Fatalf("expected dedup hit, got created=%v id=%s err=%v", created, c1Dup.CandidateID, err)
		}

		c2, created, err := tx.UpsertCaptureCandidate(store.CaptureCandidate{
			Role:       store.Meta,
			SourceSpan: "turn:12",
			Summary:    "Deferred question about backup retention",
		})
		if err != nil || !created {
			t.Fatalf("second insert failed: created=%v err=%v", created, err)
		}
		id2 = c2.CandidateID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		n, err := s.OpenCaptureCount(store.Meta)
		if err != nil || n != 2 {
			t.Fatalf("want 2 open candidates, got %d err=%v", n, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Dispose id1 via link and id2 via dismiss -> open count drops to 0.
	if err := store.Write(ctx, root, seed, base.Add(time.Minute), func(tx *store.Tx) error {
		if _, err := tx.LinkCaptureCandidate(id1, "task-123"); err != nil {
			return err
		}
		if _, err := tx.DismissCaptureCandidate(id2, "already answered in PR #25"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		n, err := s.OpenCaptureCount(store.Meta)
		if err != nil || n != 0 {
			t.Fatalf("want 0 open candidates after disposal, got %d err=%v", n, err)
		}
		all, err := s.ListCaptureCandidates(store.Meta, true, 10)
		if err != nil || len(all) != 2 {
			t.Fatalf("want 2 total candidates with includeDisposed, got %d err=%v", len(all), err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckApprovalByOperation(t *testing.T) {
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
			t.Fatalf("expected CodeApprovalRequired, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		_, err := tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "pr-25:merge",
			Kind:        store.DecisionApproval,
			Operation:   "merge",
			HeadSHA:     "aaaa1111",
			Answer:      "approved",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		if _, err := s.CheckApprovalByOperation("merge", "aaaa1111"); err != nil {
			t.Fatalf("expected approval OK for matching HEAD, got %v", err)
		}
		_, err := s.CheckApprovalByOperation("merge", "bbbb2222")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalStaleHead {
			t.Fatalf("expected CodeApprovalStaleHead for moved HEAD, got %v", err)
		}
		_, err = s.CheckApprovalByOperation("merge", "")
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
		_, err := tx.RecordDecision(store.DecisionRecord{
			DecisionKey: "pr-25:merge:revoked",
			Kind:        store.DecisionApproval,
			Operation:   "merge",
			HeadSHA:     "aaaa1111",
			Answer:      "rejected",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		_, err := s.CheckApprovalByOperation("merge", "aaaa1111")
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			t.Fatalf("newer denial must override older approval for same HEAD, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
