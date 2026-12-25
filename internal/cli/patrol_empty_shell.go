package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const maxEmptyShellProbes = 32

// emptyShellAuditIssues reports read-only findings for non-worktree workspaces
// holding only idle bare-shell panes, and idle bare-shell tabs left beside
// tracked roles. Non-shell foreground processes and parent repo workspaces
// owning linked worktrees are excluded.
func emptyShellAuditIssues(ctx context.Context, client herdr.Client, machineLabel string, agents []herdr.Agent, activeRoles []store.RoleRecord, panes []herdr.Pane, consult consultPaneIndex) []patrolIssue {
	workspaces, err := client.WorkspaceList(ctx)
	if err != nil {
		return nil
	}
	if len(panes) == 0 {
		return nil
	}
	agentsByWS, agentTabs := map[string]int{}, map[string]bool{}
	for _, a := range agents {
		if a.WorkspaceID != "" {
			agentsByWS[a.WorkspaceID]++
		}
		if a.TabID != "" {
			agentTabs[a.TabID] = true
		}
	}
	rolesByWS, roleTabs, activePaths := map[string][]store.RoleRecord{}, map[string]bool{}, map[string]bool{}
	for _, r := range activeRoles {
		if r.WorkspaceID != "" {
			rolesByWS[r.WorkspaceID] = append(rolesByWS[r.WorkspaceID], r)
		}
		if r.TabID != "" {
			roleTabs[r.TabID] = true
		}
		if r.WorktreePath != "" {
			activePaths[canonicalPath(r.WorktreePath)] = true
		}
	}
	panesByWS := map[string][]herdr.Pane{}
	for _, p := range panes {
		if p.WorkspaceID != "" {
			panesByWS[p.WorkspaceID] = append(panesByWS[p.WorkspaceID], p)
		}
	}
	for wsID := range panesByWS {
		slices.SortFunc(panesByWS[wsID], func(a, b herdr.Pane) int {
			return strings.Compare(a.PaneID, b.PaneID)
		})
	}
	parentWorkspaces := map[string]bool{}
	for _, parent := range workspaces {
		for _, child := range workspaces {
			if linkedWorktreeBelongsToParent(parent, child, panesByWS[parent.WorkspaceID]) {
				parentWorkspaces[parent.WorkspaceID] = true
				break
			}
		}
	}

	probes := 0
	allIdleBareShell := func(ps []herdr.Pane) bool {
		if len(ps) == 0 {
			return false
		}
		for _, p := range ps {
			if strings.TrimSpace(p.Agent) != "" {
				return false
			}
		}
		for _, p := range ps {
			if probes >= maxEmptyShellProbes {
				return false
			}
			probes++
			if !paneIsIdleBareShell(ctx, client.Runner, p.PaneID) {
				return false
			}
		}
		return true
	}

	var issues []patrolIssue
	for _, ws := range workspaces {
		if ws.Worktree != nil && ws.Worktree.IsLinkedWorktree {
			continue
		}
		ps := panesByWS[ws.WorkspaceID]
		if len(ps) == 0 {
			continue
		}
		homeWorkspace := isHomeWorkspace(ws)
		if len(rolesByWS[ws.WorkspaceID]) > 0 || homeWorkspace {
			byTab := map[string][]herdr.Pane{}
			var tabIDs []string
			for _, p := range ps {
				if p.TabID == "" {
					continue
				}
				if _, ok := byTab[p.TabID]; !ok {
					tabIDs = append(tabIDs, p.TabID)
				}
				byTab[p.TabID] = append(byTab[p.TabID], p)
			}
			slices.Sort(tabIDs)
			idleShellTabs := map[string]bool{}
			for _, tabID := range tabIDs {
				if !consult.tabs[tabID] && !agentTabs[tabID] && !roleTabs[tabID] && allIdleBareShell(byTab[tabID]) {
					idleShellTabs[tabID] = true
				}
			}
			keptHomeAnchor := false
			for _, tabID := range tabIDs {
				tps := byTab[tabID]
				if !idleShellTabs[tabID] {
					continue
				}
				if homeWorkspace {
					if !keptHomeAnchor {
						keptHomeAnchor = true
						continue
					}
				} else if keepRepoAnchorTab(ws, tabID, ps, idleShellTabs) {
					continue
				}
				issues = append(issues, patrolIssue{
					Machine: machineLabel,
					Kind:    "empty_shell_tab",
					Subject: patrol.Printable(tabID),
					PaneID:  patrol.Printable(tps[0].PaneID),
					Title:   fmt.Sprintf("[%s] empty_shell_tab: %s", machineLabel, patrol.Printable(tabID)),
					Detail:  fmt.Sprintf("workspace_id=%s tab_id=%s pane_id=%s contains only idle bare shell pane(s); close with 'herdr tab close %s' if unused.", patrol.Printable(ws.WorkspaceID), patrol.Printable(tabID), patrol.Printable(tps[0].PaneID), patrol.Printable(tabID)),
				})
			}
			continue
		}
		if consult.workspaces[ws.WorkspaceID] || agentsByWS[ws.WorkspaceID] > 0 || len(rolesByWS[ws.WorkspaceID]) > 0 || parentWorkspaces[ws.WorkspaceID] {
			continue
		}
		if ws.Worktree != nil && ws.Worktree.CheckoutPath != "" && activePaths[canonicalPath(ws.Worktree.CheckoutPath)] {
			continue
		}
		if !allIdleBareShell(ps) {
			continue
		}
		issues = append(issues, patrolIssue{
			Machine: machineLabel,
			Kind:    "empty_shell_workspace",
			Subject: patrol.Printable(ws.WorkspaceID),
			PaneID:  patrol.Printable(ps[0].PaneID),
			Title:   fmt.Sprintf("[%s] empty_shell_workspace: %s", machineLabel, patrol.Printable(ws.WorkspaceID)),
			Detail:  fmt.Sprintf("workspace_id=%s label=%q pane_id=%s contains only idle bare shell pane(s); close with 'herdr workspace close %s' if unused.", patrol.Printable(ws.WorkspaceID), patrol.Printable(ws.Label), patrol.Printable(ps[0].PaneID), patrol.Printable(ws.WorkspaceID)),
		})
	}
	return issues
}

