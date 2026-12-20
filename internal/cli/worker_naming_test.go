package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func namingHarness(t *testing.T, parent, mode string) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig + fmt.Sprintf("\n[hierarchy]\nmode = %q\n[naming.engines]\n\"model-test\" = \"sol\"\n", mode))
	h.init("solo")
	if parent != store.Meta {
		seed := store.Seed{Target: "solo", MachineID: "local"}
		if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
			_, err := tx.RegisterRole(store.RoleRecord{Role: parent, ParentRole: store.Meta, Tier: store.TierLead})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	h.env = map[string]string{"HERDR_PANE_ID": "w1:p1"}
	parentJSON, _ := json.Marshal(map[string]any{"result": map[string]any{"agents": []any{
		map[string]any{"name": parent, "pane_id": "w1:p1", "tab_id": "w1:t1", "workspace_id": "w1", "cwd": "/work", "agent_status": "working"},
	}}})
	var calls [][]string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if name == "git" {
			if slices.Contains(args, "--is-inside-work-tree") {
				return []byte("false\n"), nil
			}
			if slices.Contains(args, "get-url") {
				return []byte("https://code.example.test/sample-project.git\n"), nil
			}
			return nil, errors.New("not a repository")
		}
		if name != "herdr" || len(args) < 2 {
			return nil, fmt.Errorf("unexpected command: %s %v", name, args)
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return parentJSON, nil
		case "tab create":
			return []byte(`{"result":{"tab":{"tab_id":"w1:t9"},"root_pane":{"pane_id":"w1:p9","tab_id":"w1:t9","workspace_id":"w1"}}}`), nil
		case "pane process-info":
			return []byte(fmt.Sprintf(`{"result":{"process_info":{"pane_id":%q,"shell_pid":100,"foreground_process_group_id":100,"foreground_processes":[{"pid":100,"name":"zsh"}]},"type":"pane_process_info"}}`, args[len(args)-1])), nil
		case "agent start":
			return []byte(`{"result":{"type":"agent_started"}}`), nil
		case "pane read":
			return []byte(""), nil
		case "worktree create":
			return []byte(`{"result":{"workspace":{"workspace_id":"w99","worktree":{"checkout_path":"/tmp/worktree","repo_root":"/tmp/repo"}},"tab":{"tab_id":"w99:t1"},"root_pane":{"pane_id":"w99:p1","tab_id":"w99:t1","workspace_id":"w99"}}}`), nil
		default:
			return nil, fmt.Errorf("unexpected herdr command: %v", args)
		}
	}
	t.Cleanup(func() { h.env = nil })
	return h
}

func spawnResult(h *harness, args ...string) (int, map[string]any) {
	h.t.Helper()
	commandArgs := append([]string{"worker", "spawn"}, args...)
	insertAt := len(commandArgs)
	for i, arg := range commandArgs {
		if arg == "--" {
			insertAt = i
			break
		}
	}
	commandArgs = append(commandArgs, "")
	copy(commandArgs[insertAt+1:], commandArgs[insertAt:])
	commandArgs[insertAt] = "--json"
	code := h.run(commandArgs...)
	var doc map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		h.t.Fatalf("spawn result is not JSON: %v stdout=%q stderr=%q", err, h.stdout.String(), h.stderr.String())
	}
	return code, doc
}

