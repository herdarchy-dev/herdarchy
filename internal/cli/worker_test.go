package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

type workerFlowRunner struct {
	agents                 string
	agentsAfterPaneRun     string
	paneRan                bool
	wtDir                  string
	dirtyByPath            map[string]bool
	failStart              bool
	failClearName          bool
	failAgentRename        bool
	failWorktreeRem        bool
	failStatus             bool
	worktreeNotFound       bool
	worktreeRemoveError    error
	pruneError             error
	workspaceListOverride  string
	workspaceCloseNotFound bool
	tabNotFound            bool
	paneOutput             string
	paneReadError          bool
	// busyShell is how many pane process-info answers report a startup
	// command in the foreground before the shell owns it; -1 means always.
	busyShell int
	// busyStarts is how many agent start answers are agent_pane_busy.
	busyStarts   int
	onAgentStart func()
	tabArgs      []string
	calls        [][]string
}

func (r *workerFlowRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	if name == "git" && len(args) >= 4 && args[0] == "-C" && args[2] == "status" {
		if r.failStatus {
			return nil, errors.New("git status failed")
		}
		if r.dirtyByPath[args[1]] {
			return []byte(" M dirty.go\n"), nil
		}
		return []byte(""), nil
	}
	if name == "profile-setup" {
		return nil, nil
	}
	if out, err, ok := (prFixture{branchMerged: true}).answer(name, args); ok {
		return out, err
	}
	if name == "git" && len(args) == 4 && args[0] == "-C" && args[2] == "worktree" && args[3] == "prune" {
		return []byte(""), r.pruneError
	}
	if name == "git" && len(args) >= 6 && args[0] == "-C" && args[2] == "worktree" && args[3] == "remove" {
		if err := os.RemoveAll(args[5]); err != nil {
			return nil, err
		}
		return []byte(""), nil
	}
	if name != "herdr" || len(args) < 2 {
		return nil, errors.New("unexpected command: " + name)
	}
	switch args[0] + " " + args[1] {
	case "agent list":
		if r.paneRan && r.agentsAfterPaneRun != "" {
			return []byte(r.agentsAfterPaneRun), nil
		}
		return []byte(r.agents), nil
	case "pane list":
		return []byte(`{"result":{"panes":[]}}`), nil
	case "workspace list":
		if r.workspaceListOverride != "" {
			return []byte(r.workspaceListOverride), nil
		}
		return []byte(`{"result":{"workspaces":[{"workspace_id":"w1"},{"workspace_id":"w2"}]}}`), nil
	case "worktree create":
		r.workspaceCloseNotFound = false
		return []byte(fmt.Sprintf(
			`{"result":{"workspace":{"workspace_id":"w99","worktree":{"checkout_path":%q,"repo_root":"/tmp/repo"}},"tab":{"tab_id":"w99:t1"},"root_pane":{"pane_id":"w99:p1","tab_id":"w99:t1","workspace_id":"w99"}}}`,
			r.wtDir,
		)), nil
	case "tab create":
		r.tabArgs = append([]string(nil), args...)
		return []byte(`{"result":{"tab":{"tab_id":"w1:t9"},"root_pane":{"pane_id":"w1:p9","tab_id":"w1:t9","workspace_id":"w1"}}}`), nil
	case "pane process-info":
		fg := 100
		if r.busyShell != 0 {
			r.busyShell--
			fg = 200
		}
		return []byte(fmt.Sprintf(`{"result":{"process_info":{"pane_id":%q,"shell_pid":100,"foreground_process_group_id":%d,"foreground_processes":[{"pid":%d,"name":"zsh"}]},"type":"pane_process_info"}}`,
			args[len(args)-1], fg, fg)), nil
	case "pane run":
		r.paneRan = true
		return []byte(`{"result":{"type":"pane_run"}}`), nil
	case "agent start":
		if r.busyStarts > 0 {
			r.busyStarts--
			return nil, &command.ExitError{Name: "herdr", Code: 1,
				Stderr: `{"error":{"code":"agent_pane_busy","message":"agent target pane is not an available shell"},"id":"cli:agent:start"}`}
		}
		if r.failStart {
			return nil, errors.New("start failed")
		}
		if r.onAgentStart != nil {
			r.onAgentStart()
			r.onAgentStart = nil
		}
		return []byte(`{"result":{"type":"agent_started"}}`), nil
	case "agent rename":
		if r.failAgentRename && args[len(args)-1] != "--clear" {
			return nil, errors.New("rename failed")
		}
		if r.failClearName && args[len(args)-1] == "--clear" {
			return nil, errors.New("clear failed")
		}
		return []byte(`{"result":{"ok":true}}`), nil
	case "pane read":
		if r.paneReadError {
			return nil, errors.New("pane read failed")
		}
		return []byte(r.paneOutput), nil
	case "worktree remove":
		if r.worktreeRemoveError != nil {
			return nil, r.worktreeRemoveError
		}
		if r.worktreeNotFound {
			r.workspaceCloseNotFound = true
			return nil, &command.ExitError{Name: "herdr", Code: 1,
				Stderr: `{"error":{"code":"workspace_not_found","message":"workspace not found"}}`}
		}
		if r.failWorktreeRem {
			return nil, errors.New("worktree remove failed")
		}
		return []byte(`{"result":{"type":"ok"}}`), nil
	case "tab close":
		if r.tabNotFound {
			return nil, &command.ExitError{Name: "herdr", Code: 1,
				Stderr: `{"error":{"code":"tab_not_found","message":"tab not found"}}`}
		}
		return []byte(`{"result":{"type":"ok"}}`), nil
	case "workspace close":
		if r.workspaceCloseNotFound {
			return nil, &command.ExitError{Name: "herdr", Code: 1,
				Stderr: `{"error":{"code":"workspace_not_found","message":"workspace not found"}}`}
		}
		return []byte(`{"result":{"type":"ok"}}`), nil
	}
	return nil, errors.New("unexpected herdr command: " + strings.Join(args, " "))
}

// runWorkerCLI runs herdarchy as the agent in paneID against runner.
// It adapts legacy fixture labels to generated worker names.
func runWorkerCLI(ctx context.Context, rep *replay, runner command.Runner, paneID string, args ...string) (int, string, string) {
	return runWorkerCLIWithConfig(ctx, rep, runner, paneID, soloConfig+"\n[naming.engines]\n\"*\" = \"sol\"\n", args...)
}

func runWorkerCLIWithConfig(ctx context.Context, rep *replay, runner command.Runner, paneID, configText string, args ...string) (int, string, string) {
	rep.config(configText)
	if rep.env["HERDR_SOCKET_PATH"] == "" {
		socketPath, _ := startTabMoveSocket(rep.t, nil)
		rep.env = map[string]string{"HERDR_SOCKET_PATH": socketPath}
	}
	if len(args) > 2 && args[0] == "worker" {
		switch args[1] {
		case "spawn":
			if args[2] != "w-bad" && (strings.HasPrefix(args[2], "w-") || args[2] == "rogue") && !slices.Contains(args, "--as") {
				task := strings.TrimPrefix(args[2], "w-")
				args[2] = "worker-sol-" + task
				args = append(args, "--task", task, "--engine", "sol")
			}
		case "collect":
			if strings.HasPrefix(args[2], "w-") {
				args[2] = "worker-sol-" + strings.TrimPrefix(args[2], "w-")
			}
		}
	}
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
			return rep.env[k]
		},
		Runner: runner,
		Now:    func() time.Time { return time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC) },
	}
	return Run(ctx, args, env), out.String(), errOut.String()
}

