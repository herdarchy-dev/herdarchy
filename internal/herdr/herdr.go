// Package herdr reads live agent state from the herdr CLI.
package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

// ErrUnavailable means herdr could not be asked for its state,
// or answered with output that does not match the expected shape.
var ErrUnavailable = errors.New("herdr state unavailable")

// AgentSession identifies the agent session herdr tracks for a pane.
type AgentSession struct {
	Agent  string `json:"agent"`
	Kind   string `json:"kind"`
	Source string `json:"source"`
	Value  string `json:"value"`
}

// Agent is one entry of `herdr agent list`.
// Name is empty for agents that were started without a name.
type Agent struct {
	Name           string            `json:"name"`
	Agent          string            `json:"agent"`
	PaneID         string            `json:"pane_id"`
	Revision       int64             `json:"revision"`
	StateChangeSeq int64             `json:"state_change_seq"`
	TabID          string            `json:"tab_id"`
	WorkspaceID    string            `json:"workspace_id"`
	CWD            string            `json:"cwd"`
	ForegroundCWD  string            `json:"foreground_cwd"`
	Status         string            `json:"agent_status"`
	Tokens         map[string]string `json:"tokens"`
	AgentSession   *AgentSession     `json:"agent_session,omitempty"`
}

// Process is one foreground process from `herdr pane process-info`.
type Process struct {
	PID  int      `json:"pid"`
	Name string   `json:"name"`
	Argv []string `json:"argv"`
}

// WorkspaceWorktree describes the Git worktree attached to a Herdr workspace.
type WorkspaceWorktree struct {
	CheckoutPath     string `json:"checkout_path"`
	IsLinkedWorktree bool   `json:"is_linked_worktree"`
	RepoKey          string `json:"repo_key"`
	RepoName         string `json:"repo_name"`
	RepoRoot         string `json:"repo_root"`
}

// Workspace is one entry of `herdr workspace list`.
type Workspace struct {
	WorkspaceID string             `json:"workspace_id"`
	Label       string             `json:"label"`
	Worktree    *WorkspaceWorktree `json:"worktree,omitempty"`
}

// SupportsNudge reports whether agentCLI is a host without asyncRewake that
// Herdarchy wakes with an empty-input-guarded nudge when idle.
// Claude Code uses asyncRewake and is never nudged.
func SupportsNudge(agentCLI string) bool {
	return agentCLI == "codex" || agentCLI == "agy"
}

// State is the lifecycle state of a role in one agent list.
type State string

// The states herdr reports, and Gone for a role it does not list.
const (
	Working State = "working"
	Idle    State = "idle"
	Done    State = "done"
	// Blocked: herdr recognized an approval or question dialog.
	Blocked State = "blocked"
	// Unknown: an agent is there, but herdr cannot tell what it is doing.
	Unknown State = "unknown"
	Gone    State = "gone"
)

// Waiting reports whether the role is waiting for input: idle, done or
// blocked. A working role and an unknown one are not.
func (s State) Waiting() bool { return s == Idle || s == Done || s == Blocked }

// Roles is the state of each named agent in one agent list.
type Roles map[string]State

// RolesOf indexes the named agents of a list by name. A status herdr does
// not document is Unknown, and so is a name listed twice, since the list
// then cannot tell which agent is the role. Either changes that role only.
// Agents without a name are left out.
func RolesOf(agents []Agent) Roles {
	roles := Roles{}
	for _, a := range agents {
		if a.Name == "" {
			continue
		}
		s := State(a.Status)
		switch s {
		case Working, Idle, Done, Blocked, Unknown:
		default:
			s = Unknown
		}
		if _, dup := roles[a.Name]; dup {
			s = Unknown
		}
		roles[a.Name] = s
	}
	return roles
}

// State returns the state of role, or Gone when the list does not have it.
func (r Roles) State(role string) State {
	if s, ok := r[role]; ok {
		return s
	}
	return Gone
}

// Client calls the herdr binary on PATH through a Runner.
type Client struct {
	Runner command.Runner
}

// NotificationShow displays a Herdr notification with optional body and sound.
func (c Client) NotificationShow(ctx context.Context, title, body, sound string) error {
	args := []string{"notification", "show"}
	if sound != "" {
		args = append(args, "--sound", sound)
	}
	if body != "" {
		args = append(args, "--body", body)
	}
	args = append(args, title)
	if _, err := c.Runner.Run(ctx, "herdr", args...); err != nil {
		return fmt.Errorf("%w: notification show: %v", ErrUnavailable, err)
	}
	return nil
}

