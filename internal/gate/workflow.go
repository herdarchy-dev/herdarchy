package gate

import (
	"fmt"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func CheckWorkflowDoneInTx(tx *store.Tx, role, common, branch, head string, reviewVerified, requireVerifiedReview bool) error {
	r, ok, err := tx.Role(role)
	if err != nil || !ok || r.Workflow == "" {
		return err
	}
	v, err := tx.Snapshot.DeriveRoleWorkflow(r, common, branch, head, reviewVerified, requireVerifiedReview)
	if err != nil {
		return err
	}
	return CheckWorkflowDone(r.Workflow, v)
}

func CheckWorkflowBeforeReview(v store.WorkflowView) error {
	if v.Stage == "escalated" {
		return &store.Error{Code: store.CodeWorkflowBoundExceeded, Err: fmt.Errorf("workflow rework limit reached (%d/%d rejected reviews)", v.ReworkCount, v.MaxRework), Next: v.NextAction}
	}
	if v.Stage == "implement" {
		return &store.Error{Code: store.CodeWorkflowOrderRefused, Err: fmt.Errorf("workflow requires verification before review"), Next: v.NextAction}
	}
	return nil
}

func CheckWorkflowBeforeMergeAsk(v store.WorkflowView) error {
	if v.Template != store.WorkflowImplReviewPR || v.Stage == "pr_green" || v.Stage == "merge_approval" {
		return nil
	}
	return workflowIncomplete(v)
}

func CheckWorkflowDone(template string, v store.WorkflowView) error {
	want := map[string]string{store.WorkflowImplReview: "reviewed", store.WorkflowImplReviewPR: "merge_approval"}[template]
	if want == "" || v.Stage == want {
		return nil
	}
	return workflowIncomplete(v)
}

func workflowIncomplete(v store.WorkflowView) error {
	next := v.NextAction
	if next == "" {
		next = "Complete the required workflow stages before continuing."
	}
	return &store.Error{Code: store.CodeWorkflowIncomplete, Err: fmt.Errorf("workflow %s is at stage %s", v.Template, v.Stage), Next: next}
}
