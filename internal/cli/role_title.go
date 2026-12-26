package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/tabtitle"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

type roleTitleOutput struct {
	Role  string `json:"role"`
	Tier  string `json:"tier"`
	Title string `json:"title"`
	AskID string `json:"ask_id"`
}

func newRoleCmd(env Env) *cobra.Command {
	return newParent("role", "Query and manage tracked roles", newRoleArrangeCmd(env), newRoleMoveCmd(env), newRolePauseCmd(env), newRoleRenameCmd(env), newRoleResumeCmd(env), newRoleTabTitleCmd(env), newRoleTitleCmd(env))
}

func newRoleTitleCmd(env Env) *cobra.Command {
	var pane string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "title",
		Short: "Print a role's short title for a pane",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			paneID := pane
			if !cmd.Flags().Changed("pane") {
				paneID = env.Getenv("HERDR_PANE_ID")
			}
			root, err := xdg.StateDir(env.Getenv)
			if err != nil {
				return nil
			}
			data, found, err := store.RoleTitleForPane(cmd.Context(), root, paneID)
			if err != nil || !found {
				return nil
			}
			title := roleTitle(data.Role, data.AskBody, data.Tier)
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(roleTitleOutput{
					Role: data.Role, Tier: data.Tier, Title: title, AskID: data.AskID,
				})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), title)
			return err
		},
	}
	cmd.Flags().StringVar(&pane, "pane", pane, "pane ID (defaults to HERDR_PANE_ID)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write role, tier, title, and ask ID as JSON")
	return cmd
}

func roleTitle(role, body, tier string) string {
	if tier == store.TierLead {
		return role
	}
	ask := ""
	for _, line := range strings.Split(body, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			ask = line
			break
		}
	}
	if ask == "" {
		return role
	}
	runes := []rune(ask)
	if utf8.RuneCountInString(ask) > 40 {
		ask = string(runes[:39]) + "…"
	}
	return role + ": " + ask
}

func adoptedTabTitle(ctx context.Context, root string, rec store.RoleRecord) string {
	return adoptedTabTitleWithStatus(ctx, root, rec, "")
}

func adoptedTabTitleWithStatus(ctx context.Context, root string, rec store.RoleRecord, status string) string {
	title := roleTitle(rec.Role, "", rec.Tier)
	if data, found, err := store.RoleTitleForPane(ctx, root, rec.PaneID); err == nil && found {
		title = roleTitle(data.Role, data.AskBody, data.Tier)
	}
	event := ""
	if status == "" {
		event = "Stop"
	}
	return tabtitle.FormatLabel(event, status, title, rec.Tier)
}

func needsTrackedTabTitleRepair(label, role, tier string) bool {
	return tabtitle.CanReplace(label, "", role, tier)
}

func syncAdoptedTabTitle(ctx context.Context, client herdr.Client, root string, rec store.RoleRecord) {
	if rec.TabID == "" {
		return
	}
	tabs, err := client.TabList(ctx, rec.WorkspaceID)
	if err != nil {
		return
	}
	var current string
	found := false
	for _, tab := range tabs {
		if tab.TabID == rec.TabID {
			current = tab.Label
			found = true
			break
		}
	}
	if !found || !needsTrackedTabTitleRepair(current, rec.Role, rec.Tier) {
		return
	}
	status := ""
	if agents, aerr := client.AgentList(ctx); aerr == nil {
		for _, a := range agents {
			if (rec.PaneID != "" && a.PaneID == rec.PaneID) || (rec.Role != "" && a.Name == rec.Role) {
				status = a.Status
				break
			}
		}
	}
	want := adoptedTabTitleWithStatus(ctx, root, rec, status)
	if want == "" || want == current {
		return
	}
	_ = client.TabRename(ctx, rec.TabID, want)
}

func syncLeadTabTitle(ctx context.Context, env Env, root string, rec store.RoleRecord) {
	var session *herdr.AgentSession
	status := ""
	if agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx); err == nil {
		for _, agent := range agents {
			if agent.PaneID == rec.PaneID {
				session, status = agent.AgentSession, agent.Status
				break
			}
		}
	}
	syncHandoffTabTitle(ctx, env, root, rec, session, status, rec.TabID)
}
