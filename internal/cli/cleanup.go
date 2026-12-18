package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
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
	Error        string `json:"error,omitempty"`
	WorktreePath string `json:"worktree_path,omitempty"`
}

type cleanupJSON struct {
	Items []cleanupItem `json:"items"`
}

func newCleanupCmd(env Env) *cobra.Command {
	var dryRun, apply, force, asJSON bool
	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Audit orphaned roles/worktrees and safely clean up eligible resources",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runCleanup(cmd.Context(), env, apply, force, asJSON))
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show planned cleanup actions without changing anything (default)")
	cmd.Flags().BoolVar(&apply, "apply", false, "execute low- and medium-risk cleanup actions (high-risk requires --force)")
	cmd.Flags().BoolVar(&force, "force", false, "also apply high-risk items (dirty worktrees, open asks, or active children)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.MarkFlagsMutuallyExclusive("dry-run", "apply")
	return writesResult(cmd)
}

func highRiskReasons(asks, kids int, dirty bool) []string {
	var parts []string
	if asks > 0 {
		parts = append(parts, fmt.Sprintf("%d open ask(s)", asks))
	}
	if kids > 0 {
		parts = append(parts, fmt.Sprintf("%d active child(ren)", kids))
	}
	if dirty {
		parts = append(parts, "dirty worktree")
	}
	return parts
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

	items := make([]cleanupItem, 0)
	failures := 0

	applyAction := func(it *cleanupItem, rl store.RoleRecord, state herdr.State, useForce bool) {
		var actionErr error
		switch it.Action {
		case "remove_worktree":
			actionErr = client.WorktreeRemove(ctx, rl.WorkspaceID, useForce)
		case "close_tab":
			if state != herdr.Gone {
				actionErr = client.TabClose(ctx, rl.TabID)
			}
		case "mark_closed":
		}
		if actionErr != nil {
			it.Error = actionErr.Error()
			failures++
			return
		}
		if err := markRoleClosed(ctx, d, env.Now(), rl.Role, useForce); err != nil {
			it.Error = err.Error()
			failures++
			return
		}
		it.Applied = true
	}

	for _, rl := range roles {
		if rl.Role == store.Meta || rl.Tier == store.TierMeta {
			continue
		}
		state := live.State(rl.Role)
		dirty, dirtyErr := worktreeDirty(ctx, env, rl.WorktreePath)
		if dirtyErr != nil {
			dirty = true
		}
		hasWorktree := rl.WorktreePath != "" && rl.WorkspaceID != ""
		reasons := highRiskReasons(openAsks[rl.Role], activeKids[rl.Role], dirty)

		switch {
		case rl.State == store.RoleActive && state == herdr.Gone:
			var item cleanupItem
			if len(reasons) > 0 {
				action := "mark_closed"
				if hasWorktree {
					action = "remove_worktree"
				}
				item = cleanupItem{
					Role: rl.Role, Risk: RiskHigh, Action: action,
					Reason:       "pane gone with " + strings.Join(reasons, ", "),
					WorktreePath: rl.WorktreePath,
				}
				if apply && force {
					applyAction(&item, rl, state, true)
				}
			} else if hasWorktree {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskMedium, Action: "remove_worktree",
					Reason:       "pane is gone with clean worktree",
					WorktreePath: rl.WorktreePath,
				}
				if apply {
					applyAction(&item, rl, state, false)
				}
			} else {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskLow, Action: "mark_closed",
					Reason:       "pane is gone with no open asks or dirty worktree",
					WorktreePath: rl.WorktreePath,
				}
				if apply {
					applyAction(&item, rl, state, false)
				}
			}
			items = append(items, item)

		case rl.State == store.RoleCollected:
			var item cleanupItem
			if len(reasons) > 0 {
				action := "mark_closed"
				if hasWorktree {
					action = "remove_worktree"
				} else if rl.TabID != "" {
					action = "close_tab"
				}
				item = cleanupItem{
					Role: rl.Role, Risk: RiskHigh, Action: action,
					Reason:       "collected role has " + strings.Join(reasons, ", "),
					WorktreePath: rl.WorktreePath,
				}
				if apply && force {
					applyAction(&item, rl, state, true)
				}
			} else if hasWorktree {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskMedium, Action: "remove_worktree",
					Reason:       "collected role has clean worktree",
					WorktreePath: rl.WorktreePath,
				}
				if apply {
					applyAction(&item, rl, state, false)
				}
			} else if rl.TabID != "" {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskLow, Action: "close_tab",
					Reason: "collected role still has open tab",
				}
				if apply {
					applyAction(&item, rl, state, false)
				}
			} else {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskLow, Action: "mark_closed",
					Reason: "collected role has no open pane or worktree",
				}
				if apply {
					applyAction(&item, rl, state, false)
				}
			}
			items = append(items, item)
		}
	}

	r.data = cleanupJSON{Items: items}
	if failures > 0 {
		r.outcome = OutcomePartial
		r.failure = &failure{
			code:    "cleanup_partial",
			scope:   "cleanup",
			exit:    ExitTempFail,
			message: fmt.Sprintf("%d cleanup item(s) failed", failures),
			next:    "Inspect item errors and retry 'herdarchy cleanup --apply'.",
		}
	} else {
		r.outcome = OutcomeOK
	}
	r.human = func(w io.Writer) error {
		if len(items) == 0 {
			_, err := fmt.Fprintln(w, "nothing to clean up")
			return err
		}
		for _, it := range items {
			verb := "planned"
			if it.Applied {
				verb = "applied"
			} else if it.Error != "" {
				verb = "failed"
			}
			line := fmt.Sprintf("[%s] %s %-18s %-15s %s", it.Risk, verb, it.Role, it.Action, it.Reason)
			if it.Error != "" {
				line += " (error: " + it.Error + ")"
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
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
