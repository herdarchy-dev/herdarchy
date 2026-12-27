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

type treePlanRow struct {
	CurrentName            string   `json:"current_name"`
	Agent                  string   `json:"agent"`
	Engine                 string   `json:"engine"`
	Status                 string   `json:"status"`
	PaneID                 string   `json:"pane_id"`
	TabID                  string   `json:"tab_id,omitempty"`
	WorkspaceID            string   `json:"workspace_id,omitempty"`
	WorkspaceLabel         string   `json:"workspace_label,omitempty"`
	WorkspaceLabelMismatch bool     `json:"workspace_label_mismatch,omitempty"`
	CWD                    string   `json:"cwd,omitempty"`
	Registered             bool     `json:"registered"`
	Tier                   string   `json:"tier,omitempty"`
	ParentRole             string   `json:"parent_role,omitempty"`
	NameValid              bool     `json:"name_valid"`
	NameUnique             bool     `json:"name_unique"`
	PolicyName             string   `json:"policy_name"`
	PlacementDrift         []string `json:"placement_drift,omitempty"`
	FixCommand             string   `json:"fix_command,omitempty"`
}

func newTreeCmd(env Env) *cobra.Command {
	return newParent("tree", "Inspect live agents and role state", newTreeShowCmd(env), newTreePlanCmd(env))
}

func newTreePlanCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "plan",
		Short: "Compare live agents with tracked roles and print proposed fixes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runTreePlan(cmd.Context(), env, asJSON))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runTreePlan(ctx context.Context, env Env, asJSON bool) int {
	r := reply{command: "tree plan", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var roles []store.RoleRecord
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		roles, err = s.Roles()
		return err
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(), next: "Retry when herdr can list agents."}
		return report(env, asJSON, r)
	}
	workspaces, _ := client.WorkspaceList(ctx)
	metaWS := activeMetaWorkspace(agents, roles)
	mainWSByRepo := repoMainWorkspaces(workspaces)
	wsByID := make(map[string]herdr.Workspace, len(workspaces))
	for _, ws := range workspaces {
		wsByID[ws.WorkspaceID] = ws
	}
	byName, counts, rolesByWS := map[string]store.RoleRecord{}, map[string]int{}, map[string][]store.RoleRecord{}
	for _, role := range roles {
		byName[role.Role] = role
		if role.State == store.RoleActive && role.WorkspaceID != "" {
			rolesByWS[role.WorkspaceID] = append(rolesByWS[role.WorkspaceID], role)
		}
	}
	for _, agent := range agents {
		if agent.Name != "" {
			counts[agent.Name]++
		}
	}
	rows := make([]treePlanRow, 0, len(agents))
	for _, agent := range agents {
		row := treePlanRow{CurrentName: agent.Name, Agent: agent.Agent, Engine: "unknown", Status: agent.Status,
			PaneID: agent.PaneID, TabID: agent.TabID, WorkspaceID: agent.WorkspaceID, CWD: agent.CWD,
			PolicyName: "pending"}
		ws, hasWS := wsByID[agent.WorkspaceID]
		if hasWS {
			row.WorkspaceLabel = ws.Label
		}
		role, storeUsed := byName[agent.Name]
		collected := storeUsed && role.State == store.RoleCollected
		switch {
		case storeUsed && role.State == store.RoleActive:
			row.Registered, row.Tier, row.ParentRole = true, role.Tier, role.ParentRole
			if role.Role == store.Meta || role.Tier == store.TierMeta {
				row.NameValid = agent.Name == store.Meta
			} else {
				row.NameValid = policy.ValidName(agent.Name) == nil && roleNameMatchesRule(agent.Name, role.Tier)
			}
			if hasWS && role.WorkspaceID == agent.WorkspaceID && dedicatedWorkspaceMismatch(ws, rolesByWS[agent.WorkspaceID]) {
				row.WorkspaceLabelMismatch = true
			}
		case collected:
			row.Tier, row.ParentRole = role.Tier, role.ParentRole
			row.NameValid = policy.ValidName(agent.Name) == nil && roleNameMatchesRule(agent.Name, role.Tier)
		case agent.Name != "":
			row.NameValid = policy.ValidName(agent.Name) == nil &&
				(agent.Name == store.Meta || roleNameMatchesRule(agent.Name, store.TierLead) || roleNameMatchesRule(agent.Name, store.TierWorker))
		}
		if collected {
			row.NameUnique = counts[agent.Name] == 1
		} else {
			row.NameUnique = counts[agent.Name] == 1 && (!storeUsed || row.Registered)
		}
		switch {
		case agent.Name == "":
			row.FixCommand = "herdarchy worker adopt <name> --pane " + quoteCommandArg(agent.PaneID) + " --as <tier> [--parent <role>]"
		case collected:
			row.FixCommand = "herdarchy cleanup --apply"
		case !row.NameValid || !row.NameUnique:
			row.FixCommand = "herdarchy role rename " + quoteCommandArg(agent.Name) + " <unique-policy-name>"
		case !row.Registered:
			row.FixCommand = "herdarchy worker adopt " + quoteCommandArg(agent.Name) + " --pane " + quoteCommandArg(agent.PaneID) + " --as <tier> [--parent <role>]"
		}
		if row.Registered {
			if drift := detectRolePlacementDrift(role, agent, metaWS, mainWSByRepo, byName, wsByID); len(drift.Reasons) > 0 {
				row.PlacementDrift = drift.Reasons
				if row.FixCommand == "" {
					row.FixCommand = drift.FixCommand
				}
			}
		}
		rows = append(rows, row)
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"agents": rows}
	r.human = func(w io.Writer) error {
		for _, row := range rows {
			line := fmt.Sprintf("%s tier=%s parent=%s pane=%s registered=%t engine=%s policy=%s fix=%s", row.CurrentName, row.Tier, row.ParentRole, row.PaneID, row.Registered, row.Engine, row.PolicyName, row.FixCommand)
			if row.WorkspaceLabelMismatch {
				line += fmt.Sprintf(" workspace_label_mismatch=true workspace_label=%q", row.WorkspaceLabel)
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
		}
		if len(rows) == 0 {
			_, err := fmt.Fprintln(w, "no live agents")
			return err
		}
		return nil
	}
	return report(env, asJSON, r)
}

func quoteCommandArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