// AgentList returns the agents of the current herdr server.
// Every failure wraps ErrUnavailable.
func (c Client) AgentList(ctx context.Context) ([]Agent, error) {
	out, err := c.Runner.Run(ctx, "herdr", "agent", "list")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp struct {
		Result *struct {
			Agents *[]Agent `json:"agents"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("%w: agent list: %v", ErrUnavailable, err)
	}
	if resp.Result == nil || resp.Result.Agents == nil {
		return nil, fmt.Errorf("%w: agent list: no result.agents in the output", ErrUnavailable)
	}
	return *resp.Result.Agents, nil
}

// WorkspaceList returns the workspaces of the current herdr server.
// Every failure wraps ErrUnavailable.
func (c Client) WorkspaceList(ctx context.Context) ([]Workspace, error) {
	out, err := c.Runner.Run(ctx, "herdr", "workspace", "list")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp struct {
		Result *struct {
			Workspaces *[]Workspace `json:"workspaces"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("%w: workspace list: %v", ErrUnavailable, err)
	}
	if resp.Result == nil || resp.Result.Workspaces == nil {
		return nil, fmt.Errorf("%w: workspace list: no result.workspaces in the output", ErrUnavailable)
	}
	return *resp.Result.Workspaces, nil
}

// PaneRead returns the raw visible text (including ANSI sequences) of paneID.
// Every failure wraps ErrUnavailable.
func (c Client) PaneRead(ctx context.Context, paneID string) (string, error) {
	out, err := c.Runner.Run(ctx, "herdr", "pane", "read", "--source", "visible", "--raw", paneID)
	if err != nil {
		return "", fmt.Errorf("%w: pane read %s: %v", ErrUnavailable, paneID, err)
	}
	return string(out), nil
}

// PaneReadVisibleTail returns up to 25 lines from the visible pane output.
func (c Client) PaneReadVisibleTail(ctx context.Context, paneID string) (string, error) {
	if err := safeArg("pane", paneID); err != nil {
		return "", err
	}
	out, err := c.Runner.Run(ctx, "herdr", "pane", "read", paneID, "--source", "visible", "--lines", "25")
	if err != nil {
		return "", fmt.Errorf("%w: pane read %s: %v", ErrUnavailable, paneID, err)
	}
	return string(out), nil
}

// PaneProcessInfo returns foreground process arguments for paneID.
func (c Client) PaneProcessInfo(ctx context.Context, paneID string) ([]Process, error) {
	if err := safeArg("pane", paneID); err != nil {
		return nil, err
	}
	out, err := c.Runner.Run(ctx, "herdr", "pane", "process-info", "--pane", paneID)
	if err != nil {
		return nil, fmt.Errorf("%w: pane process-info %s: %v", ErrUnavailable, paneID, err)
	}
	var resp struct {
		Result struct {
			Info struct {
				Processes []Process `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("%w: pane process-info %s: %v", ErrUnavailable, paneID, err)
	}
	return resp.Result.Info.Processes, nil
}

// AgentPrompt submits text to target via `herdr agent prompt`.
// Every failure wraps ErrUnavailable.
func (c Client) AgentPrompt(ctx context.Context, target, text string) error {
	if _, err := c.Runner.Run(ctx, "herdr", "agent", "prompt", target, text); err != nil {
		return fmt.Errorf("%w: agent prompt %s: %v", ErrUnavailable, target, err)
	}
	return nil
}

// AgentRename assigns name to target (a pane ID or existing agent name) via `herdr agent rename`.
func (c Client) AgentRename(ctx context.Context, target, name string) error {
	if err := safeArg("target", target); err != nil {
		return err
	}
	if err := safeArg("name", name); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "agent", "rename", target, name); err != nil {
		return fmt.Errorf("%w: agent rename %s -> %s: %v", ErrUnavailable, target, name, err)
	}
	return nil
}

// AgentClearName removes the agent name of target via `herdr agent rename <target> --clear`.
func (c Client) AgentClearName(ctx context.Context, target string) error {
	if err := safeArg("target", target); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "agent", "rename", target, "--clear"); err != nil {
		return fmt.Errorf("%w: agent rename %s --clear: %v", ErrUnavailable, target, err)
	}
	return nil
}

// PaneRef identifies a newly created pane/tab/workspace from herdr.
type PaneRef struct {
	WorkspaceID  string
	TabID        string
	PaneID       string
	WorktreePath string
	RepoRoot     string
}

type herdrCreateResp struct {
	Result *struct {
		Workspace *struct {
			WorkspaceID string `json:"workspace_id"`
			Worktree    *struct {
				CheckoutPath string `json:"checkout_path"`
				RepoRoot     string `json:"repo_root"`
			} `json:"worktree"`
		} `json:"workspace"`
		Tab *struct {
			TabID string `json:"tab_id"`
		} `json:"tab"`
		RootPane *struct {
			PaneID      string `json:"pane_id"`
			TabID       string `json:"tab_id"`
			WorkspaceID string `json:"workspace_id"`
		} `json:"root_pane"`
	} `json:"result"`
}

func parseCreateResp(op string, out []byte) (PaneRef, error) {
	var resp herdrCreateResp
	if err := json.Unmarshal(out, &resp); err != nil {
		return PaneRef{}, fmt.Errorf("%w: %s: %v", ErrUnavailable, op, err)
	}
	if resp.Result == nil || resp.Result.RootPane == nil || resp.Result.RootPane.PaneID == "" {
		return PaneRef{}, fmt.Errorf("%w: %s: missing root_pane in output", ErrUnavailable, op)
	}
	ref := PaneRef{
		PaneID:      resp.Result.RootPane.PaneID,
		TabID:       resp.Result.RootPane.TabID,
		WorkspaceID: resp.Result.RootPane.WorkspaceID,
	}
	if resp.Result.Tab != nil && resp.Result.Tab.TabID != "" {
		ref.TabID = resp.Result.Tab.TabID
	}
	if resp.Result.Workspace != nil {
		if resp.Result.Workspace.WorkspaceID != "" {
			ref.WorkspaceID = resp.Result.Workspace.WorkspaceID
		}
		if resp.Result.Workspace.Worktree != nil {
			ref.WorktreePath = resp.Result.Workspace.Worktree.CheckoutPath
			ref.RepoRoot = resp.Result.Workspace.Worktree.RepoRoot
		}
	}
	return ref, nil
}

func safeArg(name, val string) error {
	if val == "" || val[0] == '-' {
		return fmt.Errorf("unsafe %s %q", name, val)
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("unsafe %s %q", name, val)
		}
	}
	return nil
}

// TabCreate opens a new background tab in workspaceID at cwd. Each env
// entry, KEY=VALUE, is set in the tab's shell.
func (c Client) TabCreate(ctx context.Context, workspaceID, cwd, label string, env []string) (PaneRef, error) {
	args := []string{"tab", "create", "--no-focus"}
	if workspaceID != "" {
		if err := safeArg("workspace", workspaceID); err != nil {
			return PaneRef{}, err
		}
		args = append(args, "--workspace", workspaceID)
	}
	if cwd != "" {
		if err := safeArg("cwd", cwd); err != nil {
			return PaneRef{}, err
		}
		args = append(args, "--cwd", cwd)
	}
	if label != "" {
		if err := safeArg("label", label); err != nil {
			return PaneRef{}, err
		}
		args = append(args, "--label", label)
	}
	for _, kv := range env {
		if err := safeArg("env", kv); err != nil {
			return PaneRef{}, err
		}
		args = append(args, "--env", kv)
	}
	out, err := c.Runner.Run(ctx, "herdr", args...)
	if err != nil {
		return PaneRef{}, fmt.Errorf("%w: tab create: %v", ErrUnavailable, err)
	}
	return parseCreateResp("tab create", out)
}

// WorkspaceCreate creates a shell-only workspace at cwd without focusing it.
func (c Client) WorkspaceCreate(ctx context.Context, cwd, label string) (PaneRef, error) {
	if err := safeArg("cwd", cwd); err != nil {
		return PaneRef{}, err
	}
	args := []string{"workspace", "create", "--no-focus", "--cwd", cwd}
	if label != "" {
		if err := safeArg("label", label); err != nil {
			return PaneRef{}, err
		}
		args = append(args, "--label", label)
	}
	out, err := c.Runner.Run(ctx, "herdr", args...)
	if err != nil {
		return PaneRef{}, fmt.Errorf("%w: workspace create: %v", ErrUnavailable, err)
	}
	return parseCreateResp("workspace create", out)
}

// WorktreeCreate creates and opens a Git worktree-backed workspace.
func (c Client) WorktreeCreate(ctx context.Context, repoPath, branch, base, label string) (PaneRef, error) {
	if err := safeArg("repo", repoPath); err != nil {
		return PaneRef{}, err
	}
	if err := safeArg("branch", branch); err != nil {
		return PaneRef{}, err
	}
	args := []string{"worktree", "create", "--no-focus", "--cwd", repoPath, "--branch", branch}
	if base != "" {
		if err := safeArg("base", base); err != nil {
			return PaneRef{}, err
		}
		args = append(args, "--base", base)
	}
	if label != "" {
		if err := safeArg("label", label); err != nil {
			return PaneRef{}, err
		}
		args = append(args, "--label", label)
	}
	out, err := c.Runner.Run(ctx, "herdr", args...)
	if err != nil {
		return PaneRef{}, fmt.Errorf("%w: worktree create: %v", ErrUnavailable, err)
	}
	return parseCreateResp("worktree create", out)
}

// AgentStart launches kind in paneID as name and waits for readiness.
func (c Client) AgentStart(ctx context.Context, name, kind, paneID string, timeoutMs int, extraArgs []string) error {
	return c.AgentStartWithEnv(ctx, name, kind, paneID, timeoutMs, nil, extraArgs)
}

// AgentStartWithEnv launches kind in paneID with extra environment values and
// waits for readiness. Each env entry must be a KEY=VALUE assignment.
func (c Client) AgentStartWithEnv(ctx context.Context, name, kind, paneID string, timeoutMs int, env, extraArgs []string) error {
	if err := safeArg("name", name); err != nil {
		return err
	}
	if err := safeArg("kind", kind); err != nil {
		return err
	}
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	args := []string{"agent", "start", name, "--kind", kind, "--pane", paneID}
	if timeoutMs > 0 {
		args = append(args, "--timeout", fmt.Sprintf("%d", timeoutMs))
	}
	for _, entry := range env {
		if err := safeArg("environment", entry); err != nil || !strings.Contains(entry, "=") || strings.HasPrefix(entry, "=") {
			return fmt.Errorf("unsafe environment assignment %q", entry)
		}
		args = append(args, "--env", entry)
	}
	if len(extraArgs) > 0 {
		args = append(args, "--")
		args = append(args, extraArgs...)
	}
	if _, err := c.Runner.Run(ctx, "herdr", args...); err != nil {
		if errorCode(err) == "agent_pane_busy" {
			return fmt.Errorf("%w: %w: agent start %s: %v", ErrUnavailable, ErrPaneBusy, name, err)
		}
		return fmt.Errorf("%w: agent start %s: %v", ErrUnavailable, name, err)
	}
	return nil
}

// ErrPaneBusy means herdr refused `agent start` because the pane is not an
// available shell (agent_pane_busy). herdr refuses before it writes any
// input to the pane.
var ErrPaneBusy = errors.New("pane is not an available shell")

// ErrNotFound means herdr reported that the referenced tab, pane, or
// workspace does not exist (tab_not_found, pane_not_found, workspace_not_found).
var ErrNotFound = errors.New("herdr resource not found")

func isNotFoundCode(code string) bool {
	return code == "tab_not_found" || code == "pane_not_found" || code == "workspace_not_found"
}

// errorCode returns the code of the JSON error herdr wrote to standard error
// when it exited with err, or "" when there is none.
func errorCode(err error) string {
	var exitErr *command.ExitError
	if !errors.As(err, &exitErr) {
		return ""
	}
	var resp struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal([]byte(exitErr.Stderr), &resp) != nil {
		return ""
	}
	return resp.Error.Code
}

// WaitShellAvailable returns once the shell of paneID is available: it owns
// the terminal foreground alone, with no command, editor or agent running in
// it. herdr makes this check before `agent start` accepts a pane. A new pane
// passes it only after its shell has started and run the foreground commands
// of its startup files. herdr offers no wait for this state, so it asks
// `herdr pane process-info` every interval. When ctx ends first it returns
// the context's error and the last failed check, if any.
func (c Client) WaitShellAvailable(ctx context.Context, paneID string, interval time.Duration) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	for {
		ok, err := c.shellAvailable(ctx, paneID)
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			if err != nil {
				return fmt.Errorf("%w (last check: %v)", ctx.Err(), err)
			}
			return ctx.Err()
		case <-time.After(interval):
		}
	}
}

// shellAvailable makes herdr's available-shell check on one
// `herdr pane process-info` answer: the foreground process group is the
// shell's and holds no other process.
func (c Client) shellAvailable(ctx context.Context, paneID string) (bool, error) {
	out, err := c.Runner.Run(ctx, "herdr", "pane", "process-info", "--pane", paneID)
	if err != nil {
		return false, fmt.Errorf("%w: pane process-info %s: %v", ErrUnavailable, paneID, err)
	}
	var resp struct {
		Result *struct {
			Info *struct {
				ShellPID   *uint32 `json:"shell_pid"`
				Foreground *uint32 `json:"foreground_process_group_id"`
				Processes  []struct {
					PID uint32 `json:"pid"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return false, fmt.Errorf("%w: pane process-info %s: %v", ErrUnavailable, paneID, err)
	}
	if resp.Result == nil || resp.Result.Info == nil {
		return false, fmt.Errorf("%w: pane process-info %s: no result.process_info in the output", ErrUnavailable, paneID)
	}
	info := resp.Result.Info
	if info.ShellPID == nil || info.Foreground == nil || *info.Foreground != *info.ShellPID || len(info.Processes) == 0 {
		return false, nil
	}
	for _, p := range info.Processes {
		if p.PID != *info.ShellPID {
			return false, nil
		}
	}
	return true, nil
}

// TabClose closes a herdr tab. herdr rejects a `--` separator here; safeArg
// refuses an ID that starts with `-`, which is what `--` would have guarded.
func (c Client) TabClose(ctx context.Context, tabID string) error {
	if err := safeArg("tab", tabID); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "tab", "close", tabID); err != nil {
		if isNotFoundCode(errorCode(err)) {
			return fmt.Errorf("%w: %w: tab close %s: %v", ErrUnavailable, ErrNotFound, tabID, err)
		}
		return fmt.Errorf("%w: tab close %s: %v", ErrUnavailable, tabID, err)
	}
	return nil
}

// PaneClose closes one herdr pane without closing its tab's other panes.
func (c Client) PaneClose(ctx context.Context, paneID string) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "pane", "close", paneID); err != nil {
		if isNotFoundCode(errorCode(err)) {
			return fmt.Errorf("%w: %w: pane close %s: %v", ErrUnavailable, ErrNotFound, paneID, err)
		}
		return fmt.Errorf("%w: pane close %s: %v", ErrUnavailable, paneID, err)
	}
	return nil
}

