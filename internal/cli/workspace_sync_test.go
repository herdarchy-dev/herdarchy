package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestConsultPaneDoesNotHideTrackedWorkspaceLabelMismatch(t *testing.T) {
	client := herdr.Client{Runner: &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"workspace", "list"}) {
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-linked","label":"old-label","worktree":{"checkout_path":"/worktree/sample","is_linked_worktree":true}}]}}`), nil
		}
		return nil, errors.New("unexpected command")
	}}}
	consult := indexConsultPanes(nil, []herdr.Pane{{
		PaneID: "w-linked:p2", TabID: "w-linked:t2", WorkspaceID: "w-linked",
		Tokens: map[string]string{consultToken: "1"},
	}})
	roles := []store.RoleRecord{{
		Role: "worker-codex-live", Tier: store.TierWorker, WorkspaceID: "w-linked",
		WorktreePath: "/worktree/sample",
	}}
	issues := workspaceAuditIssues(context.Background(), client, "local", nil, roles, consult)
	if len(issues) != 1 || issues[0].Kind != "workspace_label_mismatch" || issues[0].Subject != "worker-codex-live" {
		t.Fatalf("consult pane should suppress only orphan detection, not the unmarked role's label mismatch: %+v", issues)
	}
}

func TestWorkerAdoptSyncsDedicatedLinkedWorkspaceLabel(t *testing.T) {
	t.Parallel()

	runCase := func(t *testing.T, linked, shared, failList, failRename bool) [][]string {
		t.Helper()
		h := newHarness(t)
		h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
		h.config(soloConfig)
		h.init("solo")
		wtDir := realTempDir(t)
		repoDir := realTempDir(t)
		if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
			if _, err := tx.AdoptRole(store.RoleRecord{
				Role: "meta", Tier: store.TierMeta, Machine: "local",
				PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude",
			}); err != nil {
				return err
			}
			if shared {
				_, err := tx.AdoptRole(store.RoleRecord{
					Role: "worker-other", ParentRole: "meta", Tier: store.TierWorker, Machine: "local",
					PaneID: "w2:p9", TabID: "w2:t9", WorkspaceID: "w2", WorktreePath: wtDir, RepoRoot: repoDir, AgentKind: "codex",
				})
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		var renames [][]string
		h.runner.Handle = func(name string, args []string) ([]byte, error) {
			if name != "herdr" || len(args) < 2 {
				return nil, errors.New("unexpected command: " + name)
			}
			switch args[0] + " " + args[1] {
			case "agent list":
				return []byte(`{"result":{"agents":[{"name":"worker-demo","agent":"codex","pane_id":"w2:p1","tab_id":"w2:t1","workspace_id":"w2","cwd":"` + wtDir + `","agent_status":"idle"}]}}`), nil
			case "tab list":
				return []byte(`{"result":{"tabs":[{"tab_id":"w2:t1","workspace_id":"w2","label":"release-prep","number":1,"pane_count":1}]}}`), nil
			case "workspace list":
				if failList {
					return nil, errors.New("workspace list unavailable")
				}
				return json.Marshal(map[string]any{
					"result": map[string]any{
						"workspaces": []map[string]any{{
							"workspace_id": "w2",
							"label":        "custom-topic",
							"worktree": map[string]any{
								"checkout_path":      wtDir,
								"is_linked_worktree": linked,
								"repo_root":          repoDir,
							},
						}},
					},
				})
			case "workspace rename":
				renames = append(renames, append([]string(nil), args...))
				if failRename {
					return nil, errors.New("workspace rename unavailable")
				}
				return []byte(`{"result":{"ok":true}}`), nil
			default:
				return nil, errors.New("unexpected herdr command: " + args[0] + " " + args[1])
			}
		}
		code, doc := h.result("worker", "adopt", "worker-demo", "--as", "worker", "--parent", "meta", "--worktree", wtDir, "--repo", repoDir)
		if code != ExitOK || doc["outcome"] != "ok" {
			t.Fatalf("worker adopt failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
		}
		return renames
	}

	if got := runCase(t, true, false, false, false); len(got) != 1 || !slices.Equal(got[0], []string{"workspace", "rename", "w2", "worker-demo"}) {
		t.Fatalf("dedicated linked workspace renames = %v, want [[workspace rename w2 worker-demo]]", got)
	}
	if got := runCase(t, false, false, false, false); len(got) != 0 {
		t.Fatalf("main checkout workspace must not be renamed: %v", got)
	}
	if got := runCase(t, true, true, false, false); len(got) != 0 {
		t.Fatalf("shared linked workspace must not be renamed: %v", got)
	}
	if got := runCase(t, true, false, true, false); len(got) != 0 {
		t.Fatalf("workspace list failure must be non-fatal: %v", got)
	}
	if got := runCase(t, true, false, false, true); len(got) != 1 {
		t.Fatalf("expected rename attempt despite error: %v", got)
	}
}

func TestPatrolAuditsWorkspaceLabelMismatchAndOrphanWorktrees(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	cleanWT := realTempDir(t)
	dirtyWT := realTempDir(t)
	errWT := realTempDir(t)
	missingWT := filepath.Join(realTempDir(t), "does-not-exist")
	ownedByPathWT := realTempDir(t)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, rec := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude"},
			{Role: "worker-drift", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w2:p1", TabID: "w2:t1", WorkspaceID: "w2", WorktreePath: "/wt/drift", AgentKind: "codex"},
			{Role: "worker-ok", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w3:p1", TabID: "w3:t1", WorkspaceID: "w3", WorktreePath: "/wt/ok", AgentKind: "codex"},
			{Role: "worker-role-ws", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w7:p1", TabID: "w7:t1", WorkspaceID: "w7", WorktreePath: "/wt/owned-ws", AgentKind: "codex"},
			{Role: "worker-role-path", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w8:p1", TabID: "w8:t1", WorkspaceID: "w8-other", WorktreePath: ownedByPathWT, AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(rec); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	workspacesJSON, err := json.Marshal(map[string]any{"result": map[string]any{"workspaces": []map[string]any{
		{"workspace_id": "w1", "label": "demo-repo", "worktree": map[string]any{"checkout_path": "/repo", "is_linked_worktree": false}},
		{"workspace_id": "w2", "label": "stale-title", "worktree": map[string]any{"checkout_path": "/wt/drift", "is_linked_worktree": true}},
		{"workspace_id": "w3", "label": "worker-ok", "worktree": map[string]any{"checkout_path": "/wt/ok", "is_linked_worktree": true}},
		{"workspace_id": "w4", "label": "clean-orphan", "worktree": map[string]any{"checkout_path": cleanWT, "is_linked_worktree": true}},
		{"workspace_id": "w5", "label": "dirty-orphan", "worktree": map[string]any{"checkout_path": dirtyWT, "is_linked_worktree": true}},
		{"workspace_id": "w6", "label": "missing-orphan", "worktree": map[string]any{"checkout_path": missingWT, "is_linked_worktree": true}},
		{"workspace_id": "w7", "label": "owned-ws", "worktree": map[string]any{"checkout_path": "/wt/owned-ws", "is_linked_worktree": true}},
		{"workspace_id": "w8", "label": "owned-path", "worktree": map[string]any{"checkout_path": ownedByPathWT, "is_linked_worktree": true}},
		{"workspace_id": "w9", "label": "git-err", "worktree": map[string]any{"checkout_path": errWT, "is_linked_worktree": true}},
		{"workspace_id": "w10", "label": "pane-agent", "worktree": map[string]any{"checkout_path": cleanWT, "is_linked_worktree": true}},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" && len(args) >= 4 && args[0] == "-C" && args[2] == "status" {
			switch args[1] {
			case cleanWT:
				return []byte("## feat/clean...origin/feat/clean\n"), nil
			case dirtyWT:
				return []byte("## feat/demo...origin/main\n M a.go\n?? b.go\n"), nil
			case errWT:
				return nil, errors.New("git failed")
			}
			return nil, errors.New("unexpected git path: " + args[1])
		}
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected command: " + name)
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"worker-drift","agent":"codex","pane_id":"w2:p1","tab_id":"w2:t1","workspace_id":"w2","agent_status":"working"},
				{"name":"worker-ok","agent":"codex","pane_id":"w3:p1","tab_id":"w3:t1","workspace_id":"w3","agent_status":"working"}
			]}}`), nil
		case "pane read":
			return []byte("Running...\n"), nil
		case "workspace list":
			return workspacesJSON, nil
		case "pane list":
			return []byte(`{"result":{"panes":[
				{"pane_id":"w4:p1","tab_id":"w4:t1","workspace_id":"w4","agent":""},
				{"pane_id":"w5:p2","tab_id":"w5:t1","workspace_id":"w5","agent":""},
				{"pane_id":"w10:p1","tab_id":"w10:t1","workspace_id":"w10","agent":"codex"}
			]}}`), nil
		default:
			return nil, errors.New("unexpected herdr command: " + args[0] + " " + args[1])
		}
	}
	var out, errOut bytes.Buffer
	env := Env{
		Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string {
			switch k {
			case "HOME":
				return filepath.Dir(h.configHome)
			case "XDG_CONFIG_HOME":
				return h.configHome
			case "XDG_STATE_HOME":
				return h.stateHome
			}
			return ""
		},
		Runner: h.runner,
		Now:    func() time.Time { return h.now() },
	}
	snap := collectLocalPatrolSnapshot(context.Background(), env, "local", false, false)
	byKey := map[string]patrolIssue{}
	for _, iss := range snap.Issues {
		byKey[iss.Kind+":"+iss.Subject] = iss
	}
	if _, ok := byKey["workspace_label_mismatch:worker-drift"]; !ok {
		t.Fatalf("expected workspace_label_mismatch for worker-drift, got %+v", snap.Issues)
	}
	if _, ok := byKey["workspace_label_mismatch:worker-ok"]; ok {
		t.Fatalf("matching workspace worker-ok should not be flagged: %+v", snap.Issues)
	}
	clean, ok := byKey["orphan_worktree:w4"]
	if !ok || !containsAll(clean.Detail, "workspace_id=w4", "pane_id=w4:p1", "branch=feat/clean", "dirty_files=0", "path="+cleanWT, "herdr worktree remove --workspace w4") {
		t.Fatalf("clean orphan_worktree mismatch: %+v", clean)
	}
	dirty, ok := byKey["dirty_orphan_worktree:w5"]
	if !ok || !containsAll(dirty.Title, "2 dirty file(s)") || !containsAll(dirty.Detail, "workspace_id=w5", "pane_id=w5:p2", "branch=feat/demo", "dirty_files=2", "path="+dirtyWT) {
		t.Fatalf("dirty_orphan_worktree mismatch: %+v", dirty)
	}
	if containsAny(dirty.Detail, "--force", "rm -rf") {
		t.Fatalf("dirty_orphan_worktree must never suggest force deletion: %q", dirty.Detail)
	}
	if miss, ok := byKey["orphan_worktree:w6"]; !ok || !containsAll(miss.Detail, "path missing") || containsAny(miss.Detail, "herdr worktree remove") {
		t.Fatalf("missing path orphan_worktree mismatch: %+v", miss)
	}
	if ge, ok := byKey["orphan_worktree:w9"]; !ok || !containsAll(ge.Detail, "git status unavailable") || containsAny(ge.Detail, "herdr worktree remove") {
		t.Fatalf("git error orphan_worktree mismatch: %+v", ge)
	}
	for _, skip := range []string{"w1", "w2", "w3", "w7", "w8", "w10"} {
		for _, k := range []string{"orphan_worktree:" + skip, "dirty_orphan_worktree:" + skip} {
			if iss, bad := byKey[k]; bad {
				t.Fatalf("unexpected orphan issue %s: %+v", k, iss)
			}
		}
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !bytes.Contains([]byte(s), []byte(sub)) {
			return false
		}
	}
	return true
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if bytes.Contains([]byte(s), []byte(sub)) {
			return true
		}
	}
	return false
}
