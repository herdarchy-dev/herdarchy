package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func closeNoticeHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.env = map[string]string{"HOME": h.home(), "HERDR_PANE_ID": "pane-meta"}
	return h
}

func seedCloseNoticeRole(t *testing.T, h *harness, surface string, collected bool, parents ...string) {
	t.Helper()
	seed := store.Seed{Target: "solo", MachineID: "local"}
	err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "pane-meta"}); err != nil {
			return err
		}
		parent := store.Meta
		if len(parents) > 0 {
			parent = parents[0]
		}
		if parent != store.Meta {
			for _, role := range []string{parent, "lead-other"} {
				if _, err := tx.RegisterRole(store.RoleRecord{Role: role, ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "pane-" + role, AgentKind: "codex"}); err != nil {
					return err
				}
			}
		}
		rec := store.RoleRecord{Role: "worker-fixture", ParentRole: parent, Tier: store.TierWorker, Machine: "local", PaneID: "pane-worker", AgentKind: "codex"}
		if surface == "tab" {
			rec.TabID = "tab-fixture"
		} else if surface == "worktree" || surface == "workspace" {
			rec.WorkspaceID, rec.WorktreePath, rec.RepoRoot = "workspace-fixture", closeNoticeWorktree(h), "/fixture/repository"
		}
		if _, err := tx.RegisterRole(rec); err != nil {
			return err
		}
		if collected {
			_, err := tx.CollectRole(rec.Role, false, true)
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// closeNoticeWorktree returns the checkout of worker-fixture, creating it.
func closeNoticeWorktree(h *harness) string {
	dir := filepath.Join(filepath.Dir(h.stateHome), "worktree")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		h.t.Fatal(err)
	}
	return dir
}

func setCloseNoticeRunner(h *harness, agents string, notificationErr error) {
	if agents == "" {
		agents = `{"result":{"agents":[]}}`
	}
	workspaceOpen := true
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if out, err, ok := (prFixture{branchMerged: true}).answer(name, args); ok {
			return out, err
		}
		if name == "git" {
			return nil, nil
		}
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected command")
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(agents), nil
		case "pane list":
			return []byte(`{"result":{"panes":[]}}`), nil
		case "workspace list":
			if workspaceOpen {
				return []byte(`{"result":{"type":"workspace_list","workspaces":[{"workspace_id":"workspace-fixture"}]}}`), nil
			}
			return []byte(`{"result":{"type":"workspace_list","workspaces":[]}}`), nil
		case "worktree remove", "workspace close":
			workspaceOpen = false
			return []byte(`{"result":{"type":"ok"}}`), nil
		case "notification show":
			return nil, notificationErr
		default:
			return []byte(`{"result":{"ok":true}}`), nil
		}
	}
}

func assertCloseNotice(t *testing.T, h *harness, source, surface, target, role, actor, reason string) {
	t.Helper()
	if surface == "worktree" {
		target = closeNoticeWorktree(h)
	}
	rows := storetest.Rows(t, h.storeRoot(), `SELECT sender || '|' || recipient || '|' || kind || '|' || wakes || '|' || body
		FROM messages WHERE sender='patrol' AND recipient='meta' AND kind='note'`)
	if len(rows) != 1 || !strings.HasPrefix(rows[0], "patrol|meta|note|0|") {
		t.Fatalf("non-waking patrol notes = %v, want one", rows)
	}
	body := strings.TrimPrefix(rows[0], "patrol|meta|note|0|")
	for _, part := range []string{"Closed " + surface + " " + target, "Reason: " + reason} {
		if !strings.Contains(body, part) {
			t.Errorf("note body %q lacks %q", body, part)
		}
	}
	if role != "" && !strings.Contains(body, "Role: "+role) || actor != "" && !strings.Contains(body, "Actor: "+actor) {
		t.Errorf("note body %q lacks role %q or actor %q", body, role, actor)
	}
	events := storetest.Rows(t, h.storeRoot(), `SELECT enforcer || '|' || role || '|' || decision || '|' || detail FROM enforcer_events WHERE enforcer='close_notice'`)
	if !slices.Equal(events, []string{"close_notice|" + role + "|ok|" + body}) {
		t.Fatalf("close_notice events = %v", events)
	}
	label := role
	if label == "" {
		label = surface
	}
	want := []string{"notification", "show", "--sound", "none", "--body", body, fmt.Sprintf("Herdarchy %s closed %s", source, label)}
	var got [][]string
	for _, c := range h.runner.Calls() {
		if c.Name == "herdr" && len(c.Args) >= 2 && c.Args[0] == "notification" && c.Args[1] == "show" {
			got = append(got, c.Args)
		}
	}
	if len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("notification calls = %v, want %v", got, want)
	}
}

