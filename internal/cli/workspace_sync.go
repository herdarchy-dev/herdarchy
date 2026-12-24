package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// syncDedicatedWorkspaceLabel renames a linked worktree workspace to match its
// sole active tracked role. Shared and main-checkout workspaces are left intact.
func syncDedicatedWorkspaceLabel(ctx context.Context, client herdr.Client, root string, rec store.RoleRecord) {
	if rec.WorkspaceID == "" || rec.WorktreePath == "" || rec.Role == "" {
		return
	}
	shared := false
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		roles, err := s.Roles()
		if err != nil {
			return err
		}
		for _, r := range roles {
			if r.State == store.RoleActive && r.WorkspaceID == rec.WorkspaceID && r.Role != rec.Role {
				shared = true
				break
			}
		}
		return nil
	}); err != nil || shared {
		return
	}
	workspaces, err := client.WorkspaceList(ctx)
	if err != nil {
		return
	}
	for _, ws := range workspaces {
		if ws.WorkspaceID != rec.WorkspaceID {
			continue
		}
		if ws.Worktree == nil || !ws.Worktree.IsLinkedWorktree || ws.Label == rec.Role {
			return
		}
		_ = client.WorkspaceRename(ctx, rec.WorkspaceID, rec.Role)
		return
	}
}

// dedicatedWorkspaceMismatch reports whether ws is a linked worktree workspace
// whose label differs from its sole active tracked role.
func dedicatedWorkspaceMismatch(ws herdr.Workspace, roles []store.RoleRecord) bool {
	return ws.Worktree != nil && ws.Worktree.IsLinkedWorktree &&
		len(roles) == 1 && roles[0].WorktreePath != "" && ws.Label != roles[0].Role
}