// WorkspaceClose closes a herdr workspace.
func (c Client) WorkspaceClose(ctx context.Context, workspaceID string) error {
	if err := safeArg("workspace", workspaceID); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "workspace", "close", workspaceID); err != nil {
		if isNotFoundCode(errorCode(err)) {
			return fmt.Errorf("%w: %w: workspace close %s: %v", ErrUnavailable, ErrNotFound, workspaceID, err)
		}
		return fmt.Errorf("%w: workspace close %s: %v", ErrUnavailable, workspaceID, err)
	}
	return nil
}

// WorktreeRemove removes a herdr Git worktree workspace. It never passes
// --force, so herdr refuses a worktree with modified or untracked files.
func (c Client) WorktreeRemove(ctx context.Context, workspaceID string) error {
	if err := safeArg("workspace", workspaceID); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "worktree", "remove", "--workspace", workspaceID); err != nil {
		if isNotFoundCode(errorCode(err)) {
			return fmt.Errorf("%w: %w: worktree remove %s: %v", ErrUnavailable, ErrNotFound, workspaceID, err)
		}
		return fmt.Errorf("%w: worktree remove %s: %v", ErrUnavailable, workspaceID, err)
	}
	return nil
}

// Tab is one entry of `herdr tab list`.
type Tab struct {
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	PaneCount   int    `json:"pane_count"`
	Focused     bool   `json:"focused"`
}

