package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newReviewCmd(env Env) *cobra.Command {
	var criteriaFile, criteriaText, prRef, baseRef, prBodyFile, backend, cwd string
	var includePrior, asJSON bool

	cmd := &cobra.Command{
		Use:   "review [--criteria FILE | --criteria-text TEXT] [--pr NUM|URL] [--base REF] [--pr-body FILE] [--backend agy|codex|claude] [--cwd DIR]",
		Short: "Run an isolated read-only independent review and record the verdict in the store",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runReview(cmd.Context(), env, reviewFlags{
				criteriaFile: criteriaFile,
				criteriaText: criteriaText,
				prRef:        prRef,
				baseRef:      baseRef,
				prBodyFile:   prBodyFile,
				backend:      backend,
				cwd:          cwd,
				includePrior: includePrior,
				asJSON:       asJSON,
			}))
		},
	}
	cmd.Flags().StringVar(&criteriaFile, "criteria", "", "file containing acceptance criteria (refused when invoked by a tracked worker with an open parent ask)")
	cmd.Flags().StringVar(&criteriaText, "criteria-text", "", "inline acceptance criteria text (for standalone sessions)")
	cmd.Flags().StringVar(&prRef, "pr", "", "GitHub pull request number or URL to inspect and verify against current HEAD")
	cmd.Flags().StringVar(&baseRef, "base", "", "base git ref for diff calculation (defaults to PR base or origin/HEAD)")
	cmd.Flags().StringVar(&prBodyFile, "pr-body", "", "draft PR description file to inspect and bind via pr_body_hash")
	cmd.Flags().StringVar(&backend, "backend", "", "override configured reviewer backend (agy, codex, or claude)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository or worktree directory (defaults to current working directory)")
	cmd.Flags().BoolVar(&includePrior, "include-prior", false, "attach findings from the latest review on this branch as reference context")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	writesResult(cmd)

	cmd.AddCommand(
		newReviewCheckCmd(env),
		newReviewListCmd(env),
		newReviewHookGuardCmd(env),
	)
	return cmd
}

type reviewFlags struct {
	criteriaFile string
	criteriaText string
	prRef        string
	baseRef      string
	prBodyFile   string
	backend      string
	cwd          string
	includePrior bool
	asJSON       bool
}

type reviewPRMeta struct {
	BaseRefName string `json:"baseRefName"`
	Body        string `json:"body"`
	HeadRefOid  string `json:"headRefOid"`
	URL         string `json:"url"`
}

type reviewPRHeadMeta struct {
	HeadRefName string `json:"headRefName"`
	HeadRefOid  string `json:"headRefOid"`
}

