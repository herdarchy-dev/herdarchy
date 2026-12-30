package reconcile

import (
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"time"
)

func Decide(role RoleState, live LiveState, wt WorktreeState, f RoleFacts) Decision {
	d := Decision{CleanupAction: CleanupNoop, CleanupRisk: RiskNone, NextRoleState: role, Sweep: SweepPolicy{Eligible: role == RoleActive}}
	if role == RoleActive {
		d.Sweep.Causes = append(d.Sweep.Causes, "past_due")
		switch live {
		case LiveAbsent:
			d.Sweep.Causes = append(d.Sweep.Causes, "gone")
		case LiveIdle, LiveDone, LiveBlocked:
			if f.HasReceivedMsg {
				d.Sweep.Causes = append(d.Sweep.Causes, "unread", "silent")
			}
			if live == LiveBlocked {
				d.Sweep.Causes = append(d.Sweep.Causes, "blocked")
			}
		}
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
				d.CleanupAction = CleanupRemoveWorktree
			case LiveIdle:
				after := f.IdleLeftoverAfter
				if after <= 0 {
					after = 15 * time.Minute
				}
				if f.OpenAsks == 0 && f.ActiveKids == 0 && !f.AgyTimerRunning && f.IdleAge >= after {
					d.PatrolKind = "leftover_tab"
					d.CleanupAction = CleanupRemoveWorktree
				}
			case LiveDone:
				if f.OpenAsks == 0 && f.ActiveKids == 0 && !f.AgyTimerRunning {
					d.PatrolKind = "leftover_tab"
					d.CleanupAction = CleanupRemoveWorktree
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
			d.CleanupAction = CleanupRemoveWorktree
		case LiveWorking:
			d.PatrolKind = "paused_but_working"
		case LiveBlocked:
			d.PatrolKind = "blocked"
		case LiveUnknown:
			d.PatrolKind = "live_state_unknown"
		}
	} else if role == RoleCollected || role == RoleClosed {
		if live == LiveAbsent {
			if role == RoleCollected {
				if wt == WorktreeNone || wt == WorktreeCleanMerged {
					d.PatrolKind = "collected_unclosed"
				}
				d.CleanupAction = CleanupRemoveWorktree
			}
		} else {
			d.CleanupAction = CleanupRemoveWorktree
			if role == RoleCollected {
				d.PatrolKind = "collected_live_pane"
			} else {
				d.PatrolKind, d.CleanupRisk = "closed_live_pane", RiskHigh
			}
			if live == LiveWorking {
				d.PatrolSeverity = "high"
			}
		}
	}
	return ApplyWorktree(d, role, live, wt, f.Force)
}
func ApplyWorktree(d Decision, role RoleState, live LiveState, wt WorktreeState, force bool) Decision {
	if d.CleanupAction == "" || d.CleanupAction == CleanupNoop {
		return d
	}
	switch wt {
	case WorktreeNone:
		if live == LiveAbsent {
			d.CleanupAction = CleanupMarkClosed
		} else {
			d.CleanupAction = CleanupCloseTab
		}
	case WorktreeCleanMerged:
		d.CleanupAction = CleanupRemoveWorktree
	default:
		if live == LiveAbsent {
			d.CleanupAction = CleanupKeepWorktree
		} else {
			d.CleanupAction = CleanupClosePaneKeepWorktree
		}
	}
	if role == RoleClosed || wt == WorktreeNone || wt == WorktreeCleanMerged {
		d.NextRoleState = RoleClosed
	} else {
		d.NextRoleState = RoleCollected
	}
	if wt == WorktreeCleanOpenPR || wt == WorktreeDirty || live == LiveWorking {
		d.CleanupRisk = RiskHigh
	} else if wt == WorktreeCleanMerged && d.CleanupRisk != RiskHigh {
		d.CleanupRisk = RiskMedium
	} else if d.CleanupRisk == RiskNone {
		d.CleanupRisk = RiskLow
	}
	return d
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