// Pane is one entry of `herdr pane list` or `herdr pane current`.
type Pane struct {
	PaneID                string            `json:"pane_id"`
	TabID                 string            `json:"tab_id"`
	WorkspaceID           string            `json:"workspace_id"`
	CWD                   string            `json:"cwd"`
	ForegroundCWD         string            `json:"foreground_cwd"`
	Agent                 string            `json:"agent"`
	Status                string            `json:"agent_status"`
	TerminalTitleStripped string            `json:"terminal_title_stripped"`
	Tokens                map[string]string `json:"tokens,omitempty"`
	AgentSession          *AgentSession     `json:"agent_session,omitempty"`
}

// PaneCurrent returns the calling pane from `herdr pane current --current`.
func (c Client) PaneCurrent(ctx context.Context) (Pane, error) {
	out, err := c.Runner.Run(ctx, "herdr", "pane", "current", "--current")
	if err != nil {
		return Pane{}, fmt.Errorf("%w: pane current: %v", ErrUnavailable, err)
	}
	var resp struct {
		Result *struct {
			Pane *Pane `json:"pane"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return Pane{}, fmt.Errorf("%w: pane current: %v", ErrUnavailable, err)
	}
	if resp.Result == nil || resp.Result.Pane == nil {
		return Pane{}, fmt.Errorf("%w: pane current: no result.pane in the output", ErrUnavailable)
	}
	return *resp.Result.Pane, nil
}

// TabGet returns one tab from `herdr tab get`.
func (c Client) TabGet(ctx context.Context, tabID string) (Tab, error) {
	if err := safeArg("tab", tabID); err != nil {
		return Tab{}, err
	}
	out, err := c.Runner.Run(ctx, "herdr", "tab", "get", tabID)
	if err != nil {
		return Tab{}, fmt.Errorf("%w: tab get %s: %v", ErrUnavailable, tabID, err)
	}
	var resp struct {
		Result *struct {
			Tab *Tab `json:"tab"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return Tab{}, fmt.Errorf("%w: tab get %s: %v", ErrUnavailable, tabID, err)
	}
	if resp.Result == nil || resp.Result.Tab == nil {
		return Tab{}, fmt.Errorf("%w: tab get %s: no result.tab in the output", ErrUnavailable, tabID)
	}
	return *resp.Result.Tab, nil
}

// TabList returns tabs from `herdr tab list` (optionally scoped to workspaceID).
func (c Client) TabList(ctx context.Context, workspaceID string) ([]Tab, error) {
	args := []string{"tab", "list"}
	if workspaceID != "" {
		if err := safeArg("workspace", workspaceID); err != nil {
			return nil, err
		}
		args = append(args, "--workspace", workspaceID)
	}
	out, err := c.Runner.Run(ctx, "herdr", args...)
	if err != nil {
		return nil, fmt.Errorf("%w: tab list: %v", ErrUnavailable, err)
	}
	var resp struct {
		Result *struct {
			Tabs *[]Tab `json:"tabs"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("%w: tab list: %v", ErrUnavailable, err)
	}
	if resp.Result == nil || resp.Result.Tabs == nil {
		return nil, fmt.Errorf("%w: tab list: no result.tabs in the output", ErrUnavailable)
	}
	return *resp.Result.Tabs, nil
}

// PaneList returns panes from `herdr pane list` (optionally scoped to workspaceID).
func (c Client) PaneList(ctx context.Context, workspaceID string) ([]Pane, error) {
	args := []string{"pane", "list"}
	if workspaceID != "" {
		if err := safeArg("workspace", workspaceID); err != nil {
			return nil, err
		}
		args = append(args, "--workspace", workspaceID)
	}
	out, err := c.Runner.Run(ctx, "herdr", args...)
	if err != nil {
		return nil, fmt.Errorf("%w: pane list: %v", ErrUnavailable, err)
	}
	var resp struct {
		Result *struct {
			Panes *[]Pane `json:"panes"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("%w: pane list: %v", ErrUnavailable, err)
	}
	if resp.Result == nil || resp.Result.Panes == nil {
		return nil, fmt.Errorf("%w: pane list: no result.panes in the output", ErrUnavailable)
	}
	return *resp.Result.Panes, nil
}

// PaneReportMetadata sets or clears one pane metadata token from the Herdarchy
// source. Empty value clears the token.
func (c Client) PaneReportMetadata(ctx context.Context, paneID, token, value string) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	if err := safeArg("token", token); err != nil {
		return err
	}
	args := []string{"pane", "report-metadata", paneID, "--source", "herdarchy"}
	if value == "" {
		args = append(args, "--clear-token", token)
	} else {
		if err := safeArg("token value", value); err != nil {
			return err
		}
		args = append(args, "--token", token+"="+value)
	}
	if _, err := c.Runner.Run(ctx, "herdr", args...); err != nil {
		if isNotFoundCode(errorCode(err)) {
			return fmt.Errorf("%w: %w: pane report-metadata %s: %v", ErrUnavailable, ErrNotFound, paneID, err)
		}
		return fmt.Errorf("%w: pane report-metadata %s: %v", ErrUnavailable, paneID, err)
	}
	return nil
}

// PaneRun submits a shell command to paneID. Callers must verify that the pane
// is an available shell before using this escape hatch for a selected launcher.
func (c Client) PaneRun(ctx context.Context, paneID, shellCommand string) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	if err := safeArg("command", shellCommand); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "pane", "run", paneID, shellCommand); err != nil {
		if isNotFoundCode(errorCode(err)) {
			return fmt.Errorf("%w: %w: pane run %s: %v", ErrUnavailable, ErrNotFound, paneID, err)
		}
		if errorCode(err) == "agent_pane_busy" {
			return fmt.Errorf("%w: %w: pane run %s: %v", ErrUnavailable, ErrPaneBusy, paneID, err)
		}
		return fmt.Errorf("%w: pane run %s: %v", ErrUnavailable, paneID, err)
	}
	return nil
}

