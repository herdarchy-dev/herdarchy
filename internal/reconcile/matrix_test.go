package reconcile

import (
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"slices"
	"testing"
	"time"
)

func TestMatrix96(t *testing.T) {
	rs, ls, ws := AllRoleStates(), AllLiveStates(), AllWorktreeStates()
	if len(rs)*len(ls)*len(ws) != 96 {
		t.Fatal("matrix does not have 96 cells")
	}
	f := RoleFacts{Tier: store.TierWorker, IdleAge: 15 * time.Minute, HasReceivedMsg: true}
	for i := range 96 {
		ri, li, wi := i/24, i/4%6, i%4
		r, l, w := rs[ri], ls[li], ws[wi]
		got := Decide(r, l, w, f)
		kind, action, next := wantCell(ri, li, wi)
		if got.CleanupAction == "" || got.PatrolKind != kind || got.CleanupAction != action || got.NextRoleState != next || got.Sweep.Eligible != (r == RoleActive) || (got.CleanupAction == CleanupNoop && got.CleanupRisk != RiskNone) || (r == RoleActive && l == LiveIdle && !slices.Equal(Decide(r, l, w, RoleFacts{Tier: store.TierWorker}).Sweep.Causes, []string{"past_due"})) {
			t.Errorf("%s/%s/%s: %+v; want %q/%s/%s", r, l, w, got, kind, action, next)
		}
		if r == RoleCollected && l != LiveAbsent && (got.PatrolKind != "collected_live_pane" || (got.CleanupAction != CleanupCloseTab && got.CleanupAction != CleanupRemoveWorktree && got.CleanupAction != CleanupClosePaneKeepWorktree)) {
			t.Errorf("collected live surface %s/%s: %+v", l, w, got)
		}
		causes := []string{}
		if r == RoleActive {
			causes = append(causes, "past_due")
			switch l {
			case LiveAbsent:
				causes = append(causes, "gone")
			case LiveIdle, LiveDone:
				causes = append(causes, "unread", "silent")
			case LiveBlocked:
				causes = append(causes, "unread", "silent", "blocked")
			}
		}
		if !slices.Equal(got.Sweep.Causes, causes) {
			t.Errorf("%s/%s causes=%v, want %v", r, l, got.Sweep.Causes, causes)
		}
	}
}

var patrolKinds = [4][6]string{
	{"role_gone", "leftover_tab", "leftover_tab", "", "blocked", "live_state_unknown"},
	{"paused_role_gone", "", "", "paused_but_working", "blocked", "live_state_unknown"},
	{"collected_unclosed", "collected_live_pane", "collected_live_pane", "collected_live_pane", "collected_live_pane", "collected_live_pane"},
	{"", "closed_live_pane", "closed_live_pane", "closed_live_pane", "closed_live_pane", "closed_live_pane"},
}

var expectedActions = [2][4]CleanupAction{{CleanupMarkClosed, CleanupRemoveWorktree, CleanupKeepWorktree, CleanupKeepWorktree}, {CleanupCloseTab, CleanupRemoveWorktree, CleanupClosePaneKeepWorktree, CleanupClosePaneKeepWorktree}}
var expectedNext = [4]RoleState{RoleClosed, RoleClosed, RoleCollected, RoleCollected}

