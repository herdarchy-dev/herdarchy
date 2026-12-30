package cli

import (
	"context"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	gatecore "github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/vcs"
)

type workflowContext struct {
	role                          store.RoleRecord
	view                          store.WorkflowView
	gitCommonDir, branch, headSHA string
	reviewVerified                bool
	requireVerifiedReview         bool
	reviewCheckErr                error
}

func workflowFor(ctx context.Context, env Env, d deployment, roleName, paneID, cwd, head string) (workflowContext, bool, error) {
	if roleName == "" && paneID == "" {
		return workflowContext{}, false, nil
	}
	var role store.RoleRecord
	var found bool
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		if paneID != "" {
			resolved, _, _, resolveErr := resolveActorInSnapshot(s, actor.ResolveInput{PaneID: paneID, LocalMachine: d.local.MachineID})
			if resolveErr != nil {
				return resolveErr
			}
			if resolved.Record != nil {
				role, found = *resolved.Record, true
			}
		} else {
			role, found, err = s.Role(roleName)
		}
		return err
	})
	if err != nil {
		return workflowContext{}, false, err
	}
	w := workflowContext{role: role, headSHA: head}
	if !found || role.Workflow == "" {
		return w, false, nil
	}
	if cwd == "" {
		cwd = role.WorktreePath
	}
	if w.headSHA == "" && cwd != "" {
		w.headSHA = resolveGitHead(ctx, env.Runner, cwd)
	}
	if cwd != "" {
		w.gitCommonDir, _ = review.ResolveGitCommonDir(ctx, env.Runner, cwd)
		w.branch = vcs.ResolveBranch(ctx, env.Runner, cwd)
	}
	w.requireVerifiedReview = d.cfg.Review.RequireDifferentFamily
	if w.requireVerifiedReview {
		if w.gitCommonDir == "" || w.headSHA == "" {
			w.reviewCheckErr = gatecore.ReviewFamilyUnavailableError("cannot resolve the Git common directory or current HEAD")
		} else {
			_, _, w.reviewCheckErr = gatecore.VerifyAcceptedReviewOrRangeDiff(ctx, env.Runner, d.root, d.seed(), w.gitCommonDir, cwd, w.branch, "", w.headSHA, role.PaneID, true)
			w.reviewVerified = w.reviewCheckErr == nil
		}
	} else if w.gitCommonDir != "" && w.branch != "" && w.headSHA != "" {
		_, w.reviewVerified, w.reviewCheckErr = gatecore.VerifyAcceptedReviewOrRangeDiff(ctx, env.Runner, d.root, d.seed(), w.gitCommonDir, cwd, w.branch, "", w.headSHA, role.PaneID, false)
	}
	err = store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		w.view, err = s.DeriveRoleWorkflow(role, w.gitCommonDir, w.branch, w.headSHA, w.reviewVerified, w.requireVerifiedReview)
		return err
	})
	if err != nil {
		return workflowContext{}, false, err
	}
	return w, true, nil
}

func writeWorkflowEscalation(ctx context.Context, env Env, d deployment, w workflowContext) error {
	return writeAndWake(ctx, env, d, env.Now(), wakeOpts{}, func(tx *store.Tx) error { return sendWorkflowEscalationInTx(tx, w) })
}

func sendWorkflowEscalationInTx(tx *store.Tx, w workflowContext) error {
	role, found, err := tx.Role(w.role.Role)
	if err != nil || !found || role.Workflow == "" {
		return err
	}
	view, err := tx.Snapshot.DeriveRoleWorkflow(role, w.gitCommonDir, w.branch, w.headSHA, w.reviewVerified, w.requireVerifiedReview)
	if err != nil || view.Stage != "escalated" || role.ParentRole == "" {
		return err
	}
	_, err = tx.SendWorkflowEscalationNote(role.Role, role.ParentRole, w.headSHA)
	return err
}
