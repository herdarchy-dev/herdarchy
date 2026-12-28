package cli

import (
	"context"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const (
	rejectLimitMeta   = store.Meta
	rejectLimitParent = "parent-limit-fixture"
	rejectLimitWorker = "worker-limit-fixture"
	rejectLimitOther  = "other-limit-fixture"
	rejectLimitCommon = "/repo/.git"
	rejectLimitBranch = "feature/limit-fixture"
)

func newReviewRejectLimitHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.storeWrite(func(tx *store.Tx) error {
		for _, role := range []store.RoleRecord{
			{Role: rejectLimitMeta, Tier: store.TierMeta, Machine: "local", PaneID: "pane-meta-fixture"},
			{Role: rejectLimitParent, ParentRole: rejectLimitMeta, Tier: store.TierLead, Machine: "local", PaneID: "pane-parent-fixture"},
			{Role: rejectLimitWorker, ParentRole: rejectLimitParent, Tier: store.TierWorker, Machine: "local", PaneID: "pane-worker-fixture"},
			{Role: rejectLimitOther, ParentRole: rejectLimitMeta, Tier: store.TierLead, Machine: "local", PaneID: "pane-other-fixture"},
		} {
			if _, err := tx.AdoptRole(role); err != nil {
				return err
			}
		}
		return nil
	})
	return h
}

func addLimitReview(t *testing.T, h *harness, common, branch, verdict string) {
	t.Helper()
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.RecordReview(store.ReviewRecord{
			GitCommonDir: common, Branch: branch, HeadSHA: "head-fixture",
			Backend: "test", Verdict: verdict,
		})
		return err
	})
}

func addLimitAsk(t *testing.T, h *harness, from, to string) string {
	t.Helper()
	var msg store.Message
	h.storeWrite(func(tx *store.Tx) error {
		due := h.now().Add(time.Hour)
		var err error
		msg, err = tx.Send(store.Message{From: from, To: to, Kind: store.KindAsk, Body: "fixture ask", Due: &due}, "test")
		return err
	})
	return msg.ID
}

func addLimitNote(t *testing.T, h *harness, from, to string) {
	t.Helper()
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.Send(store.Message{From: from, To: to, Kind: store.KindNote, Body: "fixture note"}, "test")
		return err
	})
}

func TestReviewRejectLimitConditions(t *testing.T) {
	tests := []struct {
		name        string
		reviews     []struct{ common, branch, verdict string }
		message     string
		before      bool
		caller      string
		branch      string
		detached    bool
		closeCaller bool
		fourth      bool
		wantStreak  int
		wantBlock   bool
	}{
		{name: "two rejects", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, wantStreak: 2},
		{name: "three rejects", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, wantStreak: 3, wantBlock: true},
		{name: "accept between rejects", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictAccept}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, wantStreak: 1},
		{name: "other branch", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, "feature/other-fixture", store.VerdictReject}}, wantStreak: 2},
		{name: "other repository", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {"/other/.git", rejectLimitBranch, store.VerdictReject}}, wantStreak: 2},
		{name: "parent reply before newest reject", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, message: "reply", before: true, wantStreak: 3, wantBlock: true},
		{name: "parent reply after newest reject", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, message: "reply", wantStreak: 3},
		{name: "new parent ask", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, message: "ask", wantStreak: 3},
		{name: "parent note does not count", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, message: "note", wantStreak: 3, wantBlock: true},
		{name: "other role message does not count", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, message: "other-ask", wantStreak: 3, wantBlock: true},
		{name: "untracked caller", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, caller: "untracked-fixture"},
		{name: "inactive caller", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, closeCaller: true},
		{name: "role without parent", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, caller: rejectLimitMeta},
		{name: "detached head", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, detached: true},
		{name: "new message required after fourth reject", reviews: []struct{ common, branch, verdict string }{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}, message: "reply", fourth: true, wantStreak: 4, wantBlock: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newReviewRejectLimitHarness(t)
			for _, review := range tt.reviews {
				addLimitReview(t, h, review.common, review.branch, review.verdict)
			}
			if tt.message != "" {
				h.at = clock.Add(-time.Minute)
				var replyAsk string
				if tt.message == "reply" {
					replyAsk = addLimitAsk(t, h, rejectLimitWorker, rejectLimitParent)
				}
				if tt.before {
					h.at = clock.Add(-time.Second)
				}
				h.at = clock.Add(time.Minute)
				if tt.before {
					h.at = clock.Add(-time.Second)
				}
				switch tt.message {
				case "reply":
					h.storeWrite(func(tx *store.Tx) error {
						_, err := tx.Reply(rejectLimitParent, replyAsk, "fixture reply", "test")
						return err
					})
				case "ask":
					addLimitAsk(t, h, rejectLimitParent, rejectLimitWorker)
				case "note":
					addLimitNote(t, h, rejectLimitParent, rejectLimitWorker)
				case "other-ask":
					addLimitAsk(t, h, rejectLimitOther, rejectLimitWorker)
				}
				h.at = time.Time{}
			}

			caller := tt.caller
			if caller == "" {
				caller = rejectLimitWorker
			}
			if tt.closeCaller {
				h.closeRoles(caller)
			}
			branch := tt.branch
			if !tt.detached && branch == "" {
				branch = rejectLimitBranch
			}
			streak, refused, err := checkReviewRejectLimit(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, rejectLimitCommon, branch, caller)
			if err != nil {
				t.Fatal(err)
			}
			if tt.fourth {
				h.at = clock.Add(2 * time.Minute)
				addLimitReview(t, h, rejectLimitCommon, rejectLimitBranch, store.VerdictReject)
				h.at = time.Time{}
				streak, refused, err = checkReviewRejectLimit(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, rejectLimitCommon, branch, caller)
				if err != nil {
					t.Fatal(err)
				}
			}
			if streak != tt.wantStreak || refused != tt.wantBlock {
				t.Fatalf("streak=%d refused=%v, want streak=%d refused=%v", streak, refused, tt.wantStreak, tt.wantBlock)
			}
		})
	}
}
