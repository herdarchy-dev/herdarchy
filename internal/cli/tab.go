package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

type tabCreateJSON struct {
	WorkspaceID string `json:"workspace_id,omitempty"`
	TabID       string `json:"tab_id"`
	PaneID      string `json:"pane_id"`
}

func newTabCmd(env Env) *cobra.Command {
	return newParent(
		"tab",
		"Manage human-facing tabs in herdr",
		newTabCreateCmd(env),
		newTabConsultCmd(env),
	)
}

func newTabCreateCmd(env Env) *cobra.Command {
	var workspace, cwd, label string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "create",
		Short: "Open a background non-agent shell tab in herdr",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runTabCreate(cmd.Context(), env, workspace, cwd, label, asJSON))
		},
	}
	cmd.Flags().StringVar(&workspace, "workspace", "", "target herdr workspace ID (defaults to HERDR_WORKSPACE_ID)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory for the shell tab")
	cmd.Flags().StringVar(&label, "label", "", "optional tab label")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func invalidTabArg(msg string) *failure {
	return &failure{
		code:    "invalid_argument",
		scope:   "tab",
		exit:    ExitError,
		message: msg,
		next:    "Pass valid --workspace, --cwd, and --label values without control characters or leading '-'.",
	}
}

func runTabCreate(ctx context.Context, env Env, workspace, cwd, label string, asJSON bool) int {
	r := reply{command: "tab create", outcome: OutcomeError}

	workspace = strings.TrimSpace(workspace)
	if workspace == "" && env.Getenv != nil {
		workspace = strings.TrimSpace(env.Getenv("HERDR_WORKSPACE_ID"))
	}
	cwd = strings.TrimSpace(cwd)
	label = strings.TrimSpace(label)

	var cwdAbs string
	if cwd != "" {
		if strings.HasPrefix(cwd, "-") || strings.ContainsAny(cwd, "\r\n\x00") {
			r.failure = invalidTabArg(fmt.Sprintf("invalid --cwd value %q", cwd))
			return report(env, asJSON, r)
		}
		abs, err := filepath.Abs(cwd)
		if err != nil {
			r.failure = invalidTabArg(fmt.Sprintf("resolve --cwd %q: %v", cwd, err))
			return report(env, asJSON, r)
		}
		cwdAbs = abs
	}

	ref, err := herdr.Client{Runner: env.Runner}.TabCreate(ctx, workspace, cwdAbs, label, nil)
	if err != nil {
		if errors.Is(err, herdr.ErrUnavailable) {
			r.failure = &failure{
				code:    "herdr_unavailable",
				scope:   "herdr",
				exit:    ExitTempFail,
				message: err.Error(),
				next:    "Retry when 'herdr tab create' answers.",
			}
		} else {
			r.failure = invalidTabArg(err.Error())
		}
		return report(env, asJSON, r)
	}
	if ref.WorkspaceID == "" && workspace != "" {
		ref.WorkspaceID = workspace
	}
	r.outcome = OutcomeOK
	r.data = tabCreateJSON{
		WorkspaceID: ref.WorkspaceID,
		TabID:       ref.TabID,
		PaneID:      ref.PaneID,
	}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "created shell tab %s (pane %s, workspace %s)\n", ref.TabID, ref.PaneID, ref.WorkspaceID)
		return err
	}
	return report(env, asJSON, r)
}
