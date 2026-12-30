package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newRolePauseCmd(env Env) *cobra.Command {
	var role, untilStr, reason string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "pause",
		Short: "Pause nudges and unread/silent sweep alerts for a role until a timestamp",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runRolePause(cmd.Context(), env, role, untilStr, reason, asJSON))
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "role name (defaults to active role for HERDR_PANE_ID)")
	cmd.Flags().StringVar(&untilStr, "until", "", "RFC3339 timestamp when the pause expires (must be in the future)")
	cmd.Flags().StringVar(&reason, "reason", "", "optional pause reason")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func newRoleResumeCmd(env Env) *cobra.Command {
	var role string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "resume",
		Short: "Clear a role's timed pause and nudge it if eligible",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runRoleResume(cmd.Context(), env, role, asJSON))
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "role name (defaults to active role for HERDR_PANE_ID)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func resolveRoleForPause(s *store.Snapshot, env Env, roleArg, localMachine string) (string, error) {
	if role := strings.TrimSpace(roleArg); role != "" {
		if err := store.ValidRole(role); err != nil {
			return "", err
		}
		return role, nil
	}
	paneID := strings.TrimSpace(env.Getenv("HERDR_PANE_ID"))
	if paneID == "" {
		return "", &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("--role not set and HERDR_PANE_ID is empty"), Next: "Pass --role <ROLE> or run inside a tracked role pane."}
	}
	resolved, _, _, err := resolveActorInSnapshot(s, actor.ResolveInput{PaneID: paneID, LocalMachine: localMachine})
	if err != nil || resolved.Record == nil {
		return "", cmp.Or[error](err, &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("no active role found for pane %q", paneID), Next: "Pass --role <ROLE> or run inside a tracked role pane."})
	}
	return resolved.Record.Role, nil
}

func runRolePause(ctx context.Context, env Env, roleArg, untilStr, reason string, asJSON bool) int {
	r := reply{command: "role pause", outcome: OutcomeError}
	now := env.Now()
	until, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(untilStr))
	if err != nil || !until.After(now) {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: "--until must be a valid RFC3339 timestamp in the future", next: "Pass e.g. --until 2030-01-01T12:00:00Z."}
		return report(env, asJSON, r)
	}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var updated store.RoleRecord
	if err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		roleName, err := resolveRoleForPause(tx.Snapshot, env, roleArg, d.local.MachineID)
		if err != nil {
			return err
		}
		updated, err = tx.PauseRole(roleName, until, reason)
		return err
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"role": updated.Role, "paused_until": updated.PausedUntil, "pause_reason": updated.PauseReason}
	r.human = func(w io.Writer) error {
		_, e := fmt.Fprintf(w, "paused %s until %s\n", updated.Role, updated.PausedUntil)
		return e
	}
	return report(env, asJSON, r)
}

func runRoleResume(ctx context.Context, env Env, roleArg string, asJSON bool) int {
	r := reply{command: "role resume", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var roleName string
	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var err error
		if roleName, err = resolveRoleForPause(tx.Snapshot, env, roleArg, d.local.MachineID); err != nil {
			return err
		}
		return tx.ResumeRole(roleName)
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx); err == nil {
		nudgeWaiting(ctx, env, d.root, d.seed(), agents, map[string]bool{roleName: true})
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"role": roleName, "resumed": true}
	r.human = func(w io.Writer) error { _, e := fmt.Fprintf(w, "resumed %s\n", roleName); return e }
	return report(env, asJSON, r)
}
