package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/reconcile"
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

func retainConsultWorktree(it *cleanupItem, rl store.RoleRecord, consult consultPaneIndex) bool {
	if it.Action != "remove_worktree" || !consult.protectsWorkspace(rl.WorkspaceID) {
		return false
	}
	it.Action = "keep_worktree"
	it.Reason = "kept because this workspace contains a marked consultation pane"
	return true
}

func worktreeRetentionReason(dirty, openPR bool, reason string) string {
	if dirty {
		reason = "worktree has uncommitted changes"
		if openPR {
			reason += "; a pull request is open"
		}
	}
	if reason == "" {
		return "worktree must be retained"
	}
	return reason
}

type cleanupJSON struct {
	Items []cleanupItem `json:"items"`
}

func newCleanupCmd(env Env) *cobra.Command {
	var dryRun, apply, force, includeUntracked, all, asJSON bool
	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Audit orphaned roles/worktrees and leftover tabs, and safely clean up eligible resources",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runCleanup(cmd.Context(), env, apply, force, includeUntracked, all, asJSON))
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "show planned cleanup actions without changing anything (default)")
	cmd.Flags().BoolVar(&apply, "apply", false, "execute low- and medium-risk cleanup actions (high-risk requires --force)")
	cmd.Flags().BoolVar(&force, "force", false, "also apply high-risk items (open asks, active children, or a worktree not confirmed as merged); a worktree with uncommitted changes or an open pull request is never removed and is reported as kept")
	cmd.Flags().BoolVar(&includeUntracked, "include-untracked", false, "when combined with --apply, also close untracked done/idle herdr tabs not in the herdarchy store")
	cmd.Flags().BoolVar(&all, "all", false, "cover every role and workspace; by default a lead covers only its descendants and its own workspace")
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

