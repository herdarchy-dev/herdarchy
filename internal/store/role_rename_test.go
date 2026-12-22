package store_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func renameFixture(t *testing.T) (string, store.Seed, time.Time) {
	t.Helper()
	root, seed := storetest.Root(t), store.Seed{Target: "lab", MachineID: "local"}
	storetest.Init(t, root, seed)
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	ts := "2026-12-20T12:00:00Z"
	storetest.Exec(t, root,
		`INSERT INTO roles(role,tier,machine,state,created_at,updated_at) VALUES('meta','meta','local','active','`+ts+`','`+ts+`')`,
		`INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('old-spruce','meta','lead','local','active','`+ts+`','`+ts+`'),('child-spruce','old-spruce','worker','local','active','`+ts+`','`+ts+`'),('sender-spruce','meta','lead','local','active','`+ts+`','`+ts+`'),('dest-spruce','meta','lead','local','active','`+ts+`','`+ts+`')`,
		`INSERT INTO role_turns(role,session,turn,changed_at) VALUES('old-spruce','session-spruce','idle','`+ts+`')`)
	return root, seed, now
}

func TestRenameRoleMovesLiveRowsAndKeepsClosedHistory(t *testing.T) {
	ctx := context.Background()
	root, seed, now := renameFixture(t)
	storetest.Exec(t, root,
		`INSERT INTO messages(message_id,sender,recipient,kind,body,wakes,due,state,sent_at) VALUES('live-out','old-spruce','dest-spruce','ask','first',1,'2026-12-20T13:00:00Z','sent','2026-12-20T12:00:00Z'),('live-in','sender-spruce','old-spruce','ask','second',1,'2026-12-20T13:00:00Z','delivered','2026-12-20T12:00:00Z'),('closed-spruce','old-spruce','dest-spruce','ask','history',1,'2026-12-20T13:00:00Z','closed','2026-12-20T12:00:00Z')`,
		`INSERT INTO handoffs(handoff_id,role,target_kind,state,created_at,updated_at) VALUES('handoff-spruce','old-spruce','claude','preparing','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`,
		`INSERT INTO evidence(evidence_id,role,kind,status,created_at) VALUES('evidence-spruce','old-spruce','run','pass','2026-12-20T12:00:00Z')`,
		`INSERT INTO capture_candidates(candidate_id,role,summary,status,created_at,updated_at) VALUES('capture-spruce','old-spruce','saved','open','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`,
		`INSERT INTO enforcer_events(event_id,enforcer,role,decision,created_at) VALUES('event-spruce','test','old-spruce','ok','2026-12-20T12:00:00Z')`)
	if err := store.RenameRole(ctx, root, seed, now.Add(time.Minute), "old-spruce", "new-spruce"); err != nil {
		t.Fatal(err)
	}
	if got := storetest.Rows(t, root, `SELECT role,parent_role FROM roles WHERE role IN ('new-spruce','child-spruce') ORDER BY role`); len(got) != 2 || got[0] != "child-spruce|new-spruce" || got[1] != "new-spruce|meta" {
		t.Fatalf("roles: %v", got)
	}
	if got := storetest.Rows(t, root, `SELECT role,session FROM role_turns`); len(got) != 1 || got[0] != "new-spruce|session-spruce" {
		t.Fatalf("turns: %v", got)
	}
	if got := storetest.Rows(t, root, `SELECT body,sender,recipient,state FROM messages WHERE message_id IN ('live-out','live-in') ORDER BY body`); len(got) != 2 || got[0] != "first|new-spruce|dest-spruce|sent" || got[1] != "second|sender-spruce|new-spruce|delivered" {
		t.Fatalf("live messages: %v", got)
	}
	if got := storetest.Rows(t, root, `SELECT sender,recipient,state FROM messages WHERE message_id='closed-spruce'`); len(got) != 1 || got[0] != "old-spruce|dest-spruce|closed" {
		t.Fatalf("closed message: %v", got)
	}
	for _, q := range []string{
		`SELECT role FROM handoffs WHERE handoff_id='handoff-spruce'`,
		`SELECT role FROM evidence WHERE role='new-spruce'`,
		`SELECT role FROM capture_candidates WHERE candidate_id='capture-spruce'`,
	} {
		if got := storetest.Rows(t, root, q); len(got) != 1 || got[0] != "new-spruce" {
			t.Fatalf("%s: %v", q, got)
		}
	}
	if got := storetest.Rows(t, root, `SELECT role FROM enforcer_events`); len(got) != 1 || got[0] != "old-spruce" {
		t.Fatalf("events: %v", got)
	}
	if got := storetest.Rows(t, root, `SELECT state FROM role_renames`); len(got) != 1 || got[0] != "applied" {
		t.Fatalf("rename: %v", got)
	}
}

