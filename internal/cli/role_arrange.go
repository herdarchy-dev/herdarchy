package cli

import (
	"context"
	"fmt"
	"io"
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
		Short: "Place an active Meta or Lead alone in the first tab",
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
		roles, err := s.Roles()
		if err != nil {
			return err
		}
		paneID := strings.TrimSpace(env.Getenv("HERDR_PANE_ID"))
		for _, role := range roles {
			if all {
				if role.State == store.RoleActive && (role.Machine == "" || role.Machine == "local" || role.Machine == d.local.MachineID) &&
					(role.Tier == store.TierMeta || role.Tier == store.TierLead) {
					selected = append(selected, role)
				}
				continue
			}
			if (roleArg != "" && role.Role != roleArg) || (roleArg == "" && (paneID == "" || role.PaneID != paneID)) {
				continue
			}
			if role.State != store.RoleActive {
				return &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("role %q is not active", role.Role)}
			}
			if role.Tier != store.TierMeta && role.Tier != store.TierLead {
				return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("role %q is %s; only active Meta and Lead roles can be arranged", role.Role, role.Tier)}
			}
			selected = append(selected, role)
			return nil
		}
		if !all && roleArg == "" && paneID == "" {
			return &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("pass a role name or run from a tracked Meta or Lead pane")}
		}
		if !all {
			return &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("no active tracked role matches the request")}
		}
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
		target := findRoleAgent(agents, role)
		if target == nil {
			return reject(store.CodeRoleNotFound, "orchestration", ExitRefused, fmt.Sprintf("active role %q is not live in herdr", role.Role), "Start the role in herdr or refresh its tracked pane, then retry.")
		}
		if all && target.WorkspaceID != "" && workspaces[target.WorkspaceID] {
			return reject(store.CodeHierarchyRefused, "orchestration", ExitRefused, "active roles share a workspace; arrange one role at a time", "")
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
			if err := validateMetaTabLabel(effectiveLabel); err != nil {
				return reject("invalid_invocation", "cli", ExitError, fmt.Sprintf("invalid Meta tab label: %v", err), "Fix handoff.meta_tab_label in config or pass a valid --label.")
			}
		}
		before := saved
		arranged, arrangeErr := arrangeRoleTab(ctx, env.Runner, target.PaneID, target.TabID, target.WorkspaceID, true, effectiveLabel)
		saved.PaneID = target.PaneID
		if arranged.TabID != "" {
			saved.TabID = arranged.TabID
		}
		if arranged.WorkspaceID != "" {
			saved.WorkspaceID = arranged.WorkspaceID
		}
		if arranged.TabID != "" && before != saved {
			if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
				return tx.RebindRolePane(saved.Role, target.PaneID, saved.TabID, saved.WorkspaceID, saved.AgentKind)
			}); err != nil {
				return fail(storeFailure(err))
			}
		}
		if arranged.TabID != "" && (saved.Tier == store.TierLead || saved.Tier == store.TierMeta && effectiveLabel == "") {
			syncHandoffTabTitle(ctx, env, d.root, saved, target.AgentSession, target.Status, arranged.TabID)
		}
		results = append(results, arranged)
		if arrangeErr != nil {
			return reject("herdr_unavailable", "herdr", ExitTempFail, fmt.Sprintf("arrange role %q: %v", saved.Role, arrangeErr), "Check herdr tab/pane state and retry.")
		}
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"roles": results}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "arranged %d role(s)\n", len(results))
		return err
	}
	return report(env, asJSON, r)
}

func findRoleAgent(agents []herdr.Agent, role store.RoleRecord) *herdr.Agent {
	for i := range agents {
		if agents[i].Name == role.Role || agents[i].Name == "" && role.PaneID != "" && agents[i].PaneID == role.PaneID {
			return &agents[i]
		}
	}
	return nil
}