func runCleanup(ctx context.Context, env Env, apply, force, includeUntracked, all, asJSON bool) int {
	r := reply{command: "cleanup", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	scope, f := resolveCleanupScope(ctx, env, d, apply, all)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	items, failures, cf := executeCleanup(ctx, env, d, scope, apply, force, includeUntracked, false)
	if cf != nil {
		r.failure = cf
		return report(env, asJSON, r)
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
			if it.Action == "keep" || it.Action == "keep_worktree" {
				verb = "kept"
			} else if it.Applied {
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

// autoCleanupSafeQuiet runs strictly low- and medium-risk tracked-role cleanup
// (never touching meta, untracked tabs, dirty worktrees, open asks, or active
// children) as a best-effort pass during periodic `mail sweep --auto-cleanup`.
func autoCleanupSafeQuiet(ctx context.Context, env Env) {
	d, f := loadDeployment(env)
	if f != nil {
		return
	}
	items, failures, cf := executeCleanup(ctx, env, d, cleanupScope{}, true, false, false, true)
	if cf != nil {
		if env.Stderr != nil {
			fmt.Fprintf(env.Stderr, "herdarchy mail sweep: auto-cleanup skipped: %s\n", cf.message)
		}
		return
	}
	applied, kept := 0, 0
	for _, it := range items {
		if it.Applied {
			applied++
		} else if it.Action == "keep_worktree" || it.Action == "close_pane_keep_worktree" {
			kept++
			if env.Stderr != nil {
				fmt.Fprintf(env.Stderr, "herdarchy mail sweep: auto-cleanup kept %s: %s\n", it.Role, it.Reason)
			}
		}
	}
	if env.Stderr != nil && (applied > 0 || failures > 0 || kept > 0) {
		fmt.Fprintf(env.Stderr, "herdarchy mail sweep: auto-cleanup applied=%d kept=%d failed=%d\n", applied, kept, failures)
	}
}

func executeCleanup(ctx context.Context, env Env, d deployment, scope cleanupScope, apply, force, includeUntracked, autoCleanup bool) ([]cleanupItem, int, *failure) {
	var roles []store.RoleRecord
	openAsks := map[string]int{}
	activeKids := map[string]int{}
	lastActivity := map[string]time.Time{}
	hasReceivedMsg := map[string]bool{}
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
			lastActivity[rl.Role] = roleLastActivity(s, rl)
			received, err := s.HasReceivedMessage(rl.Role)
			if err != nil {
				return err
			}
			hasReceivedMsg[rl.Role] = received
		}
		return nil
	}); err != nil {
		return nil, 0, storeFailure(err)
	}

	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		return nil, 0, &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Retry when 'herdr agent list' answers."}
	}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return nil, 0, &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Retry when 'herdr pane list' answers."}
	}
	consult := indexConsultPanes(agents, panes)
	cleanupAgents := filterConsultAgents(agents, consult)
	live := herdr.RolesOf(cleanupAgents)
	_, activeRolesByPane := liveRoleAgents(d.local.MachineID, cleanupAgents, roles)
	liveAgents := make(map[string]herdr.Agent, len(cleanupAgents))
	for _, agent := range cleanupAgents {
		if agent.Name != "" {
			liveAgents[agent.Name] = agent
		}
	}
	agentForRole := func(rl store.RoleRecord) (herdr.Agent, bool) {
		if agent, ok := liveAgents[rl.Role]; ok {
			return agent, true
		}
		if rl.Machine == d.local.MachineID && rl.PaneID != "" && activeRolesByPane[rl.PaneID].Role == "" {
			for _, agent := range cleanupAgents {
				if agent.PaneID == rl.PaneID && (agent.Name == "" || agent.Name == rl.Role) {
					return agent, true
				}
			}
		}
		return herdr.Agent{}, false
	}

	items := make([]cleanupItem, 0)
	failures := 0
	guard := &autoCleanupGuard{env: env, repos: map[string]*autoCleanupRepo{}}
	actor := closeNoticeActor(ctx, env, d)

	// planWorktree keeps a worktree that must not be removed. It runs for dry
	// runs too, so that they report what --apply would do.
	planWorktree := func(it *cleanupItem, rl store.RoleRecord, dirty bool) {
		if retainConsultWorktree(it, rl, consult) || it.Action != "remove_worktree" {
			return
		}
		// Without a checkout there are no files to protect, only a stale workspace.
		if _, err := os.Stat(rl.WorktreePath); !autoCleanup && os.IsNotExist(err) {
			return
		}
		safe, reason := guard.canRemove(ctx, rl)
		openPR := reason == reasonBranchOpenPR || reason == reasonCommitOpenPR
		roleState := reconcile.NormalizeRoleState(rl, env.Now())
		agent, present := agentForRole(rl)
		liveState := reconcile.NormalizeLiveState(agent.Status, present, false)
		worktreeState := reconcile.WorktreeCleanMerged
		if dirty {
			worktreeState = reconcile.WorktreeDirty
		} else if openPR {
			worktreeState = reconcile.WorktreeCleanOpenPR
		}
		idleAge := time.Duration(0)
		if last := lastActivity[rl.Role]; !last.IsZero() {
			idleAge = env.Now().Sub(last)
		}
		decision := reconcile.Decide(roleState, liveState, worktreeState, reconcile.RoleFacts{
			Tier: rl.Tier, OpenAsks: openAsks[rl.Role], ActiveKids: activeKids[rl.Role],
			HasReceivedMsg: hasReceivedMsg[rl.Role], IdleAge: idleAge, IdleLeftoverAfter: silentAfter, Force: force,
		})
		if decision.CleanupAction == reconcile.CleanupNoop {
			it.Action, it.Risk = "keep_worktree", RiskLow
			it.Reason = "retained worktree because reconciliation found no cleanup action"
			return
		}
		if worktreeState == reconcile.WorktreeDirty || worktreeState == reconcile.WorktreeCleanOpenPR {
			switch decision.CleanupAction {
			case reconcile.CleanupClosePaneKeepWorktree:
				it.Action, it.Risk = string(decision.CleanupAction), string(decision.CleanupRisk)
				paneID := agent.PaneID
				if paneID == "" {
					paneID = rl.PaneID
				}
				retentionReason := worktreeRetentionReason(dirty, openPR, reason)
				it.Reason = fmt.Sprintf("retained implementation worktree: %s; close only live pane %s and keep the worktree", retentionReason, paneID)
				if !force {
					it.Reason += "; pass --apply --force to apply this high-risk action"
				}
				return
			case reconcile.CleanupKeepWorktree:
				it.Action, it.Risk = string(decision.CleanupAction), string(decision.CleanupRisk)
				next := "commit or stash the changes before the worktree can be removed"
				if openPR {
					next = fmt.Sprintf("use 'herdarchy worker collect %s' to discard it intentionally", rl.Role)
				}
				retentionReason := worktreeRetentionReason(dirty, openPR, reason)
				it.Reason = fmt.Sprintf("retained implementation worktree: %s; %s (%s)", retentionReason, next, it.Reason)
				return
			}
		}
		if safe || force {
			return
		}
		it.Risk, it.Action = RiskHigh, "keep_worktree"
		if autoCleanup {
			it.Reason = "auto-cleanup retained implementation worktree: " + reason
			return
		}
		it.Reason = fmt.Sprintf("retained implementation worktree: %s; pass --apply --force to remove it anyway (%s)", reason, it.Reason)
	}

	applyAction := func(it *cleanupItem, rl store.RoleRecord, useForce bool) {
		if it.Action == "keep_worktree" {
			return
		}
		var actionErr error
		var closedSurface bool
		surface, target := "", ""
		switch it.Action {
		case "remove_worktree":
			surface, target = "worktree", rl.WorktreePath
			closedSurface, actionErr = removeWorktreeWithFallback(ctx, env, client, rl)
			if actionErr == nil {
				actionErr = verifyWorktreeWorkspaceClosed(ctx, client, rl.WorkspaceID)
			}
		case "close_tab":
			if rl.TabID != "" {
				surface, target = "tab", rl.TabID
				actionErr = client.TabClose(ctx, rl.TabID)
				if errors.Is(actionErr, herdr.ErrNotFound) {
					actionErr = nil
				} else if actionErr == nil {
					closedSurface = true
				}
			}
		case "close_pane_keep_worktree":
			if !force {
				return
			}
			paneID := rl.PaneID
			if agent, ok := liveAgents[rl.Role]; ok && agent.PaneID != "" {
				paneID = agent.PaneID
			}
			if paneID != "" {
				surface, target = "pane", paneID
				actionErr = client.PaneClose(ctx, paneID)
				if errors.Is(actionErr, herdr.ErrNotFound) {
					actionErr = nil
				} else if actionErr == nil {
					closedSurface = true
				}
			}
		case "mark_closed":
		}
		if actionErr != nil {
			it.Error = actionErr.Error()
			failures++
			return
		}
		var stateErr error
		if it.Action == "close_pane_keep_worktree" {
			stateErr = markRoleCollected(ctx, d, env.Now(), rl.Role, useForce)
		} else {
			stateErr = markRoleClosed(ctx, d, env.Now(), rl.Role, useForce)
		}
		if stateErr != nil {
			it.Error = stateErr.Error()
			failures++
			return
		}
		it.Applied = true
		if closedSurface {
			source := "cleanup"
			if autoCleanup {
				source = "auto-cleanup"
			}
			notifySurfaceCloseBestEffort(ctx, env, d, client, surfaceCloseNotice{
				Source: source, Surface: surface, Target: target, Role: rl.Role, Actor: actor, Reason: it.Reason,
			})
		}
	}

	// applyHighRisk applies a high-risk item only with --apply --force, and
	// never removes a dirty worktree or one with an open pull request: it
	// reports that item as kept instead.
	applyHighRisk := func(it *cleanupItem, rl store.RoleRecord, dirty bool) {
		if retainConsultWorktree(it, rl, consult) {
			return
		}
		if !autoCleanup {
			planWorktree(it, rl, dirty)
		} else if dirty && it.Action == "remove_worktree" {
			it.Action, it.Risk = "keep_worktree", RiskHigh
			it.Reason = "auto-cleanup retained implementation worktree: dirty worktree"
			return
		}
		if apply && force {
			applyAction(it, rl, true)
		}
	}

	parents := make(map[string]string, len(roles))
	for _, rl := range roles {
		parents[rl.Role] = rl.ParentRole
	}
	workspaceID := scope.liveWorkspace(agents)
	// trackedNames covers every role, so that a role outside the scope is not
	// mistaken for an untracked tab.
	trackedNames := map[string]bool{}
	for _, rl := range roles {
		if rl.State == store.RoleActive || rl.State == store.RoleCollected {
			trackedNames[rl.Role] = true
		}
		if rl.Role == store.Meta || rl.Tier == store.TierMeta || !scope.coversRole(rl, parents) {
			continue
		}
		agent := liveAgents[rl.Role]
		paneID, tabID := rl.PaneID, rl.TabID
		if agent.PaneID != "" {
			paneID = agent.PaneID
		}
		if agent.TabID != "" {
			tabID = agent.TabID
		}
		if consult.protectsCleanup(paneID, tabID, rl.Role) || consult.protectsCleanup(rl.PaneID, rl.TabID, rl.Role) {
			continue
		}
		state := live.State(rl.Role)
		dirty, dirtyErr := worktreeDirty(ctx, env, rl.WorktreePath)
		if dirtyErr != nil {
			dirty = true
		}
		hasWorktree := rl.WorktreePath != "" && rl.WorkspaceID != ""
		reasons := highRiskReasons(openAsks[rl.Role], activeKids[rl.Role], dirty)

		agentKind := rl.AgentKind
		if agent.Agent == "agy" {
			agentKind = "agy"
		}
		isLeftover, keepReason := classifyLeftoverTrackedRole(ctx, client, agentKind, paneID,
			state, openAsks[rl.Role], activeKids[rl.Role], lastActivity[rl.Role], env.Now())
		isFinishedLeftover := rl.State == store.RoleActive && isLeftover
		if keepReason != "" {
			// Keep the tracked state too: the collected-role path below would
			// otherwise close the pane before its background work can resume.
			items = append(items, cleanupItem{
				Role: rl.Role, Risk: RiskLow, Action: "keep_tab", Reason: keepReason,
			})
			continue
		}

		// A lead is resident: only an explicit `worker collect` may close it.
		if rl.Tier == store.TierLead && rl.State == store.RoleActive &&
			(isFinishedLeftover || state == herdr.Gone) {
			items = append(items, cleanupItem{
				Role: rl.Role, Risk: RiskLow, Action: "keep",
				Reason: "lead (resident)", WorktreePath: rl.WorktreePath,
			})
			continue
		}

		switch {
		case isFinishedLeftover:
			var item cleanupItem
			if !hasReceivedMsg[rl.Role] {
				action := "mark_closed"
				if hasWorktree {
					action = "remove_worktree"
				} else if rl.TabID != "" {
					action = "close_tab"
				}
				reason := fmt.Sprintf("finished (%s) with 0 open asks, never received a message; use 'worker collect' or 'cleanup --apply --force'", state)
				if dirty {
					reason = fmt.Sprintf("finished (%s) with 0 open asks, never received a message, dirty worktree", state)
				}
				item = cleanupItem{
					Role: rl.Role, Risk: RiskHigh, Action: action,
					Reason:       reason,
					WorktreePath: rl.WorktreePath,
				}
				applyHighRisk(&item, rl, dirty)
			} else if dirty {
				action := "mark_closed"
				if hasWorktree {
					action = "remove_worktree"
				} else if rl.TabID != "" {
					action = "close_tab"
				}
				item = cleanupItem{
					Role: rl.Role, Risk: RiskHigh, Action: action,
					Reason:       fmt.Sprintf("finished (%s) with 0 open asks, dirty worktree", state),
					WorktreePath: rl.WorktreePath,
				}
				applyHighRisk(&item, rl, dirty)
			} else if hasWorktree {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskMedium, Action: "remove_worktree",
					Reason:       fmt.Sprintf("finished (%s) with 0 open asks, 0 active children, and clean worktree", state),
					WorktreePath: rl.WorktreePath,
				}
				planWorktree(&item, rl, dirty)
				if apply {
					applyAction(&item, rl, false)
				}
			} else if rl.TabID != "" {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskLow, Action: "close_tab",
					Reason: fmt.Sprintf("finished (%s) with 0 open asks and 0 active children", state),
				}
				if apply {
					applyAction(&item, rl, false)
				}
			} else {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskLow, Action: "mark_closed",
					Reason: fmt.Sprintf("finished (%s) with 0 open asks and no tracked tab", state),
				}
				if apply {
					applyAction(&item, rl, false)
				}
			}
			items = append(items, item)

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
				applyHighRisk(&item, rl, dirty)
			} else if hasWorktree {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskMedium, Action: "remove_worktree",
					Reason:       "pane is gone with clean worktree",
					WorktreePath: rl.WorktreePath,
				}
				planWorktree(&item, rl, dirty)
				if apply {
					applyAction(&item, rl, false)
				}
			} else {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskLow, Action: "mark_closed",
					Reason:       "pane is gone with no open asks or dirty worktree",
					WorktreePath: rl.WorktreePath,
				}
				if apply {
					applyAction(&item, rl, false)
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
				applyHighRisk(&item, rl, dirty)
			} else if hasWorktree {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskMedium, Action: "remove_worktree",
					Reason:       "collected role has clean worktree",
					WorktreePath: rl.WorktreePath,
				}
				planWorktree(&item, rl, dirty)
				if apply {
					applyAction(&item, rl, false)
				}
			} else if rl.TabID != "" {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskLow, Action: "close_tab",
					Reason: "collected role still has open tab",
				}
				if apply {
					applyAction(&item, rl, false)
				}
			} else {
				item = cleanupItem{
					Role: rl.Role, Risk: RiskLow, Action: "mark_closed",
					Reason: "collected role has no open pane or worktree",
				}
				if apply {
					applyAction(&item, rl, false)
				}
			}
			items = append(items, item)
		}
	}

	// Audit untracked live done/idle agents not in the herdarchy roles table.
	// Always surfaced in --dry-run; only closed when --apply --include-untracked is set.
	for _, a := range cleanupAgents {
		if a.Name == store.Meta || trackedNames[a.Name] || consult.tabs[a.TabID] {
			continue
		}
		if !scope.global() && (workspaceID == "" || a.WorkspaceID != workspaceID) {
			continue
		}
		st := normalizeAgentState(a.Status)
		if st != herdr.Done && st != herdr.Idle {
			continue
		}
		label := a.Name
		if label == "" {
			label = "pane:" + a.PaneID
		}
		it := cleanupItem{
			Role:   label,
			Risk:   RiskHigh,
			Action: "close_tab",
			Reason: fmt.Sprintf("untracked %s tab (%s) not in herdarchy store; pass --apply --include-untracked to close", st, a.PaneID),
		}
		if apply && includeUntracked {
			if a.TabID == "" {
				it.Error = "missing tab_id for untracked agent"
				failures++
			} else {
				closeErr := client.TabClose(ctx, a.TabID)
				closedSurface := closeErr == nil
				if errors.Is(closeErr, herdr.ErrNotFound) {
					closeErr = nil
				}
				if closeErr != nil {
					it.Error = closeErr.Error()
					failures++
				} else {
					it.Applied = true
					if closedSurface {
						notifySurfaceCloseBestEffort(ctx, env, d, client, surfaceCloseNotice{
							Source: "cleanup", Surface: "tab", Target: a.TabID, Actor: actor, Reason: it.Reason,
						})
					}
				}
			}
		}
		items = append(items, it)
	}

	return items, failures, nil
}