// PaneSendKeys sends named key presses to paneID via herdr. Callers must
// verify the visible pane state before sending keys that change its state.
func (c Client) PaneSendKeys(ctx context.Context, paneID string, keys ...string) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	if len(keys) == 0 {
		return fmt.Errorf("keys must not be empty")
	}
	args := []string{"pane", "send-keys", paneID}
	for _, key := range keys {
		if err := safeArg("key", key); err != nil {
			return err
		}
		args = append(args, key)
	}
	if _, err := c.Runner.Run(ctx, "herdr", args...); err != nil {
		if isNotFoundCode(errorCode(err)) {
			return fmt.Errorf("%w: %w: pane send-keys %s: %v", ErrUnavailable, ErrNotFound, paneID, err)
		}
		if errorCode(err) == "agent_pane_busy" {
			return fmt.Errorf("%w: %w: pane send-keys %s: %v", ErrUnavailable, ErrPaneBusy, paneID, err)
		}
		return fmt.Errorf("%w: pane send-keys %s: %v", ErrUnavailable, paneID, err)
	}
	return nil
}

// TabRename sets the label of tabID via `herdr tab rename`.
func (c Client) TabRename(ctx context.Context, tabID, label string) error {
	if err := safeArg("tab", tabID); err != nil {
		return err
	}
	if err := safeArg("label", label); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "tab", "rename", tabID, label); err != nil {
		return fmt.Errorf("%w: tab rename %s: %v", ErrUnavailable, tabID, err)
	}
	return nil
}

