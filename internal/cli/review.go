package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/config"
	gatecore "github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/vcs"
)

func newReviewCmd(env Env) *cobra.Command {
	var criteriaFile, criteriaText, prRef, baseRef, prBodyFile, backend, profile, cwd string
	var includePrior, asJSON bool

	cmd := &cobra.Command{
		Use:   "review [--criteria FILE | --criteria-text TEXT] [--pr NUM|URL] [--base REF] [--pr-body FILE] [--backend agy|codex|claude] [--profile NAME] [--cwd DIR]",
		Short: "Run an isolated read-only independent review and record the verdict in the store",
		Long: `Run an isolated read-only independent review and record its verdict.
After three consecutive REJECTs on one repository branch, every caller needs a newer parent ask/reply or explicit user approval to retry. Record the user's approval with decision record --key KEY --kind approval --repo GIT_COMMON_DIR --operation review-retry:BRANCH --head SHA approved. Workflow limits still apply.
In private.toml, [review].require_different_family (false) refuses same-family reviews. [review].profile_order
chooses the first eligible [review.profiles] name when --backend and --profile are absent; only usage-limit failures advance an automatically selected profile to the next eligible profile.
Families union active roles on the resolved worktree (or caller Worker if none owns it) and exact-address Co-authored-by
trailers since merge base: noreply@openai.com=codex, noreply@anthropic.com=claude,
noreply@google.com or antigravity@google.com=agy. No family or unreadable store/Git range refuses.
Missing trailers pass if another source identifies a family; false/missing trailers are caught only while the role is active.
agy is one family across models. When enabled, review check, gate pre-push, gate bash for public PR creation and merge,
and decision ask recheck stored ACCEPT reviews against the current HEAD families, including range-diff carry-over.
Unknown reviewer or implementer families and unavailable Git ranges refuse the stored review.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runReview(cmd.Context(), env, reviewFlags{
				criteriaFile: criteriaFile,
				criteriaText: criteriaText,
				prRef:        prRef,
				baseRef:      baseRef,
				prBodyFile:   prBodyFile,
				backend:      backend,
				backendSet:   cmd.Flags().Changed("backend"),
				profile:      profile,
				profileSet:   cmd.Flags().Changed("profile"),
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
	cmd.Flags().StringVar(&profile, "profile", "", "select a named review configuration from private.toml (replaces backend settings)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository or worktree directory (defaults to current working directory)")
	cmd.Flags().BoolVar(&includePrior, "include-prior", true, "focus on prior findings and regressions from fixes (use --include-prior=false for a fresh review)")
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
	backendSet   bool
	profile      string
	profileSet   bool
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

func runReview(ctx context.Context, env Env, fl reviewFlags) int {
	r := reply{command: "review", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, fl.asJSON, r)
	}
	autoProfileOrder := !fl.profileSet && !fl.backendSet && strings.TrimSpace(fl.backend) == "" && len(d.cfg.Review.ProfileOrder) > 0
	var cooldowns map[string]profileCooldown
	if autoProfileOrder || fl.profileSet {
		var err error
		cooldowns, err = readProfileCooldowns(d.root, env.Now())
		if err != nil {
			r.failure = profileCooldownFailure(err)
			return report(env, fl.asJSON, r)
		}
	}
	if fl.profileSet && cooldowns[fl.profile].Until.After(env.Now()) && env.Stderr != nil {
		_, _ = fmt.Fprintf(env.Stderr, "review profile %q is paused until %s; continuing because it was explicitly selected\n", fl.profile, cooldowns[fl.profile].Until.Format(time.RFC3339))
	}
	reviewConfig, backend, unsetEnv := d.cfg.Review, fl.backend, []string(nil)
	if autoProfileOrder && !d.cfg.Review.RequireDifferentFamily {
		d.cfg.Review.ProfileOrder = activeReviewProfileOrder(d.cfg.Review, nil, cooldowns, env.Now(), env.Stderr)
		if len(d.cfg.Review.ProfileOrder) == 0 {
			r.failure = &failure{code: "review_profile_unavailable", scope: "review", exit: ExitRefused, message: "no available profile remains in review.profile_order", next: "Resume a paused profile, add an available profile to review.profile_order, or pass --profile <name> to select one explicitly."}
			return report(env, fl.asJSON, r)
		}
	}
	if !d.cfg.Review.RequireDifferentFamily {
		var pf *failure
		reviewConfig, backend, unsetEnv, pf = selectReviewProfile(d.cfg.Review, fl.profile, fl.profileSet, fl.backend, nil)
		if pf != nil {
			r.failure = pf
			return report(env, fl.asJSON, r)
		}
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
	var families map[string]struct{}
	familyRefusal := func(code, message, next string) int {
		r.failure = &failure{code: code, scope: "review", exit: ExitRefused, message: message, next: next}
		return report(env, fl.asJSON, r)
	}
	if d.cfg.Review.RequireDifferentFamily {
		var familyErr error
		families, familyErr = gatecore.ResolveReviewFamilies(ctx, env.Runner, d.root, d.seed(), fl.cwd, baseRef, localHead, env.Getenv("HERDR_PANE_ID"))
		if familyErr != nil {
			return familyRefusal("review_family_unavailable", fmt.Sprintf("cannot determine implementation families: %v", familyErr), "Restore access to the local role store and Git merge-base range, then re-run 'herdarchy review'.")
		}
		if len(families) == 0 {
			return familyRefusal("review_family_unknown", "no implementer family was found from active roles or recognized Co-authored-by trailers", "Add a Co-authored-by trailer using noreply@openai.com, noreply@anthropic.com, noreply@google.com, or antigravity@google.com, or run from the active tracked Worker worktree.")
		}
		if autoProfileOrder {
			eligible := reviewProfileOrderCandidates(d.cfg.Review, families)
			for _, name := range d.cfg.Review.ProfileOrder {
				if env.Stderr != nil && !slices.Contains(eligible, name) {
					_, _ = fmt.Fprintf(env.Stderr, "review profile %q skipped: its reviewer family matches an implementer family\n", name)
				}
			}
			autoCandidates := activeReviewProfileOrder(d.cfg.Review, families, cooldowns, env.Now(), env.Stderr)
			if len(autoCandidates) == 0 {
				if len(eligible) == 0 {
					_, _, _, pf := selectReviewProfile(d.cfg.Review, "", false, "", families)
					r.failure = pf
					return report(env, fl.asJSON, r)
				}
				r.failure = &failure{code: "review_profile_unavailable", scope: "review", exit: ExitRefused, message: "no available profile remains in review.profile_order", next: "Resume a paused profile, add an available profile to review.profile_order, or pass --profile <name> to select one explicitly."}
				return report(env, fl.asJSON, r)
			}
			d.cfg.Review.ProfileOrder = autoCandidates
		}
		var pf *failure
		reviewConfig, backend, unsetEnv, pf = selectReviewProfile(d.cfg.Review, fl.profile, fl.profileSet, fl.backend, families)
		if pf != nil {
			r.failure = pf
			return report(env, fl.asJSON, r)
		}
		reviewerFamily := gatecore.ReviewFamilyForBackend(backend)
		if reviewerFamily == "" {
			reviewerFamily = gatecore.ReviewFamilyForBackend(reviewConfig.DefaultBackend)
		}
		if reviewerFamily == "" {
			reviewerFamily = "agy"
		}
		if _, sameFamily := families[reviewerFamily]; sameFamily {
			next := "Select a reviewer profile or backend from a different family, then re-run 'herdarchy review'."
			if len(families) == 3 {
				next = "No reviewer from the supported families is left; ask for an independent reviewer outside these families."
			}
			return familyRefusal("review_same_family", fmt.Sprintf("reviewer family %s matches implementer family %s", reviewerFamily, reviewerFamily), next)
		}
	}

	gitCommonDir, _ := review.ResolveGitCommonDir(ctx, env.Runner, fl.cwd)
	wf, workflowEnabled, wfErr := workflowFor(ctx, env, d, "", env.Getenv("HERDR_PANE_ID"), fl.cwd, localHead)
	if wfErr != nil {
		r.failure = storeFailure(wfErr)
		return report(env, fl.asJSON, r)
	}
	if err := gatecore.CheckWorkflowBeforeReview(wf.view); err != nil {
		if isStoreCode(err, store.CodeWorkflowBoundExceeded) {
			if sendErr := writeWorkflowEscalation(ctx, env, d, wf); sendErr != nil {
				r.failure = storeFailure(sendErr)
				return report(env, fl.asJSON, r)
			}
		}
		r.failure = storeFailure(err)
		return report(env, fl.asJSON, r)
	}
	branch := resolveGitBranch(ctx, env.Runner, fl.cwd)
	streak, refused, limitErr := checkReviewRejectLimit(ctx, d.root, d.seed(), gitCommonDir, branch, localHead, wf.role.Role)
	if limitErr != nil {
		r.failure = storeFailure(limitErr)
		return report(env, fl.asJSON, r)
	}
	if refused {
		r.failure = &failure{
			code: store.CodeReviewRejectLimit, scope: "review", exit: ExitRefused,
			message: fmt.Sprintf("%d reviews in a row were REJECT on this branch", streak),
			next:    reviewRetryNext,
		}
		return report(env, fl.asJSON, r)
	}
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
		if fl.includePrior && gitCommonDir != "" && branch != "" {
			if prev, ok, err := s.LatestReviewForBranch(gitCommonDir, branch); err == nil && ok {
				priorFindings = prev.Findings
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
	attemptProfiles := []string{""}
	if autoProfileOrder {
		attemptProfiles = d.cfg.Review.ProfileOrder
	}
	var driverRes review.DriverResult
	var runErr error
	var exhaustedProfiles []string
	for i, profileName := range attemptProfiles {
		if i > 0 {
			var pf *failure
			reviewConfig, backend, unsetEnv, pf = selectReviewProfile(d.cfg.Review, profileName, true, "", families)
			if pf != nil {
				r.failure = pf
				return report(env, fl.asJSON, r)
			}
		}
		driverRes, runErr = review.Run(ctx, review.RunOptions{
			Backend:  backend,
			Config:   reviewConfig,
			UnsetEnv: unsetEnv,
			RepoRoot: pkt.RepoRoot,
			SelfExe:  selfExe,
			Prompt:   pkt.RenderedPrompt,
		})
		if runErr == nil || !autoProfileOrder || !driverRes.UsageLimit {
			break
		}
		now := env.Now()
		if err := updateProfileCooldown(d.root, profileName, &profileCooldown{Until: now.Add(defaultProfileCooldown), Reason: driverRes.TransientReason}, now); err != nil && env.Stderr != nil {
			_, _ = fmt.Fprintf(env.Stderr, "review profile %q cooldown could not be saved: %v\n", profileName, err)
		}
		exhaustedProfiles = append(exhaustedProfiles, fmt.Sprintf("%s (%s)", profileName, driverRes.TransientReason))
		if i+1 < len(attemptProfiles) {
			if env.Stderr != nil {
				_, _ = fmt.Fprintf(env.Stderr, "review profile %q skipped after %s; trying next profile %q", profileName, driverRes.TransientReason, attemptProfiles[i+1])
				if driverRes.RawLogPath != "" {
					_, _ = fmt.Fprintf(env.Stderr, " (raw output saved with mode 0600 to %s)", driverRes.RawLogPath)
				}
				_, _ = fmt.Fprintln(env.Stderr)
			}
			continue
		}
		runErr = fmt.Errorf("review profiles exhausted after usage limits: %s", strings.Join(exhaustedProfiles, "; "))
	}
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
		if autoProfileOrder && len(exhaustedProfiles) == len(attemptProfiles) {
			next = "Wait for one of the configured usage limits to recover, then re-run 'herdarchy review'."
		}
		recordGateEventBestEffort(ctx, env, "review", false, msg)
		r.failure = &failure{code: code, scope: "review", exit: exit, message: msg, next: next}
		return report(env, fl.asJSON, r)
	}

	// Persist verdict in SQLite reviews table.
	var stored store.ReviewRecord
	recordReview := func(tx *store.Tx) error {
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
			CallerPane:          env.Getenv("HERDR_PANE_ID"),
		})
		if werr != nil || !workflowEnabled || stored.Verdict != store.VerdictReject {
			return werr
		}
		return sendWorkflowEscalationInTx(tx, wf)
	}
	if workflowEnabled {
		err = writeAndWake(ctx, env, d, env.Now(), wakeOpts{}, recordReview)
	} else {
		err = store.Write(ctx, d.root, d.seed(), env.Now(), recordReview)
	}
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
		r.failure = reviewRejectionFailure(stored, streak)
		return report(env, fl.asJSON, r)
	}

	r.outcome = OutcomeOK
	r.data = data
	r.human = func(w io.Writer) error {
		return writeReviewHuman(w, stored, len(pkt.ChangedFiles))
	}
	return report(env, fl.asJSON, r)
}

const reviewRetryNext = "Stop making small fixes. Report the repeated findings and propose another approach. End the turn with QUESTION: to your parent for a new ask or reply, or request explicit user approval for this branch and HEAD."

func reviewRejectionFailure(stored store.ReviewRecord, streak int) *failure {
	message := fmt.Sprintf("review REJECTED for HEAD %s (%d finding(s))", shortSHA(stored.HeadSHA), len(stored.Findings))
	next := "Fix every [blocker] finding, commit, and re-run 'herdarchy review'."
	if streak+1 >= 3 {
		message = fmt.Sprintf("%s; %d reviews in a row were REJECT", message, streak+1)
		next = reviewRetryNext
	}
	return &failure{code: store.CodeReviewRejected, scope: "review", exit: ExitRefused, message: message, next: next}
}

func checkReviewRejectLimit(ctx context.Context, root string, seed store.Seed, gitCommonDir, branch, head, roleName string) (int, bool, error) {
	if strings.TrimSpace(gitCommonDir) == "" || strings.TrimSpace(branch) == "" {
		return 0, false, nil
	}
	var streak int
	var refused bool
	err := store.Read(ctx, root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(seed); err != nil {
			return err
		}
		count, newest, err := s.ReviewRejectionStreakForBranch(gitCommonDir, branch)
		streak = count
		if err != nil || streak < 3 {
			return err
		}
		if roleName != "" {
			role, found, err := s.Role(roleName)
			if err != nil {
				return err
			}
			if found && role.State == store.RoleActive && role.ParentRole != "" {
				if decided, err := s.HasParentAskOrReplyAfter(role.Role, role.ParentRole, newest); err != nil || decided {
					return err
				}
			}
		}
		approved, err := s.HasReviewRetryApprovalAfter(gitCommonDir, branch, head, newest)
		refused = !approved
		return err
	})
	return streak, refused, err
}

func selectReviewProfile(cfg config.Review, profileName string, profileSet bool, backend string, families map[string]struct{}) (config.Review, string, []string, *failure) {
	if !profileSet && strings.TrimSpace(backend) == "" {
		candidates := reviewProfileOrderCandidates(cfg, families)
		if len(candidates) > 0 {
			profileName, profileSet = candidates[0], true
		}
		if !profileSet && cfg.RequireDifferentFamily && len(cfg.ProfileOrder) > 0 {
			message, next := "no profile in review.profile_order is independent of implementer families", "Add a configured profile from a different reviewer family to review.profile_order."
			if len(families) == 3 {
				message = "no reviewer is left after excluding implementer families"
				next = "No reviewer from the supported families is left; ask for an independent reviewer outside these families."
			}
			return config.Review{}, "", nil, &failure{code: "review_same_family", scope: "review", exit: ExitRefused, message: fmt.Sprintf("%s %v", message, families), next: next}
		}
	}
	if !profileSet {
		return cfg, backend, nil, nil
	}
	profile, ok := cfg.Profiles[profileName]
	if !ok {
		return config.Review{}, "", nil, &failure{
			code: "review_profile_not_found", scope: "review", exit: ExitRefused,
			message: fmt.Sprintf("review profile %q is not configured", profileName),
			next:    "Choose a name from [review.profiles] in private.toml.",
		}
	}
	selectedBackend := strings.ToLower(strings.TrimSpace(profile.Backend))
	requestedBackend := strings.ToLower(strings.TrimSpace(backend))
	if requestedBackend != "" && requestedBackend != selectedBackend {
		return config.Review{}, "", nil, &failure{
			code: "review_profile_backend_mismatch", scope: "review", exit: ExitRefused,
			message: fmt.Sprintf("review profile %q selects backend %q, which disagrees with --backend %q", profileName, selectedBackend, backend),
			next:    "Remove --backend or set it to the backend selected by the profile.",
		}
	}

	// Keep review-wide policy such as timeout and packet size, while clearing
	// every legacy backend block so none of its values can reach the driver.
	selected := cfg
	selected.Agy = config.ReviewAgyConfig{}
	selected.Codex = config.ReviewCodexConfig{}
	selected.Claude = config.ReviewClaudeConfig{}
	selected.Profiles = nil
	switch selectedBackend {
	case "agy":
		selected.Agy = config.ReviewAgyConfig{
			Command: profile.Command, UseHostAuth: profile.UseHostAuth, Model: profile.Model, SettingsFile: profile.SettingsFile,
			PreCommand: profile.PreCommand, Env: profile.Env, ExtraArgs: profile.ExtraArgs,
		}
	case "codex":
		selected.Codex = config.ReviewCodexConfig{
			Command: profile.Command, Model: profile.Model, Effort: profile.Effort,
			Env: profile.Env, ExtraArgs: profile.ExtraArgs,
		}
	case "claude":
		selected.Claude = config.ReviewClaudeConfig{
			Command: profile.Command, Model: profile.Model, Effort: profile.Effort,
			Env: profile.Env, ExtraArgs: profile.ExtraArgs,
		}
	}
	return selected, selectedBackend, profile.UnsetEnv, nil
}

func reviewProfileOrderCandidates(cfg config.Review, families map[string]struct{}) []string {
	candidates := make([]string, 0, len(cfg.ProfileOrder))
	for _, name := range cfg.ProfileOrder {
		if cfg.RequireDifferentFamily {
			family := gatecore.ReviewFamilyForBackend(cfg.Profiles[name].Backend)
			if _, excluded := families[family]; excluded {
				continue
			}
		}
		candidates = append(candidates, name)
	}
	return candidates
}

func activeReviewProfileOrder(cfg config.Review, families map[string]struct{}, cooldowns map[string]profileCooldown, now time.Time, stderr io.Writer) []string {
	var active []string
	for _, name := range reviewProfileOrderCandidates(cfg, families) {
		if cfg.Profiles[name].RequireExplicit {
			if stderr != nil {
				_, _ = fmt.Fprintf(stderr, "review profile %q skipped: require_explicit is true; pass --profile to select it explicitly\n", name)
			}
			continue
		}
		if entry := cooldowns[name]; entry.Until.After(now) {
			if stderr != nil {
				_, _ = fmt.Fprintf(stderr, "review profile %q skipped: paused until %s\n", name, entry.Until.Format(time.RFC3339))
			}
			continue
		}
		active = append(active, name)
	}
	return active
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
	out, err := vcs.PRView(ctx, runner, cwd, prRef, "", "baseRefName,body,headRefOid,url")
	if err != nil {
		return reviewPRMeta{}, fmt.Errorf("gh pr view %s failed: %w", prRef, err)
	}
	var meta reviewPRMeta
	if err := json.Unmarshal(out, &meta); err != nil {
		return reviewPRMeta{}, fmt.Errorf("parse gh pr view JSON: %w", err)
	}
	return meta, nil
}

func newReviewCheckCmd(env Env) *cobra.Command {
	var headSHA, baseRef, cwd string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check [--head SHA] [--base REF] [--cwd DIR]",
		Short: "Verify an ACCEPT review for HEAD, including required cross-family checks",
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

	rec, carriedOver, err := gatecore.VerifyAcceptedReviewOrRangeDiff(ctx, env.Runner, d.root, d.seed(), gitCommonDir, cwd, "", baseRef, headSHA, env.Getenv("HERDR_PANE_ID"), d.cfg.Review.RequireDifferentFamily)
	if err != nil {
		r.failure = reviewGateFailure(err)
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

func reviewGateFailure(err error) *failure {
	var gateErr *gatecore.ReviewError
	if errors.As(err, &gateErr) {
		return &failure{code: gateErr.Code, scope: "review", exit: ExitRefused, message: gateErr.Message, next: gateErr.Next}
	}
	return storeFailure(err)
}

func resolveGitBranch(ctx context.Context, runner command.Runner, cwd string) string {
	return vcs.ResolveBranch(ctx, runner, cwd)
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
