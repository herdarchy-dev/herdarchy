package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestHandoffStateMachine(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "state")
	seed := Seed{Target: "mac", MachineID: "mac"}
	t0 := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	if _, err := Init(ctx, root, seed, t0); err != nil {
		t.Fatal(err)
	}

	// Prepare handoff for meta -> codex.
	var h HandoffRecord
	if err := Write(ctx, root, seed, t0, func(tx *Tx) error {
		var err error
		h, err = tx.PrepareHandoff("hf-1", Meta, "w1:p1", "codex", "/tmp/hf-1.json")
		return err
	}); err != nil {
		t.Fatalf("PrepareHandoff: %v", err)
	}
	if h.State != HandoffPreparing {
		t.Fatalf("state = %q, want preparing", h.State)
	}

	// Second concurrent handoff for meta is refused with CodeHandoffInvalid (not CodeCorrupt).
	err = Write(ctx, root, seed, t0.Add(time.Second), func(tx *Tx) error {
		_, err := tx.PrepareHandoff("hf-2", Meta, "w1:p1", "agy", "/tmp/hf-2.json")
		return err
	})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeHandoffInvalid {
		t.Fatalf("duplicate open handoff err = %v, want CodeHandoffInvalid", err)
	}

	// Commit before staging is refused.
	err = Write(ctx, root, seed, t0.Add(2*time.Second), func(tx *Tx) error {
		_, err := tx.CommitHandoff("hf-1", "w1:t2", "w1", "")
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeHandoffInvalid {
		t.Fatalf("commit before stage err = %v, want CodeHandoffInvalid", err)
	}

	// Staging with same pane as outgoing is refused.
	err = Write(ctx, root, seed, t0.Add(3*time.Second), func(tx *Tx) error {
		_, err := tx.StageHandoff("hf-1", "w1:p1")
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeHandoffInvalid {
		t.Fatalf("stage same pane err = %v, want CodeHandoffInvalid", err)
	}

	// Seed a role_turns row for meta to verify CommitHandoff clears stale turn tracking.
	if err := Write(ctx, root, seed, t0.Add(3*time.Second+500*time.Millisecond), func(tx *Tx) error {
		return tx.SetTurn(Meta, RoleTurn{Session: "sess-old", Turn: TurnBusy})
	}); err != nil {
		t.Fatalf("seed role_turns: %v", err)
	}

	// Stage replacement pane w1:p2, then verify a second concurrent handoff for lead-a cannot also stage w1:p2!
	if err := Write(ctx, root, seed, t0.Add(4*time.Second), func(tx *Tx) error {
		st, err := tx.StageHandoff("hf-1", "w1:p2")
		if err != nil || st.State != HandoffStaged || st.ToPaneID != "w1:p2" {
			t.Fatalf("StageHandoff = (%+v, %v)", st, err)
		}
		if _, err := tx.PrepareHandoff("hf-lead", "lead-a", "w1:p5", "codex", "/tmp/hf-lead.json"); err != nil {
			t.Fatalf("prepare lead-a: %v", err)
		}
		if _, err := tx.StageHandoff("hf-lead", "w1:p2"); !errors.As(err, &se) || se.Code != CodeHandoffInvalid {
			t.Fatalf("stage duplicate pane by lead-a err = %v, want CodeHandoffInvalid", err)
		}
		cm, err := tx.CommitHandoff("hf-1", "w1:t2", "w1", "sess-new")
		if err != nil || cm.State != HandoffCommitted {
			t.Fatalf("CommitHandoff = (%+v, %v)", cm, err)
		}
		role, ok, err := tx.Role(Meta)
		if err != nil || !ok || role.PaneID != "w1:p2" || role.AgentKind != "codex" || role.Tier != TierMeta {
			t.Fatalf("rebound meta role = (%+v, %v, %v)", role, ok, err)
		}
		// The outgoing session's turn row is removed.
		var turnCount int
		if err := tx.tx.QueryRowContext(tx.ctx, `SELECT count(*) FROM role_turns WHERE role = ?`, Meta).Scan(&turnCount); err != nil {
			t.Fatal(err)
		}
		if turnCount != 0 {
			t.Fatalf("role_turns count for meta = %d, want 0", turnCount)
		}
		// Now that meta owns active pane w1:p2, lead-a still cannot stage w1:p2.
		if _, err := tx.StageHandoff("hf-lead", "w1:p2"); !errors.As(err, &se) || se.Code != CodeHandoffInvalid {
			t.Fatalf("stage active role's pane err = %v, want CodeHandoffInvalid", err)
		}
		// Stage lead-a on w1:p6 then abort -> lead-a remains absent from roles.
		if _, err := tx.StageHandoff("hf-lead", "w1:p6"); err != nil {
			t.Fatalf("stage lead-a w1:p6: %v", err)
		}
		if ab, err := tx.AbortHandoff("hf-lead"); err != nil || ab.State != HandoffAborted {
			t.Fatalf("abort staged lead-a = (%+v, %v)", ab, err)
		}
		if _, ok, err := tx.Role("lead-a"); err != nil || ok {
			t.Fatalf("aborted staged handoff should not bind role, got ok=%v err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Aborting an already committed handoff is refused.
	err = Write(ctx, root, seed, t0.Add(5*time.Second), func(tx *Tx) error {
		_, err := tx.AbortHandoff("hf-1")
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeHandoffInvalid {
		t.Fatalf("abort committed err = %v, want CodeHandoffInvalid", err)
	}

	// Prepare and abort a second handoff cleanly.
	if err := Write(ctx, root, seed, t0.Add(6*time.Second), func(tx *Tx) error {
		if _, err := tx.PrepareHandoff("hf-3", Meta, "w1:p2", "claude", "/tmp/hf-3.json"); err != nil {
			return err
		}
		ab, err := tx.AbortHandoff("hf-3")
		if err != nil || ab.State != HandoffAborted {
			t.Fatalf("AbortHandoff = (%+v, %v)", ab, err)
		}
		open, err := tx.Handoffs(Meta, false)
		if err != nil || len(open) != 0 {
			t.Fatalf("open handoffs = %+v, %v", open, err)
		}
		all, err := tx.Handoffs(Meta, true)
		if err != nil || len(all) != 2 {
			t.Fatalf("all handoffs = %+v, %v (want 2)", all, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCommitHandoffKeepsIncomingSessionTurn(t *testing.T) {
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "state")
	seed := Seed{Target: "mac", MachineID: "mac"}
	t0 := time.Date(2026, 12, 19, 4, 0, 0, 0, time.UTC)
	if _, err := Init(ctx, root, seed, t0); err != nil {
		t.Fatal(err)
	}
	if err := Write(ctx, root, seed, t0, func(tx *Tx) error {
		if _, err := tx.PrepareHandoff("hf-1", Meta, "w1:p1", "codex", "/tmp/hf-1.json"); err != nil {
			return err
		}
		if _, err := tx.StageHandoff("hf-1", "w1:p2"); err != nil {
			return err
		}
		if err := tx.SetTurn(Meta, RoleTurn{Session: "sess-new", Turn: TurnBusy}); err != nil {
			return err
		}
		_, err := tx.CommitHandoff("hf-1", "w1:t2", "w1", "sess-new")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := Read(ctx, root, func(s *Snapshot) error {
		rt, err := s.Turn(Meta)
		if err != nil || rt.Session != "sess-new" || rt.Turn != TurnBusy {
			t.Fatalf("incoming turn = (%+v, %v), want kept", rt, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