// WorkspaceRename sets the label of workspaceID via `herdr workspace rename`.
func (c Client) WorkspaceRename(ctx context.Context, workspaceID, label string) error {
	if err := safeArg("workspace", workspaceID); err != nil {
		return err
	}
	if err := safeArg("label", label); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "workspace", "rename", workspaceID, label); err != nil {
		return fmt.Errorf("%w: workspace rename %s: %v", ErrUnavailable, workspaceID, err)
	}
	return nil
}

// PaneMoveToTab moves paneID into tabID, split right or down, without changing focus.
// herdr requires the pane ID first and --split with --tab.
func (c Client) PaneMoveToTab(ctx context.Context, paneID, tabID, split string) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	if err := safeArg("tab", tabID); err != nil {
		return err
	}
	if split != "right" && split != "down" {
		return fmt.Errorf("unsafe split %q", split)
	}
	if _, err := c.Runner.Run(ctx, "herdr", "pane", "move", paneID, "--tab", tabID, "--split", split, "--no-focus"); err != nil {
		return fmt.Errorf("%w: pane move %s -> tab %s: %v", ErrUnavailable, paneID, tabID, err)
	}
	return nil
}

// PaneMoveToNewTab moves paneID into a new background tab in its workspace without closing it.
// label preserves a custom source-tab label; an empty label lets herdr assign its numeric default.
func (c Client) PaneMoveToNewTab(ctx context.Context, paneID, label string) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	args := []string{"pane", "move", paneID, "--new-tab"}
	if label != "" {
		if err := safeArg("label", label); err != nil {
			return err
		}
		args = append(args, "--label", label)
	}
	args = append(args, "--no-focus")
	if _, err := c.Runner.Run(ctx, "herdr", args...); err != nil {
		return fmt.Errorf("%w: pane move %s --new-tab: %v", ErrUnavailable, paneID, err)
	}
	return nil
}