func runReview(ctx context.Context, env Env, fl reviewFlags) int {
	r := reply{command: "review", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, fl.asJSON, r)
	}
	if strings.TrimSpace(fl.criteriaFile) != "" && strings.TrimSpace(fl.criteriaText) != "" {
		r.failure = &failure{
			code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: "pass either --criteria or --criteria-text, not both",
			next:    "Provide only one of --criteria FILE or --criteria-text TEXT.",
		}
		return report(env, fl.asJSON, r)
	}

	// Resolve acceptance criteria:
	// Tracked Worker with an open parent ask -> lock criteria strictly to parent ask.
	criteria, criteriaSource, cf := resolveReviewCriteria(ctx, env, d, fl)
	if cf != nil {
		r.failure = cf
		return report(env, fl.asJSON, r)
	}

	prBody := ""
	prRef := strings.TrimSpace(fl.prRef)
	baseRef := strings.TrimSpace(fl.baseRef)
	if strings.TrimSpace(fl.prBodyFile) != "" {
		raw, err := os.ReadFile(fl.prBodyFile)
		if err != nil {
			r.failure = &failure{
				code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("read --pr-body %s: %v", fl.prBodyFile, err),
				next:    "Provide a readable PR body draft file.",
			}
			return report(env, fl.asJSON, r)
		}
		prBody = string(raw)
	}
	if prRef != "" {
		meta, err := fetchPRMetadata(ctx, env.Runner, fl.cwd, prRef)
		if err != nil {
			r.failure = &failure{
				code: "gh_unavailable", scope: "review", exit: ExitTempFail,
				message: err.Error(),
				next:    "Ensure 'gh' is authenticated and the PR exists, then retry 'herdarchy review --pr ...'.",
			}
			return report(env, fl.asJSON, r)
		}
		if meta.URL != "" {
			prRef = meta.URL
		}
		if prBody == "" {
			prBody = meta.Body
		}
		if baseRef == "" && meta.BaseRefName != "" {
			baseRef = "origin/" + meta.BaseRefName
		}
		localHead := resolveGitHead(ctx, env.Runner, fl.cwd)
		if meta.HeadRefOid != "" && localHead != "" && meta.HeadRefOid != localHead {
			r.failure = &failure{
				code: store.CodePolicyRefused, scope: "review", exit: ExitRefused,
				message: fmt.Sprintf("PR head %s does not match local HEAD %s", shortSHA(meta.HeadRefOid), shortSHA(localHead)),
				next:    "Push your branch or check out the exact PR HEAD commit before running 'herdarchy review --pr'.",
			}
			return report(env, fl.asJSON, r)
		}
	}

	// Gather current HEAD evidence and optional prior findings from SQLite.
	localHead := resolveGitHead(ctx, env.Runner, fl.cwd)
	gitCommonDir, _ := review.ResolveGitCommonDir(ctx, env.Runner, fl.cwd)
	var headEvidence []store.EvidenceRecord
	var priorFindings []store.ReviewFinding
	_ = store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		if localHead != "" {
			if evs, err := s.ListEvidence(store.EvidenceFilter{HeadSHA: localHead, Limit: 50}); err == nil {
				headEvidence = evs
			}
		}
		if fl.includePrior && gitCommonDir != "" {
			if branch := resolveGitBranch(ctx, env.Runner, fl.cwd); branch != "" {
				if prev, ok, err := s.LatestReviewForBranch(gitCommonDir, branch); err == nil && ok {
					priorFindings = prev.Findings
				}
			}
		}
		return nil
	})

	pkt, err := review.BuildPacket(ctx, env.Runner, review.PacketInput{
		RepoDir:          fl.cwd,
		BaseRef:          baseRef,
		PRRef:            prRef,
		PRBody:           prBody,
		Criteria:         criteria,
		CriteriaSource:   criteriaSource,
		PublicRepoRules:  d.cfg.Review.PublicRepoRules,
		PrivateRepoRules: d.cfg.Review.PrivateRepoRules,
		Evidence:         headEvidence,
		PriorFindings:    priorFindings,
		MaxPacketBytes:   d.cfg.Review.MaxPacketBytes,
	})
	if err != nil {
		r.failure = &failure{
			code: store.CodePolicyRefused, scope: "review", exit: ExitRefused,
			message: err.Error(),
			next:    "Ensure committed changes exist and stay within the 160 KiB packet limit, then re-run 'herdarchy review'.",
		}
		return report(env, fl.asJSON, r)
	}

	selfExe, _ := os.Executable()
	driverRes, runErr := review.Run(ctx, review.RunOptions{
		Backend:  fl.backend,
		Config:   d.cfg.Review,
		RepoRoot: pkt.RepoRoot,
		SelfExe:  selfExe,
		Prompt:   pkt.RenderedPrompt,
	})
	if runErr != nil {
		msg := runErr.Error()
		if driverRes.RawLogPath != "" {
			msg = fmt.Sprintf("%s (raw output saved with mode 0600 to %s)", msg, driverRes.RawLogPath)
		}
		exit := ExitError
		code := "review_failed"
		next := "Inspect the saved raw log and review configuration in private.toml, then re-run 'herdarchy review'."
		if driverRes.Transient {
			exit = ExitTempFail
			code = "review_backend_unavailable"
			next = "Report BLOCKED to the user and wait for Gateway/quota recovery or explicit user direction before switching backends."
		}
		recordGateEventBestEffort(ctx, env, "review", false, msg)
		r.failure = &failure{code: code, scope: "review", exit: exit, message: msg, next: next}
		return report(env, fl.asJSON, r)
	}

	// Persist verdict in SQLite reviews table.
	var stored store.ReviewRecord
	err = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		stored, werr = tx.RecordReview(store.ReviewRecord{
			GitCommonDir:        pkt.GitCommonDir,
			Branch:              pkt.Branch,
			BaseSHA:             pkt.BaseSHA,
			HeadSHA:             pkt.HeadSHA,
			PRRef:               pkt.PRRef,
			PRBodyHash:          pkt.PRBodyHash,
			Backend:             driverRes.Backend,
			Model:               driverRes.Model,
			Verdict:             driverRes.Response.Verdict,
			DeletionOpportunity: driverRes.Response.DeletionOpportunity,
			Findings:            driverRes.Response.Findings,
			CriteriaHash:        pkt.CriteriaHash,
		})
		return werr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, fl.asJSON, r)
	}

	recordGateEventBestEffort(ctx, env, "review", stored.Verdict == store.VerdictAccept,
		fmt.Sprintf("%s %s (%s/%s)", stored.Verdict, shortSHA(stored.HeadSHA), stored.Backend, stored.Model))

	data := map[string]any{
		"review":        stored,
		"changed_files": len(pkt.ChangedFiles),
		"packet_bytes":  pkt.ByteSize,
	}
	if stored.Verdict == store.VerdictReject {
		// Print the structured review lines on stdout (human mode) and preserve data in --json mode, exiting 2.
		if !fl.asJSON {
			_ = writeReviewHuman(env.Stdout, stored, len(pkt.ChangedFiles))
		}
		r.data = data
		r.keepData = true
		r.failure = &failure{
			code:    store.CodeReviewRejected,
			scope:   "review",
			exit:    ExitRefused,
			message: fmt.Sprintf("review REJECTED for HEAD %s (%d finding(s))", shortSHA(stored.HeadSHA), len(stored.Findings)),
			next:    "Fix every [blocker] finding, commit, and re-run 'herdarchy review'.",
		}
		return report(env, fl.asJSON, r)
	}

	r.outcome = OutcomeOK
	r.data = data
	r.human = func(w io.Writer) error {
		return writeReviewHuman(w, stored, len(pkt.ChangedFiles))
	}
	return report(env, fl.asJSON, r)
}