func TestWorkerSpawnStartsTheAgentOnlyInAnAvailableShell(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	rep := newReplay(t, clock, clock)
	runner := &workerFlowRunner{
		wtDir:  t.TempDir(),
		agents: `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
		// The shell runs two startup commands, and a third takes the
		// foreground between herdr's check and agent start.
		busyShell:  2,
		busyStarts: 1,
	}
	code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "w-impl",
		"--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/x")
	if code != ExitOK {
		t.Fatalf("spawn exit=%d, stderr=%s", code, errOut)
	}
	var steps []string
	for _, c := range runner.calls {
		if len(c) >= 3 && c[0] == "herdr" && (c[1] == "pane" || c[1] == "agent" && c[2] == "start") {
			steps = append(steps, c[1]+" "+c[2])
		}
	}
	want := []string{"pane process-info", "pane process-info", "pane process-info", "agent start", "pane process-info", "agent start", "pane read", "pane list"}
	if !slices.Equal(steps, want) {
		t.Fatalf("herdr steps = %v, want %v", steps, want)
	}

	// A shell that never becomes available is not started in, and the new
	// tab is closed once the wait ends.
	runner.busyShell, runner.calls = -1, nil
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	code, _, errOut = runWorkerCLI(ctx, rep, runner, "w1:p1", "worker", "spawn", "w-tab", "--kind", "claude")
	if code != ExitTempFail || !strings.Contains(errOut, "the shell in pane w1:p9 was not available") {
		t.Fatalf("busy shell spawn exit=%d, stderr=%s", code, errOut)
	}
	closed := false
	for _, c := range runner.calls {
		if len(c) >= 3 && c[1] == "agent" && c[2] == "start" {
			t.Fatalf("agent start ran in a busy shell: %v", runner.calls)
		}
		closed = closed || slices.Equal(c, []string{"herdr", "tab", "close", "w1:t9"})
	}
	if !closed {
		t.Fatalf("expected the new tab closed, calls=%v", runner.calls)
	}
}

func TestWorkerSpawnRejectsCodexHookReviewScreen(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	rep := newReplay(t, clock, clock)
	runner := &workerFlowRunner{
		wtDir:      t.TempDir(),
		agents:     `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
		paneOutput: codexHookReviewPaneOutput,
	}
	code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "w-hooks",
		"--kind", "codex")
	if code != ExitTempFail || !strings.Contains(errOut, "Codex hooks need approval") || !strings.Contains(errOut, "start a fresh session") {
		t.Fatalf("modal spawn exit=%d, stderr=%s", code, errOut)
	}
	start, read, close := -1, -1, -1
	for i, call := range runner.calls {
		switch {
		case slices.Contains(call, "start") && slices.Contains(call, "agent"):
			start = i
		case slices.Contains(call, "read") && slices.Contains(call, "pane"):
			read = i
		case slices.Equal(call, []string{"herdr", "tab", "close", "w1:t9"}):
			close = i
		}
	}
	if start < 0 || read <= start || close <= read {
		t.Fatalf("expected pane inspection after start and cleanup after detection, calls=%v", runner.calls)
	}
	code, out, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "list", "--json")
	if code != ExitOK || strings.Contains(out, "worker-sol-hooks") {
		t.Fatalf("failed spawn was registered: exit=%d out=%s stderr=%s", code, out, errOut)
	}
}

func TestWorkerSpawnStopsWhenCodexPaneReadFails(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	rep := newReplay(t, clock, clock)
	runner := &workerFlowRunner{
		wtDir:         t.TempDir(),
		agents:        `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
		paneReadError: true,
	}
	code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "w-read", "--kind", "codex")
	if code != ExitTempFail || !strings.Contains(errOut, "Could not inspect Codex startup output") {
		t.Fatalf("unreadable pane spawn exit=%d, stderr=%s", code, errOut)
	}
	if !slices.ContainsFunc(runner.calls, func(call []string) bool {
		return slices.Equal(call, []string{"herdr", "tab", "close", "w1:t9"})
	}) {
		t.Fatalf("failed inspection must clean up the unregistered tab: %v", runner.calls)
	}
	code, out, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "list", "--json")
	if code != ExitOK || strings.Contains(out, "worker-sol-read") {
		t.Fatalf("failed inspection was registered: exit=%d out=%s stderr=%s", code, out, errOut)
	}
}

func TestWorkerSpawnDoesNotApplyCodexHookGuardToClaude(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	rep := newReplay(t, clock, clock)
	runner := &workerFlowRunner{
		wtDir:      t.TempDir(),
		agents:     `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
		paneOutput: codexHookReviewPaneOutput,
	}
	code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "w-claude", "--kind", "claude")
	if code != ExitOK {
		t.Fatalf("Claude spawn exit=%d, stderr=%s", code, errOut)
	}
	for _, call := range runner.calls {
		if slices.Contains(call, "read") && slices.Contains(call, "pane") {
			t.Fatalf("non-Codex spawn inspected pane output: %v", runner.calls)
		}
	}
}

type leadPlacementRunner struct {
	workspaces    string
	paneLists     map[string]string
	gitTopLevels  map[string]string
	started       bool
	failStart     bool
	failTabCreate bool
	failArrange   bool
	calls         [][]string
}

func (r *leadPlacementRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	if name == "git" {
		if len(args) >= 4 && args[0] == "-C" && args[2] == "rev-parse" && args[3] == "--show-toplevel" {
			if root, ok := r.gitTopLevels[canonicalPath(args[1])]; ok {
				return []byte(root + "\n"), nil
			}
			return nil, errors.New("synthetic repository path not found")
		}
		return []byte("https://example.invalid/team/sample.git\n"), nil
	}
	if name != "herdr" || len(args) < 2 {
		return nil, fmt.Errorf("unexpected command: %s %s", name, strings.Join(args, " "))
	}
	switch args[0] + " " + args[1] {
	case "agent list":
		agents := `{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/tmp","agent_status":"working"}`
		if r.started {
			agents += `,{"name":"lead-sample","agent":"claude","pane_id":"w-new:p9","tab_id":"w-new:t9","workspace_id":"w-new","agent_status":"working"}`
		}
		return []byte(`{"result":{"agents":[` + agents + `]}}`), nil
	case "workspace list":
		return []byte(r.workspaces), nil
	case "workspace create":
		return []byte(`{"result":{"workspace":{"workspace_id":"w-new"},"tab":{"tab_id":"w-new:t1"},"root_pane":{"pane_id":"w-new:p1","tab_id":"w-new:t1","workspace_id":"w-new"}}}`), nil
	case "tab create":
		if r.failTabCreate {
			return nil, errors.New("tab create failed")
		}
		return []byte(`{"result":{"tab":{"tab_id":"w-new:t9"},"root_pane":{"pane_id":"w-new:p9","tab_id":"w-new:t9","workspace_id":"w-new"}}}`), nil
	case "pane process-info":
		return []byte(`{"result":{"process_info":{"shell_pid":100,"foreground_process_group_id":100,"foreground_processes":[{"pid":100}]}}}`), nil
	case "agent start":
		if r.failStart {
			return nil, errors.New("agent start failed")
		}
		r.started = true
		return []byte(`{"result":{"ok":true}}`), nil
	case "tab list":
		return []byte(`{"result":{"tabs":[{"tab_id":"w-new:t1","workspace_id":"w-new","number":1},{"tab_id":"w-new:t9","workspace_id":"w-new","number":9}]}}`), nil
	case "pane list":
		if len(args) >= 4 && args[2] == "--workspace" {
			if panes, ok := r.paneLists[args[3]]; ok {
				return []byte(panes), nil
			}
		}
		return []byte(`{"result":{"panes":[{"pane_id":"w-new:p1","tab_id":"w-new:t1","workspace_id":"w-new"},{"pane_id":"w-new:p9","tab_id":"w-new:t9","workspace_id":"w-new","agent_status":"working"}]}}`), nil
	case "pane read":
		return []byte("› Ask Codex to do anything\n"), nil
	case "tab get":
		return []byte(`{"result":{"tab":{"tab_id":"w-new:t9","workspace_id":"w-new","label":"9"}}}`), nil
	case "tab rename", "tab close", "workspace close":
		return []byte(`{"result":{"ok":true}}`), nil
	default:
		return nil, fmt.Errorf("unexpected command: %s", strings.Join(args, " "))
	}
}

func TestPrimaryWorkspaceSelection(t *testing.T) {
	cases := []struct {
		name, workspaces, requested, want string
		create, refuse                    bool
	}{
		{"none creates", `{"result":{"workspaces":[]}}`, "", "", true, false},
		{"one main ignores linked", `{"result":{"workspaces":[{"workspace_id":"linked","worktree":{"repo_root":"/repo","is_linked_worktree":true}},{"workspace_id":"main","worktree":{"repo_root":"/repo","is_linked_worktree":false}}]}}`, "", "main", false, false},
		{"many refuse", `{"result":{"workspaces":[{"workspace_id":"one","worktree":{"repo_root":"/repo","is_linked_worktree":false}},{"workspace_id":"two","worktree":{"repo_root":"/repo","is_linked_worktree":false}}]}}`, "", "", false, true},
		{"explicit main", `{"result":{"workspaces":[{"workspace_id":"one","worktree":{"repo_root":"/repo","is_linked_worktree":false}},{"workspace_id":"two","worktree":{"repo_root":"/repo","is_linked_worktree":false}}]}}`, "two", "two", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			runner := &leadPlacementRunner{workspaces: tc.workspaces}
			got, create, err := primaryWorkspace(context.Background(), herdr.Client{Runner: runner}, "/repo", tc.requested)
			if create != tc.create || (err != nil) != tc.refuse || got != tc.want {
				t.Fatalf("primaryWorkspace = (%q, %v, %v), want (%q, %v, refuse=%v)", got, create, err, tc.want, tc.create, tc.refuse)
			}
		})
	}
}

