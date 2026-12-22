package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

const renameOld, renameNew, renamePane = "worker-codex-cedar", "worker-codex-maple", "w9:p2"

func roleRenameFixture(t *testing.T, status string) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	storetest.Exec(t, h.storeRoot(),
		`INSERT INTO roles(role,tier,machine,state,created_at,updated_at) VALUES('meta','meta','local','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,state,created_at,updated_at) VALUES('worker-codex-cedar','meta','worker','local','w9:p2','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)
	h.answer(fmt.Sprintf(`{"result":{"agents":[{"name":%q,"agent":"codex","pane_id":%q,"agent_status":%q}]}}`, renameOld, renamePane, status), nil)
	return h
}

func assertRenameRefused(t *testing.T, h *harness, new string, exit int) {
	t.Helper()
	if code := h.run("role", "rename", renameOld, new); code != exit || strings.Contains(strings.Join(h.commands(), "\n"), "agent rename") {
		t.Fatalf("rename to %q exit=%d calls=%v stderr=%q", new, code, h.commands(), h.stderr.String())
	}
}

func TestRoleRenamePersistsApplyingBeforeHerdrAndSendsSilentNote(t *testing.T) {
	h := roleRenameFixture(t, "idle")
	applyingSeen := false
	list := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) == 4 && args[0] == "agent" && args[1] == "rename" && args[3] == renameNew {
			rows := storetest.Rows(t, h.storeRoot(), `SELECT state FROM role_renames WHERE old_role='worker-codex-cedar' AND new_role='worker-codex-maple'`)
			applyingSeen = len(rows) == 1 && rows[0] == "applying"
		}
		return list(name, args)
	}
	if code := h.run("role", "rename", renameOld, renameNew); code != ExitOK {
		t.Fatalf("rename exit=%d stderr=%q", code, h.stderr.String())
	}
	if !applyingSeen {
		t.Fatal("herdr rename ran before the applying row was stored")
	}
	if got := h.rows(`SELECT role FROM roles WHERE role='worker-codex-maple'`); len(got) != 1 {
		t.Fatalf("renamed role rows = %v", got)
	}
	if got := h.rows(`SELECT state FROM role_renames WHERE old_role='worker-codex-cedar'`); len(got) != 1 || got[0] != "applied" {
		t.Fatalf("rename state = %v", got)
	}
	if got := h.rows(`SELECT sender,recipient,kind,wakes,body FROM messages`); len(got) != 1 || !strings.Contains(got[0], "|worker-codex-maple|note|0|") {
		t.Fatalf("rename note = %v", got)
	}
}

func TestRoleRenameRefusesBusyAndOpenHandoffWithoutRenaming(t *testing.T) {
	for _, status := range []string{"working", "blocked"} {
		assertRenameRefused(t, roleRenameFixture(t, status), renameNew, ExitTempFail)
	}
	h := roleRenameFixture(t, "idle")
	storetest.Exec(t, h.storeRoot(), `INSERT INTO handoffs(handoff_id,role,target_kind,state,created_at,updated_at) VALUES('handoff-cedar','worker-codex-cedar','claude','preparing','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)
	assertRenameRefused(t, h, renameNew, ExitRefused)
}

func TestRoleRenameRequiresAValidUnusedName(t *testing.T) {
	for _, tc := range []struct{ name, liveName string }{{"BadName", ""}, {renameNew, renameNew}} {
		h := roleRenameFixture(t, "idle")
		if tc.liveName != "" {
			h.answer(fmt.Sprintf(`{"result":{"agents":[{"name":%q,"agent":"codex","pane_id":%q,"agent_status":"idle"},{"name":%q,"agent":"codex","pane_id":"w9:p3","agent_status":"idle"}]}}`, renameOld, renamePane, tc.liveName), nil)
		}
		assertRenameRefused(t, h, tc.name, ExitRefused)
	}
}

func TestRoleRenameReusesInactiveTargetsAndRefusesActiveTarget(t *testing.T) {
	for _, state := range []string{"closed", "collected", "active"} {
		t.Run(state, func(t *testing.T) {
			h := roleRenameFixture(t, "idle")
			storetest.Exec(t, h.storeRoot(), `INSERT INTO roles(role,parent_role,tier,machine,state,created_at,updated_at) VALUES('worker-codex-maple','meta','worker','local','`+state+`','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)
			if state == "active" {
				assertRenameRefused(t, h, renameNew, ExitRefused)
				return
			}
			if code := h.run("role", "rename", renameOld, renameNew); code != ExitOK {
				t.Fatalf("rename %s target exit=%d stderr=%q", state, code, h.stderr.String())
			}
			if got := h.rows(`SELECT state FROM roles WHERE role='worker-codex-maple'`); len(got) != 1 || got[0] != "active" {
				t.Fatalf("reused role state: %v", got)
			}
		})
	}
}

func TestRoleRenameRollsHerdrBackWhenStoreMoveFails(t *testing.T) {
	h := roleRenameFixture(t, "idle")
	storetest.Exec(t, h.storeRoot(), `CREATE TRIGGER reject_role_move BEFORE UPDATE OF role ON roles WHEN NEW.role='worker-codex-maple' BEGIN SELECT RAISE(ABORT,'fixture failure'); END`)
	var names []string
	list := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) == 4 && args[0] == "agent" && args[1] == "rename" {
			names = append(names, args[3])
		}
		return list(name, args)
	}
	code := h.run("role", "rename", renameOld, renameNew)
	if code != ExitTempFail || len(names) != 2 || names[0] != renameNew || names[1] != renameOld {
		t.Fatalf("rollback exit=%d rename calls=%v stderr=%q", code, names, h.stderr.String())
	}
	if got := h.rows(`SELECT state FROM role_renames WHERE old_role='worker-codex-cedar'`); len(got) != 1 || got[0] != "aborted" {
		t.Fatalf("rename state = %v", got)
	}
}

func TestRoleRenameSyncsDedicatedLinkedWorktreeWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name      string
		shared    bool
		wantLabel string
	}{
		{"dedicated linked worktree synced", false, renameNew},
		{"shared workspace untouched", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := roleRenameFixture(t, "idle")
			storetest.Exec(t, h.storeRoot(), `UPDATE roles SET workspace_id='w9', worktree_path='/tmp/wt-cedar' WHERE role='worker-codex-cedar'`)
			if tc.shared {
				storetest.Exec(t, h.storeRoot(), `INSERT INTO roles(role,parent_role,tier,machine,pane_id,workspace_id,state,created_at,updated_at) VALUES('worker-codex-pine','meta','worker','local','w9:p4','w9','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)
			}
			var wsRenames [][]string
			h.runner.Handle = func(_ string, args []string) ([]byte, error) {
				switch args[0] + " " + args[1] {
				case "agent list":
					return []byte(`{"result":{"agents":[{"name":"worker-codex-cedar","agent":"codex","pane_id":"w9:p2","workspace_id":"w9","agent_status":"idle"}]}}`), nil
				case "workspace list":
					return []byte(`{"result":{"workspaces":[{"workspace_id":"w9","label":"worker-codex-cedar","worktree":{"checkout_path":"/tmp/wt-cedar","repo_root":"/tmp/repo","is_linked_worktree":true}}]}}`), nil
				case "workspace rename":
					wsRenames = append(wsRenames, append([]string(nil), args...))
					return []byte(`{"result":{"ok":true}}`), nil
				default:
					return []byte(`{"result":{"ok":true}}`), nil
				}
			}
			if code := h.run("role", "rename", renameOld, renameNew); code != ExitOK {
				t.Fatalf("rename exit=%d stderr=%q", code, h.stderr.String())
			}
			if tc.wantLabel == "" {
				if len(wsRenames) != 0 {
					t.Fatalf("expected no workspace rename, got %v", wsRenames)
				}
				return
			}
			want := []string{"workspace", "rename", "w9", tc.wantLabel}
			if len(wsRenames) != 1 || !slices.Equal(wsRenames[0], want) {
				t.Fatalf("workspace renames = %v, want [%v]", wsRenames, want)
			}
		})
	}
}
