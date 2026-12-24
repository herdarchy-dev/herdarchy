package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestRepoMainWorkspacesMatchesCanonicalRepositoryPaths(t *testing.T) {
	realRepo := t.TempDir()
	aliasRoot := filepath.Join(t.TempDir(), "repo-alias")
	if err := os.Symlink(realRepo, aliasRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	for _, tc := range []struct {
		name     string
		repoRoot string
		checkout string
	}{
		{name: "repo root", repoRoot: realRepo, checkout: realRepo},
		{name: "checkout path fallback", checkout: realRepo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspaces := []herdr.Workspace{{
				WorkspaceID: "w-main",
				Worktree: &herdr.WorkspaceWorktree{
					RepoRoot: tc.repoRoot, CheckoutPath: tc.checkout,
				},
			}}
			role := store.RoleRecord{
				Role: "lead-canonical", ParentRole: store.Meta, Tier: store.TierLead,
				State: store.RoleActive, WorkspaceID: "w-main", RepoRoot: aliasRoot,
			}
			drift := detectRolePlacementDrift(
				role,
				herdr.Agent{WorkspaceID: "w-main"},
				"",
				repoMainWorkspaces(workspaces),
				nil,
				nil,
			)
			if len(drift.Reasons) != 0 {
				t.Fatalf("placement drift = %+v, want no drift", drift)
			}
		})
	}
}