func TestPrimaryWorkspaceMatchesSymlinkedRepoArgument(t *testing.T) {
	realRepo := t.TempDir()
	aliasRoot := filepath.Join(t.TempDir(), "repo-alias")
	if err := os.Symlink(realRepo, aliasRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	workspacesJSON, err := json.Marshal(struct {
		Result struct {
			Workspaces []herdr.Workspace `json:"workspaces"`
		} `json:"result"`
	}{Result: struct {
		Workspaces []herdr.Workspace `json:"workspaces"`
	}{Workspaces: []herdr.Workspace{{
		WorkspaceID: "w-main",
		Worktree:    &herdr.WorkspaceWorktree{RepoRoot: realRepo, CheckoutPath: realRepo},
	}}}})
	if err != nil {
		t.Fatal(err)
	}
	runner := &leadPlacementRunner{workspaces: string(workspacesJSON)}
	got, create, err := primaryWorkspace(context.Background(), herdr.Client{Runner: runner}, aliasRoot, "")
	if err != nil || create || got != "w-main" {
		t.Fatalf("primaryWorkspace = (%q, %v, %v), want existing workspace w-main", got, create, err)
	}
}

func TestPrimaryWorkspaceFindsMainCheckoutInUnannotatedWorkspace(t *testing.T) {
	repo := t.TempDir()
	linkedRoot := filepath.Join(repo, "synthetic-linked-worktree")
	mainCWD := filepath.Join(t.TempDir(), "shell")
	mainForeground := filepath.Join(repo, "src")
	linkedCWD := filepath.Join(linkedRoot, "src")
	if err := os.MkdirAll(mainForeground, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(linkedCWD, 0o755); err != nil {
		t.Fatal(err)
	}
	workspaces := fmt.Sprintf(`{"result":{"workspaces":[{"workspace_id":"main"},{"workspace_id":"linked-pane"},{"workspace_id":"linked-metadata","worktree":{"repo_root":%q,"is_linked_worktree":true}}]}}`, repo)
	panes := func(workspaceID, cwd, foregroundCWD string) string {
		return fmt.Sprintf(`{"result":{"panes":[{"workspace_id":%q,"cwd":%q,"foreground_cwd":%q}]}}`, workspaceID, cwd, foregroundCWD)
	}
	runner := &leadPlacementRunner{
		workspaces: workspaces,
		paneLists: map[string]string{
			"main":        panes("main", mainCWD, mainForeground),
			"linked-pane": panes("linked-pane", linkedCWD, ""),
		},
		gitTopLevels: map[string]string{
			canonicalPath(mainForeground): repo,
			canonicalPath(linkedCWD):      linkedRoot,
		},
	}
	got, create, err := primaryWorkspace(context.Background(), herdr.Client{Runner: runner}, repo, "")
	if err != nil || create || got != "main" {
		t.Fatalf("primaryWorkspace = (%q, %v, %v), want unannotated main workspace; calls=%v", got, create, err, runner.calls)
	}
}

func TestWorkerSpawnLeadCreatesAndArrangesInPrimaryWorkspace(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	rep := newReplay(t, clock, clock)
	runner := &leadPlacementRunner{workspaces: `{"result":{"workspaces":[]}}`}
	socketPath, moveCount := startTabMoveSocket(t, nil)
	rep.env = map[string]string{"HERDR_SOCKET_PATH": socketPath}
	code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "lead-sample",
		"--kind", "claude", "--as", "lead", "--repo", "/tmp/repo")
	if code != ExitOK {
		t.Fatalf("spawn lead exit=%d, stderr=%s", code, errOut)
	}
	leadDir := filepath.Join(rep.stateHome, "herdarchy", "leads", "sample")
	info, err := os.Stat(leadDir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("lead directory info=(%v, %v), want mode 0700", info, err)
	}
	joined := fmt.Sprint(runner.calls)
	for _, want := range []string{
		"workspace create --no-focus --cwd /tmp/repo --label sample",
		"tab create --no-focus --workspace w-new --cwd " + leadDir,
		"agent start lead-sample --kind claude --pane w-new:p9",
		"tab rename w-new:t9 🤖 🚧 lead-sample",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing %q in calls: %s", want, joined)
		}
	}
	if strings.Index(joined, "workspace create") > strings.Index(joined, "tab create") ||
		strings.Index(joined, "tab create") > strings.Index(joined, "agent start") ||
		strings.Index(joined, "agent start") > strings.Index(joined, "pane list") || moveCount.Load() != 1 {
		t.Fatalf("lead spawn steps are out of order or arrangement was skipped: %s", joined)
	}
	code, out, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "list", "--json")
	if code != ExitOK || !strings.Contains(out, `"workspace_id":"w-new"`) || !strings.Contains(out, `"tab_id":"w-new:t9"`) {
		t.Fatalf("saved role placement: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkerSpawnLeadClosesUnrecordedTabOnStartFailure(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	rep := newReplay(t, clock, clock)
	runner := &leadPlacementRunner{
		workspaces: `{"result":{"workspaces":[{"workspace_id":"w-new","worktree":{"repo_root":"/tmp/repo","is_linked_worktree":false}}]}}`,
		failStart:  true,
	}
	code, _, _ := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "lead-sample",
		"--kind", "claude", "--as", "lead", "--repo", "/tmp/repo")
	if code != ExitTempFail || !slices.ContainsFunc(runner.calls, func(call []string) bool {
		return slices.Equal(call, []string{"herdr", "tab", "close", "w-new:t9"})
	}) {
		t.Fatalf("failed start exit=%d, calls=%v", code, runner.calls)
	}
	if slices.ContainsFunc(runner.calls, func(call []string) bool {
		return slices.Equal(call, []string{"herdr", "workspace", "close", "w-new"})
	}) {
		t.Fatalf("failure in a pre-existing workspace must not close it: calls=%v", runner.calls)
	}
	code, out, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "list", "--json")
	if code != ExitOK || strings.Contains(out, `"role":"lead-sample"`) {
		t.Fatalf("failed lead was recorded: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkerSpawnLeadClosesCreatedWorkspaceAfterFailure(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	for _, tc := range []struct {
		name          string
		failTabCreate bool
		failStart     bool
		failArrange   bool
	}{
		{name: "tab create", failTabCreate: true},
		{name: "agent start", failStart: true},
		{name: "arrange role tab", failArrange: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := newReplay(t, clock, clock)
			runner := &leadPlacementRunner{
				workspaces:    `{"result":{"workspaces":[]}}`,
				failTabCreate: tc.failTabCreate,
				failStart:     tc.failStart,
				failArrange:   tc.failArrange,
			}
			socketPath, _ := startTabMoveSocket(t, func(string, int) error {
				if tc.failArrange {
					return errors.New("synthetic tab move failure")
				}
				return nil
			})
			rep.env = map[string]string{"HERDR_SOCKET_PATH": socketPath}
			code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "lead-sample",
				"--kind", "claude", "--as", "lead", "--repo", "/synthetic/repository")
			if code != ExitTempFail {
				t.Fatalf("failed lead spawn exit=%d, stderr=%s", code, errOut)
			}
			if !slices.ContainsFunc(runner.calls, func(call []string) bool {
				return slices.Equal(call, []string{"herdr", "workspace", "close", "w-new"})
			}) {
				t.Fatalf("expected created workspace close after %s failure, calls=%v", tc.name, runner.calls)
			}
		})
	}
}

