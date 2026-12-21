package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newRoleMoveCmd(env Env) *cobra.Command {
	var wsID, parent string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "move ROLE",
		Short: "Move a tracked role to another workspace and/or update its parent",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runRoleMove(cmd.Context(), env, args[0], wsID, parent,
				cmd.Flags().Changed("workspace"), cmd.Flags().Changed("parent"), asJSON))
		},
	}
	cmd.Flags().StringVar(&wsID, "workspace", "", "destination herdr workspace ID")
	cmd.Flags().StringVar(&parent, "parent", "", "new active parent role")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runRoleMove(ctx context.Context, env Env, roleName, wsID, parent string, wsSet, parentSet, asJSON bool) int {
	r := reply{command: "role move", outcome: OutcomeError}
	fail := func(code, scope string, exit int, msg, next string) int {
		r.failure = &failure{code: code, scope: scope, exit: exit, message: msg, next: next}
		return report(env, asJSON, r)
	}
	roleName, wsID, parent = strings.TrimSpace(roleName), strings.TrimSpace(wsID), strings.TrimSpace(parent)
	if (!wsSet && !parentSet) || (wsSet && wsID == "") || (parentSet && parent == "") {
		return fail("invalid_invocation", "cli", ExitError, "at least one non-empty --workspace or --parent flag is required", "Pass --workspace <WS_ID>, --parent <ROLE>, or both.")
	}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var role, metaRec store.RoleRecord
	var metaOK bool
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var ok bool
		var err error
		if role, ok, err = s.Role(roleName); err != nil || !ok || role.State != store.RoleActive {
			return cmp.Or[error](err, &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("active role %q not found", roleName)})
		}
		if metaRec, metaOK, err = s.Role(store.Meta); err != nil {
			return err
		}
		if parentSet {
			if err := s.ValidateRoleParent(roleName, parent); err != nil {
				return err
			}
		}
		if wsSet {
			if h, open, err := s.OpenHandoffForRole(roleName); err != nil || open {
				return cmp.Or[error](err, &store.Error{Code: store.CodeHandoffInvalid, Err: fmt.Errorf("role %q has open handoff %q in state %s", roleName, h.HandoffID, h.State)})
			}
		}
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	var newPane, newWS, newTab string
	movedInHerdr := false
	if wsSet {
		client := herdr.Client{Runner: env.Runner}
		agents, err := client.AgentList(ctx)
		if err != nil {
			return fail("herdr_unavailable", "herdr", ExitTempFail, err.Error(), "Retry when herdr can list agents.")
		}
		var live, byName *herdr.Agent
		nameN, liveMetaWS := 0, ""
		for i := range agents {
			a := &agents[i]
			if role.PaneID != "" && a.PaneID == role.PaneID {
				live = a
			}
			if a.Name == role.Role {
				byName, nameN = a, nameN+1
			}
			if a.Name == store.Meta && a.WorkspaceID != "" {
				liveMetaWS = a.WorkspaceID
			}
		}
		if live == nil && nameN == 1 {
			live = byName
		}
		if live == nil {
			return fail(store.CodeRoleNotFound, "herdr", ExitRefused, fmt.Sprintf("live pane for role %q (recorded %q) not found uniquely in herdr", role.Role, role.PaneID), "Check 'herdr agent list' and reconcile the role before moving.")
		}
		if role.Tier == store.TierLead && (wsID == liveMetaWS || (metaOK && metaRec.State == store.RoleActive && metaRec.WorkspaceID != "" && wsID == metaRec.WorkspaceID)) {
			return fail(store.CodeHierarchyRefused, "policy", ExitRefused, fmt.Sprintf("lead role %q cannot be moved into meta's active workspace %q", role.Role, wsID), "Choose a repository or dedicated workspace for the lead.")
		}
		workspaces, err := client.WorkspaceList(ctx)
		if err != nil {
			return fail("herdr_unavailable", "herdr", ExitTempFail, err.Error(), "Retry when herdr can list workspaces.")
		}
		var targetWS, curWS herdr.Workspace
		for _, ws := range workspaces {
			if ws.WorkspaceID == wsID {
				targetWS = ws
			}
			if ws.WorkspaceID == live.WorkspaceID || (curWS.WorkspaceID == "" && ws.WorkspaceID == role.WorkspaceID) {
				curWS = ws
			}
		}
		if targetWS.WorkspaceID == "" {
			return fail("workspace_not_found", "herdr", ExitRefused, fmt.Sprintf("destination workspace %q not found in herdr", wsID), "Check 'herdr workspace list' and pass an existing workspace ID.")
		}
		curLinked := curWS.Worktree != nil && curWS.Worktree.IsLinkedWorktree
		wantWT := cmp.Or(role.WorktreePath, "")
		if wantWT == "" && curLinked {
			wantWT = curWS.Worktree.CheckoutPath
		}
		if role.Tier == store.TierWorker && (curLinked || (role.WorktreePath != "" && (role.RepoRoot == "" || filepath.Clean(role.WorktreePath) != filepath.Clean(role.RepoRoot)))) &&
			(wantWT == "" || targetWS.Worktree == nil || targetWS.Worktree.CheckoutPath == "" || filepath.Clean(targetWS.Worktree.CheckoutPath) != filepath.Clean(wantWT)) {
			return fail(store.CodeHierarchyRefused, "policy", ExitRefused, fmt.Sprintf("implementation worker %q cannot be moved outside its dedicated linked worktree workspace", role.Role), "Keep implementation workers in their dedicated worktree workspace.")
		}
		if live.WorkspaceID == wsID {
			newPane, newWS, newTab = live.PaneID, live.WorkspaceID, live.TabID
		} else {
			if err := client.PaneMoveToWorkspace(ctx, live.PaneID, wsID); err != nil {
				return fail("herdr_unavailable", "herdr", ExitTempFail, err.Error(), "Retry when herdr can move the pane.")
			}
			movedInHerdr = true
			after, err := client.AgentList(ctx)
			var moved *herdr.Agent
			if err == nil {
				moved = findMovedAgent(after, wsID, *live, role.Role)
			}
			if moved == nil || moved.PaneID == "" || moved.WorkspaceID != wsID || moved.TabID == "" {
				return fail("herdr_move_unverified", "herdr", ExitTempFail, fmt.Sprintf("pane %q moved, but post-move workspace/tab could not be verified in %q", live.PaneID, wsID), "Inspect 'herdr agent list' and rerun 'herdarchy role move' once the pane placement is visible.")
			}
			newPane, newWS, newTab = moved.PaneID, moved.WorkspaceID, moved.TabID
		}
	}
	var updated store.RoleRecord
	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var err error
		updated, err = tx.MoveRole(roleName, newPane, newWS, newTab, parent)
		return err
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"role": updated.Role, "tier": updated.Tier, "pane_id": updated.PaneID, "workspace_id": updated.WorkspaceID, "tab_id": updated.TabID, "parent_role": updated.ParentRole, "moved_workspace": movedInHerdr}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "moved %s workspace=%s tab=%s parent=%s\n", updated.Role, updated.WorkspaceID, updated.TabID, updated.ParentRole)
		return err
	}
	return report(env, asJSON, r)
}

func findMovedAgent(agents []herdr.Agent, wsID string, prev herdr.Agent, roleName string) *herdr.Agent {
	var bySess, byName *herdr.Agent
	sessN, nameN := 0, 0
	for i := range agents {
		if a := &agents[i]; a.WorkspaceID == wsID {
			if a.PaneID == prev.PaneID {
				return a
			}
			if prev.AgentSession != nil && prev.AgentSession.Agent != "" && prev.AgentSession.Value != "" && a.AgentSession != nil && *a.AgentSession == *prev.AgentSession {
				bySess, sessN = a, sessN+1
			}
			if a.Name == roleName {
				byName, nameN = a, nameN+1
			}
		}
	}
	if sessN == 1 {
		return bySess
	}
	if nameN == 1 {
		return byName
	}
	return nil
}
