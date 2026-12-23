package cli

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/policy"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newRoleRenameCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "rename OLD NEW",
		Short: "Rename a role and move its live store records",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runRoleRename(cmd.Context(), env, args[0], args[1], asJSON))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func validateRoleNamePolicy(_ store.RoleRecord, name string) error {
	return policy.ValidName(name)
}

func runRoleRename(ctx context.Context, env Env, old, new string, asJSON bool) int {
	r := reply{command: "role rename", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(), next: "Retry when herdr can list agents."}
		return report(env, asJSON, r)
	}
	var target *herdr.Agent
	for i := range agents {
		if agents[i].Name == old {
			if target != nil {
				r.failure = &failure{code: "role_ambiguous", scope: "herdr", exit: ExitRefused, message: fmt.Sprintf("more than one live agent is named %q", old), next: "Resolve the duplicate name before retrying."}
				return report(env, asJSON, r)
			}
			target = &agents[i]
		}
		if agents[i].Name == new {
			r.failure = &failure{code: "name_in_use", scope: "herdr", exit: ExitRefused, message: fmt.Sprintf("new name %q is already used by a live agent", new), next: "Choose an unused role name."}
			return report(env, asJSON, r)
		}
	}
	if target == nil {
		r.failure = &failure{code: store.CodeRoleNotFound, scope: "orchestration", exit: ExitRefused, message: fmt.Sprintf("no live herdr agent named %q found", old), next: "Check 'herdr agent list' and 'herdarchy worker list'."}
		return report(env, asJSON, r)
	}
	if target.Status != string(herdr.Idle) && target.Status != string(herdr.Done) {
		r.failure = &failure{code: "role_not_idle", scope: "herdr", exit: ExitTempFail, message: fmt.Sprintf("role %q is %s; rename requires idle or done", old, target.Status), next: "Wait until the role is idle or done, then retry."}
		return report(env, asJSON, r)
	}
	var role store.RoleRecord
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var ok bool
		var err error
		role, ok, err = s.Role(old)
		if err != nil {
			return err
		}
		if !ok || role.State != store.RoleActive || role.PaneID != target.PaneID {
			return &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("active role %q is not bound to pane %q", old, target.PaneID)}
		}
		if existing, found, err := s.Role(new); err != nil {
			return err
		} else if found && existing.State != store.RoleClosed && existing.State != store.RoleCollected {
			return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("new role name %q is already used by a %s role", new, existing.State)}
		}
		children, err := s.ActiveChildren(new)
		if err != nil {
			return err
		}
		if len(children) > 0 {
			return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("new role name %q still has active child role(s): %s", new, strings.Join(children, ", "))}
		}
		if _, open, err := s.OpenHandoffForRole(new); err != nil {
			return err
		} else if open {
			return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("new role name %q has an open handoff", new)}
		}
		if handoff, open, err := s.OpenHandoffForRole(old); err != nil {
			return err
		} else if open {
			return &store.Error{Code: store.CodeHandoffInvalid, Err: fmt.Errorf("role %q has open handoff %q in state %s", old, handoff.HandoffID, handoff.State)}
		}
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if err := validateRoleNamePolicy(role, new); err != nil {
		r.failure = &failure{code: "name_policy", scope: "policy", exit: ExitRefused, message: err.Error(), next: "Choose a name that follows the role naming rules."}
		return report(env, asJSON, r)
	}
	attempted, renamed := false, false
	err = store.RenameRole(ctx, d.root, d.seed(), env.Now(), old, new, func() error {
		attempted = true
		if err := client.AgentRename(ctx, target.PaneID, new); err != nil {
			return err
		}
		renamed = true
		return nil
	})
	if err != nil {
		if !attempted {
			r.failure = storeFailure(err)
			return report(env, asJSON, r)
		}
		if renamed {
			if rollbackErr := client.AgentRename(ctx, target.PaneID, old); rollbackErr != nil {
				r.failure = &failure{code: "rename_rollback_failed", scope: "herdr", exit: ExitTempFail, message: fmt.Sprintf("store rename failed: %v; herdr rollback failed: %v", err, rollbackErr), next: "Check 'herdr agent list' and reconcile the role before retrying."}
				return report(env, asJSON, r)
			}
		}
		r.failure = &failure{code: "role_rename_failed", scope: "store", exit: ExitTempFail, message: err.Error(), next: "Retry after the store or herdr error is resolved."}
		return report(env, asJSON, r)
	}
	var note store.Message
	err = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var e error
		note, e = tx.Send(store.Message{From: store.Meta, To: new, Kind: store.KindNote, Body: fmt.Sprintf("This role is now named %s. Use the new name when sending mail.", new)}, "role rename")
		return e
	})
	if err != nil {
		r.failure = &failure{code: "rename_note_failed", scope: "store", exit: ExitTempFail, message: err.Error(), next: "The role was renamed; retry after the store is available to deliver its note."}
		return report(env, asJSON, r)
	}
	updated := role
	updated.Role = new
	syncDedicatedWorkspaceLabel(ctx, client, d.root, updated)
	sortWorkspacesQuiet(ctx, env, false)
	r.outcome, r.data = OutcomeOK, map[string]string{"old_name": old, "new_name": new}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "renamed %s to %s; sent note %s\n", old, new, note.ID)
		return err
	}
	return report(env, asJSON, r)
}