// PaneMoveToWorkspace moves paneID into a new background tab in workspaceID without changing focus.
func (c Client) PaneMoveToWorkspace(ctx context.Context, paneID, workspaceID string) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	if err := safeArg("workspace", workspaceID); err != nil {
		return err
	}
	if _, err := c.Runner.Run(ctx, "herdr", "pane", "move", paneID, "--workspace", workspaceID, "--new-tab", "--no-focus"); err != nil {
		return fmt.Errorf("%w: pane move %s -> workspace %s: %v", ErrUnavailable, paneID, workspaceID, err)
	}
	return nil
}

// PaneMoveToNewWorkspace moves paneID into a newly created background workspace without creating a spare shell tab.
func (c Client) PaneMoveToNewWorkspace(ctx context.Context, paneID, label string) error {
	if err := safeArg("pane", paneID); err != nil {
		return err
	}
	args := []string{"pane", "move", paneID, "--new-workspace", "--no-focus"}
	if label != "" {
		if err := safeArg("label", label); err != nil {
			return err
		}
		args = append(args, "--label", label)
	}
	if _, err := c.Runner.Run(ctx, "herdr", args...); err != nil {
		return fmt.Errorf("%w: pane move %s --new-workspace: %v", ErrUnavailable, paneID, err)
	}
	return nil
}

