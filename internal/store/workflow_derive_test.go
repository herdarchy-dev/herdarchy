package store_test

import (
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestDerivedWorkflows(t *testing.T) {
	root := mailStore(t)
	var reviewRole, prRole store.RoleRecord
	var rootAsk store.Message
	depDo(t, root, mailClock, func(tx *store.Tx) {
		reviewRole = depValue(tx.RegisterRole(store.RoleRecord{Role: "worker-review", ParentRole: "meta", Tier: store.TierWorker, PaneID: "pane-review", Workflow: store.WorkflowImplReview, MaxRework: 2}))
		prRole = depValue(tx.RegisterRole(store.RoleRecord{Role: "worker-pr", ParentRole: "meta", Tier: store.TierWorker, PaneID: "pane-pr", Workflow: store.WorkflowImplReviewPR}))
		defaultRole := depValue(tx.RegisterRole(store.RoleRecord{Role: "worker-default", ParentRole: "meta", Tier: store.TierWorker, PaneID: "pane-default"}))
		if v := depValue(tx.Snapshot.DeriveRoleWorkflow(defaultRole, "/repo/.git", "topic", "h0", false, false)); v.Stage != "" || v.ReworkCount != 0 {
			t.Fatalf("workflow-free role derived state: %+v", v)
		}
		rootAsk = depValue(tx.Send(ask("meta", reviewRole.Role, "review task"), "test"))
		_ = tx.ShowAsk(&rootAsk, "test")
		check := func(r store.RoleRecord, head string, carry bool, want string) {
			v := depValue(tx.Snapshot.DeriveRoleWorkflow(r, "/repo/.git", "topic", head, carry, false))
			if v.Stage != want {
				t.Fatalf("%s/%s: got %s, want %s", r.Role, head, v.Stage, want)
			}
			if r.MaxRework == 0 && v.MaxRework != store.DefaultMaxRework {
				t.Fatalf("default max rework = %d", v.MaxRework)
			}
		}
		evidence := func(r, kind, target, head string) {
			_ = depValue(tx.RecordEvidence(store.EvidenceRecord{Role: r, Kind: kind, Target: target, HeadSHA: head, Status: "pass"}))
		}
		review := func(head, verdict string) {
			_ = depValue(tx.RecordReview(store.ReviewRecord{GitCommonDir: "/repo/.git", Branch: "topic", HeadSHA: head, Backend: "test", Verdict: verdict}))
		}
		evidence(defaultRole.Role, "run", "unrelated", "h1")
		check(reviewRole, "h1", false, "implement")
		evidence(reviewRole.Role, "run", "check", "h1")
		check(reviewRole, "h1", false, "verified")
		review("h1", store.VerdictAccept)
		check(reviewRole, "h1", false, "reviewed")
		check(reviewRole, "h2", false, "implement")
		evidence(reviewRole.Role, "run", "check", "h2")
		check(reviewRole, "h2", true, "reviewed")
		for i := 0; i < 2; i++ {
			review("h2", store.VerdictReject)
		}
		v := depValue(tx.Snapshot.DeriveRoleWorkflow(reviewRole, "/repo/.git", "topic", "h2", true, false))
		if v.Stage != "escalated" || v.ReworkCount != 2 {
			t.Fatalf("rework bound: %+v", v)
		}
		if _, err := tx.Reply(reviewRole.Role, rootAsk.ID, "done", "test"); err != nil {
			t.Fatal(err)
		}
		check(reviewRole, "h2", true, "done")
		reusedRole := depValue(tx.RegisterRole(store.RoleRecord{Role: "worker-reused", ParentRole: "meta", Tier: store.TierWorker, Workflow: store.WorkflowImplReview}))
		oldAsk := depValue(tx.Send(ask("meta", reusedRole.Role, "old task"), "test"))
		_ = tx.ShowAsk(&oldAsk, "test")
		if _, err := tx.Reply(reusedRole.Role, oldAsk.ID, "done", "test"); err != nil {
			t.Fatal(err)
		}
		newAsk := depValue(tx.Send(ask("meta", reusedRole.Role, "next task"), "test"))
		_ = tx.ShowAsk(&newAsk, "test")
		check(reusedRole, "h3", false, "implement")
		check(prRole, "p1", false, "implement")
		evidence(prRole.Role, "run", "check", "p1")
		check(prRole, "p1", false, "verified")
		review("p1", store.VerdictAccept)
		check(prRole, "p1", false, "reviewed")
		evidence(prRole.Role, "pr", "pr-1", "p1")
		check(prRole, "p1", false, "pr_green")
		_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "pr-1:merge", Kind: store.DecisionApproval, Operation: "merge", HeadSHA: "p1", Prompt: "Merge?"}))
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "pr-1:merge", Answer: "maybe"}))
		check(prRole, "p1", false, "pr_green")
		_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "pr-1:merge", Kind: store.DecisionApproval, Operation: "merge", HeadSHA: "p1", Prompt: "Merge?", SupersedeReason: "approval received"}))
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "pr-1:merge", Answer: "approved"}))
		check(prRole, "p1", false, "merge_approval")
	})
}

func TestDerivedWorkflowInvalidatesStaleUpstreamEvidence(t *testing.T) {
	root := mailStore(t)
	depDo(t, root, mailClock, func(tx *store.Tx) {
		role := depValue(tx.RegisterRole(store.RoleRecord{Role: "worker-stale", ParentRole: "meta", Tier: store.TierWorker, Workflow: store.WorkflowImplReview}))
		rootAsk := depValue(tx.Send(ask("meta", role.Role, "stale evidence task"), "test"))
		_ = tx.ShowAsk(&rootAsk, "test")
		_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "upstream-check", Kind: store.DecisionApproval, Prompt: "Approve prerequisite?"}))
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "upstream-check", Answer: "approved"}))
		_ = depValue(tx.AddDepEdge(store.DepEdge{
			Consumer:  store.DepRef{Kind: "ask", Value: rootAsk.ID},
			Provider:  store.DepRef{Kind: "decision", Value: "upstream-check"},
			Condition: "complete",
			CreatedBy: role.Role,
		}))
		_ = depValue(tx.RecordEvidence(store.EvidenceRecord{Role: role.Role, Kind: "run", Target: "check", HeadSHA: "h1", Status: "pass"}))
		depCheck(t, depValue(tx.Snapshot.DeriveRoleWorkflow(role, "/repo/.git", "topic", "h1", false, false)).Stage == "verified", "fresh upstream evidence")
		_ = depValue(tx.AskDecision(store.DecisionRecord{DecisionKey: "upstream-check", Kind: store.DecisionApproval, Prompt: "Recheck prerequisite?", SupersedeReason: "new upstream result"}))
		_ = depValue(tx.RecordDecision(store.DecisionRecord{DecisionKey: "upstream-check", Answer: "approved again"}))
		depCheck(t, depValue(tx.Snapshot.DeriveRoleWorkflow(role, "/repo/.git", "topic", "h1", false, false)).Stage == "implement", "stale upstream evidence")
	})
}