func TestWorkerSpawnGeneratesAndChecksNames(t *testing.T) {
	h := namingHarness(t, store.Meta, "warn")
	code, doc := spawnResult(h, "--kind", "codex", "--task", "tidy-docs", "--", "-m", "model-test")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("spawn without NAME: exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
	}
	role := doc["data"].(map[string]any)["role"].(map[string]any)
	if role["role"] != "worker-sol-tidy-docs" {
		t.Fatalf("role = %q, want worker-sol-tidy-docs", role["role"])
	}
	joined := strings.Join(h.commands(), "\n")
	if !strings.Contains(joined, "herdr agent start worker-sol-tidy-docs") {
		t.Fatalf("generated name was not passed to herdr: %s", joined)
	}

	h = namingHarness(t, store.Meta, "warn")
	code, doc = spawnResult(h, "worker-sol-tidy-docs", "--kind", "codex", "--task", "tidy-docs", "--", "-m", "model-test")
	if code != ExitOK || doc["data"].(map[string]any)["role"].(map[string]any)["role"] != "worker-sol-tidy-docs" {
		t.Fatalf("explicit matching name: exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
	}

	h = namingHarness(t, store.Meta, "warn")
	code, doc = spawnResult(h, "--kind", "codex", "--task", "tidy-docs", "--engine", "sol")
	if code != ExitOK || doc["data"].(map[string]any)["role"].(map[string]any)["role"] != "worker-sol-tidy-docs" {
		t.Fatalf("explicit engine result: exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
	}

	h = namingHarness(t, store.Meta, "warn")
	code, doc = spawnResult(h, "worker-sol-other", "--kind", "codex", "--task", "tidy-docs", "--", "-m", "model-test")
	assertError(t, code, doc, ExitRefused, "name_policy")
	for _, call := range h.commands() {
		if strings.Contains(call, "tab create") || strings.Contains(call, "agent start") {
			t.Fatalf("mismatched NAME created a pane: %s", call)
		}
	}
}

func TestWorkerSpawnSeparatesTaskSlugFromLinkedTaskID(t *testing.T) {
	h := namingHarness(t, store.Meta, "warn")
	code, doc := spawnResult(h, "--kind", "codex", "--task", "tidy-docs", "--task-id", "T-42", "--ask", "Do the work", "--", "-m", "model-test")
	if code != ExitOK {
		t.Fatalf("spawn exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
	}
	if doc["data"].(map[string]any)["initial_ask_id"] == "" {
		t.Fatalf("initial ask was not sent: %v", doc["data"])
	}
	if got := storetest.Rows(t, h.storeRoot(), `SELECT task_id FROM messages WHERE kind = 'ask'`); !slices.Equal(got, []string{"T-42"}) {
		t.Fatalf("linked task IDs = %v, want [T-42]", got)
	}
}

func TestWorkerSpawnAppliesHierarchyMode(t *testing.T) {
	t.Run("enforce refuses direct implementation worker", func(t *testing.T) {
		h := namingHarness(t, store.Meta, "enforce")
		code, doc := spawnResult(h, "--kind", "codex", "--task", "tidy-docs", "--implementation", "--repo", "/tmp/repo", "--branch", "feature", "--", "-m", "model-test")
		assertError(t, code, doc, ExitRefused, store.CodeHierarchyRefused)
		for _, call := range h.commands() {
			if strings.Contains(call, "worktree create") || strings.Contains(call, "agent start") {
				t.Fatalf("enforced rule ran side effects: %s", call)
			}
		}
	})

	t.Run("warn permits and reports direct implementation worker", func(t *testing.T) {
		h := namingHarness(t, store.Meta, "warn")
		code, doc := spawnResult(h, "--kind", "codex", "--task", "tidy-docs", "--implementation", "--repo", "/tmp/repo", "--branch", "feature", "--", "-m", "model-test")
		if code != ExitOK || doc["outcome"] != "ok" || !strings.Contains(h.stderr.String(), "warning:") {
			t.Fatalf("warn mode exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
		}
	})

	t.Run("lead cannot spawn a lead in enforce mode", func(t *testing.T) {
		h := namingHarness(t, "lead-sample", "enforce")
		code, doc := spawnResult(h, "--as", "lead", "--project", "child-project", "--kind", "codex")
		assertError(t, code, doc, ExitRefused, store.CodeHierarchyRefused)
		for _, call := range h.commands() {
			if strings.Contains(call, "tab create") || strings.Contains(call, "agent start") {
				t.Fatalf("enforced rule ran side effects: %s", call)
			}
		}
	})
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
		t.Fatalf("git working-tree cwd created a pane: %v", h.commands())
	}
}

func TestWorkerSpawnGeneratesLeadProjectName(t *testing.T) {
	h := namingHarness(t, store.Meta, "warn")
	code, doc := spawnResult(h, "--as", "lead", "--kind", "codex")
	if code != ExitOK || doc["data"].(map[string]any)["role"].(map[string]any)["role"] != "lead-sample-project" {
		t.Fatalf("lead name result: exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
	}

	h = namingHarness(t, store.Meta, "warn")
	code, doc = spawnResult(h, "--as", "lead", "--project", "custom-project", "--kind", "codex")
	if code != ExitOK || doc["data"].(map[string]any)["role"].(map[string]any)["role"] != "lead-custom-project" {
		t.Fatalf("lead override result: exit=%d result=%v stderr=%q", code, doc, h.stderr.String())
	}
}
