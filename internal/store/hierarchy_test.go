package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestRoleHierarchyD1OptionAAndCollect(t *testing.T) {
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
}