func TestWorkerSpawnLeadKindDefaultAndOverride(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	for _, tc := range []struct {
		name     string
		kindArgs []string
		wantKind string
	}{
		{name: "configured default", wantKind: "agy"},
		{name: "explicit kind overrides default", kindArgs: []string{"--kind", "claude"}, wantKind: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := newReplay(t, clock, clock)
			runner := &leadPlacementRunner{workspaces: `{"result":{"workspaces":[]}}`}
			configText := soloConfig + "\n[naming.engines]\n\"*\" = \"sol\"\n[spawn]\nlead_default_kind = \"agy\"\n"
			args := []string{"worker", "spawn", "lead-sample", "--as", "lead", "--repo", "/synthetic/repository"}
			args = append(args, tc.kindArgs...)
			code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText, args...)
			if code != ExitOK {
				t.Fatalf("spawn lead exit=%d, stderr=%s", code, errOut)
			}
			if !slices.ContainsFunc(runner.calls, func(call []string) bool {
				return len(call) >= 7 && call[0] == "herdr" && call[1] == "agent" && call[2] == "start" &&
					slices.Contains(call, "--kind") && slices.Contains(call, tc.wantKind)
			}) {
				t.Fatalf("agent start did not use kind %q: calls=%v", tc.wantKind, runner.calls)
			}
		})
	}

	rep := newReplay(t, clock, clock)
	runner := &leadPlacementRunner{workspaces: `{"result":{"workspaces":[]}}`}
	code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "lead-sample",
		"--as", "lead", "--repo", "/synthetic/repository")
	if code != ExitError || !strings.Contains(errOut, "--kind is required") {
		t.Fatalf("unconfigured lead kind exit=%d, stderr=%s", code, errOut)
	}
	for _, call := range runner.calls {
		if len(call) >= 2 && call[0] == "herdr" && call[1] == "workspace" {
			t.Fatalf("missing lead kind must fail before workspace mutation: calls=%v", runner.calls)
		}
	}
}

func TestWorkerSpawnLeadRefusesDisallowedEngineBeforeHerdr(t *testing.T) {
	rep := newReplay(t, clock, clock)
	runner := &leadPlacementRunner{workspaces: `{"result":{"workspaces":[]}}`}
	code, out, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1",
		"worker", "spawn", "lead-sample", "--kind", "codex", "--as", "lead", "--repo", "/synthetic/repository", "--json")
	if code != ExitRefused || !strings.Contains(out, `"code":"policy_refused"`) {
		t.Fatalf("disallowed lead engine exit=%d out=%s stderr=%s", code, out, errOut)
	}
	for _, call := range runner.calls {
		if len(call) > 0 && call[0] == "herdr" {
			t.Fatalf("disallowed lead engine reached herdr: %v", runner.calls)
		}
	}
}

