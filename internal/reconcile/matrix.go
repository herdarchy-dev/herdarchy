package reconcile

import (
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"time"
)

func Decide(role RoleState, live LiveState, wt WorktreeState, f RoleFacts) Decision {
	d := Decision{CleanupAction: CleanupNoop, NextRoleState: role, Sweep: SweepPolicy{Eligible: role == RoleActive}}
	if role == RoleActive {
		d.Sweep.Causes = append(d.Sweep.Causes, "past_due")
		switch live {
		case LiveAbsent:
			d.Sweep.Causes = append(d.Sweep.Causes, "gone")
		case LiveIdle, LiveDone, LiveBlocked:
			cause := "silent"
			if f.HasReceivedMsg {
				cause = "unread"
			}
			d.Sweep.Causes = append(d.Sweep.Causes, cause)
			if live == LiveBlocked {
				d.Sweep.Causes = append(d.Sweep.Causes, "blocked")
			}
		}
	}
	if role == RoleActive {
		if f.Tier == store.TierMeta || f.Tier == store.TierLead {
			switch {
			case f.Tier == store.TierLead && live == LiveAbsent:
				d.PatrolKind = "stalled"
			case f.Tier == store.TierLead && live == LiveIdle && f.LeadStaleThreshold > 0 && f.IdleAge >= f.LeadStaleThreshold:
				d.PatrolKind = "lead_stale"
			case live == LiveBlocked:
				d.PatrolKind = "blocked"
			case live == LiveUnknown:
				d.PatrolKind = unknownKind(f)
			}
		} else {
			switch live {
			case LiveAbsent:
				d.PatrolKind = "role_gone"
				d = teardown(d, wt)
			case LiveIdle:
				after := f.IdleLeftoverAfter
				if after <= 0 {
					after = 15 * time.Minute
				}
				if f.OpenAsks == 0 && f.ActiveKids == 0 && !f.AgyTimerRunning && f.IdleAge >= after {
					d.PatrolKind = "leftover_tab"
					d = teardown(d, wt)
				}
			case LiveDone:
				if f.OpenAsks == 0 && f.ActiveKids == 0 && !f.AgyTimerRunning {
					d.PatrolKind = "leftover_tab"
					d = teardown(d, wt)
				}
			case LiveBlocked:
				d.PatrolKind = "blocked"
			case LiveUnknown:
				d.PatrolKind = unknownKind(f)
			}
		}
		if live == LiveWorking && f.TurnAge >= stuckThreshold(f) {
			d.PatrolKind = "stuck_working"
			d.Sweep.Causes = append(d.Sweep.Causes, "stuck_working")
		}
	} else if role == RolePaused {
		switch live {
		case LiveAbsent:
			d.PatrolKind = "paused_role_gone"
			d = teardown(d, wt)
		case LiveWorking:
			d.PatrolKind = "paused_but_working"
		case LiveBlocked:
			d.PatrolKind = "blocked"
		case LiveUnknown:
			d.PatrolKind = "live_state_unknown"
		}
	} else if role == RoleCollected {
		if live == LiveAbsent {
			d.PatrolKind = "collected_unclosed"
			switch wt {
			case WorktreeNone:
				d.CleanupAction, d.NextRoleState, d.CleanupRisk = CleanupMarkClosed, RoleClosed, RiskLow
			case WorktreeCleanMerged:
				d.CleanupAction, d.NextRoleState, d.CleanupRisk = CleanupRemoveWorktree, RoleClosed, RiskMedium
			default:
				d.CleanupAction, d.NextRoleState, d.CleanupRisk = CleanupKeepWorktree, RoleCollected, RiskHigh
			}
		} else {
			d.PatrolKind, d.CleanupAction, d.CleanupRisk = "collected_live_pane", CleanupRemoveWorktree, collectionRisk(wt, live)
			if live == LiveWorking {
				d.PatrolSeverity = "high"
			}
		}
	} else if role == RoleClosed && live != LiveAbsent {
		d.PatrolKind, d.CleanupAction, d.CleanupRisk = "closed_live_pane", CleanupRemoveWorktree, RiskHigh
		if live == LiveWorking {
			d.PatrolSeverity = "high"
		}
	}
	return ApplyWorktree(d, role, live, wt, f.Force)
}
func ApplyWorktree(d Decision, role RoleState, live LiveState, wt WorktreeState, force bool) Decision {
	if d.CleanupAction != CleanupRemoveWorktree {
		return d
	}
	_ = force
	if wt == WorktreeNone {
		if live == LiveAbsent {
			d.CleanupAction = CleanupMarkClosed
		} else {
			d.CleanupAction = CleanupCloseTab
		}
		d.NextRoleState = RoleClosed
	} else if wt == WorktreeCleanMerged {
		d.NextRoleState = RoleClosed
	} else {
		if live == LiveAbsent {
			d.CleanupAction = CleanupKeepWorktree
		} else {
			d.CleanupAction = CleanupClosePaneKeepWorktree
		}
		d.NextRoleState = RoleCollected
	}
	if role == RoleClosed {
		d.NextRoleState = RoleClosed
	}
	return d
}
func teardown(d Decision, wt WorktreeState) Decision {
	d.CleanupAction = CleanupRemoveWorktree
	d.CleanupRisk = RiskLow
	if wt == WorktreeCleanMerged {
		d.CleanupRisk = RiskMedium
	} else if wt == WorktreeCleanOpenPR || wt == WorktreeDirty {
		d.CleanupRisk = RiskHigh
	}
	return d
}
func collectionRisk(wt WorktreeState, live LiveState) Risk {
	if wt == WorktreeCleanOpenPR || wt == WorktreeDirty || live == LiveWorking {
		return RiskHigh
	}
	if wt == WorktreeCleanMerged {
		return RiskMedium
	}
	return RiskLow
}
func unknownKind(f RoleFacts) string {
	if f.DuplicateName {
		return "duplicate_agent_name"
	}
	return "live_state_unknown"
}
func stuckThreshold(f RoleFacts) time.Duration {
	if f.StuckWorkingThreshold > 0 {
		return f.StuckWorkingThreshold
	}
	if f.Tier == store.TierWorker {
		return 2 * time.Hour
	}
	return 6 * time.Hour
}