// PaneIsIdleShell reports whether paneID owns an idle bare interactive shell
// (foreground process group is shell_pid, single process matching shell_pid,
// and command is a bare shell with no -c or script argument).
func (c Client) PaneIsIdleShell(ctx context.Context, paneID string) (bool, error) {
	if err := safeArg("pane", paneID); err != nil {
		return false, err
	}
	out, err := c.Runner.Run(ctx, "herdr", "pane", "process-info", "--pane", paneID)
	if err != nil {
		return false, fmt.Errorf("%w: pane process-info %s: %v", ErrUnavailable, paneID, err)
	}
	var resp struct {
		Result *struct {
			Info *struct {
				ShellPID   *uint32 `json:"shell_pid"`
				Foreground *uint32 `json:"foreground_process_group_id"`
				Processes  []struct {
					PID  uint32   `json:"pid"`
					Name string   `json:"name"`
					Argv []string `json:"argv"`
				} `json:"foreground_processes"`
			} `json:"process_info"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return false, fmt.Errorf("%w: pane process-info %s: %v", ErrUnavailable, paneID, err)
	}
	if resp.Result == nil || resp.Result.Info == nil {
		return false, fmt.Errorf("%w: pane process-info %s: no result.process_info in the output", ErrUnavailable, paneID)
	}
	info := resp.Result.Info
	if info.ShellPID == nil || info.Foreground == nil || *info.Foreground != *info.ShellPID || len(info.Processes) != 1 {
		return false, nil
	}
	p := info.Processes[0]
	return p.PID == *info.ShellPID && isBareShellProcess(p.Name, p.Argv), nil
}

func isBareShellProcess(name string, argv []string) bool {
	cmd := strings.TrimSpace(name)
	if cmd == "" && len(argv) > 0 {
		cmd = strings.TrimSpace(argv[0])
	}
	base := strings.ToLower(strings.TrimPrefix(filepath.Base(cmd), "-"))
	switch base {
	case "sh", "bash", "zsh", "fish", "dash", "ash", "ksh", "tcsh", "csh":
	default:
		return false
	}
	for _, arg := range argv[min(1, len(argv)):] {
		switch arg {
		case "-l", "--login", "-i", "--interactive":
		default:
			return false
		}
	}
	return true
}
