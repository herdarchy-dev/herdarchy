package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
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
	return newParent("role", "Query and manage tracked roles", newRoleRenameCmd(env), newRoleTitleCmd(env))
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
			title := roleTitle(data.Role, data.AskBody)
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

var reGenericTabLabel = regexp.MustCompile(`^tab(?:[\s\-_#]*[0-9]+)?$`)

var genericTabLabels = map[string]bool{
	// Shells
	"sh": true, "bash": true, "zsh": true, "fish": true,
	"dash": true, "ksh": true, "csh": true, "tcsh": true,
	"nu": true, "nushell": true, "pwsh": true, "powershell": true,
	// Terminal/tab defaults
	"shell": true, "terminal": true, "term": true, "tmux": true,
	"default": true, "untitled": true,
	// Coding agent tool defaults
	"claude": true, "claude code": true, "codex": true, "openai codex": true,
	"agy": true, "antigravity": true, "gemini": true, "gemini cli": true,
	"pi": true, "cursor": true, "aider": true,
}

func isGenericTabLabel(label string) bool {
	s := strings.TrimSpace(label)
	if s == "" {
		return true
	}
	allDigits := true
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return true
	}
	lower := strings.ToLower(s)
	if reGenericTabLabel.MatchString(lower) {
		return true
	}
	return genericTabLabels[strings.TrimPrefix(lower, "-")]
}

func adoptedTabTitle(ctx context.Context, root string, rec store.RoleRecord) string {
	title := roleTitle(rec.Role, "")
	if data, found, err := store.RoleTitleForPane(ctx, root, rec.PaneID); err == nil && found {
		title = roleTitle(data.Role, data.AskBody)
	}
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, title)
	return strings.TrimSpace(cleaned)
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
	if !found || !isGenericTabLabel(current) {
		return
	}
	want := adoptedTabTitle(ctx, root, rec)
	if want == "" || want == current {
		return
	}
	_ = client.TabRename(ctx, rec.TabID, want)
}
