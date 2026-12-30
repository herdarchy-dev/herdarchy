package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func evalTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "state")
}

func TestSyncPatrolNoticesDedupResolveRecurAndSkipMeta(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := evalTempDir(t)
	seed := store.Seed{Target: "mac", MachineID: "m1"}
	base := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)

	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}

	// Pass 1: two active issues + one about meta (must be skipped).
	var sent []store.Message
	err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		var serr error
		sent, serr = tx.SyncPatrolNotices("patrol:", []store.PatrolNoticeInput{
			{
				EpisodeKey: "patrol:local:w-1:p1/blocked",
				Machine:    "local",
				Kind:       "blocked",
				Subject:    "w-1",
				Body:       "[local] w-1 blocked waiting for approval",
			},
			{
				EpisodeKey: "patrol:gpu-1:gpu-1/remote_unreachable",
				Machine:    "gpu-1",
				Kind:       "remote_unreachable",
				Subject:    "gpu-1",
				Body:       "[gpu-1] SSH unreachable: connection timed out",
			},
			{
				EpisodeKey: "patrol:local:meta:p0/blocked",
				Machine:    "local",
				Kind:       "blocked",
				Subject:    store.Meta,
				Body:       "[local] meta blocked (must not wake meta)",
			},
		}, nil)
		return serr
	})
	if err != nil {
		t.Fatalf("pass 1: %v", err)
	}
	if len(sent) != 2 {
		t.Fatalf("pass 1 sent=%d, want 2", len(sent))
	}
	for _, m := range sent {
		if m.From != store.Patrol || m.To != store.Meta || m.Kind != store.KindNote || !m.Wakes {
			t.Fatalf("unexpected patrol message: %+v", m)
		}
	}

	// Pass 2: same issues still active -> 0 new messages.
	err = store.Write(ctx, root, seed, base.Add(2*time.Minute), func(tx *store.Tx) error {
		var serr error
		sent, serr = tx.SyncPatrolNotices("patrol:", []store.PatrolNoticeInput{
			{
				EpisodeKey: "patrol:local:w-1:p1/blocked",
				Machine:    "local",
				Kind:       "blocked",
				Subject:    "w-1",
				Body:       "[local] w-1 blocked waiting for approval",
			},
			{
				EpisodeKey: "patrol:gpu-1:gpu-1/remote_unreachable",
				Machine:    "gpu-1",
				Kind:       "remote_unreachable",
				Subject:    "gpu-1",
				Body:       "[gpu-1] SSH unreachable: connection timed out",
			},
		}, nil)
		return serr
	})
	if err != nil {
		t.Fatalf("pass 2: %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("pass 2 sent=%d, want 0 (already notified)", len(sent))
	}

	// Different prefix ("sweep:") must not resolve "patrol:" episodes.
	err = store.Write(ctx, root, seed, base.Add(3*time.Minute), func(tx *store.Tx) error {
		var serr error
		sent, serr = tx.SyncPatrolNotices("sweep:", []store.PatrolNoticeInput{
			{
				EpisodeKey: "sweep:msg-1/past_due",
				Machine:    "local",
				Kind:       "past_due",
				Subject:    "w-2",
				Body:       "w-2 past due",
			},
		}, nil)
		return serr
	})
	if err != nil {
		t.Fatalf("sweep pass: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("sweep pass sent=%d, want 1", len(sent))
	}

	// Pass 3: w-1 resolves (disappears from patrol active list), gpu-1 remains.
	err = store.Write(ctx, root, seed, base.Add(4*time.Minute), func(tx *store.Tx) error {
		var serr error
		sent, serr = tx.SyncPatrolNotices("patrol:", []store.PatrolNoticeInput{
			{
				EpisodeKey: "patrol:gpu-1:gpu-1/remote_unreachable",
				Machine:    "gpu-1",
				Kind:       "remote_unreachable",
				Subject:    "gpu-1",
				Body:       "[gpu-1] SSH unreachable: connection timed out",
			},
		}, nil)
		return serr
	})
	if err != nil {
		t.Fatalf("pass 3: %v", err)
	}
	if len(sent) != 0 {
		t.Fatalf("pass 3 sent=%d, want 0", len(sent))
	}

	// Pass 4: w-1 recurs -> notifies meta once again; gpu-1 still suppressed.
	err = store.Write(ctx, root, seed, base.Add(6*time.Minute), func(tx *store.Tx) error {
		var serr error
		sent, serr = tx.SyncPatrolNotices("patrol:", []store.PatrolNoticeInput{
			{
				EpisodeKey: "patrol:local:w-1:p1/blocked",
				Machine:    "local",
				Kind:       "blocked",
				Subject:    "w-1",
				Body:       "[local] w-1 blocked again",
			},
			{
				EpisodeKey: "patrol:gpu-1:gpu-1/remote_unreachable",
				Machine:    "gpu-1",
				Kind:       "remote_unreachable",
				Subject:    "gpu-1",
				Body:       "[gpu-1] SSH unreachable: connection timed out",
			},
		}, nil)
		return serr
	})
	if err != nil {
		t.Fatalf("pass 4: %v", err)
	}
	if len(sent) != 1 {
		t.Fatalf("pass 4 sent=%d, want 1 (w-1 recurred)", len(sent))
	}
	if sent[0].Body != "[local] w-1 blocked again" {
		t.Fatalf("unexpected recurrence body: %q", sent[0].Body)
	}
}

func TestPatrolSendGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := evalTempDir(t)
	seed := store.Seed{Target: "mac", MachineID: "m1"}
	base := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)

	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}

	// Non-patrol actor impersonating patrol must be refused.
	err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		_, err := tx.Send(store.Message{
			From:  store.Patrol,
			To:    store.Meta,
			Kind:  store.KindNote,
			Body:  "spoofed",
			Wakes: true,
		}, "worker-1")
		return err
	})
	var se *store.Error
	if !errors.As(err, &se) || se.Code != store.CodeMailRole {
		t.Fatalf("expected CodeMailRole for spoofed patrol actor, got %v", err)
	}

	// Patrol waking a non-meta role must be refused.
	err = store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		_, err := tx.Send(store.Message{
			From:  store.Patrol,
			To:    "worker-1",
			Kind:  store.KindNote,
			Body:  "bad recipient",
			Wakes: true,
		}, store.Patrol)
		return err
	})
	if !errors.As(err, &se) || se.Code != store.CodeMailRole {
		t.Fatalf("expected CodeMailRole for patrol->worker, got %v", err)
	}
	var note store.Message
	err = store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		var err error
		note, err = tx.Send(store.Message{
			From: store.Patrol, To: "worker-1", Kind: store.KindNote, Body: "quiet notice",
		}, store.Patrol)
		return err
	})
	if err != nil || note.To != "worker-1" || note.Wakes {
		t.Fatalf("patrol quiet notice = %+v, %v; want non-waking note to worker", note, err)
	}
}

