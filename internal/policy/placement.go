package policy

import (
	"fmt"
	"path/filepath"
)

// Workspace, Tab and CWD name the rules of a Placement.
type (
	Workspace string
	Tab       string
	CWD       string
)

// Placement rules. WorkspacePrimary is the repository's primary workspace:
// its worktree repo_root equals the repository and it is not a linked
// worktree. WorkspaceLinkedWorktree is a new linked worktree for the role.
// TabFirstAlone is the first tab, holding only the role's pane. CWDLeadDir
// is the project's lead directory, outside any git work tree.
const (
	WorkspacePrimary        Workspace = "primary"
	WorkspaceLinkedWorktree Workspace = "linked_worktree"
	WorkspaceParent         Workspace = "parent"

	TabFirstAlone Tab = "first_alone"
	TabNew        Tab = "new"

	CWDLeadDir  CWD = "lead_dir"
	CWDWorktree CWD = "worktree"
	CWDParent   CWD = "parent"
)

// Placement is where a new role goes.
type Placement struct {
	Workspace Workspace
	Tab       Tab
	CWD       CWD
	// Dir is the lead directory when CWD is CWDLeadDir, and empty otherwise.
	Dir string
}

// Place returns the placement of a new role of tier. implementation tells
// an implementation worker from a research or review worker. stateDir is
// the herdarchy state directory ($XDG_STATE_HOME/herdarchy) and project the
// project slug; both are used only for a lead. Meta is not spawned and has
// no placement here.
func Place(tier string, implementation bool, stateDir, project string) (Placement, error) {
	switch {
	case tier == TierLead:
		if !filepath.IsAbs(stateDir) || project == "" {
			return Placement{}, fmt.Errorf("a lead needs an absolute state directory and a project, got %q and %q", stateDir, project)
		}
		return Placement{WorkspacePrimary, TabFirstAlone, CWDLeadDir, LeadDir(stateDir, project)}, nil
	case tier == TierWorker && implementation:
		return Placement{Workspace: WorkspaceLinkedWorktree, Tab: TabFirstAlone, CWD: CWDWorktree}, nil
	case tier == TierWorker:
		return Placement{Workspace: WorkspaceParent, Tab: TabNew, CWD: CWDParent}, nil
	default:
		return Placement{}, fmt.Errorf("no placement for tier %q: only lead and worker are spawned", tier)
	}
}

// LeadDir returns the lead directory of project under stateDir:
// <stateDir>/leads/<project>.
func LeadDir(stateDir, project string) string {
	return filepath.Join(stateDir, "leads", project)
}