func assertNoCloseNotice(t *testing.T, h *harness) {
	t.Helper()
	messages := storetest.Rows(t, h.storeRoot(), `SELECT message_id FROM messages WHERE sender='patrol' AND recipient='meta' AND kind='note'`)
	events := storetest.Rows(t, h.storeRoot(), `SELECT event_id FROM enforcer_events WHERE enforcer='close_notice'`)
	for _, c := range h.runner.Calls() {
		if c.Name == "herdr" && len(c.Args) >= 2 && c.Args[0] == "notification" && c.Args[1] == "show" {
			t.Fatalf("unexpected notification call %v", c.Args)
		}
	}
	if len(messages) != 0 || len(events) != 0 {
		t.Fatalf("unexpected notice rows: messages=%v events=%v", messages, events)
	}
}

func assertQuietParentLeadClose(t *testing.T, h *harness, reason string) {
	t.Helper()
	if messages := storetest.Rows(t, h.storeRoot(), `SELECT message_id FROM messages WHERE sender='patrol' AND recipient='meta' AND kind='note'`); len(messages) != 0 {
		t.Fatalf("parent Lead close sent Meta notes: %v", messages)
	}
	body := "Closed tab tab-fixture; Role: worker-fixture; Actor: lead-parent; Reason: " + reason
	events := storetest.Rows(t, h.storeRoot(), `SELECT enforcer || '|' || role || '|' || decision || '|' || detail FROM enforcer_events WHERE enforcer='close_notice'`)
	if !slices.Equal(events, []string{"close_notice|worker-fixture|ok|" + body}) {
		t.Fatalf("close_notice events = %v", events)
	}
	want := []string{"notification", "show", "--sound", "none", "--body", body, "Herdarchy worker collect closed worker-fixture"}
	var got [][]string
	for _, c := range h.runner.Calls() {
		if c.Name == "herdr" && len(c.Args) >= 2 && c.Args[0] == "notification" && c.Args[1] == "show" {
			got = append(got, c.Args)
		}
	}
	if len(got) != 1 || !slices.Equal(got[0], want) {
		t.Fatalf("notification calls = %v, want %v", got, want)
	}
}

func TestCleanupCloseNotices(t *testing.T) {
	for _, tc := range []struct {
		name, source, seedSurface, surface, target, role, reason string
		args                                                     []string
		agents                                                   string
		notificationErr                                          error
		collected, notify                                        bool
	}{
		{name: "tracked tab", source: "cleanup", seedSurface: "tab", surface: "tab", target: "tab-fixture", role: "worker-fixture", reason: "collected role still has open tab", args: []string{"cleanup", "--apply"}, collected: true, notify: true},
		{name: "tracked worktree", source: "cleanup", seedSurface: "worktree", surface: "worktree", role: "worker-fixture", reason: "collected role has clean worktree", args: []string{"cleanup", "--apply"}, collected: true, notify: true},
		{name: "auto cleanup", source: "auto-cleanup", seedSurface: "tab", surface: "tab", target: "tab-fixture", role: "worker-fixture", reason: "collected role still has open tab", args: []string{"mail", "sweep", "--auto-cleanup"}, collected: true, notify: true},
		{name: "dry run", seedSurface: "tab", args: []string{"cleanup", "--dry-run"}, collected: true},
		{name: "mark closed only", args: []string{"cleanup", "--apply"}, collected: true},
		{name: "untracked tab", source: "cleanup", surface: "tab", target: "tab-untracked", reason: "untracked done tab (pane-untracked) not in herdarchy store; pass --apply --include-untracked to close", args: []string{"cleanup", "--apply", "--include-untracked"}, agents: `{"result":{"agents":[{"agent":"codex","pane_id":"pane-untracked","tab_id":"tab-untracked","agent_status":"done"}]}}`, notify: true},
		{name: "failed toast", source: "cleanup", seedSurface: "tab", surface: "tab", target: "tab-fixture", role: "worker-fixture", reason: "collected role still has open tab", args: []string{"cleanup", "--apply"}, notificationErr: errors.New("notification failed"), collected: true, notify: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := closeNoticeHarness(t)
			seedCloseNoticeRole(t, h, tc.seedSurface, tc.collected)
			setCloseNoticeRunner(h, tc.agents, tc.notificationErr)
			if code := h.run(tc.args...); code != ExitOK {
				t.Fatalf("%v exit=%d stderr=%s", tc.args, code, h.stderr.String())
			}
			if tc.notify {
				actor := ""
				if tc.role != "" {
					actor = "meta"
				}
				assertCloseNotice(t, h, tc.source, tc.surface, tc.target, tc.role, actor, tc.reason)
			} else {
				assertNoCloseNotice(t, h)
			}
		})
	}
}