func wantCell(ri, li, wi int) (string, CleanupAction, RoleState) {
	kind, action, next := patrolKinds[ri][li], CleanupNoop, AllRoleStates()[ri]
	if ri == 2 && li == 0 && wi > 1 {
		kind = ""
	}
	if (ri == 0 && li < 3) || (ri == 1 && li == 0) || ri == 2 || (ri == 3 && li > 0) {
		row := 1
		if li == 0 {
			row = 0
		}
		action, next = expectedActions[row][wi], expectedNext[wi]
	}
	if ri == 3 {
		next = RoleClosed
	}
	return kind, action, next
}
func TestStuckWorkingThresholds(t *testing.T) {
	for _, tier := range []string{store.TierWorker, store.TierLead, store.TierMeta} {
		for _, w := range AllWorktreeStates() {
			threshold := 6 * time.Hour
			if tier == store.TierWorker {
				threshold = 2 * time.Hour
			}
			for _, age := range []time.Duration{threshold, threshold - time.Nanosecond} {
				f := RoleFacts{Tier: tier, TurnAge: age}
				d := Decide(RoleActive, LiveWorking, w, f)
				want := age == threshold
				if (d.PatrolKind == "stuck_working") != want || slices.Contains(d.Sweep.Causes, "stuck_working") != want {
					t.Errorf("%s/%s age %s: %+v", tier, w, age, d)
				}
			}
		}
	}
}
func TestWorktreeGuardAndNormalization(t *testing.T) {
	rs, ls, ws := AllRoleStates(), AllLiveStates(), AllWorktreeStates()
	for _, a := range []CleanupAction{CleanupCloseTab, CleanupMarkClosed, CleanupKeepWorktree, CleanupClosePaneKeepWorktree} {
		d := ApplyWorktree(Decision{CleanupAction: a}, RoleActive, LiveWorking, WorktreeDirty, false)
		if d.CleanupAction != CleanupClosePaneKeepWorktree || d.CleanupRisk != RiskHigh || d.NextRoleState != RoleCollected {
			t.Errorf("modifier %s: %+v", a, d)
		}
	}
	direct := ApplyWorktree(Decision{CleanupAction: CleanupMarkClosed}, RoleActive, LiveAbsent, WorktreeCleanMerged, false)
	if direct.CleanupAction != CleanupRemoveWorktree || direct.CleanupRisk != RiskMedium || direct.NextRoleState != RoleClosed {
		t.Errorf("merged modifier: %+v", direct)
	}
	for _, force := range []bool{false, true} {
		for i := range 96 {
			r, l, w := rs[i/24], ls[i/4%6], ws[i%4]
			b := Decision{CleanupAction: CleanupRemoveWorktree, NextRoleState: r}
			if d := ApplyWorktree(b, r, l, w, force); (w == WorktreeCleanOpenPR || w == WorktreeDirty) && d.CleanupAction == CleanupRemoveWorktree {
				t.Errorf("force=%t %s/%s/%s: %+v", force, r, l, w, d)
			}
			d := Decide(r, l, w, RoleFacts{Tier: store.TierWorker, IdleAge: 15 * time.Minute, Force: force})
			if (w == WorktreeCleanOpenPR || w == WorktreeDirty) && d.CleanupAction == CleanupRemoveWorktree {
				t.Errorf("Decide force=%t: %+v", force, d)
			}
		}
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		state, pause string
		want         RoleState
	}{{store.RoleActive, "", RoleActive}, {store.RoleActive, now.Add(time.Hour).Format(time.RFC3339), RolePaused}, {store.RoleActive, now.Add(-time.Hour).Format(time.RFC3339), RoleActive}, {store.RoleCollected, "", RoleCollected}, {store.RoleClosed, "", RoleClosed}} {
		if got := NormalizeRoleState(store.RoleRecord{State: c.state, PausedUntil: c.pause}, now); got != c.want {
			t.Errorf("role %s=%s, want %s", c.state, got, c.want)
		}
	}
	for _, c := range []struct {
		status       string
		present, dup bool
		want         LiveState
	}{{"", false, true, LiveAbsent}, {"idle", true, true, LiveUnknown}, {"idle", true, false, LiveIdle}, {"done", true, false, LiveDone}, {"working", true, false, LiveWorking}, {"blocked", true, false, LiveBlocked}, {"other", true, false, LiveUnknown}} {
		if got := NormalizeLiveState(c.status, c.present, c.dup); got != c.want {
			t.Errorf("live %q=%s, want %s", c.status, got, c.want)
		}
	}
}
