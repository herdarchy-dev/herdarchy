package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/store"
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
		Short: "Print an active role's name for a pane",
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
			if err != nil || !found || data.RoleState != store.RoleActive {
				return nil
			}
			title := data.Role
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(roleTitleOutput{
					Role: data.Role, Tier: data.Tier, Title: title,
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