func writeReviewHuman(w io.Writer, rec store.ReviewRecord, fileCount int) error {
	backendLabel := rec.Backend
	if rec.Model != "" {
		backendLabel += "/" + rec.Model
	}
	if _, err := fmt.Fprintf(w, "%s  head=%s  files=%d  backend=%s\n",
		rec.Verdict, shortSHA(rec.HeadSHA), fileCount, backendLabel); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(w, "deletion_opportunity: %s\n", rec.DeletionOpportunity); err != nil {
		return err
	}
	for _, f := range rec.Findings {
		if _, err := fmt.Fprintf(w, "[%s] %s — %s (%s)\n", f.Severity, f.Location, f.Impact, f.Evidence); err != nil {
			return err
		}
	}
	return nil
}

func resolveReviewCriteria(ctx context.Context, env Env, d deployment, fl reviewFlags) (string, string, *failure) {
	// Always verify the store is readable at the current schema version before calling any LLM.
	var isTrackedWorker bool
	var isTrackedRole bool
	var ask store.Message
	var hasAsk bool
	var turnAsk *store.Message
	var role string

	if strings.TrimSpace(env.Getenv("HERDR_PANE_ID")) != "" {
		caller, cf := callerRole(ctx, env)
		if cf != nil && cf.code != "mail_no_caller" {
			return "", "", cf
		}
		role = caller
	}

	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		if role != "" {
			if r, ok, err := s.Role(role); err != nil {
				return err
			} else if ok {
				isTrackedRole = true
				if r.Tier == store.TierWorker {
					isTrackedWorker = true
					if rt, err := s.Turn(role); err != nil {
						return err
					} else if rt.Ask != "" {
						turnAsk, err = s.Message(rt.Ask)
						if err != nil {
							return err
						}
					}
					ask, hasAsk, err = s.ActiveAskForRole(role)
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return "", "", storeFailure(err)
	}
	refuseMailState := func(message string) (string, string, *failure) {
		return "", "", &failure{code: store.CodePolicyRefused, scope: "review", exit: ExitRefused, message: message,
			next: "End the current turn without calling interactive user-input tools. The Stop hook will deliver updated mail; then re-run 'herdarchy review'."}
	}
	if isTrackedWorker && turnAsk != nil && turnAsk.State == store.StateClosed {
		return refuseMailState(fmt.Sprintf("tracked worker %q's current ask (%s) was closed or superseded mid-turn", role, turnAsk.ID))
	}
	if isTrackedWorker && hasAsk && ask.State == store.StateSent {
		return refuseMailState(fmt.Sprintf("tracked worker %q has an undelivered parent ask (%s, state=sent)", role, ask.ID))
	}

	if isTrackedWorker && hasAsk {
		if strings.TrimSpace(fl.criteriaFile) != "" || strings.TrimSpace(fl.criteriaText) != "" {
			return "", "", &failure{
				code:    store.CodePolicyRefused,
				scope:   "review",
				exit:    ExitRefused,
				message: fmt.Sprintf("worker %q has an active parent ask (%s); overriding acceptance criteria with --criteria/--criteria-text is refused", role, ask.ID),
				next:    "Re-run 'herdarchy review' without --criteria/--criteria-text so the parent ask in SQLite is used as the locked acceptance criteria.",
			}
		}
		return ask.Body, "parent_ask:" + ask.ID, nil
	}

	if strings.TrimSpace(fl.criteriaFile) != "" {
		raw, err := os.ReadFile(fl.criteriaFile)
		if err != nil {
			return "", "", &failure{
				code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("read --criteria %s: %v", fl.criteriaFile, err),
				next:    "Provide a readable acceptance criteria file.",
			}
		}
		text := strings.TrimSpace(string(raw))
		if text == "" {
			return "", "", &failure{
				code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--criteria file is empty",
				next:    "Provide non-empty acceptance criteria in the file.",
			}
		}
		return text, "file:" + fl.criteriaFile, nil
	}
	if text := strings.TrimSpace(fl.criteriaText); text != "" {
		return text, "flag", nil
	}
	message := "caller is not a tracked role and has no parent-ask acceptance criteria"
	next := "Pass --criteria FILE or --criteria-text TEXT to provide acceptance criteria."
	switch {
	case isTrackedWorker:
		message = fmt.Sprintf("tracked worker %q has no active parent ask", role)
		next = "As a worker without an active parent ask, pass --criteria FILE or --criteria-text TEXT."
	case isTrackedRole:
		message = fmt.Sprintf("parent-ask criteria apply only to tracked workers; tracked non-worker role %q must provide acceptance criteria", role)
		next = "Pass --criteria FILE or --criteria-text TEXT for this tracked non-worker role."
	}
	return "", "", &failure{
		code:    "invalid_invocation",
		scope:   "cli",
		exit:    ExitError,
		message: message,
		next:    next,
	}
}

func fetchPRMetadata(ctx context.Context, runner command.Runner, cwd, prRef string) (reviewPRMeta, error) {
	if runner == nil {
		return reviewPRMeta{}, errors.New("command runner unavailable")
	}
	args := ghPRViewArgs(ctx, runner, cwd, prRef, "baseRefName,body,headRefOid,url")
	out, err := runner.Run(ctx, "gh", args...)
	if err != nil {
		return reviewPRMeta{}, fmt.Errorf("gh pr view %s failed: %w", prRef, err)
	}
	var meta reviewPRMeta
	if err := json.Unmarshal(out, &meta); err != nil {
		return reviewPRMeta{}, fmt.Errorf("parse gh pr view JSON: %w", err)
	}
	return meta, nil
}

func fetchPRHeadMetadata(ctx context.Context, runner command.Runner, cwd, prRef string) (reviewPRHeadMeta, error) {
	if runner == nil {
		return reviewPRHeadMeta{}, errors.New("command runner unavailable")
	}
	args := ghPRViewArgs(ctx, runner, cwd, prRef, "headRefName,headRefOid")
	out, err := runner.Run(ctx, "gh", args...)
	if err != nil {
		return reviewPRHeadMeta{}, fmt.Errorf("gh pr view %s failed: %w", prRef, err)
	}
	var meta reviewPRHeadMeta
	if err := json.Unmarshal(out, &meta); err != nil {
		return reviewPRHeadMeta{}, fmt.Errorf("parse gh pr view JSON: %w", err)
	}
	return meta, nil
}

func ghPRViewArgs(ctx context.Context, runner command.Runner, cwd, prRef, fields string) []string {
	args := []string{"pr", "view", prRef, "--json", fields}
	// Honor --cwd when prRef is not already a full URL by resolving origin's owner/repo.
	if strings.TrimSpace(cwd) != "" && !strings.Contains(prRef, "://") {
		if out, err := runner.Run(ctx, "git", "-C", cwd, "remote", "get-url", "origin"); err == nil {
			if _, ownerRepo := review.NormalizeRepoRef(string(out)); strings.Contains(ownerRepo, "/") {
				args = append(args, "--repo", ownerRepo)
			}
		}
	}
	return args
}

func newReviewCheckCmd(env Env) *cobra.Command {
	var headSHA, baseRef, cwd string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check [--head SHA] [--base REF] [--cwd DIR]",
		Short: "Verify an ACCEPT review exists for HEAD (or carries over via unchanged range-diff)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runReviewCheck(cmd.Context(), env, headSHA, baseRef, cwd, asJSON))
		},
	}
	cmd.Flags().StringVar(&headSHA, "head", "", "target git HEAD SHA (auto-detected from --cwd if omitted)")
	cmd.Flags().StringVar(&baseRef, "base", "", "base git ref for range-diff rebase verification")
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository or worktree directory")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runReviewCheck(ctx context.Context, env Env, headSHA, baseRef, cwd string, asJSON bool) int {
	r := reply{command: "review check", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	gitCommonDir, err := review.ResolveGitCommonDir(ctx, env.Runner, cwd)
	if err != nil {
		r.failure = &failure{code: store.CodeReviewRequired, scope: "review", exit: ExitRefused, message: err.Error(),
			next: "Run inside a git repository or pass --cwd DIR."}
		return report(env, asJSON, r)
	}
	if strings.TrimSpace(headSHA) == "" {
		headSHA = resolveGitHead(ctx, env.Runner, cwd)
	}
	if headSHA == "" {
		r.failure = &failure{code: store.CodeReviewRequired, scope: "review", exit: ExitRefused, message: "cannot resolve HEAD SHA",
			next: "Pass --head SHA or run inside a git repository."}
		return report(env, asJSON, r)
	}

	rec, carriedOver, cf := verifyAcceptedReviewOrRangeDiff(ctx, env, d, gitCommonDir, cwd, "", baseRef, headSHA)
	if cf != nil {
		r.failure = cf
		return report(env, asJSON, r)
	}
	r.outcome = OutcomeOK
	r.data = map[string]any{
		"review":       rec,
		"head_sha":     headSHA,
		"carried_over": carriedOver,
	}
	r.human = func(w io.Writer) error {
		mode := "exact"
		if carriedOver {
			mode = "range-diff-rebase"
		}
		_, err := fmt.Fprintf(w, "review OK (%s) head=%s review_id=%s backend=%s\n",
			mode, shortSHA(headSHA), rec.ReviewID, rec.Backend)
		return err
	}
	return report(env, asJSON, r)
}

func verifyAcceptedReviewOrRangeDiff(ctx context.Context, env Env, d deployment, gitCommonDir, cwd, branchOverride, baseRef, headSHA string) (store.ReviewRecord, bool, *failure) {
	var exactRec store.ReviewRecord
	var exactFound bool
	var branchRec store.ReviewRecord
	var branchFound bool
	branch := strings.TrimSpace(branchOverride)
	if branch == "" {
		branch = resolveGitBranch(ctx, env.Runner, cwd)
	}
	expectedBase := resolveMergeBaseForCheck(ctx, env.Runner, cwd, baseRef, headSHA)

	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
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
		return store.ReviewRecord{}, false, storeFailure(err)
	}

	if exactFound {
		if exactRec.Verdict != store.VerdictAccept {
			return store.ReviewRecord{}, false, &failure{
				code:    store.CodeReviewRejected,
				scope:   "review",
				exit:    ExitRefused,
				message: fmt.Sprintf("latest review for HEAD %s is REJECT (%s)", shortSHA(headSHA), exactRec.ReviewID),
				next:    "Fix the blocker findings, commit, and re-run 'herdarchy review'.",
			}
		}
		// Prevent --base HEAD~1 partial-diff bypass: when a target merge-base is resolvable,
		// the recorded review's base_sha MUST match it.
		if expectedBase != "" && (exactRec.BaseSHA == "" || exactRec.BaseSHA != expectedBase) {
			return store.ReviewRecord{}, false, &failure{
				code:    store.CodeReviewRequired,
				scope:   "review",
				exit:    ExitRefused,
				message: fmt.Sprintf("review for HEAD %s used base %s, which does not match target merge-base %s", shortSHA(headSHA), shortSHA(exactRec.BaseSHA), shortSHA(expectedBase)),
				next:    "Re-run 'herdarchy review' against the target base branch.",
			}
		}
		return exactRec, false, nil
	}

	// Attempt linear rebase carry-over strictly from the newest review on the same branch.
	if branchFound && branchRec.Verdict == store.VerdictAccept && branchRec.BaseSHA != "" && branchRec.HeadSHA != "" {
		if expectedBase != "" {
			ok, _ := review.VerifyRangeDiffUnchanged(ctx, env.Runner, cwd, branchRec.BaseSHA, branchRec.HeadSHA, expectedBase, headSHA)
			if ok {
				return branchRec, true, nil
			}
		}
	}

	return store.ReviewRecord{}, false, &failure{
		code:    store.CodeReviewRequired,
		scope:   "review",
		exit:    ExitRefused,
		message: fmt.Sprintf("no ACCEPT review recorded for HEAD %s", shortSHA(headSHA)),
		next:    "Run 'herdarchy review' to obtain an ACCEPT verdict for the current HEAD.",
	}
}