// workspaceAuditIssues reports linked worktree workspaces whose label diverges
// from their sole active tracked role, and orphan linked worktree workspaces
// with no active role or running agent.
func workspaceAuditIssues(ctx context.Context, client herdr.Client, machineLabel string, agents []herdr.Agent, activeRoles []store.RoleRecord, consult consultPaneIndex) []patrolIssue {
	workspaces, err := client.WorkspaceList(ctx)
	if err != nil {
		return nil
	}
	agentsByWS := map[string]int{}
	for _, a := range agents {
		if a.WorkspaceID != "" {
			agentsByWS[a.WorkspaceID]++
		}
	}
	rolesByWS := map[string][]store.RoleRecord{}
	activePaths := map[string]bool{}
	for _, r := range activeRoles {
		if r.WorkspaceID != "" {
			rolesByWS[r.WorkspaceID] = append(rolesByWS[r.WorkspaceID], r)
		}
		if r.WorktreePath != "" {
			activePaths[filepath.Clean(r.WorktreePath)] = true
		}
	}

	var issues []patrolIssue
	var candidates []herdr.Workspace
	for _, ws := range workspaces {
		if consult.workspaces[ws.WorkspaceID] || ws.Worktree == nil || !ws.Worktree.IsLinkedWorktree {
			continue
		}
		if dedicatedWorkspaceMismatch(ws, rolesByWS[ws.WorkspaceID]) {
			r := rolesByWS[ws.WorkspaceID][0]
			issues = append(issues, patrolIssue{
				Machine: machineLabel,
				Kind:    "workspace_label_mismatch",
				Subject: patrol.Printable(r.Role),
				PaneID:  patrol.Printable(r.PaneID),
				Title:   fmt.Sprintf("[%s] workspace_label_mismatch: %s", machineLabel, patrol.Printable(r.Role)),
				Detail:  fmt.Sprintf("linked worktree workspace %s is labeled %q instead of %q", patrol.Printable(ws.WorkspaceID), patrol.Printable(ws.Label), patrol.Printable(r.Role)),
			})
		}
		if agentsByWS[ws.WorkspaceID] > 0 || len(rolesByWS[ws.WorkspaceID]) > 0 {
			continue
		}
		if ws.Worktree.CheckoutPath != "" && activePaths[filepath.Clean(ws.Worktree.CheckoutPath)] {
			continue
		}
		candidates = append(candidates, ws)
	}
	if len(candidates) == 0 {
		return issues
	}

	panesByWS := map[string][]herdr.Pane{}
	if panes, perr := client.PaneList(ctx, ""); perr == nil {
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
	}

	for _, ws := range candidates {
		ps := panesByWS[ws.WorkspaceID]
		hasAgentPane := false
		for _, p := range ps {
			if strings.TrimSpace(p.Agent) != "" {
				hasAgentPane = true
				break
			}
		}
		if hasAgentPane {
			continue
		}
		paneID := ""
		if len(ps) > 0 {
			paneID = ps[0].PaneID
		}
		checkoutPath := ws.Worktree.CheckoutPath
		branch, dirty, pathExists, statusKnown := inspectWorktreeGitStatus(ctx, client.Runner, checkoutPath)
		meta := []string{"workspace_id=" + patrol.Printable(ws.WorkspaceID)}
		if paneID != "" {
			meta = append(meta, "pane_id="+patrol.Printable(paneID))
		}
		if branch != "" {
			meta = append(meta, "branch="+patrol.Printable(branch))
		}
		if statusKnown && dirty > 0 {
			meta = append(meta, fmt.Sprintf("dirty_files=%d", dirty), "path="+patrol.Printable(checkoutPath))
			issues = append(issues, patrolIssue{
				Machine: machineLabel,
				Kind:    "dirty_orphan_worktree",
				Subject: patrol.Printable(ws.WorkspaceID),
				PaneID:  patrol.Printable(paneID),
				Title:   fmt.Sprintf("[%s] dirty_orphan_worktree: %s (%d dirty file(s))", machineLabel, patrol.Printable(ws.WorkspaceID), dirty),
				Detail:  strings.Join(meta, " ") + "; Review and commit, stash, or discard changes manually before removing; never auto-delete or force-remove.",
			})
			continue
		}
		meta = append(meta, "path="+patrol.Printable(checkoutPath))
		var advice string
		switch {
		case statusKnown:
			advice = fmt.Sprintf("dirty_files=0; remove with 'herdr worktree remove --workspace %s' if no longer needed.", patrol.Printable(ws.WorkspaceID))
		case !pathExists:
			advice = "path missing; Inspect manually before closing or removing."
		default:
			advice = "git status unavailable; Inspect manually before closing or removing."
		}
		issues = append(issues, patrolIssue{
			Machine: machineLabel,
			Kind:    "orphan_worktree",
			Subject: patrol.Printable(ws.WorkspaceID),
			PaneID:  patrol.Printable(paneID),
			Title:   fmt.Sprintf("[%s] orphan_worktree: %s", machineLabel, patrol.Printable(ws.WorkspaceID)),
			Detail:  strings.Join(meta, " ") + "; " + advice,
		})
	}
	return issues
}

func inspectWorktreeGitStatus(ctx context.Context, runner command.Runner, checkoutPath string) (branch string, dirty int, pathExists, statusKnown bool) {
	if checkoutPath == "" {
		return "", 0, false, false
	}
	info, err := os.Stat(checkoutPath)
	if err != nil || !info.IsDir() {
		return "", 0, false, false
	}
	out, err := runner.Run(ctx, "git", "-C", checkoutPath, "status", "--porcelain=v1", "--branch")
	if err != nil {
		return "", 0, true, false
	}
	for _, line := range strings.Split(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "## ") {
			branch = parseStatusBranch(strings.TrimPrefix(line, "## "))
			continue
		}
		dirty++
	}
	return branch, dirty, true, true
}

func parseStatusBranch(hdr string) string {
	hdr = strings.TrimSpace(strings.TrimPrefix(hdr, "No commits yet on "))
	if head, _, ok := strings.Cut(hdr, "..."); ok {
		hdr = head
	}
	if strings.HasPrefix(hdr, "HEAD (no branch)") {
		return "detached"
	}
	return hdr
}
