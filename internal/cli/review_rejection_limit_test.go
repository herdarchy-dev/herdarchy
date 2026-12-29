package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

const (
	rejectLimitParent = "parent-limit-fixture"
	rejectLimitWorker = "worker-limit-fixture"
	rejectLimitOther  = "other-limit-fixture"
	rejectLimitCommon = "/repo/.git"
	rejectLimitBranch = "feature/limit-fixture"
)

type reviewLimitRecord struct{ common, branch, verdict string }

var threeRejects = []reviewLimitRecord{{rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}, {rejectLimitCommon, rejectLimitBranch, store.VerdictReject}}

func newReviewRejectLimitHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.storeWrite(func(tx *store.Tx) error {
		for _, role := range []store.RoleRecord{
			{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "pane-meta-fixture"},
			{Role: rejectLimitParent, ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "pane-parent-fixture"},
			{Role: rejectLimitWorker, ParentRole: rejectLimitParent, Tier: store.TierWorker, Machine: "local", PaneID: "pane-worker-fixture"},
			{Role: rejectLimitOther, ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "pane-other-fixture"},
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
		reviews     []reviewLimitRecord
		message     string
		before      bool
		caller      string
		untracked   bool
		detached    bool
		closeCaller bool
		fourth      bool
		wantStreak  int
		wantBlock   bool
	}{
		{name: "two rejects", reviews: threeRejects[:2], wantStreak: 2},
		{name: "three rejects", reviews: threeRejects, wantStreak: 3, wantBlock: true},
		{name: "accept between rejects", reviews: []reviewLimitRecord{threeRejects[0], {rejectLimitCommon, rejectLimitBranch, store.VerdictAccept}, threeRejects[2]}, wantStreak: 1},
		{name: "other branch", reviews: []reviewLimitRecord{threeRejects[0], threeRejects[1], {rejectLimitCommon, "feature/other-fixture", store.VerdictReject}}, wantStreak: 2},
		{name: "other repository", reviews: []reviewLimitRecord{threeRejects[0], threeRejects[1], {"/other/.git", rejectLimitBranch, store.VerdictReject}}, wantStreak: 2},
		{name: "parent reply before newest reject", reviews: threeRejects, message: "reply", before: true, wantStreak: 3, wantBlock: true},
		{name: "parent reply after newest reject", reviews: threeRejects, message: "reply", wantStreak: 3},
		{name: "new parent ask", reviews: threeRejects, message: "ask", wantStreak: 3},
		{name: "parent note does not count", reviews: threeRejects, message: "note", wantStreak: 3, wantBlock: true},
		{name: "other role message does not count", reviews: threeRejects, message: "other-ask", wantStreak: 3, wantBlock: true},
		{name: "untracked caller", reviews: threeRejects, untracked: true},
		{name: "inactive caller", reviews: threeRejects, closeCaller: true},
		{name: "role without parent", reviews: threeRejects, caller: store.Meta},
		{name: "detached head", reviews: threeRejects, detached: true},
		{name: "new message required after fourth reject", reviews: threeRejects, message: "reply", fourth: true, wantStreak: 4, wantBlock: true},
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
			if caller == "" && !tt.untracked {
				caller = rejectLimitWorker
			}
			if tt.closeCaller {
				h.closeRoles(caller)
			}
			branch := rejectLimitBranch
			if tt.detached {
				branch = ""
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

func TestReviewRejectLimitCommandRefusesBeforePacketOrReviewer(t *testing.T) {
	h := newReviewRejectLimitHarness(t)
	repo := filepath.Join(filepath.Dir(h.configHome), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "init", "-b", "topic")
	runRealGit(t, repo, "config", "user.name", "Test")
	runRealGit(t, repo, "config", "user.email", "test@example.invalid")
	runRealGit(t, repo, "config", "commit.gpgsign", "false")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("fixture\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", "file.txt")
	runRealGit(t, repo, "commit", "-m", "fixture")
	common, branch, head := filepath.Join(repo, ".git"), runRealGit(t, repo, "branch", "--show-current"), runRealGit(t, repo, "rev-parse", "HEAD")
	storetest.Exec(t, h.storeRoot(), "UPDATE roles SET workflow='impl-review', max_rework=5 WHERE role='"+rejectLimitWorker+"'")
	h.env = map[string]string{"HERDR_PANE_ID": "pane-worker-fixture"}
	addLimitAsk(t, h, rejectLimitParent, rejectLimitWorker)
	h.storeWrite(func(tx *store.Tx) error { _, err := tx.Deliver(rejectLimitWorker, "test"); return err })
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{Role: rejectLimitWorker, Kind: store.EvidenceRun, Target: "fixture", HeadSHA: head, Status: store.EvidencePass, Summary: "fixture"})
		return err
	})
	for _, rec := range threeRejects {
		addLimitReview(t, h, common, branch, rec.verdict)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) == 2 && args[0] == "agent" && args[1] == "list" {
			return []byte(`{"result":{"agents":[]}}`), nil
		}
		if name == "git" {
			return (command.Exec{}).Run(context.Background(), name, args...)
		}
		return nil, nil
	}
	code, doc := h.result("review", "--cwd", repo, "--base", "HEAD")
	assertError(t, code, doc, ExitRefused, store.CodeReviewRejectLimit)
	info := doc["error"].(map[string]any)
	if info["message"] != "3 reviews in a row were REJECT on this branch" || info["next_action"] != "Stop making small fixes. End the turn with QUESTION: to your parent, giving the repeated findings and proposing another approach." {
		t.Fatalf("refusal = %v", info)
	}
	reviews, messages := h.rows(`SELECT verdict FROM reviews WHERE git_common_dir=? AND branch=?`, common, branch), h.rows(`SELECT kind FROM messages`)
	if len(reviews) != 3 || len(messages) != 1 {
		t.Fatalf("review refusal had side effects: reviews=%v messages=%v", reviews, messages)
	}
}

func TestThirdRejectAsksParentForAnotherApproach(t *testing.T) {
	f := reviewRejectionFailure(store.ReviewRecord{HeadSHA: "0123456789abcdef", Findings: []store.ReviewFinding{{}}}, 2)
	if f.code != store.CodeReviewRejected || f.message != "review REJECTED for HEAD 0123456789ab (1 finding(s)); 3 reviews in a row were REJECT" || f.next != "Stop making small fixes. End this turn with QUESTION: to your parent, giving the repeated findings and proposing another approach." {
		t.Fatalf("third REJECT failure = %+v", f)
	}
}
