package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func namingHarness(t *testing.T, parent, mode string) *harness {
	h := newHarness(t)
	h.config(soloConfig + fmt.Sprintf("\n[hierarchy]\nmode = %q\n[naming.engines]\n\"model-test\" = \"sol\"\n", mode))
	h.init("solo")
	if parent != store.Meta {
		if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
			_, err := tx.RegisterRole(store.RoleRecord{Role: parent, ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w1:p1"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	h.env = map[string]string{"HERDR_PANE_ID": "w1:p1"}
	parentJSON := []byte(fmt.Sprintf(`{"result":{"agents":[{"name":%q,"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`, parent))
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" {
			if slices.Contains(args, "--is-inside-work-tree") {
				return []byte("false\n"), nil
			}
			if slices.Contains(args, "get-url") {
				return []byte("https://code.example.test/sample-project.git\n"), nil
			}
			return nil, nil
		}
		switch strings.Join(args[:2], " ") {
		case "agent list":
			return parentJSON, nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w1","worktree":{"repo_root":"/tmp/repo","is_linked_worktree":false}}]}}`), nil
		case "workspace create":
			return []byte(`{"result":{"workspace":{"workspace_id":"w1"},"tab":{"tab_id":"w1:t1"},"root_pane":{"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1"}}}`), nil
		case "tab list":
			return []byte(`{"result":{"tabs":[{"tab_id":"w1:t1","workspace_id":"w1","number":1,"pane_count":1}]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[{"pane_id":"w1:p9","tab_id":"w1:t1","workspace_id":"w1"}]}}`), nil
		case "tab create":
			return []byte(`{"result":{"tab":{"tab_id":"w1:t9"},"root_pane":{"pane_id":"w1:p9","tab_id":"w1:t9","workspace_id":"w1"}}}`), nil
		case "pane process-info":
			return []byte(fmt.Sprintf(`{"result":{"process_info":{"pane_id":%q,"shell_pid":100,"foreground_process_group_id":100,"foreground_processes":[{"pid":100,"name":"zsh"}]},"type":"pane_process_info"}}`, args[len(args)-1])), nil
		case "worktree create":
			return []byte(`{"result":{"workspace":{"workspace_id":"w99","worktree":{"checkout_path":"/tmp/worktree","repo_root":"/tmp/repo"}},"tab":{"tab_id":"w99:t1"},"root_pane":{"pane_id":"w99:p1","tab_id":"w99:t1","workspace_id":"w99"}}}`), nil
		}
		return nil, nil
	}
	return h
}

func spawnRole(t *testing.T, h *harness, args ...string) string {
	code, doc := spawnResult(h, args...)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("spawn: exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
	}
	return doc["data"].(map[string]any)["role"].(map[string]any)["role"].(string)
}

func TestWorkerSpawnGeneratesAndChecksNames(t *testing.T) {
	for _, args := range [][]string{
		{"--kind", "codex", "--task", "tidy-docs", "--", "-m", "model-test"},
		{"worker-sol-tidy-docs", "--kind", "codex", "--task", "tidy-docs", "--", "-m", "model-test"},
		{"--kind", "codex", "--task", "tidy-docs", "--engine", "sol"},
	} {
		if got := spawnRole(t, namingHarness(t, store.Meta, "warn"), args...); got != "worker-sol-tidy-docs" {
			t.Fatalf("role=%q", got)
		}
	}

	h := namingHarness(t, store.Meta, "warn")
	code, doc := spawnResult(h, "worker-sol-other", "--kind", "codex", "--task", "tidy-docs", "--", "-m", "model-test")
	assertError(t, code, doc, ExitRefused, "name_policy")
	commands := strings.Join(h.commands(), "\n")
	if strings.Contains(commands, "tab create") || strings.Contains(commands, "agent start") {
		t.Fatal("mismatched NAME created a pane")
	}
}

func TestWorkerSpawnAppliesHierarchyMode(t *testing.T) {
	for _, tc := range []struct {
		name, parent, mode string
		args               []string
		enforced           bool
	}{
		{"meta implementation worker", store.Meta, "enforce", []string{"--kind", "codex", "--task", "tidy-docs", "--implementation", "--repo", "/tmp/repo", "--branch", "feature", "--", "-m", "model-test"}, true},
		{"warn implementation worker", store.Meta, "warn", []string{"--kind", "codex", "--task", "tidy-docs", "--implementation", "--repo", "/tmp/repo", "--branch", "feature", "--", "-m", "model-test"}, false},
		{"lead child lead", "lead-sample", "enforce", []string{"--as", "lead", "--repo", "/tmp/repo", "--project", "child-project", "--kind", "claude"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := namingHarness(t, tc.parent, tc.mode)
			code, doc := spawnResult(h, tc.args...)
			if tc.enforced {
				assertError(t, code, doc, ExitRefused, store.CodeHierarchyRefused)
			} else if code != ExitOK || doc["outcome"] != "ok" || !strings.Contains(h.stderr.String(), "warning:") {
				t.Fatalf("warn mode exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
			}
			if tc.enforced {
				commands := strings.Join(h.commands(), "\n")
				if strings.Contains(commands, "tab create") || strings.Contains(commands, "worktree create") {
					t.Fatal("enforced rule ran spawn side effects")
				}
			}
		})
	}
}

func TestWorkerSpawnRefusesGitWorktreeCWDForNonImplementation(t *testing.T) {
	h := namingHarness(t, store.Meta, "warn")
	previous := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" && slices.Contains(args, "--is-inside-work-tree") {
			return []byte("true\n"), nil
		}
		return previous(name, args)
	}
	code, doc := spawnResult(h, "--kind", "codex", "--task", "tidy-docs", "--cwd", t.TempDir(), "--", "-m", "model-test")
	assertError(t, code, doc, ExitRefused, "placement_refused")
	if strings.Contains(strings.Join(h.commands(), "\n"), "tab create") {
		t.Fatal("git working-tree cwd created a pane")
	}
}

func TestWorkerSpawnGeneratesLeadProjectName(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--as", "lead", "--repo", "/tmp/repo", "--kind", "claude"}, "lead-sample-project"},
		{[]string{"--as", "lead", "--repo", "/tmp/repo", "--project", "custom-project", "--kind", "claude"}, "lead-custom-project"},
	} {
		if got := spawnRole(t, namingHarness(t, store.Meta, "warn"), tc.args...); got != tc.want {
			t.Fatalf("lead role=%q, want %q", got, tc.want)
		}
	}
}