func TestEnforcerEventsRecordAndQuery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := evalTempDir(t)
	seed := store.Seed{Target: "mac", MachineID: "m1"}
	base := time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC)

	if _, err := store.Init(ctx, root, seed, base); err != nil {
		t.Fatal(err)
	}

	if err := store.Write(ctx, root, seed, base, func(tx *store.Tx) error {
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "mail-hook-start",
			Host:     "codex",
			Role:     "w-1",
			Decision: "ok",
		})
		_, err = tx.RecordEnforcerEvent(store.EnforcerEvent{Enforcer: "mail_nudge", Role: "w-nudged"})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Write(ctx, root, seed, base.Add(10*time.Minute), func(tx *store.Tx) error {
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "mail-hook-stop",
			Host:     "claude",
			Role:     "w-2",
			Decision: "block",
			Detail:   "evidence_missing",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		all, err := s.EnforcerSeenRoles(time.Time{})
		if err != nil {
			return err
		}
		if len(all) != 2 || all["w-1"].IsZero() || all["w-2"].IsZero() || !all["w-nudged"].IsZero() {
			t.Fatalf("unexpected all seen roles: %+v", all)
		}

		recentRoles, err := s.EnforcerSeenRoles(base.Add(5 * time.Minute))
		if err != nil {
			return err
		}
		if len(recentRoles) != 1 || recentRoles["w-2"].IsZero() {
			t.Fatalf("unexpected recent seen roles: %+v", recentRoles)
		}

		evs, err := s.RecentEnforcerEvents(1)
		if err != nil {
			return err
		}
		if len(evs) != 1 || evs[0].Enforcer != "mail-hook-stop" || evs[0].Role != "w-2" {
			t.Fatalf("unexpected recent events: %+v", evs)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
