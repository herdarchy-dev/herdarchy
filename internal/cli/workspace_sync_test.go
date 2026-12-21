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

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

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

func TestPatrolAuditsWorkspaceLabelMismatchAndZombieWorktree(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{
			Role: "meta", Tier: store.TierMeta, Machine: "local",
			PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude",
		}); err != nil {
			return err
		}
		if _, err := tx.AdoptRole(store.RoleRecord{
			Role: "worker-drift", ParentRole: "meta", Tier: store.TierWorker, Machine: "local",
			PaneID: "w2:p1", TabID: "w2:t1", WorkspaceID: "w2", WorktreePath: "/wt/drift", AgentKind: "codex",
		}); err != nil {
			return err
		}
		_, err := tx.AdoptRole(store.RoleRecord{
			Role: "worker-ok", ParentRole: "meta", Tier: store.TierWorker, Machine: "local",
			PaneID: "w3:p1", TabID: "w3:t1", WorkspaceID: "w3", WorktreePath: "/wt/ok", AgentKind: "codex",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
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
			return []byte(`{"result":{"workspaces":[
				{"workspace_id":"w1","label":"demo-repo","worktree":{"checkout_path":"/repo","is_linked_worktree":false}},
				{"workspace_id":"w2","label":"stale-title","worktree":{"checkout_path":"/wt/drift","is_linked_worktree":true}},
				{"workspace_id":"w3","label":"worker-ok","worktree":{"checkout_path":"/wt/ok","is_linked_worktree":true}},
				{"workspace_id":"w4","label":"empty-shell-wt","worktree":{"checkout_path":"/wt/zombie","is_linked_worktree":true}}
			]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[
				{"pane_id":"w4:p1","tab_id":"w4:t1","workspace_id":"w4","agent":""}
			]}}`), nil
		default:
			return nil, errors.New("unexpected herdr command: " + args[0] + " " + args[1])
		}
	}
	var out, errOut bytes.Buffer
	env := Env{
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string {
			if k == "HOME" {
				return filepath.Dir(h.configHome)
			}
			if k == "XDG_CONFIG_HOME" {
				return h.configHome
			}
			if k == "XDG_STATE_HOME" {
				return h.stateHome
			}
			return ""
		},
		Runner: h.runner,
		Now:    func() time.Time { return h.now() },
	}
	snap := collectLocalPatrolSnapshot(context.Background(), env, "local", false)
	seen := map[string]bool{}
	for _, iss := range snap.Issues {
		seen[iss.Kind+":"+iss.Subject] = true
	}
	if !seen["workspace_label_mismatch:worker-drift"] {
		t.Fatalf("expected workspace_label_mismatch for worker-drift, got %+v", snap.Issues)
	}
	if !seen["zombie_workspace:w4"] {
		t.Fatalf("expected zombie_workspace for w4, got %+v", snap.Issues)
	}
	if seen["workspace_label_mismatch:worker-ok"] {
		t.Fatalf("matching workspace worker-ok should not be flagged: %+v", snap.Issues)
	}
}