func TestWorkerCollectCloseNotices(t *testing.T) {
	for _, tc := range []struct {
		name, seedSurface, surface, target, reason string
		args                                       []string
		notificationErr                            error
		notify                                     bool
	}{
		{name: "tab", seedSurface: "tab", surface: "tab", target: "tab-fixture", reason: "collected worker; closed tab", args: []string{"worker", "collect", "worker-fixture"}, notify: true},
		{name: "worktree", seedSurface: "worktree", surface: "worktree", reason: "collected worker; removed clean worktree", args: []string{"worker", "collect", "worker-fixture"}, notify: true},
		{name: "workspace", seedSurface: "workspace", surface: "workspace", target: "workspace-fixture", reason: "collected worker; closed workspace", args: []string{"worker", "collect", "worker-fixture", "--close"}, notify: true},
		{name: "keep open", seedSurface: "tab", args: []string{"worker", "collect", "worker-fixture", "--keep-open"}},
		{name: "failed toast", seedSurface: "tab", surface: "tab", target: "tab-fixture", reason: "collected worker; closed tab", args: []string{"worker", "collect", "worker-fixture"}, notificationErr: errors.New("notification failed"), notify: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := closeNoticeHarness(t)
			seedCloseNoticeRole(t, h, tc.seedSurface, false)
			setCloseNoticeRunner(h, "", tc.notificationErr)
			if code := h.run(tc.args...); code != ExitOK {
				t.Fatalf("%v exit=%d stderr=%s", tc.args, code, h.stderr.String())
			}
			if tc.notify {
				assertCloseNotice(t, h, "worker collect", tc.surface, tc.target, "worker-fixture", "meta", tc.reason)
			} else {
				assertNoCloseNotice(t, h)
			}
		})
	}
}

func TestWorkerCollectParentLeadCloseOnlyNotifiesLocally(t *testing.T) {
	for _, tc := range []struct {
		name, actor, pane string
		metaNotice        bool
	}{
		{name: "parent Lead", actor: "lead-parent", pane: "pane-lead-parent"},
		{name: "another Lead", actor: "lead-other", pane: "pane-lead-other", metaNotice: true},
		{name: "Meta", actor: "meta", pane: "pane-meta", metaNotice: true},
		{name: "unknown actor", pane: "pane-operator", metaNotice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := closeNoticeHarness(t)
			seedCloseNoticeRole(t, h, "tab", false, "lead-parent")
			h.env["HERDR_PANE_ID"] = tc.pane
			setCloseNoticeRunner(h, "", nil)
			if code := h.run("worker", "collect", "worker-fixture"); code != ExitOK {
				t.Fatalf("worker collect exit=%d stderr=%s", code, h.stderr.String())
			}
			if tc.metaNotice {
				assertCloseNotice(t, h, "worker collect", "tab", "tab-fixture", "worker-fixture", tc.actor, "collected worker; closed tab")
			} else {
				assertQuietParentLeadClose(t, h, "collected worker; closed tab")
			}
		})
	}
}