func keepRepoAnchorTab(ws herdr.Workspace, tabID string, workspacePanes []herdr.Pane, idleShellTabs map[string]bool) bool {
	if ws.Worktree == nil {
		return false
	}
	roots := repoPathIdentities(ws.Worktree.RepoRoot, ws.Worktree.CheckoutPath)
	anchorTab := ""
	for _, pane := range workspacePanes {
		if pane.TabID == "" || !paneHasRepoCWD(pane, roots) {
			continue
		}
		if !idleShellTabs[pane.TabID] {
			return false
		}
		if anchorTab == "" || pane.TabID < anchorTab {
			anchorTab = pane.TabID
		}
	}
	return tabID == anchorTab
}

func paneHasRepoCWD(pane herdr.Pane, roots []string) bool {
	for _, root := range roots {
		if pathWithin(root, pane.CWD) {
			return true
		}
	}
	return false
}

func linkedWorktreeBelongsToParent(parent, child herdr.Workspace, parentPanes []herdr.Pane) bool {
	if parent.Worktree != nil && parent.Worktree.IsLinkedWorktree ||
		child.Worktree == nil || !child.Worktree.IsLinkedWorktree {
		return false
	}
	childRoot := canonicalPath(child.Worktree.RepoRoot)
	if parent.Worktree != nil {
		for _, parentRoot := range repoPathIdentities(parent.Worktree.RepoRoot, parent.Worktree.CheckoutPath) {
			if childRoot != "" && parentRoot == childRoot {
				return true
			}
		}
		parentKey, childKey := canonicalPath(parent.Worktree.RepoKey), canonicalPath(child.Worktree.RepoKey)
		if parentKey != "" && childKey != "" && parentKey == childKey {
			return true
		}
	}
	if childRoot != "" {
		for _, pane := range parentPanes {
			if pathWithin(childRoot, pane.CWD) {
				return true
			}
		}
	}
	return false
}

func paneIsIdleBareShell(ctx context.Context, runner command.Runner, paneID string) bool {
	if paneID == "" || paneID[0] == '-' {
		return false
	}
	out, err := runner.Run(ctx, "herdr", "pane", "process-info", "--pane", paneID)
	if err != nil {
		return false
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
	if err := json.Unmarshal(out, &resp); err != nil || resp.Result == nil || resp.Result.Info == nil {
		return false
	}
	info := resp.Result.Info
	if info.ShellPID == nil || info.Foreground == nil || *info.Foreground != *info.ShellPID || len(info.Processes) != 1 {
		return false
	}
	p := info.Processes[0]
	if p.PID != *info.ShellPID {
		return false
	}
	cmd := strings.TrimSpace(p.Name)
	if cmd == "" && len(p.Argv) > 0 {
		cmd = strings.TrimSpace(p.Argv[0])
	}
	switch strings.ToLower(strings.TrimPrefix(filepath.Base(cmd), "-")) {
	case "sh", "bash", "zsh", "fish", "dash", "ash", "ksh", "tcsh", "csh":
	default:
		return false
	}
	for _, arg := range p.Argv[min(1, len(p.Argv)):] {
		switch arg {
		case "-l", "--login", "-i", "--interactive":
		default:
			return false
		}
	}
	return true
}
