package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestRoleHierarchyD1OptionAAndCollect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "state")
	seed := Seed{Target: "lab", MachineID: "local"}
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	if _, err := Init(ctx, root, seed, now); err != nil {
		t.Fatalf("Init: %v", err)
	}

	// Meta spawns lead-a, lead-a spawns worker-1 and sublead-1, sublead-1 spawns worker-2.
	if err := Write(ctx, root, seed, now, func(tx *Tx) error {
		if _, err := tx.RegisterRole(RoleRecord{
			Role: "lead-a", ParentRole: Meta, Tier: TierLead,
			PaneID: "w1:p2", TabID: "w1:t2", WorkspaceID: "w1", AgentKind: "claude",
		}); err != nil {
			return err
		}
		if _, err := tx.RegisterRole(RoleRecord{
			Role: "worker-1", ParentRole: "lead-a", Tier: TierWorker,
			PaneID: "w2:p1", TabID: "w2:t1", WorkspaceID: "w2",
			WorktreePath: "/repo/.wt/w1", RepoRoot: "/repo", AgentKind: "codex",
		}); err != nil {
			return err
		}
		if _, err := tx.RegisterRole(RoleRecord{
			Role: "sublead-1", ParentRole: "lead-a", Tier: TierLead,
			PaneID: "w1:p3", TabID: "w1:t3", WorkspaceID: "w1", AgentKind: "agy",
		}); err != nil {
			return err
		}
		if _, err := tx.RegisterRole(RoleRecord{
			Role: "worker-2", ParentRole: "sublead-1", Tier: TierWorker,
			PaneID: "w1:p4", TabID: "w1:t4", WorkspaceID: "w1", AgentKind: "claude",
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("RegisterRole chain: %v", err)
	}

	// D-1 Option A: worker-1 cannot spawn any child!
	err = Write(ctx, root, seed, now.Add(time.Second), func(tx *Tx) error {
		_, err := tx.RegisterRole(RoleRecord{
			Role: "rogue-child", ParentRole: "worker-1", Tier: TierWorker,
		})
		return err
	})
	var se *Error
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("worker spawn child err = %v, want CodeHierarchyRefused", err)
	}

	// Duplicate active role is refused.
	err = Write(ctx, root, seed, now.Add(2*time.Second), func(tx *Tx) error {
		_, err := tx.RegisterRole(RoleRecord{
			Role: "worker-1", ParentRole: "lead-a", Tier: TierWorker,
		})
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("duplicate active role err = %v, want CodeHierarchyRefused", err)
	}

	// Cannot collect sublead-1 while worker-2 is active.
	err = Write(ctx, root, seed, now.Add(3*time.Second), func(tx *Tx) error {
		_, err := tx.CollectRole("sublead-1", false, false)
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeRoleNotCollectable {
		t.Fatalf("collect parent with active child err = %v, want CodeRoleNotCollectable", err)
	}

	// Send an open ask to worker-2 -> cannot collect worker-2 until answered (unless --force).
	due := now.Add(30 * time.Minute)
	if err := Write(ctx, root, seed, now.Add(4*time.Second), func(tx *Tx) error {
		_, err := tx.Send(Message{
			From: "sublead-1", To: "worker-2", Kind: KindAsk, Body: "Check X", Due: &due,
		}, "test")
		return err
	}); err != nil {
		t.Fatalf("Send: %v", err)
	}
	err = Write(ctx, root, seed, now.Add(5*time.Second), func(tx *Tx) error {
		_, err := tx.CollectRole("worker-2", false, false)
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeRoleNotCollectable {
		t.Fatalf("collect with open ask err = %v, want CodeRoleNotCollectable", err)
	}

	// Force-collect worker-2, then normal-collect sublead-1 cleanly.
	if err := Write(ctx, root, seed, now.Add(6*time.Second), func(tx *Tx) error {
		r2, err := tx.CollectRole("worker-2", true, true)
		if err != nil || r2.State != RoleClosed {
			t.Fatalf("force collect worker-2 = %+v, %v", r2, err)
		}
		rs, err := tx.CollectRole("sublead-1", false, false)
		if err != nil || rs.State != RoleCollected {
			t.Fatalf("collect sublead-1 = %+v, %v", rs, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Cannot collect meta.
	err = Write(ctx, root, seed, now.Add(7*time.Second), func(tx *Tx) error {
		_, err := tx.CollectRole(Meta, false, true)
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("collect meta err = %v, want CodeHierarchyRefused", err)
	}

	// Cannot re-spawn a collected (not yet closed) role.
	err = Write(ctx, root, seed, now.Add(8*time.Second), func(tx *Tx) error {
		_, err := tx.RegisterRole(RoleRecord{Role: "sublead-1", ParentRole: "lead-a", Tier: TierLead})
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("respawn collected role err = %v, want CodeHierarchyRefused", err)
	}

	// Worker without a parent is refused.
	err = Write(ctx, root, seed, now.Add(9*time.Second), func(tx *Tx) error {
		_, err := tx.RegisterRole(RoleRecord{Role: "orphan-w", ParentRole: "", Tier: TierWorker})
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("orphan worker err = %v, want CodeHierarchyRefused", err)
	}

	// Re-spawning a closed role succeeds and updates created_at.
	later := now.Add(10 * time.Second)
	if err := Write(ctx, root, seed, later, func(tx *Tx) error {
		re, err := tx.RegisterRole(RoleRecord{
			Role: "worker-2", ParentRole: "lead-a", Tier: TierWorker, PaneID: "w1:p99", AgentKind: "codex",
		})
		if err != nil {
			return err
		}
		if re.State != RoleActive || re.CreatedAt != later.UTC().Format(time.RFC3339Nano) {
			t.Fatalf("respawned worker-2 = %+v", re)
		}
		return nil
	}); err != nil {
		t.Fatalf("respawn closed worker-2: %v", err)
	}

	// RebindRolePane reactivates a role and validates kind.
	if err := Write(ctx, root, seed, now.Add(11*time.Second), func(tx *Tx) error {
		if err := tx.RebindRolePane("sublead-1", "w1:p88", "w1:t88", "w1", "claude"); err != nil {
			return err
		}
		rec, ok, err := tx.Role("sublead-1")
		if err != nil || !ok || rec.State != RoleActive || rec.PaneID != "w1:p88" {
			t.Fatalf("rebound sublead-1 = (%+v, %v, %v)", rec, ok, err)
		}
		if err := tx.RebindRolePane("sublead-1", "w1:p89", "w1:t89", "w1", "badkind"); err == nil {
			t.Fatal("expected bad agent kind to fail")
		}
		return nil
	}); err != nil {
		t.Fatalf("RebindRolePane: %v", err)
	}

	// Cycle check: lead-a cannot be re-spawned under its own active descendant sublead-1.
	// First close worker-1 and worker-2, force-close lead-a? No, even while lead-a is active,
	// CanSpawn rejects self-spawn and ancestor-cycle cleanly.
	err = Read(ctx, root, func(s *Snapshot) error {
		return s.CanSpawn("sublead-1", "lead-a", TierLead)
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("cycle spawn err = %v, want CodeHierarchyRefused", err)
	}
}

func TestAdoptRoleEdgeCases(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "state")
	now := time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC)
	seed := Seed{Target: "mac", MachineID: "local"}
	if _, err := Init(ctx, root, seed, now); err != nil {
		t.Fatal(err)
	}

	// Adopting a worker with an untracked parent auto-seeds the parent lead with pane_id="".
	if err := Write(ctx, root, seed, now, func(tx *Tx) error {
		w, err := tx.AdoptRole(RoleRecord{
			Role: "w-1", ParentRole: "orch-lead", Tier: TierWorker, PaneID: "w1:p2", TabID: "w1:t2", AgentKind: "codex",
		})
		if err != nil || w.ParentRole != "orch-lead" {
			t.Fatalf("adopt w-1 = (%+v, %v)", w, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Cannot adopt the auto-seeded parent as a worker while it has active child w-1.
	var se *Error
	err = Write(ctx, root, seed, now.Add(time.Second), func(tx *Tx) error {
		_, err := tx.AdoptRole(RoleRecord{
			Role: "orch-lead", ParentRole: Meta, Tier: TierWorker, PaneID: "w1:p1", AgentKind: "claude",
		})
		return err
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("adopt parent as worker err = %v, want CodeHierarchyRefused", err)
	}

	// Adopting the auto-seeded parent as a root lead binds its pane cleanly!
	if err := Write(ctx, root, seed, now.Add(2*time.Second), func(tx *Tx) error {
		lead, err := tx.AdoptRole(RoleRecord{
			Role: "orch-lead", Tier: TierLead, PaneID: "w1:p1", TabID: "w1:t1", AgentKind: "claude",
		})
		if err != nil || lead.PaneID != "w1:p1" || lead.Tier != TierLead {
			t.Fatalf("adopt auto-seeded orch-lead = (%+v, %v)", lead, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Re-adopting on same pane with changed tier or changed parent is refused.
	err = Read(ctx, root, func(s *Snapshot) error {
		return s.CanAdopt(RoleRecord{Role: "w-1", ParentRole: Meta, Tier: TierWorker, PaneID: "w1:p2", AgentKind: "codex"})
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("re-adopt with changed parent err = %v, want CodeHierarchyRefused", err)
	}
	err = Read(ctx, root, func(s *Snapshot) error {
		return s.CanAdopt(RoleRecord{Role: "w-1", ParentRole: "orch-lead", Tier: TierLead, PaneID: "w1:p2", AgentKind: "codex"})
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("re-adopt with changed tier err = %v, want CodeHierarchyRefused", err)
	}

	// Collect (not closed) w-1: pane w1:p2 remains reserved and w-1 cannot be re-adopted while collected.
	if err := Write(ctx, root, seed, now.Add(3*time.Second), func(tx *Tx) error {
		_, err := tx.CollectRole("w-1", false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	err = Read(ctx, root, func(s *Snapshot) error {
		return s.CanAdopt(RoleRecord{Role: "w-new", ParentRole: "orch-lead", Tier: TierWorker, PaneID: "w1:p2", AgentKind: "codex"})
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("pane owned by collected role err = %v, want CodeHierarchyRefused", err)
	}
	err = Read(ctx, root, func(s *Snapshot) error {
		return s.CanAdopt(RoleRecord{Role: "w-1", ParentRole: "orch-lead", Tier: TierWorker, PaneID: "w1:p9", AgentKind: "codex"})
	})
	if !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
		t.Fatalf("re-adopt collected role err = %v, want CodeHierarchyRefused", err)
	}
}

func TestHasReceivedMessage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "state")
	now := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	seed := Seed{Target: "mac", MachineID: "local"}
	if _, err := Init(ctx, root, seed, now); err != nil {
		t.Fatal(err)
	}

	if err := Write(ctx, root, seed, now, func(tx *Tx) error {
		if _, err := tx.AdoptRole(RoleRecord{
			Role: "w-unmessaged", ParentRole: Meta, Tier: TierWorker, PaneID: "w1:p2", TabID: "w1:t2", AgentKind: "codex",
		}); err != nil {
			return err
		}
		if _, err := tx.RegisterRole(RoleRecord{
			Role: "w-ask", ParentRole: Meta, Tier: TierWorker, PaneID: "w1:p3", TabID: "w1:t3", AgentKind: "codex",
		}); err != nil {
			return err
		}
		_, err := tx.RegisterRole(RoleRecord{
			Role: "w-note", ParentRole: Meta, Tier: TierWorker, PaneID: "w1:p4", TabID: "w1:t4", AgentKind: "claude",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	check := func(role string, want bool) {
		t.Helper()
		var got bool
		if err := Read(ctx, root, func(s *Snapshot) error {
			var rerr error
			got, rerr = s.HasReceivedMessage(role)
			return rerr
		}); err != nil {
			t.Fatalf("HasReceivedMessage(%s): %v", role, err)
		}
		if got != want {
			t.Fatalf("HasReceivedMessage(%s) = %v, want %v", role, got, want)
		}
	}

	check("w-unmessaged", false)
	check("w-ask", false)
	check("w-note", false)

	due := now.Add(30 * time.Minute)
	var askID string
	if err := Write(ctx, root, seed, now.Add(time.Second), func(tx *Tx) error {
		m, err := tx.Send(Message{From: Meta, To: "w-ask", Kind: KindAsk, Body: "do work", Due: &due}, "test")
		if err != nil {
			return err
		}
		askID = m.ID
		_, err = tx.Send(Message{From: Meta, To: "w-note", Kind: KindNote, Body: "heads up"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	check("w-unmessaged", false)
	check("w-ask", true)
	check("w-note", true)

	// Closing/replying the ask keeps HasReceivedMessage true.
	if err := Write(ctx, root, seed, now.Add(2*time.Second), func(tx *Tx) error {
		_, err := tx.Reply("w-ask", askID, "done", "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("w-ask", true)
}

func TestMoveRoleAllowsLeadParentMetaWhenAbsent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "state")
	now := time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)
	seed := Seed{Target: "remote", MachineID: "remote"}
	if _, err := Init(ctx, root, seed, now); err != nil {
		t.Fatalf("Init: %v", err)
	}
	if err := Write(ctx, root, seed, now, func(tx *Tx) error {
		if _, err := tx.AdoptRole(RoleRecord{Role: "lead-remote", Tier: TierLead, Machine: "remote", PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude"}); err != nil {
			return err
		}
		_, err := tx.RegisterRole(RoleRecord{Role: "worker-codex-sub", ParentRole: "lead-remote", Tier: TierWorker, Machine: "remote", PaneID: "w2:p1", TabID: "w2:t1", WorkspaceID: "w2", AgentKind: "codex"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := Read(ctx, root, func(s *Snapshot) error {
		if err := s.ValidateRoleParent("lead-remote", Meta); err != nil {
			return err
		}
		var se *Error
		if err := s.ValidateRoleParent("worker-codex-sub", Meta); !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
			t.Fatalf("worker parent meta err = %v, want %s", err, CodeHierarchyRefused)
		}
		se = nil
		if err := s.ValidateRoleParent("lead-remote", "lead-missing"); !errors.As(err, &se) || se.Code != CodeHierarchyRefused {
			t.Fatalf("lead missing non-meta parent err = %v, want %s", err, CodeHierarchyRefused)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := Write(ctx, root, seed, now.Add(time.Second), func(tx *Tx) error {
		moved, err := tx.MoveRole("lead-remote", "", "", "", Meta)
		if err != nil {
			return err
		}
		if moved.ParentRole != Meta {
			t.Fatalf("moved parent = %q, want %q", moved.ParentRole, Meta)
		}
		metaRec, ok, err := tx.Role(Meta)
		if err != nil || !ok || metaRec.Tier != TierMeta || metaRec.State != RoleActive {
			t.Fatalf("seeded meta = (%+v, %v, %v)", metaRec, ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
