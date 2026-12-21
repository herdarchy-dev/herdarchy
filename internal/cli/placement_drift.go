package cli

import (
	"cmp"
	"path/filepath"
	"slices"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type placementDrift struct {
	Reasons    []string
	TargetWS   string
	FixCommand string
}

// activeMetaWorkspace prefers the live meta agent's workspace ID and falls
// back to the active meta role record.
func activeMetaWorkspace(agents []herdr.Agent, roles []store.RoleRecord) string {
	for _, a := range agents {
		if a.Name == store.Meta && a.WorkspaceID != "" {
			return a.WorkspaceID
		}
	}
	for _, r := range roles {
		if r.Role == store.Meta && r.State == store.RoleActive && r.WorkspaceID != "" {
			return r.WorkspaceID
		}
	}
	return ""
}

// repoMainWorkspaces maps cleaned repository roots to sorted, deduplicated
// non-linked main workspace IDs.
func repoMainWorkspaces(workspaces []herdr.Workspace) map[string][]string {
	out := map[string][]string{}
	for _, ws := range workspaces {
		if ws.WorkspaceID == "" || ws.Worktree == nil || ws.Worktree.IsLinkedWorktree {
			continue
		}
		root := cmp.Or(ws.Worktree.RepoRoot, ws.Worktree.CheckoutPath)
		if root == "" {
			continue
		}
		key := filepath.Clean(root)
		if !slices.Contains(out[key], ws.WorkspaceID) {
			out[key] = append(out[key], ws.WorkspaceID)
		}
	}
	for k := range out {
		slices.Sort(out[k])
	}
	return out
}

// detectLeadPlacementDrift detects lead co-residence with meta, missing parent
// role, and separation from the assigned repository's main workspace, returning
// a single `herdarchy role move` fix command when any drift holds.
func detectLeadPlacementDrift(role store.RoleRecord, agent herdr.Agent, metaWS string, mainWSByRepo map[string][]string) placementDrift {
	if role.State != store.RoleActive || role.Tier != store.TierLead {
		return placementDrift{}
	}
	var d placementDrift
	liveWS := cmp.Or(agent.WorkspaceID, role.WorkspaceID)
	metaCoresident := metaWS != "" && liveWS != "" && liveWS == metaWS
	if metaCoresident {
		d.Reasons = append(d.Reasons, "meta_coresident")
	}
	missingParent := role.ParentRole == ""
	if missingParent {
		d.Reasons = append(d.Reasons, "missing_parent")
	}
	if role.RepoRoot != "" {
		var candidates []string
		for _, wsID := range mainWSByRepo[filepath.Clean(role.RepoRoot)] {
			if wsID != metaWS {
				candidates = append(candidates, wsID)
			}
		}
		if len(candidates) > 0 && !slices.Contains(candidates, liveWS) {
			d.Reasons = append(d.Reasons, "repo_workspace_mismatch")
			d.TargetWS = candidates[0]
		}
	}
	if len(d.Reasons) == 0 {
		return d
	}
	cmd := "herdarchy role move " + quoteCommandArg(role.Role)
	switch {
	case d.TargetWS != "":
		cmd += " --workspace " + quoteCommandArg(d.TargetWS)
	case metaCoresident:
		cmd += " --workspace <ws-id>"
	}
	if missingParent {
		cmd += " --parent meta"
	}
	d.FixCommand = cmd
	return d
}
