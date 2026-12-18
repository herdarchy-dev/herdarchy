package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// Risk tiers for cleanup (D-5 Option A).
const (
	RiskLow    = "low"
	RiskMedium = "medium"
	RiskHigh   = "high"
)

type cleanupItem struct {
	Role         string `json:"role"`
	Risk         string `json:"risk"`
	Action       string `json:"action"`
	Reason       string `json:"reason"`
	Applied      bool   `json:"applied"`
	WorktreePath string `json:"worktree_path,omitempty"`
}

func newCleanupCmd(env Env) *cobra.Command {
	var dryRun, apply, force, asJSON bool
	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Audit orphaned roles/worktrees and safely clean up eligible resources",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if dryRun && apply {
				fmt.Fprintln(env.Stderr, "herdarchy cleanup: --dry-run and --apply are mutually exclusive")
				return done(ExitError)
			}
			return done(runCleanup(cmd.Context(), env, apply, force, asJSON))
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show planned cleanup actions without changing anything (default)")
	cmd.Flags().BoolVar(&apply, "apply", false, "execute low- and medium-risk cleanup actions (high-risk requires --force)")
	cmd.Flags().BoolVar(&force, "force", false, "also apply high-risk items (dirty worktrees or open asks)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runCleanup(ctx context.Context, env Env, apply, force, asJSON bool) int {
	r := reply{command: "cleanup", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var roles []store.RoleRecord
	openAsks := map[string]int{}
	activeKids := map[string]int{}
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		roles, err = s.Roles()
		if err != nil {
			return err
		}
		for _, rl := range roles {
			n, err := s.OpenAsksCount(rl.Role)
			if err != nil {
				return err
			}
			openAsks[rl.Role] = n
			kids, err := s.ActiveChildren(rl.Role)
			if err != nil {
				return err
			}
			activeKids[rl.Role] = len(kids)
		}
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}

	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Retry when 'herdr agent list' answers."}
		return report(env, asJSON, r)
	}
	live := herdr.RolesOf(agents)

	var items []cleanupItem
	for _, rl := range roles {
		if rl.Role == store.Meta {
			continue
		}
		state := live.State(rl.Role)
		dirty, dirtyErr := worktreeDirty(ctx, env, rl.WorktreePath)
		if dirtyErr != nil {
			dirty = true
		}

		switch {
		case rl.State == store.RoleActive && state == herdr.Gone:
			if openAsks[rl.Role] > 0 || activeKids[rl.Role] > 0 || dirty {
				reason := "pane gone with "
				var parts []string
				if openAsks[rl.Role] > 0 {
					parts = append(parts, fmt.Sprintf("%d open ask(s)", openAsks[rl.Role]))
				}
				if activeKids[rl.Role] > 0 {
					parts = append(parts, fmt.Sprintf("%d active child(ren)", activeKids[rl.Role]))
				}
				if dirty {
					parts = append(parts, "dirty worktree")
				}
				for i, p := range parts {
					if i > 0 {
						reason += ", "
					}
					reason += p
				}
				item := cleanupItem{Role: rl.Role, Risk: RiskHigh, Action: "mark_closed", Reason: reason, WorktreePath: rl.WorktreePath}
				if apply && force {
					if err := markRoleClosed(ctx, d, env.Now(), rl.Role, true); err == nil {
						item.Applied = true
					}
				}
				items = append(items, item)
			} else {
				item := cleanupItem{Role: rl.Role, Risk: RiskLow, Action: "mark_closed", Reason: "pane is gone with no open asks or dirty worktree", WorktreePath: rl.WorktreePath}
				if apply {
					if err := markRoleClosed(ctx, d, env.Now(), rl.Role, false); err == nil {
						item.Applied = true
					}
				}
				items = append(items, item)
			}

		case rl.State == store.RoleCollected:
			if dirty {
				item := cleanupItem{Role: rl.Role, Risk: RiskHigh, Action: "remove_worktree", Reason: "collected role has dirty worktree", WorktreePath: rl.WorktreePath}
				if apply && force && rl.WorkspaceID != "" {
					if client.WorktreeRemove(ctx, rl.WorkspaceID, true) == nil && markRoleClosed(ctx, d, env.Now(), rl.Role, true) == nil {
						item.Applied = true
					}
				}
				items = append(items, item)
			} else if rl.WorktreePath != "" && rl.WorkspaceID != "" {
				item := cleanupItem{Role: rl.Role, Risk: RiskMedium, Action: "remove_worktree", Reason: "collected role has clean worktree", WorktreePath: rl.WorktreePath}
				if apply {
					if client.WorktreeRemove(ctx, rl.WorkspaceID, false) == nil && markRoleClosed(ctx, d, env.Now(), rl.Role, true) == nil {
						item.Applied = true
					}
				}
				items = append(items, item)
			} else if rl.TabID != "" {
				item := cleanupItem{Role: rl.Role, Risk: RiskLow, Action: "close_tab", Reason: "collected role still has open tab"}
				if apply {
					if state == herdr.Gone || client.TabClose(ctx, rl.TabID) == nil {
						if markRoleClosed(ctx, d, env.Now(), rl.Role, true) == nil {
							item.Applied = true
						}
					}
				}
				items = append(items, item)
			}
		}
	}

	r.outcome, r.data = OutcomeOK, items
	r.human = func(w io.Writer) error {
		if len(items) == 0 {
			_, err := fmt.Fprintln(w, "nothing to clean up")
			return err
		}
		for _, it := range items {
			verb := "planned"
			if it.Applied {
				verb = "applied"
			}
			if _, err := fmt.Fprintf(w, "[%s] %s %-18s %-15s %s\n", it.Risk, verb, it.Role, it.Action, it.Reason); err != nil {
				return err
			}
		}
		return nil
	}
	return report(env, asJSON, r)
}

func markRoleClosed(ctx context.Context, d deployment, now time.Time, role string, force bool) error {
	return store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		_, err := tx.CollectRole(role, true, force)
		return err
	})
}
