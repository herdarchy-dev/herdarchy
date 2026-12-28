package gate

import (
	"context"
	"fmt"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/vcs"
)

// ReviewError is a deterministic refusal from review verification. Store and
// command failures are returned unchanged so callers can preserve their usual
// error reporting.
type ReviewError struct {
	Code    string
	Message string
	Next    string
}

func (e *ReviewError) Error() string { return e.Message }

// VerifyAcceptedReviewOrRangeDiff requires the latest ACCEPT review for HEAD,
// allowing carry-over only when the target-base range-diff is unchanged. When a
// worker with an open ask runs in callerPane, the review must also have seen the
// prerequisites of that ask as they are now.
func VerifyAcceptedReviewOrRangeDiff(ctx context.Context, runner command.Runner, root string, seed store.Seed, gitCommonDir, cwd, branchOverride, baseRef, headSHA, callerPane string, requireDifferentFamily bool) (store.ReviewRecord, bool, error) {
	var exactRec store.ReviewRecord
	var exactFound bool
	var branchRec store.ReviewRecord
	var branchFound bool
	branch := strings.TrimSpace(branchOverride)
	if branch == "" {
		branch = vcs.ResolveBranch(ctx, runner, cwd)
	}
	expectedBase := resolveMergeBaseForCheck(ctx, runner, cwd, baseRef, headSHA)

	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(seed); err != nil {
			return err
		}
		var rerr error
		exactRec, exactFound, rerr = s.LatestReviewForHead(gitCommonDir, headSHA)
		if rerr != nil {
			return rerr
		}
		if branch != "" {
			branchRec, branchFound, rerr = s.LatestReviewForBranch(gitCommonDir, branch)
			if rerr != nil {
				return rerr
			}
		}
		return nil
	}); err != nil {
		return store.ReviewRecord{}, false, err
	}

	accept := func(rec store.ReviewRecord, carriedOver bool) (store.ReviewRecord, bool, error) {
		if err := store.Read(ctx, root, func(s *store.Snapshot) error {
			return s.VerifyReviewDeps(rec.DepsFingerprint, callerPane)
		}); err != nil {
			return store.ReviewRecord{}, false, err
		}
		if requireDifferentFamily {
			if expectedBase == "" {
				return store.ReviewRecord{}, false, ReviewFamilyUnavailableError("cannot resolve the target merge base")
			}
			families, err := ResolveReviewFamilies(ctx, runner, root, seed, cwd, expectedBase, headSHA, callerPane)
			if err != nil {
				return store.ReviewRecord{}, false, ReviewFamilyUnavailableError(fmt.Sprintf("cannot determine implementation families: %v", err))
			}
			if len(families) == 0 {
				return store.ReviewRecord{}, false, reviewFamilyError("review_family_unknown", "no implementer family was found for the current HEAD")
			}
			reviewerFamily := ReviewFamilyForBackend(rec.Backend)
			if reviewerFamily == "" {
				return store.ReviewRecord{}, false, reviewFamilyError("review_family_unknown", fmt.Sprintf("stored review backend %q has no recognized family", rec.Backend))
			}
			if _, same := families[reviewerFamily]; same {
				return store.ReviewRecord{}, false, reviewFamilyError("review_same_family", fmt.Sprintf("stored review family %s matches an implementer family", reviewerFamily))
			}
		}
		return rec, carriedOver, nil
	}
	if exactFound {
		if exactRec.Verdict != store.VerdictAccept {
			return store.ReviewRecord{}, false, &ReviewError{
				Code:    store.CodeReviewRejected,
				Message: fmt.Sprintf("latest review for HEAD %s is REJECT (%s)", shortSHA(headSHA), exactRec.ReviewID),
				Next:    "Fix the blocker findings, commit, and re-run 'herdarchy review'.",
			}
		}
		// Prevent --base HEAD~1 partial-diff bypass when the target merge-base
		// is resolvable.
		if expectedBase != "" && (exactRec.BaseSHA == "" || exactRec.BaseSHA != expectedBase) {
			return store.ReviewRecord{}, false, &ReviewError{
				Code:    store.CodeReviewRequired,
				Message: fmt.Sprintf("review for HEAD %s used base %s, which does not match target merge-base %s", shortSHA(headSHA), shortSHA(exactRec.BaseSHA), shortSHA(expectedBase)),
				Next:    "Re-run 'herdarchy review' against the target base branch.",
			}
		}
		return accept(exactRec, false)
	}

	// Carry over only the newest ACCEPT review on the same branch.
	if branchFound && branchRec.Verdict == store.VerdictAccept && branchRec.BaseSHA != "" && branchRec.HeadSHA != "" && expectedBase != "" {
		if ok, _ := review.VerifyRangeDiffUnchanged(ctx, runner, cwd, branchRec.BaseSHA, branchRec.HeadSHA, expectedBase, headSHA); ok {
			return accept(branchRec, true)
		}
	}

	return store.ReviewRecord{}, false, &ReviewError{
		Code:    store.CodeReviewRequired,
		Message: fmt.Sprintf("no ACCEPT review recorded for HEAD %s", shortSHA(headSHA)),
		Next:    "Run 'herdarchy review' to obtain an ACCEPT verdict for the current HEAD.",
	}
}

// ReviewFamilyUnavailableError refuses a stored review when its implementer
// family cannot be checked against the current HEAD.
func ReviewFamilyUnavailableError(reason string) *ReviewError {
	return reviewFamilyError("review_family_unavailable", reason)
}

func reviewFamilyError(code, message string) *ReviewError {
	return &ReviewError{
		Code:    code,
		Message: message + "; get a review from another family",
		Next:    "Get a review from another family after resolving the implementation family check.",
	}
}

func resolveMergeBaseForCheck(ctx context.Context, runner command.Runner, cwd, baseRef, headSHA string) string {
	if runner == nil {
		return ""
	}
	ref := strings.TrimSpace(baseRef)
	if ref == "" {
		ref = vcs.ResolveFirstRef(ctx, runner, cwd, []string{"origin/HEAD", "origin/main", "origin/master", "main", "master"})
	}
	if ref == "" {
		return ""
	}
	return vcs.ResolveFirstMergeBase(ctx, runner, cwd, []string{ref}, headSHA)
}
