package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

type roleTitleOutput struct {
	Role  string `json:"role"`
	Title string `json:"title"`
	AskID string `json:"ask_id"`
}

func newRoleCmd(env Env) *cobra.Command {
	return newParent("role", "Query a tracked role", newRoleTitleCmd(env))
}

func newRoleTitleCmd(env Env) *cobra.Command {
	pane := env.Getenv("HERDR_PANE_ID")
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "title",
		Short: "Print a role's short title for a pane",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := xdg.StateDir(env.Getenv)
			if err != nil {
				return nil
			}
			data, found, err := store.RoleTitleForPane(cmd.Context(), root, pane)
			if err != nil || !found {
				return nil
			}
			title := roleTitle(data.Role, data.AskBody)
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(roleTitleOutput{
					Role: data.Role, Title: title, AskID: data.AskID,
				})
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), title)
			return err
		},
	}
	cmd.Flags().StringVar(&pane, "pane", pane, "pane ID (defaults to HERDR_PANE_ID)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write role, title, and ask ID as JSON")
	return cmd
}

func roleTitle(role, body string) string {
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