// worker spawn checks the due time of its initial ask against the cap
// before it opens a tab, so it starts no agent that then has no ask. A due
// time at the cap spawns the worker with its ask.
func TestWorkerSpawnRefusesADueOverTheCapBeforeOpeningATab(t *testing.T) {
	t.Parallel()
	rep := newReplay(t, clock, clock)
	runner := &workerFlowRunner{
		wtDir:  t.TempDir(),
		agents: `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
	}
	// runWorkerCLI runs at 2026-12-19T00:00:00Z.
	for _, due := range []string{"+4h0m1s", "2026-12-19T13:30:00+09:00"} {
		runner.calls = nil
		code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "w-late",
			"--kind", "codex", "--ask", "Implement feature X", "--due", due)
		for _, c := range runner.calls {
			if len(c) >= 2 && c[0] == "herdr" && (c[1] == "tab" || c[1] == "worktree" || c[1] == "agent" && len(c) >= 3 && c[2] == "start") {
				t.Fatalf("--due %s: spawn ran %v before it refused the due time", due, c)
			}
		}
		if code != ExitRefused || !strings.Contains(errOut, "invalid --due") {
			t.Fatalf("--due %s: exit=%d, stderr=%s; want %d and the invalid --due failure", due, code, errOut, ExitRefused)
		}
	}
	code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "w-cap",
		"--kind", "codex", "--ask", "Implement feature X", "--due", "+4h")
	if code != ExitOK {
		t.Fatalf("--due +4h: exit=%d, stderr=%s", code, errOut)
	}
}

func TestWorkerSpawnUsesCallerPaneWhenLiveNameIsBlank(t *testing.T) {
	t.Parallel()
	rep := newReplay(t, clock, clock)
	runner := &workerFlowRunner{agents: `{"result":{"agents":[
		{"name":"","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}
	]}}`}
	code, _, errOut := runWorkerCLI(context.Background(), rep, runner, "w1:p1", "worker", "spawn", "w-place", "--kind", "claude")
	if got := strings.Join(runner.tabArgs, " "); code != ExitOK || !strings.Contains(got, "--workspace w1 --cwd /work") {
		t.Fatalf("spawn exit=%d, tab args=%q, stderr=%s", code, got, errOut)
	}
}

func TestWorkerSpawnCollectAndCleanupFlow(t *testing.T) {
	t.Parallel()
	rep := newReplay(t, clock, clock)
	rep.closeRoles("w1", "lead")
	wtDir := filepath.Join(rep.home(), "wt-impl")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}

	runner := &workerFlowRunner{
		wtDir: wtDir,
		agents: fmt.Sprintf(`{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}
		]}}`),
		dirtyByPath: map[string]bool{},
	}

	runCLI := func(paneID string, args ...string) (int, string, string) {
		return runWorkerCLI(context.Background(), rep, runner, paneID, args...)
	}

	// 1. Input validation checks.
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-bad", "--kind", "codex", "--implementation"); code != ExitError {
		t.Fatalf("missing --repo/--branch exit=%d, want 1", code)
	}
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-bad", "--kind", "codex", "--implementation", "--repo", "/tmp/r", "--branch", "--flag"); code != ExitError {
		t.Fatalf("leading '-' --branch exit=%d, want 1", code)
	}
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-bad", "--kind", "codex", "--implementation", "--repo", "/tmp/r", "--branch", "ok", "--cwd", "/tmp"); code != ExitError {
		t.Fatalf("--cwd with --implementation exit=%d, want 1", code)
	}
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-bad", "--kind", "codex", "--branch", "feat/x"); code != ExitError {
		t.Fatalf("--branch without --implementation exit=%d, want 1", code)
	}
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-bad", "--kind", "codex", "--ask", "   "); code != ExitError {
		t.Fatalf("blank --ask exit=%d, want 1", code)
	}
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-bad", "--kind", "codex", "--timeout", "1s"); code != ExitError {
		t.Fatalf("too-short --timeout exit=%d, want 1", code)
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
	if spawnResp.Data.Role.Role != "worker-sol-impl" || spawnResp.Data.Role.ParentRole != "meta" ||
		spawnResp.Data.Role.Tier != "worker" || spawnResp.Data.Role.WorktreePath != wtDir ||
		spawnResp.Data.InitialID == "" {
		t.Fatalf("unexpected spawn data: %+v", spawnResp.Data)
	}

	// Now w-impl is live in herdr.
	runner.agents = fmt.Sprintf(`{"result":{"agents":[
		{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"},
		{"name":"worker-sol-impl","agent":"codex","pane_id":"w99:p1","tab_id":"w99:t1","workspace_id":"w99","cwd":%q,"agent_status":"idle"}
	]}}`, wtDir)

	// 3. D-1 Option A: w-impl (a worker) cannot spawn a child!
	if code, _, errOut := runCLI("w99:p1", "worker", "spawn", "rogue", "--kind", "claude"); code != ExitRefused {
		t.Fatalf("worker spawning child exit=%d, want 2 (stderr=%s)", code, errOut)
	}

	// 4. Meta spawns a non-implementation worker tab in the parent workspace.
	if code, _, errOut := runCLI("w1:p1", "worker", "spawn", "worker-sol-review", "--kind", "claude", "--task", "review"); code != ExitOK {
		t.Fatalf("spawn worker-sol-review exit=%d, stderr=%s", code, errOut)
	}
	runner.agents = fmt.Sprintf(`{"result":{"agents":[
		{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"},
		{"name":"worker-sol-impl","agent":"codex","pane_id":"w99:p1","tab_id":"w99:t1","workspace_id":"w99","cwd":%q,"agent_status":"idle"},
		{"name":"worker-sol-review","agent":"claude","pane_id":"w1:p9","tab_id":"w1:t9","workspace_id":"w1","cwd":"/work","agent_status":"idle"}
	]}}`, wtDir)

	// 5. --remove-worktree on a non-worktree tab role is refused and never touches parent workspace!
	runner.calls = nil
	if code, _, _ := runCLI("w1:p1", "worker", "collect", "worker-sol-review", "--remove-worktree"); code != ExitError {
		t.Fatalf("collect tab role with --remove-worktree exit=%d, want 1", code)
	}
	for _, c := range runner.calls {
		if len(c) >= 3 && c[1] == "worktree" && c[2] == "remove" {
			t.Fatalf("must not invoke worktree remove for tab role: %v", runner.calls)
		}
	}

	// 6. Collecting meta is refused.
	if code, _, _ := runCLI("w1:p1", "worker", "collect", "meta", "--force"); code != ExitRefused {
		t.Fatalf("collect meta exit=%d, want 2", code)
	}

	// 7. worker list --json wraps in {"roles":[...]} and --tree prints hierarchy.
	code, out, errOut = runCLI("w1:p1", "worker", "list", "--json")
	if code != ExitOK {
		t.Fatalf("worker list --json exit=%d err=%s", code, errOut)
	}
	var listResp struct {
		Data struct {
			Roles []map[string]any `json:"roles"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &listResp); err != nil || len(listResp.Data.Roles) < 3 {
		t.Fatalf("unexpected worker list --json: %s (err=%v)", out, err)
	}
	code, out, errOut = runCLI("w1:p1", "worker", "list", "--tree")
	if code != ExitOK || !strings.Contains(out, "meta") || !strings.Contains(out, "worker-sol-impl") || !strings.Contains(out, "worker-sol-review") {
		t.Fatalf("worker list --tree exit=%d out=%q err=%q", code, out, errOut)
	}

	// 8. Dirty worktree blocks bare worker collect w-impl even before DB write.
	runner.dirtyByPath[wtDir] = true
	if code, _, errOut := runCLI("w1:p1", "worker", "collect", "w-impl"); code != ExitRefused || !strings.Contains(errOut, "uncommitted changes") {
		t.Fatalf("dirty bare collect exit=%d, stderr=%s", code, errOut)
	}
	runner.dirtyByPath[wtDir] = false

	// 9. Clean worktree but open initial ask -> refused without --force.
	if code, _, _ := runCLI("w1:p1", "worker", "collect", "w-impl"); code != ExitRefused {
		t.Fatalf("collect with open ask exit=%d, want 2", code)
	}

	// 10. Force-collect with --remove-worktree when herdr fails leaves role in collected (recoverable via cleanup).
	runner.failWorktreeRem = true
	if code, _, _ := runCLI("w1:p1", "worker", "collect", "w-impl", "--remove-worktree", "--force"); code != ExitTempFail {
		t.Fatalf("failing remove-worktree exit=%d, want 75", code)
	}
	runner.failWorktreeRem = false

	// 11. Because w-impl still has an open ask, cleanup classifies it HIGH risk and refuses without --force!
	code, out, errOut = runCLI("w1:p1", "cleanup", "--dry-run", "--json")
	if code != ExitOK {
		t.Fatalf("cleanup --dry-run --json exit=%d err=%s", code, errOut)
	}
	var cleanResp struct {
		Data struct {
			Items []cleanupItem `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &cleanResp); err != nil || len(cleanResp.Data.Items) != 1 || cleanResp.Data.Items[0].Risk != RiskHigh {
		t.Fatalf("expected 1 high-risk cleanup item for open ask, got %s (err=%v)", out, err)
	}

	// --dry-run and --apply are mutually exclusive.
	if code, _, _ := runCLI("w1:p1", "cleanup", "--dry-run", "--apply"); code != ExitError {
		t.Fatalf("--dry-run --apply exit=%d, want 1", code)
	}

	// cleanup --apply --force when herdr fails reports partial failure (ExitTempFail), never silently succeeds!
	runner.failWorktreeRem = true
	code, out, _ = runCLI("w1:p1", "cleanup", "--apply", "--force")
	if code != ExitTempFail || !strings.Contains(out, "failed") {
		t.Fatalf("cleanup failure exit=%d, want 75, out=%q", code, out)
	}
	runner.failWorktreeRem = false

	// cleanup --apply --force now removes w-impl's worktree cleanly.
	runner.calls = nil
	code, out, errOut = runCLI("w1:p1", "cleanup", "--apply", "--force")
	if code != ExitOK || !strings.Contains(out, "[high] applied worker-sol-impl") {
		t.Fatalf("cleanup --apply --force exit=%d out=%q err=%q", code, out, errOut)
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

	// 12. Startup failure rolls back freshly created tab with `--` AND implementation worktree with an unforced `worktree remove`.
	runner.failStart = true
	runner.calls = nil
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-fail-tab", "--kind", "claude"); code != ExitTempFail {
		t.Fatalf("failed tab start exit=%d, want 75", code)
	}
	rolledBackTab := false
	for _, c := range runner.calls {
		if slices.Equal(c, []string{"herdr", "tab", "close", "w1:t9"}) {
			rolledBackTab = true
		}
	}
	if !rolledBackTab {
		t.Fatalf("expected rollback tab close -- w1:t9, calls=%v", runner.calls)
	}

	runner.calls = nil
	if code, _, _ := runCLI("w1:p1", "worker", "spawn", "w-fail-wt", "--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/fail"); code != ExitTempFail {
		t.Fatalf("failed impl start exit=%d, want 75", code)
	}
	rolledBackWT := false
	for _, c := range runner.calls {
		if slices.Equal(c, []string{"herdr", "worktree", "remove", "--workspace", "w99"}) {
			rolledBackWT = true
		}
	}
	if !rolledBackWT {
		t.Fatalf("expected rollback worktree remove, calls=%v", runner.calls)
	}
}

type adoptTestRunner struct {
	agents string
	calls  []string
}

func (r *adoptTestRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, line)
	if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
		return []byte(r.agents), nil
	}
	if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "rename" {
		return []byte(`{"result":{"ok":true}}`), nil
	}
	return nil, errors.New("unexpected command: " + line)
}

func TestWorkerAdoptRenameMovesStoreAndHerdrName(t *testing.T) {
	rep := newReplay(t, clock, clock)
	runner := &adoptTestRunner{agents: `{"result":{"agents":[
		{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"},
		{"name":"old-lead","agent":"claude","pane_id":"w2:p1","tab_id":"w2:t1","agent_status":"idle"}
	]}}`}
	var out, errOut bytes.Buffer
	env := Env{
		Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string {
			switch k {
			case "HOME":
				return rep.home()
			case "XDG_CONFIG_HOME":
				return rep.configHome
			case "XDG_STATE_HOME":
				return rep.stateHome
			}
			return ""
		},
		Runner: runner,
		Now:    func() time.Time { return time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC) },
	}
	code := Run(context.Background(), []string{"worker", "adopt", "old-lead", "--rename", "lead-demo", "--project", "demo", "--json"}, env)
	if code != ExitOK {
		t.Fatalf("adopt --rename: code=%d out=%s err=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), `"role":"lead-demo"`) || !strings.Contains(out.String(), `"project":"demo"`) {
		t.Fatalf("renamed role and project missing from response: %s", out.String())
	}
	if !slices.Contains(runner.calls, "herdr agent rename w2:p1 lead-demo") {
		t.Fatalf("herdr was not renamed to destination role: calls=%v", runner.calls)
	}
	if err := store.Read(context.Background(), filepath.Join(rep.stateHome, "herdarchy"), func(s *store.Snapshot) error {
		if _, ok, err := s.Role("old-lead"); err != nil {
			return err
		} else if ok {
			t.Fatal("old role remains in store")
		}
		role, ok, err := s.Role("lead-demo")
		if err != nil {
			return err
		}
		if !ok || role.Project != "demo" {
			t.Fatalf("renamed role = %+v, exists=%v", role, ok)
		}
		return nil
	}); err != nil {
		t.Fatalf("read renamed store role: %v", err)
	}
}

func TestWorkerAdoptRenameRollsHerdrBackWhenStoreRenameFails(t *testing.T) {
	rep := newReplay(t, clock, clock)
	root := filepath.Join(rep.stateHome, "herdarchy")
	storetest.Exec(t, root, `CREATE TRIGGER reject_role_rename BEFORE UPDATE OF role ON roles WHEN NEW.role='lead-demo' BEGIN SELECT RAISE(ABORT,'fixture rejection'); END`)
	runner := &adoptTestRunner{agents: `{"result":{"agents":[
		{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"},
		{"name":"old-lead","agent":"claude","pane_id":"w2:p1","tab_id":"w2:t1","agent_status":"idle"}
	]}}`}
	var out, errOut bytes.Buffer
	env := Env{
		Stdout: &out, Stderr: &errOut,
		Getenv: func(k string) string {
			switch k {
			case "HOME":
				return rep.home()
			case "XDG_CONFIG_HOME":
				return rep.configHome
			case "XDG_STATE_HOME":
				return rep.stateHome
			}
			return ""
		},
		Runner: runner,
		Now:    func() time.Time { return time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC) },
	}
	code := Run(context.Background(), []string{"worker", "adopt", "old-lead", "--rename", "lead-demo", "--as", "lead"}, env)
	if code != ExitTempFail || !strings.Contains(errOut.String(), "fixture rejection") {
		t.Fatalf("failed store rename: code=%d err=%s", code, errOut.String())
	}
	if !slices.Contains(runner.calls, "herdr agent rename w2:p1 lead-demo") || !slices.Contains(runner.calls, "herdr agent rename w2:p1 old-lead") {
		t.Fatalf("herdr rename and rollback calls missing: %v", runner.calls)
	}
	if err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
		if _, ok, err := s.Role("old-lead"); err != nil {
			return err
		} else if !ok {
			t.Fatal("original role disappeared after rollback")
		}
		if _, ok, err := s.Role("lead-demo"); err != nil {
			return err
		} else if ok {
			t.Fatal("destination role remains after rollback")
		}
		return nil
	}); err != nil {
		t.Fatalf("read after rollback: %v", err)
	}
}

func TestWorkerAdoptCLI(t *testing.T) {
	t.Parallel()
	rep := newReplay(t, clock, clock)
	runner := &adoptTestRunner{
		agents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},
			{"name":"orch-root","agent":"claude","pane_id":"w2:p1","tab_id":"w2:t1","workspace_id":"w2","agent_status":"idle"},
			{"name":"","agent":"codex","pane_id":"w2:p2","tab_id":"w2:t2","workspace_id":"w2","agent_status":"working"},
			{"name":"","agent":"codex","pane_id":"w2:p3","tab_id":"w2:t3","workspace_id":"w2","agent_status":"idle"},
			{"name":"dup-agent","agent":"codex","pane_id":"w3:p1","tab_id":"w3:t1","workspace_id":"w3","agent_status":"idle"},
			{"name":"dup-agent","agent":"codex","pane_id":"w3:p2","tab_id":"w3:t2","workspace_id":"w3","agent_status":"idle"}
		]}}`,
	}

	runCLI := func(args ...string) (int, string, string) {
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
				}
				return ""
			},
			Runner: runner,
			Now:    func() time.Time { return time.Date(2026, 12, 20, 2, 0, 0, 0, time.UTC) },
		}
		return Run(context.Background(), args, env), out.String(), errOut.String()
	}

	// 1. Adopt a manually started lead (defaults to tier=lead, parent_role=meta).
	code, out, errOut := runCLI("worker", "adopt", "orch-root", "--json")
	if code != ExitOK || !strings.Contains(out, `"role":"orch-root"`) || !strings.Contains(out, `"tier":"lead"`) || !strings.Contains(out, `"pane_id":"w2:p1"`) {
		t.Fatalf("adopt orch-root: code=%d out=%s err=%s", code, out, errOut)
	}

	// 2. Re-adopting the same role on the same pane is idempotent and refreshes tab_id.
	runner.agents = strings.Replace(runner.agents, `"tab_id":"w2:t1"`, `"tab_id":"w2:t9"`, 1)
	code, out, errOut = runCLI("worker", "adopt", "orch-root", "--json")
	if code != ExitOK || !strings.Contains(out, `"tab_id":"w2:t9"`) {
		t.Fatalf("re-adopt orch-root: code=%d out=%s err=%s", code, out, errOut)
	}

	// 3. Adopting a worker without --parent is refused BEFORE renaming the unnamed pane.
	runner.calls = nil
	if code, _, _ := runCLI("worker", "adopt", "w-orphan", "--pane", "w2:p2", "--as", "worker"); code != ExitRefused {
		t.Fatalf("adopt worker without parent exit=%d, want 2", code)
	}
	if strings.Contains(strings.Join(runner.calls, "\n"), "agent rename") {
		t.Fatalf("refused adopt must not mutate herdr via agent rename: %v", runner.calls)
	}

	// 4. Adopting an unnamed pane with --parent renames it in herdr and records it as worker.
	runner.calls = nil
	code, out, errOut = runCLI("worker", "adopt", "w-adopted", "--pane", "w2:p2", "--parent", "orch-root", "--json")
	if code != ExitOK || !strings.Contains(out, `"tier":"worker"`) || !strings.Contains(out, `"parent_role":"orch-root"`) {
		t.Fatalf("adopt unnamed worker: code=%d out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(strings.Join(runner.calls, "\n"), "herdr agent rename w2:p2 w-adopted") {
		t.Fatalf("expected herdr agent rename for unnamed pane, calls=%v", runner.calls)
	}

	// 5. Adopting meta binds pane_id/tab_id cleanly with tier=meta.
	code, out, errOut = runCLI("worker", "adopt", "meta", "--json")
	if code != ExitOK || !strings.Contains(out, `"tier":"meta"`) || !strings.Contains(out, `"pane_id":"w1:p1"`) {
		t.Fatalf("adopt meta: code=%d out=%s err=%s", code, out, errOut)
	}

	// 6. Refuses duplicate herdr name, store pane collision, conflicting active pane,
	// changed tier/parent on re-adopt, and conflicting --kind — all without calling agent rename.
	runner.calls = nil
	if code, _, _ := runCLI("worker", "adopt", "dup-agent"); code != ExitRefused {
		t.Fatalf("ambiguous adopt exit=%d, want 2", code)
	}
	if code, _, errOut := runCLI("worker", "adopt", "other-name", "--pane", "w2:p1"); code != ExitRefused || !strings.Contains(errOut, "already named") {
		t.Fatalf("adopt pane named differently: code=%d err=%s", code, errOut)
	}
	// Live herdr duplicate name collision when adopting an unnamed pane w2:p3 as orch-root.
	if code, _, errOut := runCLI("worker", "adopt", "orch-root", "--pane", "w2:p3"); code != ExitRefused || !strings.Contains(errOut, "already named") {
		t.Fatalf("adopt unnamed pane with existing live name: code=%d err=%s", code, errOut)
	}
	// Store pane collision: w2:p2 is unnamed in herdr mock but already owned by active w-adopted in store.
	if code, _, errOut := runCLI("worker", "adopt", "w-hijack", "--pane", "w2:p2", "--parent", "orch-root"); code != ExitRefused || !strings.Contains(errOut, "already owned") {
		t.Fatalf("store pane collision: code=%d err=%s", code, errOut)
	}
	// Store active-role conflict: w-adopted is active on w2:p2, cannot adopt unnamed free pane w2:p3.
	if code, _, errOut := runCLI("worker", "adopt", "w-adopted", "--pane", "w2:p3", "--parent", "orch-root"); code != ExitRefused || !strings.Contains(errOut, "already active") {
		t.Fatalf("active role different pane: code=%d err=%s", code, errOut)
	}
	// Conflicting --kind against detected herdr agent kind.
	if code, _, errOut := runCLI("worker", "adopt", "w-badkind", "--pane", "w2:p3", "--kind", "claude"); code != ExitRefused || !strings.Contains(errOut, "conflicting with --kind") {
		t.Fatalf("conflicting --kind: code=%d err=%s", code, errOut)
	}
	// Explicit conflicting --as on same-pane re-adopt is refused.
	if code, _, errOut := runCLI("worker", "adopt", "orch-root", "--as", "worker", "--parent", "meta"); code != ExitRefused || !strings.Contains(errOut, "cannot re-adopt") {
		t.Fatalf("conflicting --as on re-adopt: code=%d err=%s", code, errOut)
	}
	if strings.Contains(strings.Join(runner.calls, "\n"), "agent rename") {
		t.Fatalf("refused adopts must never invoke herdr agent rename: %v", runner.calls)
	}

	// 7. worker list shows all adopted roles.
	code, out, errOut = runCLI("worker", "list", "--json")
	if code != ExitOK || !strings.Contains(out, `"orch-root"`) || !strings.Contains(out, `"w-adopted"`) || !strings.Contains(out, `"meta"`) {
		t.Fatalf("worker list: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestWorkerCollectDefaultsToCloseAndRecoversNotFound(t *testing.T) {
	t.Parallel()
	rep := newReplay(t, clock, clock)
	wtDir := filepath.Join(rep.home(), "wt-clean")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &workerFlowRunner{
		wtDir: wtDir,
		agents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}
		]}}`,
		dirtyByPath: map[string]bool{},
	}
	runCLI := func(args ...string) (int, string, string) {
		return runWorkerCLI(context.Background(), rep, runner, "w1:p1", args...)
	}
	hasCall := func(want []string) bool {
		return slices.ContainsFunc(runner.calls, func(call []string) bool { return slices.Equal(call, want) })
	}

	// 1. Bare worker collect on a tab role closes its tab and marks closed by default.
	if code, _, errOut := runCLI("worker", "spawn", "w-tab", "--kind", "claude"); code != ExitOK {
		t.Fatalf("spawn w-tab: code=%d err=%s", code, errOut)
	}
	runner.calls = nil
	code, out, errOut := runCLI("worker", "collect", "w-tab", "--json")
	if code != ExitOK || !strings.Contains(out, `"state":"closed"`) {
		t.Fatalf("bare collect w-tab: code=%d out=%s err=%s", code, out, errOut)
	}
	foundTabClose := false
	for _, c := range runner.calls {
		if slices.Equal(c, []string{"herdr", "tab", "close", "w1:t9"}) {
			foundTabClose = true
		}
	}
	if !foundTabClose {
		t.Fatalf("expected tab close on bare collect, calls=%v", runner.calls)
	}

	// 2. --keep-open leaves tab open and marks collected; mutually exclusive with --close.
	if code, _, errOut := runCLI("worker", "spawn", "w-keep", "--kind", "claude"); code != ExitOK {
		t.Fatalf("spawn w-keep: code=%d err=%s", code, errOut)
	}
	if code, _, _ := runCLI("worker", "collect", "w-keep", "--keep-open", "--close"); code != ExitError {
		t.Fatalf("--keep-open --close exit=%d, want 1", code)
	}
	runner.calls = nil
	code, out, errOut = runCLI("worker", "collect", "w-keep", "--keep-open", "--json")
	if code != ExitOK || !strings.Contains(out, `"state":"collected"`) {
		t.Fatalf("collect --keep-open: code=%d out=%s err=%s", code, out, errOut)
	}
	for _, c := range runner.calls {
		if len(c) >= 3 && c[1] == "tab" && c[2] == "close" {
			t.Fatalf("--keep-open must not close tab, calls=%v", runner.calls)
		}
	}
	// Cleanup recovers even if herdr reports tab_not_found.
	runner.tabNotFound = true
	code, out, errOut = runCLI("cleanup", "--apply")
	if code != ExitOK || !strings.Contains(out, "applied worker-sol-keep") {
		t.Fatalf("cleanup tab_not_found: code=%d out=%s err=%s", code, out, errOut)
	}
	runner.tabNotFound = false

	// 3. Bare worker collect on a worktree role removes clean worktree and marks closed.
	if code, _, errOut := runCLI("worker", "spawn", "w-wt1", "--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/wt1"); code != ExitOK {
		t.Fatalf("spawn w-wt1: code=%d err=%s", code, errOut)
	}
	runner.calls = nil
	code, out, errOut = runCLI("worker", "collect", "w-wt1", "--json")
	if code != ExitOK || !strings.Contains(out, `"state":"closed"`) {
		t.Fatalf("bare collect w-wt1: code=%d out=%s err=%s", code, out, errOut)
	}
	if !hasCall([]string{"herdr", "worktree", "remove", "--workspace", "w99"}) {
		t.Fatalf("expected worktree remove on bare collect, calls=%v", runner.calls)
	}

	// 4. --close closes a worktree workspace but keeps the role collected.
	if code, _, errOut := runCLI("worker", "spawn", "w-wt-close", "--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/wt-close"); code != ExitOK {
		t.Fatalf("spawn w-wt-close: code=%d err=%s", code, errOut)
	}
	runner.calls = nil
	code, out, errOut = runCLI("worker", "collect", "w-wt-close", "--close", "--json")
	if code != ExitOK || !strings.Contains(out, `"state":"collected"`) {
		t.Fatalf("collect --close w-wt-close: code=%d out=%s err=%s", code, out, errOut)
	}
	if !hasCall([]string{"herdr", "workspace", "close", "w99"}) || hasCall([]string{"herdr", "worktree", "remove", "--workspace", "w99"}) {
		t.Fatalf("--close must keep the worktree after closing its workspace, calls=%v", runner.calls)
	}

	// 5. workspace_not_found with an existing checkout falls back to Git removal.
	if code, _, errOut := runCLI("worker", "spawn", "w-wt2", "--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/wt2"); code != ExitOK {
		t.Fatalf("spawn w-wt2: code=%d err=%s", code, errOut)
	}
	if code, _, errOut := runCLI("worker", "collect", "w-wt2", "--keep-open"); code != ExitOK {
		t.Fatalf("keep-open w-wt2: code=%d err=%s", code, errOut)
	}
	runner.worktreeNotFound = true
	runner.calls = nil
	code, out, errOut = runCLI("cleanup", "--apply")
	if code != ExitOK || !strings.Contains(out, "applied worker-sol-wt2") {
		t.Fatalf("cleanup workspace_not_found existing dir: code=%d out=%s err=%s", code, out, errOut)
	}
	if !hasCall([]string{"git", "-C", "/tmp/repo", "worktree", "remove", "--", wtDir}) {
		t.Fatalf("existing checkout must invoke raw Git removal after workspace_not_found, calls=%v", runner.calls)
	}

	if code, _, errOut := runCLI("worker", "spawn", "w-wt3", "--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/wt3"); code != ExitOK {
		t.Fatalf("spawn w-wt3: code=%d err=%s", code, errOut)
	}
	if code, _, errOut := runCLI("worker", "collect", "w-wt3", "--keep-open"); code != ExitOK {
		t.Fatalf("keep-open w-wt3: code=%d err=%s", code, errOut)
	}
	runner.pruneError = errors.New("prune failure")
	runner.calls = nil
	code, out, errOut = runCLI("cleanup", "--apply")
	if code != ExitTempFail || !strings.Contains(out+errOut, "git worktree prune failed") {
		t.Fatalf("cleanup prune failure: code=%d out=%s err=%s", code, out, errOut)
	}
	if !hasCall([]string{"herdr", "workspace", "close", "w99"}) || !hasCall([]string{"git", "-C", "/tmp/repo", "worktree", "prune"}) {
		t.Fatalf("missing absent-checkout close/prune calls: %v", runner.calls)
	}
	if hasCall([]string{"git", "-C", "/tmp/repo", "worktree", "remove", "--", wtDir}) {
		t.Fatalf("missing checkout must not invoke raw Git removal: %v", runner.calls)
	}
	runner.pruneError = nil
	runner.calls = nil
	code, out, errOut = runCLI("cleanup", "--apply")
	if code != ExitOK || !strings.Contains(out, "applied worker-sol-wt3") {
		t.Fatalf("cleanup workspace_not_found missing dir: code=%d out=%s err=%s", code, out, errOut)
	}

	// worker collect follows the same fallback for a missing checkout.
	if code, _, errOut := runCLI("worker", "spawn", "w-wt4", "--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/wt4"); code != ExitOK {
		t.Fatalf("spawn w-wt4: code=%d err=%s", code, errOut)
	}
	runner.calls = nil
	code, out, errOut = runCLI("worker", "collect", "w-wt4", "--json")
	if code != ExitOK || !strings.Contains(out, `"state":"closed"`) {
		t.Fatalf("collect workspace_not_found missing dir: code=%d out=%s err=%s", code, out, errOut)
	}
	if !hasCall([]string{"herdr", "workspace", "close", "w99"}) || !hasCall([]string{"git", "-C", "/tmp/repo", "worktree", "prune"}) {
		t.Fatalf("missing checkout must close and prune: %v", runner.calls)
	}
	if hasCall([]string{"git", "-C", "/tmp/repo", "worktree", "remove", "--", wtDir}) {
		t.Fatalf("missing checkout must not invoke raw Git removal: %v", runner.calls)
	}
	runner.worktreeNotFound = false
}

func TestWorktreeRemoveFailedFallbackWithExistingCheckout(t *testing.T) {
	wtDir := filepath.Join(t.TempDir(), "worktree")
	if err := os.Mkdir(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &workerFlowRunner{
		worktreeRemoveError: &command.ExitError{Name: "herdr", Code: 1,
			Stderr: `{"error":{"code":"worktree_remove_failed","message":"worktree is not a working tree"}}`},
	}
	role := store.RoleRecord{Role: "worker-remove-failed", WorkspaceID: "w99", WorktreePath: wtDir, RepoRoot: "/tmp/repo"}
	closed, err := removeWorktreeWithFallback(context.Background(), Env{Runner: runner}, herdr.Client{Runner: runner}, role)
	if closed || err == nil || !strings.Contains(err.Error(), "checkout still exists") {
		t.Fatalf("removeWorktreeWithFallback = (%v, %v), want fallback and actionable existing-checkout error", closed, err)
	}
	hasCall := func(want []string) bool {
		return slices.ContainsFunc(runner.calls, func(call []string) bool { return slices.Equal(call, want) })
	}
	if !hasCall([]string{"herdr", "workspace", "close", "w99"}) || !hasCall([]string{"git", "-C", "/tmp/repo", "worktree", "prune"}) {
		t.Fatalf("worktree_remove_failed must close the workspace and prune: %v", runner.calls)
	}
	if hasCall([]string{"git", "-C", "/tmp/repo", "worktree", "remove", "--", wtDir}) {
		t.Fatalf("worktree_remove_failed must not invoke raw Git removal: %v", runner.calls)
	}
	if err := verifyWorktreeWorkspaceClosed(context.Background(), herdr.Client{Runner: runner}, role.WorkspaceID); err != nil {
		t.Fatalf("workspace should be gone after fallback close: %v", err)
	}
}

// TestDirtyWorktreeIsNeverRemoved checks that neither collect nor cleanup
// removes a linked worktree with uncommitted changes, even with --force.
func TestDirtyWorktreeIsNeverRemoved(t *testing.T) {
	rep := newReplay(t, clock, clock)
	wtDir := filepath.Join(rep.home(), "wt-dirty")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	runner := &workerFlowRunner{
		wtDir: wtDir,
		agents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}
		]}}`,
		dirtyByPath: map[string]bool{wtDir: true},
	}
	runCLI := func(args ...string) (int, string, string) {
		return runWorkerCLI(context.Background(), rep, runner, "w1:p1", args...)
	}
	removed := func() bool {
		for _, c := range runner.calls {
			if len(c) >= 3 && (c[1] == "worktree" && c[2] == "remove" || len(c) >= 5 && c[3] == "worktree" && c[4] == "remove") {
				return true
			}
		}
		return false
	}

	// The open ask makes --force necessary, so --force is exercised for real.
	if code, _, errOut := runCLI("worker", "spawn", "w-dirty", "--kind", "codex", "--implementation",
		"--repo", "/tmp/repo", "--branch", "feat/dirty", "--ask", "Do it", "--due", "+30m"); code != ExitOK {
		t.Fatalf("spawn: code=%d err=%s", code, errOut)
	}

	for _, args := range [][]string{
		{"worker", "collect", "w-dirty", "--force"},
		{"worker", "collect", "w-dirty", "--remove-worktree", "--force"},
	} {
		runner.calls = nil
		code, _, errOut := runCLI(args...)
		if code != ExitRefused || !strings.Contains(errOut, wtDir) ||
			!strings.Contains(errOut, "stash") || !strings.Contains(errOut, "--keep-open") {
			t.Fatalf("%v on dirty worktree: code=%d, want 2; stderr=%s", args, code, errOut)
		}
		if removed() {
			t.Fatalf("%v removed a dirty worktree: calls=%v", args, runner.calls)
		}
	}

	// A failing dirty check counts as dirty.
	runner.dirtyByPath[wtDir] = false
	runner.failStatus = true
	if code, _, errOut := runCLI("worker", "collect", "w-dirty", "--force"); code != ExitRefused {
		t.Fatalf("collect --force with failing git status: code=%d, want 2; stderr=%s", code, errOut)
	}
	runner.failStatus = false
	runner.dirtyByPath[wtDir] = true

	// Keeping the worktree open is still allowed with --force.
	if code, _, errOut := runCLI("worker", "collect", "w-dirty", "--keep-open", "--force"); code != ExitOK {
		t.Fatalf("collect --keep-open --force: code=%d err=%s", code, errOut)
	}

	// cleanup --apply --force keeps the dirty leftover and reports it as kept.
	runner.calls = nil
	code, out, errOut := runCLI("cleanup", "--apply", "--force")
	if code != ExitOK || !strings.Contains(out, "kept") || !strings.Contains(out, "worker-sol-dirty") {
		t.Fatalf("cleanup --apply --force on dirty: code=%d out=%q err=%q", code, out, errOut)
	}
	if removed() {
		t.Fatalf("cleanup --apply --force removed a dirty worktree: calls=%v", runner.calls)
	}

	// Once clean, cleanup removes it, without asking herdr to force.
	runner.dirtyByPath[wtDir] = false
	runner.calls = nil
	code, out, errOut = runCLI("cleanup", "--apply", "--force")
	if code != ExitOK || !strings.Contains(out, "applied worker-sol-dirty") {
		t.Fatalf("cleanup --apply --force on clean: code=%d out=%q err=%q", code, out, errOut)
	}
	if !slices.ContainsFunc(runner.calls, func(c []string) bool {
		return slices.Equal(c, []string{"herdr", "worktree", "remove", "--workspace", "w99"})
	}) {
		t.Fatalf("expected herdr worktree remove without --force, calls=%v", runner.calls)
	}
}

