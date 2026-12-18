package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type workerFlowRunner struct {
	agents      string
	dirtyByPath map[string]bool
	failStart   bool
	calls       [][]string
}

func (r *workerFlowRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	if name == "git" && len(args) >= 4 && args[0] == "-C" && args[2] == "status" {
		if r.dirtyByPath[args[1]] {
			return []byte(" M dirty.go\n"), nil
		}
		return []byte(""), nil
	}
	if name != "herdr" || len(args) < 2 {
		return nil, errors.New("unexpected command: " + name)
	}
	switch args[0] + " " + args[1] {
	case "agent list":
		return []byte(r.agents), nil
	case "worktree create":
		return []byte(`{"result":{"workspace":{"workspace_id":"w99","worktree":{"checkout_path":"/tmp/wt-impl","repo_root":"/tmp/repo"}},"tab":{"tab_id":"w99:t1"},"root_pane":{"pane_id":"w99:p1","tab_id":"w99:t1","workspace_id":"w99"}}}`), nil
	case "tab create":
		return []byte(`{"result":{"tab":{"tab_id":"w1:t9"},"root_pane":{"pane_id":"w1:p9","tab_id":"w1:t9","workspace_id":"w1"}}}`), nil
	case "agent start":
		if r.failStart {
			return nil, errors.New("start failed")
		}
		return []byte(`{"result":{"type":"agent_started"}}`), nil
	case "pane read":
		return []byte(""), nil
	case "tab close", "workspace close", "worktree remove":
		return []byte(`{"result":{"type":"ok"}}`), nil
	}
	return nil, errors.New("unexpected herdr command: " + strings.Join(args, " "))
}

func TestWorkerSpawnCollectAndCleanupFlow(t *testing.T) {
	rep := newReplay(t, clock, clock)
	wtDir := filepath.Join(rep.home(), "wt-impl")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runner := &workerFlowRunner{
		agents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"},
			{"name":"w-impl","agent":"codex","pane_id":"w99:p1","tab_id":"w99:t1","workspace_id":"w99","cwd":"/tmp/wt-impl","agent_status":"idle"}
		]}}`,
		dirtyByPath: map[string]bool{},
	}

	runCLI := func(paneID string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		env := Env{
			Stdout: &out,
			Stderr: &errOut,
			Getenv: func(k string) string {
				switch k {
				case "HOME":
					return rep.home()
				case "XDG_CONFIG_HOME":
					return rep.configHome
				case "XDG_STATE_HOME":
					return rep.stateHome
				case "HERDR_PANE_ID":
					return paneID
				}
				return ""
			},
			Runner: runner,
			Now:    func() time.Time { return time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC) },
		}
		return Run(context.Background(), args, env), out.String(), errOut.String()
	}

	// 1. --implementation without --repo/--branch is refused.
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-bad", "--kind", "codex", "--implementation"); code != ExitError {
		t.Fatalf("missing --repo/--branch exit=%d, want 1", code)
	}

	// 2. Meta spawns an implementation worker in a dedicated worktree with an initial ask.
	code, out, errOut := runCLI("w1:p1", "worker", "spawn", "w-impl",
		"--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/x",
		"--ask", "Implement feature X", "--due", "+30m", "--json")
	if code != ExitOK {
		t.Fatalf("spawn w-impl exit=%d, stderr=%s", code, errOut)
	}
	var spawnResp struct {
		Data struct {
			Role struct {
				Role         string `json:"role"`
				ParentRole   string `json:"parent_role"`
				Tier         string `json:"tier"`
				WorktreePath string `json:"worktree_path"`
			} `json:"role"`
			InitialID string `json:"initial_ask_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &spawnResp); err != nil {
		t.Fatalf("decode spawn: %v (%s)", err, out)
	}
	if spawnResp.Data.Role.Role != "w-impl" || spawnResp.Data.Role.ParentRole != "meta" ||
		spawnResp.Data.Role.Tier != "worker" || spawnResp.Data.Role.WorktreePath != "/tmp/wt-impl" ||
		spawnResp.Data.InitialID == "" {
		t.Fatalf("unexpected spawn data: %+v", spawnResp.Data)
	}

	// 3. D-1 Option A: w-impl (a worker) cannot spawn a child!
	if code, _, errOut := runCLI("w99:p1", "worker", "spawn", "rogue", "--kind", "claude"); code != ExitRefused {
		t.Fatalf("worker spawning child exit=%d, want 2 (stderr=%s)", code, errOut)
	}

	// 4. Meta spawns a non-implementation sub-lead (tab in parent workspace).
	if code, _, errOut := runCLI("w1:p1", "worker", "spawn", "lead-sub", "--kind", "claude", "--as", "lead"); code != ExitOK {
		t.Fatalf("spawn lead-sub exit=%d, stderr=%s", code, errOut)
	}

	// 5. worker list --tree prints hierarchy cleanly.
	code, out, errOut = runCLI("w1:p1", "worker", "list", "--tree")
	if code != ExitOK || !strings.Contains(out, "meta") || !strings.Contains(out, "w-impl") || !strings.Contains(out, "lead-sub") {
		t.Fatalf("worker list --tree exit=%d out=%q err=%q", code, out, errOut)
	}

	// 6. Collect w-impl without --force fails because its initial ask is still open.
	if code, _, _ := runCLI("w1:p1", "worker", "collect", "w-impl"); code != ExitRefused {
		t.Fatalf("collect with open ask exit=%d, want 2", code)
	}

	// 7. Collect w-impl with --force succeeds, then cleanup --dry-run reports medium-risk worktree removal.
	if code, _, errOut := runCLI("w1:p1", "worker", "collect", "w-impl", "--force"); code != ExitOK {
		t.Fatalf("force collect w-impl exit=%d, stderr=%s", code, errOut)
	}
	// Create dummy /tmp/wt-impl check: since /tmp/wt-impl doesn't exist, worktreeDirty returns false (clean).
	code, out, errOut = runCLI("w1:p1", "cleanup", "--dry-run")
	if code != ExitOK || !strings.Contains(out, "[medium] planned w-impl") {
		t.Fatalf("cleanup --dry-run exit=%d out=%q err=%q", code, out, errOut)
	}

	// 8. cleanup --apply executes medium-risk worktree removal.
	runner.calls = nil
	code, out, errOut = runCLI("w1:p1", "cleanup", "--apply")
	if code != ExitOK || !strings.Contains(out, "[medium] applied w-impl") {
		t.Fatalf("cleanup --apply exit=%d out=%q err=%q", code, out, errOut)
	}
	foundRemove := false
	for _, c := range runner.calls {
		if slices.Equal(c, []string{"herdr", "worktree", "remove", "--workspace", "w99"}) {
			foundRemove = true
		}
	}
	if !foundRemove {
		t.Fatalf("expected herdr worktree remove --workspace w99 in calls: %v", runner.calls)
	}

	// 9. Startup failure rolls back freshly created tab so no orphan pane remains.
	runner.failStart = true
	runner.calls = nil
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-fail", "--kind", "claude"); code != ExitTempFail {
		t.Fatalf("failed start exit=%d, want 75", code)
	}
	rolledBack := false
	for _, c := range runner.calls {
		if slices.Equal(c, []string{"herdr", "tab", "close", "w1:t9"}) {
			rolledBack = true
		}
	}
	if !rolledBack {
		t.Fatalf("expected rollback tab close on agent start failure, calls=%v", runner.calls)
	}
}