func TestRenameRoleReusesInactiveTargetsAndPreservesHistory(t *testing.T) {
	ctx := context.Background()
	for _, state := range []string{store.RoleClosed, store.RoleCollected} {
		for _, withChild := range []bool{false, true} {
			t.Run(state+"/child="+map[bool]string{false: "no", true: "yes"}[withChild], func(t *testing.T) {
				root, seed, now := renameFixture(t)
				storetest.Exec(t, root,
					`INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('new-spruce','meta','lead','local','`+state+`','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`,
					`INSERT INTO messages(message_id,sender,recipient,kind,body,wakes,due,state,sent_at) VALUES('history-new','new-spruce','dest-spruce','ask','kept',1,'2026-12-20T13:00:00Z','closed','2026-12-20T12:00:00Z')`,
					`INSERT INTO evidence(evidence_id,role,kind,status,summary,created_at) VALUES('history-new','new-spruce','run','pass','kept','2026-12-20T12:00:00Z')`,
					`INSERT INTO handoffs(handoff_id,role,target_kind,state,created_at,updated_at) VALUES('history-new','new-spruce','claude','committed','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`,
					`INSERT INTO role_renames(old_role,new_role,state,created_at,updated_at) VALUES('new-spruce','prior-spruce','aborted','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`,
					`INSERT INTO role_turns(role,session,turn,changed_at) VALUES('new-spruce','stale-session','busy','2026-12-20T12:00:00Z')`,
					`INSERT INTO capture_candidates(candidate_id,role,source_span,summary,status,created_at,updated_at) VALUES('candidate-target','new-spruce','span-dup','kept','open','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z'),('candidate-old-dup','old-spruce','span-dup','duplicate','open','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z'),('candidate-old','old-spruce','span-old','moved','open','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
				if withChild {
					storetest.Exec(t, root, `INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('child-new','new-spruce','worker','local','closed','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
				}
				if err := store.RenameRole(ctx, root, seed, now.Add(time.Minute), "old-spruce", "new-spruce"); err != nil {
					t.Fatal(err)
				}
				if got := storetest.Rows(t, root, `SELECT state FROM roles WHERE role='new-spruce'`); len(got) != 1 || got[0] != store.RoleActive {
					t.Fatalf("target role: %v", got)
				}
				if got := storetest.Rows(t, root, `SELECT sender,recipient,body,state FROM messages WHERE message_id='history-new'`); len(got) != 1 || got[0] != "new-spruce|dest-spruce|kept|closed" {
					t.Fatalf("target message: %v", got)
				}
				if got := storetest.Rows(t, root, `SELECT role,summary FROM evidence WHERE evidence_id='history-new'`); len(got) != 1 || got[0] != "new-spruce|kept" {
					t.Fatalf("target evidence: %v", got)
				}
				if got := storetest.Rows(t, root, `SELECT role,state,updated_at FROM handoffs WHERE handoff_id='history-new'`); len(got) != 1 || got[0] != "new-spruce|committed|2026-12-20T12:00:00Z" {
					t.Fatalf("target handoff: %v", got)
				}
				if got := storetest.Rows(t, root, `SELECT old_role,new_role,state FROM role_renames WHERE old_role='new-spruce'`); len(got) != 1 || got[0] != "new-spruce|prior-spruce|aborted" {
					t.Fatalf("target rename history: %v", got)
				}
				if got := storetest.Rows(t, root, `SELECT session FROM role_turns WHERE role='new-spruce'`); len(got) != 1 || got[0] != "session-spruce" {
					t.Fatalf("role turns: %v", got)
				}
				if got := storetest.Rows(t, root, `SELECT role,source_span FROM capture_candidates WHERE role='new-spruce' ORDER BY candidate_id`); len(got) != 2 || got[0] != "new-spruce|span-old" || got[1] != "new-spruce|span-dup" {
					t.Fatalf("capture candidates: %v", got)
				}
				if withChild {
					if got := storetest.Rows(t, root, `SELECT parent_role,state FROM roles WHERE role='child-new'`); len(got) != 1 || got[0] != "new-spruce|closed" {
						t.Fatalf("historical child: %v", got)
					}
				}
				if got := storetest.Rows(t, root, `PRAGMA foreign_key_check`); len(got) != 0 {
					t.Fatalf("foreign key check: %v", got)
				}
			})
		}
	}
}

func TestRenameRoleRefusesUnsafeTargetsBeforeCallback(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(*testing.T, string)
	}{
		{"active", func(t *testing.T, root string) {
			storetest.Exec(t, root, `INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('new-spruce','meta','lead','local','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
		}},
		{"active child", func(t *testing.T, root string) {
			storetest.Exec(t, root, `INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('new-spruce','meta','lead','local','closed','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z'),('child-new','new-spruce','worker','local','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
		}},
		{"open handoff", func(t *testing.T, root string) {
			storetest.Exec(t, root,
				`INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('new-spruce','meta','lead','local','collected','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`,
				`INSERT INTO handoffs(handoff_id,role,target_kind,state,created_at,updated_at) VALUES('open-new','new-spruce','claude','preparing','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
		}},
		{"old alias", func(t *testing.T, root string) {
			storetest.Exec(t, root, `INSERT INTO role_renames(old_role,new_role,state,created_at,updated_at) VALUES('old-spruce','prior-spruce','applied','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
		}},
		{"target old alias", func(t *testing.T, root string) {
			storetest.Exec(t, root, `INSERT INTO role_renames(old_role,new_role,state,created_at,updated_at) VALUES('new-spruce','prior-spruce','applying','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
		}},
		{"target new alias", func(t *testing.T, root string) {
			storetest.Exec(t, root, `INSERT INTO role_renames(old_role,new_role,state,created_at,updated_at) VALUES('prior-spruce','new-spruce','applied','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, seed, now := renameFixture(t)
			tc.setup(t, root)
			called := false
			err := store.RenameRole(context.Background(), root, seed, now, "old-spruce", "new-spruce", func() error { called = true; return nil })
			var se *store.Error
			if !errors.As(err, &se) || se.Code != store.CodeHierarchyRefused || called {
				t.Fatalf("RenameRole error=%v callback=%v", err, called)
			}
		})
	}
}

func TestRenameRoleRechecksTargetBeforeMoving(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(map[bool]string{false: "active", true: "active child"}[child], func(t *testing.T) {
			root, seed, now := renameFixture(t)
			storetest.Exec(t, root, `INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('new-spruce','meta','lead','local','closed','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
			err := store.RenameRole(context.Background(), root, seed, now, "old-spruce", "new-spruce", func() error {
				if child {
					storetest.Exec(t, root, `INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('child-new','new-spruce','worker','local','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
				} else {
					storetest.Exec(t, root, `UPDATE roles SET state='active' WHERE role='new-spruce'`)
				}
				return nil
			})
			var se *store.Error
			if !errors.As(err, &se) || se.Code != store.CodeHierarchyRefused {
				t.Fatalf("RenameRole error=%v", err)
			}
		})
	}
}

func TestRenameRoleFailureRollsBackAndAborts(t *testing.T) {
	ctx := context.Background()
	root, seed, now := renameFixture(t)
	storetest.Exec(t, root,
		`INSERT INTO evidence(evidence_id,role,kind,status,created_at) VALUES('evidence-spruce','old-spruce','run','pass','2026-12-20T12:00:00Z')`,
		`INSERT INTO capture_candidates(candidate_id,role,summary,status,created_at,updated_at) VALUES('capture-spruce','old-spruce','saved','open','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`,
		`CREATE TRIGGER reject_capture_update BEFORE UPDATE OF role ON capture_candidates BEGIN SELECT RAISE(ABORT,'fixture failure'); END`)
	err := store.RenameRole(ctx, root, seed, now.Add(time.Minute), "old-spruce", "new-spruce")
	if err == nil {
		t.Fatal("RenameRole succeeded despite a failing row update")
	}
	if got := storetest.Rows(t, root, `SELECT role FROM roles WHERE role='old-spruce'`); len(got) != 1 {
		t.Fatalf("role update escaped rollback: %v", got)
	}
	if got := storetest.Rows(t, root, `SELECT role FROM evidence`); len(got) != 1 || got[0] != "old-spruce" {
		t.Fatalf("evidence update escaped rollback: %v", got)
	}
	if got := storetest.Rows(t, root, `SELECT state FROM role_renames`); len(got) != 1 || got[0] != "aborted" {
		t.Fatalf("rename state: %v", got)
	}
}

func TestMessageRenameTriggerRequiresApplyingRename(t *testing.T) {
	root, _, _ := renameFixture(t)
	if got := storetest.Rows(t, root, `SELECT count(*) FROM role_renames WHERE state='applying'`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("applying rows: %v", got)
	}
	storetest.Exec(t, root, `INSERT INTO messages(message_id,sender,recipient,kind,body,wakes,due,state,sent_at) VALUES('message-spruce','sender-spruce','dest-spruce','ask','body',1,'2026-12-20T13:00:00Z','sent','2026-12-20T12:00:00Z')`)
	for _, q := range []string{
		`UPDATE messages SET sender='new-spruce' WHERE message_id='message-spruce'`,
		`UPDATE messages SET recipient='new-spruce' WHERE message_id='message-spruce'`,
	} {
		if err := storetest.TryExec(root, q); err == nil {
			t.Fatalf("trigger allowed %s without applying row", q)
		}
	}
}

func TestSendToRenamedRoleUsesAliasAndNotifiesSender(t *testing.T) {
	ctx := context.Background()
	root, seed, now := renameFixture(t)
	if err := store.RenameRole(ctx, root, seed, now, "old-spruce", "new-spruce"); err != nil {
		t.Fatal(err)
	}
	due := now.Add(time.Hour)
	if err := store.Write(ctx, root, seed, now.Add(time.Minute), func(tx *store.Tx) error {
		m, err := tx.Send(store.Message{From: "sender-spruce", To: "old-spruce", Kind: store.KindAsk, Body: "hello", Due: &due}, "test")
		if err != nil {
			return err
		}
		if m.To != "new-spruce" {
			t.Fatalf("sent to %q, want new-spruce", m.To)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := storetest.Rows(t, root, `SELECT recipient FROM messages WHERE body='hello'`); len(got) != 1 || got[0] != "new-spruce" {
		t.Fatalf("delivered message: %v", got)
	}
	if got := storetest.Rows(t, root, `SELECT sender,recipient,body FROM messages WHERE kind='note' AND recipient='sender-spruce'`); len(got) != 1 || got[0] != "new-spruce|sender-spruce|redirected to new-spruce" {
		t.Fatalf("sender note: %v", got)
	}
	if err := store.Write(ctx, root, seed, now.Add(2*time.Minute), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{Role: "old-spruce", ParentRole: store.Meta, Tier: store.TierLead})
		return err
	}); err == nil {
		t.Fatal("registered a role under an active alias")
	}
}

func TestRenameRoleSupportsRoundTripsAndFlattensAliases(t *testing.T) {
	for _, steps := range [][]string{
		{"old-spruce", "new-spruce", "old-spruce"},
		{"old-spruce", "new-spruce", "final-spruce", "old-spruce"},
		{"old-spruce", "new-spruce", "final-spruce", "new-spruce"},
	} {
		t.Run(strings.Join(steps, "-to-"), func(t *testing.T) {
			ctx := context.Background()
			root, seed, now := renameFixture(t)
			seen := map[string]bool{}
			for i := 0; i+1 < len(steps); i++ {
				seen[steps[i]] = true
				if err := store.RenameRole(ctx, root, seed, now.Add(time.Duration(i)*time.Minute), steps[i], steps[i+1]); err != nil {
					t.Fatalf("rename %s -> %s: %v", steps[i], steps[i+1], err)
				}
			}
			current := steps[len(steps)-1]
			seen[current] = true
			for _, name := range sortedNames(seen) {
				due := now.Add(time.Hour)
				if err := store.Write(ctx, root, seed, now.Add(10*time.Minute), func(tx *store.Tx) error {
					m, err := tx.Send(store.Message{From: "sender-spruce", To: name, Kind: store.KindAsk,
						Body: "round-trip-" + name, Due: &due}, "test")
					if err == nil && m.To != current {
						t.Errorf("Send to %q redirected to %q, want %q", name, m.To, current)
					}
					return err
				}); err != nil {
					t.Fatalf("Send to %q: %v", name, err)
				}
			}
			if got := storetest.Rows(t, root, `SELECT count(*) FROM role_renames a JOIN role_renames b ON a.new_role=b.old_role WHERE a.state='applied' AND b.state='applied'`); len(got) != 1 || got[0] != "0" {
				t.Fatalf("alias cycle edges: %v", got)
			}
			if got := storetest.Rows(t, root, `SELECT count(*) FROM role_renames WHERE state='applied' AND new_role<>?`, current); len(got) != 1 || got[0] != "0" {
				t.Fatalf("aliases do not point to current %q: %v", current, got)
			}
		})
	}
}

func TestRenameRoleRefusesAliasForAnotherLiveRole(t *testing.T) {
	ctx := context.Background()
	root, seed, now := renameFixture(t)
	storetest.Exec(t, root, `INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('other-spruce','meta','worker','local','active','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
	if err := store.RenameRole(ctx, root, seed, now, "other-spruce", "third-spruce"); err != nil {
		t.Fatal(err)
	}
	err := store.RenameRole(ctx, root, seed, now.Add(time.Minute), "old-spruce", "other-spruce")
	var se *store.Error
	if !errors.As(err, &se) || se.Code != store.CodeHierarchyRefused {
		t.Fatalf("rename to another role's alias error = %v", err)
	}
}

func sortedNames(names map[string]bool) []string {
	out := make([]string, 0, len(names))
	for name := range names {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

func TestRenameRoleRefusesInactiveTargetsWithUnrelatedAliases(t *testing.T) {
	for _, state := range []string{store.RoleClosed, store.RoleCollected} {
		for _, aliasDirection := range []string{"old", "new"} {
			t.Run(state+"/alias="+aliasDirection, func(t *testing.T) {
				root, seed, now := renameFixture(t)
				storetest.Exec(t, root,
					`INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('new-spruce','meta','lead','local','`+state+`','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
				if aliasDirection == "old" {
					storetest.Exec(t, root, `INSERT INTO role_renames(old_role,new_role,state,created_at,updated_at) VALUES('new-spruce','prior-spruce','applied','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
				} else {
					storetest.Exec(t, root, `INSERT INTO role_renames(old_role,new_role,state,created_at,updated_at) VALUES('prior-spruce','new-spruce','applied','2026-12-20T12:00:00Z','2026-12-20T12:00:00Z')`)
				}
				err := store.RenameRole(context.Background(), root, seed, now, "old-spruce", "new-spruce")
				var se *store.Error
				if !errors.As(err, &se) || se.Code != store.CodeHierarchyRefused {
					t.Fatalf("RenameRole error = %v, want hierarchy_refused", err)
				}
				if got := storetest.Rows(t, root, `SELECT state FROM roles WHERE role='new-spruce'`); len(got) != 1 || got[0] != state {
					t.Fatalf("inactive target changed: %v", got)
				}
			})
		}
	}
}
