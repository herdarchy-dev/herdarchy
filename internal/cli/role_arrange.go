package cli

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newRoleArrangeCmd(env Env) *cobra.Command {
	var all, asJSON bool
	var label string
	cmd := &cobra.Command{
		Use:   "arrange [ROLE | --all] [--label LABEL] [--json]",
		Short: "Arrange an active Meta or Lead without evicting another active role",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runRoleArrange(cmd.Context(), env, strings.Join(args, " "), all, cmd.Flags().Changed("label"), label, asJSON))
		},
	}
	cmd.Flags().BoolVar(&all, "all", false, "arrange all active local Meta and Lead roles")
	cmd.Flags().StringVar(&label, "label", "", "Meta tab label override; Lead labels are managed")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runRoleArrange(ctx context.Context, env Env, roleArg string, all, labelSet bool, label string, asJSON bool) int {
	r := reply{command: "role arrange", outcome: OutcomeError}
	fail := func(f *failure) int { r.failure = f; return report(env, asJSON, r) }
	reject := func(code, scope string, exit int, message, next string) int {
		return fail(&failure{code: code, scope: scope, exit: exit, message: message, next: next})
	}
	if err := validateMetaTabLabel(label); err != nil {
		return reject("invalid_invocation", "cli", ExitError, fmt.Sprintf("invalid --label: %v", err), "Pass a non-option tab label without control characters.")
	}
	if labelSet && strings.TrimSpace(label) == "" {
		return reject("invalid_invocation", "cli", ExitError, "invalid --label: must not be empty", "Pass a non-empty tab label.")
	}
	if all && roleArg != "" {
		return reject("invalid_invocation", "cli", ExitError, "ROLE cannot be combined with --all", "Pass one ROLE or --all.")
	}
	d, f := loadDeployment(env)
	if f != nil {
		return fail(f)
	}
	var selected []store.RoleRecord
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		if all {
			roles, err := s.Roles()
			if err != nil {
				return err
			}
			for _, role := range roles {
				if role.State == store.RoleActive && (role.Machine == "" || role.Machine == "local" || role.Machine == d.local.MachineID) &&
					(role.Tier == store.TierMeta || role.Tier == store.TierLead) {
					selected = append(selected, role)
				}
			}
			return nil
		}
		var role store.RoleRecord
		var ok bool
		var err error
		if roleArg == "" {
			paneID := strings.TrimSpace(env.Getenv("HERDR_PANE_ID"))
			if paneID == "" {
				return &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("pass a role name or run from a tracked Meta or Lead pane")}
			}
			role, ok, err = s.RoleByPane(paneID)
		} else {
			role, ok, err = s.Role(roleArg)
		}
		if err != nil {
			return err
		}
		if !ok || role.State != store.RoleActive {
			return &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("no active tracked role matches the request")}
		}
		if role.Tier != store.TierMeta && role.Tier != store.TierLead {
			return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("role %q is %s; only active Meta and Lead roles can be arranged", role.Role, role.Tier)}
		}
		selected = append(selected, role)
		return nil
	}); err != nil {
		return fail(storeFailure(err))
	}
	for _, role := range selected {
		if labelSet && role.Tier == store.TierLead {
			return reject("invalid_invocation", "cli", ExitError, "Lead tab labels are managed and cannot be overridden", "Omit --label for a Lead role.")
		}
	}
	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		return reject("herdr_unavailable", "herdr", ExitTempFail, err.Error(), "Retry when 'herdr agent list' answers.")
	}
	targets := make(map[string]*herdr.Agent, len(selected))
	workspaces := map[string]bool{}
	for _, role := range selected {
		i := slices.IndexFunc(agents, func(a herdr.Agent) bool {
			return a.Name == role.Role || a.Name == "" && role.PaneID != "" && a.PaneID == role.PaneID
		})
		if i < 0 {
			return reject(store.CodeRoleNotFound, "orchestration", ExitRefused, fmt.Sprintf("active role %q is not live in herdr", role.Role), "Start the role in herdr or refresh its tracked pane, then retry.")
		}
		target := &agents[i]
		if all && target.WorkspaceID != "" && workspaces[target.WorkspaceID] {
			return reject(store.CodeHierarchyRefused, "orchestration", ExitRefused, "active roles share a workspace; move one role to a separate workspace before using --all", "")
		}
		workspaces[target.WorkspaceID] = true
		targets[role.Role] = target
	}
	var results []arrangeMetaResult
	for _, saved := range selected {
		target := targets[saved.Role]
		effectiveLabel := ""
		if saved.Tier == store.TierMeta {
			effectiveLabel = strings.TrimSpace(d.cfg.Handoff.MetaTabLabel)
			if labelSet {
				effectiveLabel = strings.TrimSpace(label)
			}
		}
		arranged, arrangeErr := arrangeRoleTab(ctx, env.Runner, d.root, d.local.MachineID, saved.Role, target.PaneID, target.TabID, target.WorkspaceID, true, effectiveLabel)
		changed := arranged.TabID != "" && (saved.PaneID != target.PaneID || saved.TabID != arranged.TabID || arranged.WorkspaceID != "" && saved.WorkspaceID != arranged.WorkspaceID)
		tabID, workspaceID := saved.TabID, saved.WorkspaceID
		if arranged.TabID != "" {
			tabID = arranged.TabID
		}
		if arranged.WorkspaceID != "" {
			workspaceID = arranged.WorkspaceID
		}
		if changed {
			if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
				current, ok, err := tx.Role(saved.Role)
				if err != nil {
					return err
				}
				if !ok || current.State != store.RoleActive || current.Tier != saved.Tier || current.PaneID != saved.PaneID || current.TabID != saved.TabID || current.WorkspaceID != saved.WorkspaceID {
					return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("role %q changed while arranging; refresh state and retry", saved.Role), Next: "Refresh the role state and retry."}
				}
				return tx.RebindRolePane(saved.Role, target.PaneID, tabID, workspaceID, saved.AgentKind)
			}); err != nil {
				return fail(storeFailure(err))
			}
		}
		saved.PaneID, saved.TabID, saved.WorkspaceID = target.PaneID, tabID, workspaceID
		if arranged.BlockingRole != "" {
			return reject(store.CodeHierarchyRefused, "orchestration", ExitRefused,
				fmt.Sprintf("first tab is held by active role %q; refusing to move role %q", arranged.BlockingRole, saved.Role),
				"Move the active role out of the first tab, then retry.")
		}
		if arrangeErr == nil && arranged.TabID != "" && effectiveLabel == "" {
			syncPaneTabTitle(ctx, env, saved.PaneID)
		}
		results = append(results, arranged)
		if arrangeErr != nil {
			return reject("herdr_unavailable", "herdr", ExitTempFail, fmt.Sprintf("arrange role %q: %v", saved.Role, arrangeErr), "Check herdr tab/pane state and retry.")
		}
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"roles": results}
	r.human = func(w io.Writer) error { _, err := fmt.Fprintf(w, "arranged %d role(s)\n", len(results)); return err }
	return report(env, asJSON, r)
}
