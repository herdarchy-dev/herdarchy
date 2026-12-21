package store_test

import (
	"context"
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
