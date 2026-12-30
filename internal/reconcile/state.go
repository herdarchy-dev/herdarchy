// Package reconcile normalizes role and live state before applying lifecycle rules.
package reconcile

import (
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"time"
)

type RoleState string

const (
	RoleActive    RoleState = "active"
	RolePaused    RoleState = "paused"
	RoleCollected RoleState = "collected"
	RoleClosed    RoleState = "closed"
)

func AllRoleStates() []RoleState {
	return []RoleState{RoleActive, RolePaused, RoleCollected, RoleClosed}
}
func (s RoleState) String() string { return string(s) }
func NormalizeRoleState(r store.RoleRecord, now time.Time) RoleState {
	switch r.State {
	case store.RoleActive:
		if r.IsPausedAt(now) {
			return RolePaused
		}
		return RoleActive
	case store.RoleCollected:
		return RoleCollected
	default:
		return RoleClosed
	}
}

type LiveState string

const (
	LiveAbsent  LiveState = "absent"
	LiveIdle    LiveState = "idle"
	LiveDone    LiveState = "done"
	LiveWorking LiveState = "working"
	LiveBlocked LiveState = "blocked"
	LiveUnknown LiveState = "unknown"
)

func AllLiveStates() []LiveState {
	return []LiveState{LiveAbsent, LiveIdle, LiveDone, LiveWorking, LiveBlocked, LiveUnknown}
}
func (s LiveState) String() string { return string(s) }
func NormalizeLiveState(status string, present, duplicate bool) LiveState {
	if !present {
		return LiveAbsent
	}
	if duplicate {
		return LiveUnknown
	}
	switch herdr.State(status) {
	case herdr.Idle:
		return LiveIdle
	case herdr.Done:
		return LiveDone
	case herdr.Working:
		return LiveWorking
	case herdr.Blocked:
		return LiveBlocked
	}
	return LiveUnknown
}

type WorktreeState string

const (
	WorktreeNone        WorktreeState = "none"
	WorktreeCleanMerged WorktreeState = "clean-merged"
	WorktreeCleanOpenPR WorktreeState = "clean-open-pr"
	WorktreeDirty       WorktreeState = "dirty"
)

func AllWorktreeStates() []WorktreeState {
	return []WorktreeState{WorktreeNone, WorktreeCleanMerged, WorktreeCleanOpenPR, WorktreeDirty}
}
func (s WorktreeState) String() string { return string(s) }

type RoleFacts struct {
	Tier                                      string
	OpenAsks, ActiveKids                      int
	HasReceivedMsg                            bool
	TurnAge, IdleAge, IdleLeftoverAfter       time.Duration
	StuckWorkingThreshold, LeadStaleThreshold time.Duration
	AgyTimerRunning, DuplicateName, Force     bool
}
type CleanupAction string

const (
	CleanupNoop                  CleanupAction = "noop"
	CleanupMarkClosed            CleanupAction = "mark_closed"
	CleanupCloseTab              CleanupAction = "close_tab"
	CleanupRemoveWorktree        CleanupAction = "remove_worktree"
	CleanupKeepWorktree          CleanupAction = "keep_worktree"
	CleanupClosePaneKeepWorktree CleanupAction = "close_pane_keep_worktree"
)

type Risk string

const (
	RiskNone   Risk = "none"
	RiskLow    Risk = "low"
	RiskMedium Risk = "medium"
	RiskHigh   Risk = "high"
)

type SweepPolicy struct {
	Eligible bool
	Causes   []string
}
type Decision struct {
	PatrolKind, PatrolSeverity string
	CleanupAction              CleanupAction
	CleanupRisk                Risk
	NextRoleState              RoleState
	Sweep                      SweepPolicy
}