func resolveGitBranch(ctx context.Context, runner command.Runner, cwd string) string {
	if runner == nil {
		return ""
	}
	args := []string{"rev-parse", "--abbrev-ref", "HEAD"}
	if strings.TrimSpace(cwd) != "" {
		args = append([]string{"-C", cwd}, args...)
	}
	out, err := runner.Run(ctx, "git", args...)
	if err != nil {
		return ""
	}
	b := strings.TrimSpace(string(out))
	if b == "HEAD" {
		return ""
	}
	return b
}

func resolveMergeBaseForCheck(ctx context.Context, runner command.Runner, cwd, baseRef, headSHA string) string {
	if runner == nil {
		return ""
	}
	gitArgs := func(rest ...string) []string {
		if strings.TrimSpace(cwd) != "" {
			return append([]string{"-C", cwd}, rest...)
		}
		return rest
	}
	ref := strings.TrimSpace(baseRef)
	if ref == "" {
		for _, cand := range []string{"origin/HEAD", "origin/main", "origin/master", "main", "master"} {
			if out, err := runner.Run(ctx, "git", gitArgs("rev-parse", "--verify", "--quiet", cand)...); err == nil && strings.TrimSpace(string(out)) != "" {
				ref = cand
				break
			}
		}
	}
	if ref == "" {
		return ""
	}
	out, err := runner.Run(ctx, "git", gitArgs("merge-base", ref, headSHA)...)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func newReviewListCmd(env Env) *cobra.Command {
	var cwd, headSHA string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list [--cwd DIR] [--head SHA] [--limit N]",
		Short: "List recorded independent reviews",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runReviewList(cmd.Context(), env, cwd, headSHA, limit, asJSON))
		},
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "filter to the repository at DIR")
	cmd.Flags().StringVar(&headSHA, "head", "", "filter by HEAD SHA")
	cmd.Flags().IntVar(&limit, "limit", 30, "maximum rows to return")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runReviewList(ctx context.Context, env Env, cwd, headSHA string, limit int, asJSON bool) int {
	r := reply{command: "review list", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	commonDir := ""
	if strings.TrimSpace(cwd) != "" {
		var err error
		commonDir, err = review.ResolveGitCommonDir(ctx, env.Runner, cwd)
		if err != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "review", exit: ExitError, message: err.Error(),
				next: "Pass a valid git repository directory to --cwd."}
			return report(env, asJSON, r)
		}
	}
	var list []store.ReviewRecord
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var rerr error
		list, rerr = s.ListReviews(commonDir, headSHA, limit)
		return rerr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if list == nil {
		list = []store.ReviewRecord{}
	}
	r.outcome = OutcomeOK
	r.data = map[string]any{"reviews": list}
	r.human = func(w io.Writer) error {
		if len(list) == 0 {
			_, err := fmt.Fprintln(w, "no reviews recorded")
			return err
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		if _, err := fmt.Fprintln(tw, "CREATED\tVERDICT\tHEAD\tBRANCH\tBACKEND\tFINDINGS"); err != nil {
			return err
		}
		for _, rec := range list {
			if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%d\n",
				rec.CreatedAt.UTC().Format(patrol.DueLayout), rec.Verdict, shortSHA(rec.HeadSHA), rec.Branch, rec.Backend, len(rec.Findings)); err != nil {
				return err
			}
		}
		return tw.Flush()
	}
	return report(env, asJSON, r)
}

func newReviewHookGuardCmd(env Env) *cobra.Command {
	var repoRoot string
	cmd := &cobra.Command{
		Use:    "hook-guard --repo DIR",
		Short:  "Internal PreToolUse boundary guard for isolated read-only agy reviews",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			return done(runReviewHookGuard(env, repoRoot))
		},
	}
	cmd.Flags().StringVar(&repoRoot, "repo", "", "allowed repository root")
	return cmd
}

func runReviewHookGuard(env Env, repoRoot string) int {
	raw, err := io.ReadAll(env.Stdin)
	if err != nil {
		_ = json.NewEncoder(env.Stdout).Encode(map[string]string{
			"decision": "deny",
			"reason":   fmt.Sprintf("failed reading PreToolUse stdin: %v", err),
		})
		return ExitOK
	}
	allow, reason := review.EvaluateHookGuard(repoRoot, raw)
	if allow {
		_ = json.NewEncoder(env.Stdout).Encode(map[string]string{"decision": "allow"})
		return ExitOK
	}
	_ = json.NewEncoder(env.Stdout).Encode(map[string]string{
		"decision": "deny",
		"reason":   reason,
	})
	return ExitOK
}