func TestRemoveWorktreeWithEmptyRepoRoot(t *testing.T) {
	for _, exists := range []bool{false, true} {
		t.Run(fmt.Sprintf("directory_exists_%v", exists), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "worktree")
			if exists {
				if err := os.Mkdir(path, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			runner := &workerFlowRunner{}
			role := store.RoleRecord{Role: "worker-empty-root", WorkspaceID: "w99", WorktreePath: path}
			closed, err := removeWorktreeWithFallback(context.Background(), Env{Runner: runner}, herdr.Client{Runner: runner}, role)
			if exists && (err == nil || !strings.Contains(err.Error(), "repo_root is empty") || !strings.Contains(err.Error(), "repair")) || !exists && err != nil || exists == closed {
				t.Fatalf("removeWorktreeWithFallback = (%v, %v), want close=%v", closed, err, !exists)
			}
			if !exists && !slices.ContainsFunc(runner.calls, func(call []string) bool {
				return slices.Equal(call, []string{"herdr", "workspace", "close", "w99"})
			}) {
				t.Fatalf("missing workspace close for absent worktree: %v", runner.calls)
			}
		})
	}
}

func TestRemovalFailsClosedWhenWorkspaceRemainsListed(t *testing.T) {
	for _, tc := range []struct {
		name, role string
		cleanup    bool
	}{{"collect", "w-still-open", false}, {"cleanup", "w-cleanup-still-open", true}} {
		t.Run(tc.name, func(t *testing.T) {
			rep := newReplay(t, clock, clock)
			runner := &workerFlowRunner{wtDir: filepath.Join(rep.home(), tc.role), dirtyByPath: map[string]bool{}, agents: `{"result":{"agents":[
				{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}
			]}}`}
			runCLI := func(args ...string) (int, string, string) {
				return runWorkerCLI(context.Background(), rep, runner, "w1:p1", args...)
			}
			if code, _, stderr := runCLI("worker", "spawn", tc.role, "--kind", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/still-open"); code != ExitOK {
				t.Fatalf("spawn: exit=%d stderr=%s", code, stderr)
			}
			args := []string{"worker", "collect", tc.role, "--json"}
			if tc.cleanup {
				if code, _, stderr := runCLI("worker", "collect", tc.role, "--keep-open"); code != ExitOK {
					t.Fatalf("collect --keep-open: exit=%d stderr=%s", code, stderr)
				}
				args = []string{"cleanup", "--apply"}
			}
			runner.workspaceListOverride = `{"id":"cli:workspace:list","result":{"type":"workspace_list","workspaces":[{"workspace_id":"w99"}]}}`
			code, out, stderr := runCLI(args...)
			if code != ExitTempFail || !strings.Contains(out+stderr, "still present after worktree removal") {
				t.Fatalf("%s must fail closed for a remaining workspace: exit=%d out=%s stderr=%s", tc.name, code, out, stderr)
			}
		})
	}
}
