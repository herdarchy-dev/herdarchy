package cli

import (
	"context"
	"fmt"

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
// from their sole active tracked role, and linked worktree workspaces that still
// have open panes after all agents exited.
func workspaceAuditIssues(ctx context.Context, client herdr.Client, machineLabel string, agents []herdr.Agent, activeRoles []store.RoleRecord) []patrolIssue {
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
	for _, r := range activeRoles {
		if r.WorkspaceID != "" {
			rolesByWS[r.WorkspaceID] = append(rolesByWS[r.WorkspaceID], r)
		}
	}

	var issues []patrolIssue
	var emptyLinkedWS []herdr.Workspace
	for _, ws := range workspaces {
		if ws.Worktree == nil || !ws.Worktree.IsLinkedWorktree {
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
		if agentsByWS[ws.WorkspaceID] == 0 {
			emptyLinkedWS = append(emptyLinkedWS, ws)
		}
	}
	if len(emptyLinkedWS) == 0 {
		return issues
	}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return issues
	}
	panesByWS := map[string][]herdr.Pane{}
	for _, p := range panes {
		if p.WorkspaceID != "" {
			panesByWS[p.WorkspaceID] = append(panesByWS[p.WorkspaceID], p)
		}
	}
	for _, ws := range emptyLinkedWS {
		ps := panesByWS[ws.WorkspaceID]
		if len(ps) == 0 {
			continue
		}
		issues = append(issues, patrolIssue{
			Machine: machineLabel,
			Kind:    "zombie_workspace",
			Subject: patrol.Printable(ws.WorkspaceID),
			PaneID:  patrol.Printable(ps[0].PaneID),
			Title:   fmt.Sprintf("[%s] zombie_workspace: %s", machineLabel, patrol.Printable(ws.WorkspaceID)),
			Detail:  fmt.Sprintf("linked worktree workspace %q (%s) has %d pane(s) and no running agent", patrol.Printable(ws.Label), patrol.Printable(ws.Worktree.CheckoutPath), len(ps)),
		})
	}
	return issues
}