func markRoleClosed(ctx context.Context, d deployment, now time.Time, role string, force bool) error {
	return store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		_, err := tx.CollectRole(role, true, force)
		return err
	})
}

func markRoleCollected(ctx context.Context, d deployment, now time.Time, role string, force bool) error {
	return store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		_, err := tx.CollectRole(role, false, force)
		return err
	})
}

// roleLastActivity returns the last turn-change timestamp for rl, falling back
// to rl.CreatedAt when no role_turns record exists yet.
func roleLastActivity(s *store.Snapshot, rl store.RoleRecord) time.Time {
	if at, _, err := s.TurnChange(rl.Role); err == nil && at != nil && !at.IsZero() {
		return *at
	}
	if createdAt, err := time.Parse(time.RFC3339Nano, rl.CreatedAt); err == nil {
		return createdAt
	}
	return time.Time{}
}

// isLeftoverTrackedRole reports whether a tracked active non-meta role with no
// open asks and no active children is eligible for leftover-tab reporting and
// cleanup. Done roles are eligible immediately; idle roles wait silentAfter
// (15m) from their last turn change so recently active idle roles are kept.
func isLeftoverTrackedRole(state herdr.State, openAsks, activeKids int, lastActive, now time.Time) bool {
	if openAsks > 0 || activeKids > 0 {
		return false
	}
	switch state {
	case herdr.Done:
		return true
	case herdr.Idle:
		return !lastActive.IsZero() && now.Sub(lastActive) >= silentAfter
	default:
		return false
	}
}

// classifyLeftoverTrackedRole applies the shared leftover eligibility rule and
// protects agy panes whose visible screen shows a timer or cannot be read.
func classifyLeftoverTrackedRole(ctx context.Context, client herdr.Client, agentKind, paneID string,
	state herdr.State, openAsks, activeKids int, lastActive, now time.Time) (bool, string) {
	if !isLeftoverTrackedRole(state, openAsks, activeKids, lastActive, now) {
		return false, ""
	}
	if agentKind != "agy" {
		return true, ""
	}
	if paneID == "" {
		return false, "kept because the agy pane screen could not be read: missing pane ID"
	}
	text, err := client.PaneRead(ctx, paneID)
	if err != nil {
		return false, "kept because the agy pane screen could not be read: " + err.Error()
	}
	if strings.Contains(strings.ToLower(patrol.StripANSI(text)), "timer running") {
		return false, "kept because the agy screen shows timer running"
	}
	return true, ""
}
