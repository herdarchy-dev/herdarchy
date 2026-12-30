package cli

import (
	"context"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// cleanupScope limits cleanup to what the calling role owns. The zero value
// covers every role and workspace.
type cleanupScope struct {
	caller store.RoleRecord
}

func (s cleanupScope) global() bool { return s.caller.Role == "" }

// resolveCleanupScope returns the scope of an explicit cleanup. Meta and a
// shell outside herdr cover everything, a lead covers its descendants unless it
// passes --all, and a pane with no active role must pass --all.
func resolveCleanupScope(ctx context.Context, env Env, d deployment, apply, all bool) (cleanupScope, *failure) {
	resolved, err := resolveCallerActorByPane(ctx, env, d)
	if err != nil {
		return cleanupScope{}, callerIdentityFailure(err)
	}
	capabilities := actor.CapabilitiesOf(resolved.Kind)
	switch capabilities.CleanupApply {
	case actor.CleanupGlobal:
		return cleanupScope{}, nil
	case actor.CleanupProtected:
		return cleanupScope{}, &failure{code: store.CodePolicyRefused, scope: "cleanup", exit: ExitRefused,
			message: "consultation panes are protected from cleanup",
			next:    "Run cleanup from a role pane or an external shell."}
	case actor.CleanupExplicitAll:
		if all {
			return cleanupScope{}, nil
		}
		f := callerIdentityFailure(errUnresolvedCaller)
		f.next = "Run it from a pane with an active role, or pass --all to cover every role and workspace."
		return cleanupScope{}, f
	}
	caller, recordErr := callerRecord(resolved)
	if recordErr != nil {
		return cleanupScope{}, callerIdentityFailure(recordErr)
	}
	if capabilities.CleanupApply == actor.CleanupDenied && (apply || all) {
		return cleanupScope{}, &failure{code: store.CodeHierarchyRefused, scope: "hierarchy", exit: ExitRefused,
			message: "worker role \"" + caller.Role + "\" owns no child roles and cannot run cleanup --apply or --all",
			next:    "Ask the parent lead or meta to run the cleanup."}
	}
	if all {
		return cleanupScope{}, nil
	}
	return cleanupScope{caller: caller}, nil
}

// coversRole reports whether rl is a descendant of the caller. parents maps
// each role to its parent.
func (s cleanupScope) coversRole(rl store.RoleRecord, parents map[string]string) bool {
	if s.global() {
		return true
	}
	if rl.Role == s.caller.Role {
		return false
	}
	seen := map[string]bool{}
	for cur := rl.ParentRole; cur != "" && !seen[cur]; cur = parents[cur] {
		if cur == s.caller.Role {
			return true
		}
		seen[cur] = true
	}
	return false
}

// liveWorkspace returns the workspace that holds the caller's pane now, or the
// recorded one when herdr does not list the pane.
func (s cleanupScope) liveWorkspace(agents []herdr.Agent) string {
	for _, a := range agents {
		if a.PaneID != "" && a.PaneID == s.caller.PaneID && a.WorkspaceID != "" {
			return a.WorkspaceID
		}
	}
	return s.caller.WorkspaceID
}
