package cli

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const zeroGitOID = "0000000000000000000000000000000000000000"

func newGatePrePushCmd(env Env) *cobra.Command {
	var cwd, remoteName, remoteURL string
	var enforce, asJSON bool
	cmd := &cobra.Command{
		Use:   "pre-push [REMOTE [URL]] [--cwd DIR] [--enforce]",
		Short: "Unified git pre-push gate (default branch block, gitleaks, added-line budget, public-repo review check)",
		Args:  cobra.MaximumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) >= 1 && remoteName == "" {
				remoteName = args[0]
			}
			if len(args) >= 2 && remoteURL == "" {
				remoteURL = args[1]
			}
			return done(runGatePrePush(cmd.Context(), env, cwd, remoteName, remoteURL, enforce, asJSON))
		},
	}
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository or worktree directory")
	cmd.Flags().StringVar(&remoteName, "remote", "", "git remote name (passed by git pre-push as $1)")
	cmd.Flags().StringVar(&remoteURL, "url", "", "git remote URL (passed by git pre-push as $2)")
	cmd.Flags().BoolVar(&enforce, "enforce", false, "enforce even when no agent environment variable is detected")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type prePushRefUpdate struct {
	LocalRef  string
	LocalOID  string
	RemoteRef string
	RemoteOID string
}

func isAgentPushEnv(getenv func(string) string) bool {
	if getenv == nil {
		return false
	}
	for _, key := range []string{
		"HERDR_PANE_ID",
		"CLAUDECODE",
		"CODEX_THREAD_ID",
		"CODEX_CI",
		"CODEX_SANDBOX",
		"ANTIGRAVITY_CLI",
		"ANTIGRAVITY_AGENT",
		"HERDARCHY_ENFORCE_PRE_PUSH",
	} {
		if strings.TrimSpace(getenv(key)) != "" {
			return true
		}
	}
	return false
}

func parsePrePushUpdates(raw string) []prePushRefUpdate {
	var updates []prePushRefUpdate
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 4 {
			continue
		}
		updates = append(updates, prePushRefUpdate{
			LocalRef:  fields[0],
			LocalOID:  fields[1],
			RemoteRef: fields[2],
			RemoteOID: fields[3],
		})
	}
	return updates
}

func runGatePrePush(ctx context.Context, env Env, cwd, remoteName, remoteURL string, enforce, asJSON bool) int {
	r := reply{command: "gate pre-push", outcome: OutcomeError}

	// Pass through human manual pushes unless explicitly enforced.
	if !enforce && !isAgentPushEnv(env.Getenv) {
		r.outcome = OutcomeOK
		r.data = map[string]any{"decision": "allow", "reason": "manual_push_passthrough"}
		r.human = func(w io.Writer) error {
			_, err := fmt.Fprintln(w, "gate pre-push: ALLOW (manual push)")
			return err
		}
		return report(env, asJSON, r)
	}

	d, df := loadDeployment(env)
	if df != nil {
		r.failure = df
		return report(env, asJSON, r)
	}
	cfg := d.cfg

	if strings.TrimSpace(remoteName) == "" {
		remoteName = "origin"
	}
	if strings.TrimSpace(remoteURL) == "" && env.Runner != nil {
		if out, err := env.Runner.Run(ctx, "git", prePushGitArgs(cwd, "remote", "get-url", remoteName)...); err == nil {
			remoteURL = strings.TrimSpace(string(out))
		}
	}

	var rawStdin string
	if env.Stdin != nil {
		if b, err := io.ReadAll(env.Stdin); err == nil {
			rawStdin = string(b)
		}
	}
	updates := parsePrePushUpdates(rawStdin)
	if len(updates) == 0 {
		// Allow direct CLI smoke invocations without ref lines by checking current HEAD.
		headSHA := resolveGitHead(ctx, env.Runner, cwd)
		branch := resolveGitBranch(ctx, env.Runner, cwd)
		if headSHA != "" {
			localRef := "HEAD"
			if branch != "" {
				localRef = "refs/heads/" + branch
			}
			updates = []prePushRefUpdate{{
				LocalRef:  localRef,
				LocalOID:  headSHA,
				RemoteRef: localRef,
				RemoteOID: zeroGitOID,
			}}
		}
	}

	defaultRefs := resolveDefaultBranchRefs(ctx, env.Runner, cwd, remoteName)
	isPublic := review.IsPublicRepo(remoteURL, cfg.Review.PublicRepoRules, cfg.Review.PrivateRepoRules)
	runGitleaks := cfg.Review.Gitleaks == nil || *cfg.Review.Gitleaks
	budget := cfg.Worker.DiffBudget
	// A positive lint.max_diff_lines overrides the worker budget for this same
	// added-line check; no other check consumes MaxDiffLines.
	if cfg.Lint.MaxDiffLines > 0 {
		budget = cfg.Lint.MaxDiffLines
	}

	repoRoot := cwd
	if env.Runner != nil {
		if out, err := env.Runner.Run(ctx, "git", prePushGitArgs(cwd, "rev-parse", "--show-toplevel")...); err == nil {
			if s := strings.TrimSpace(string(out)); s != "" {
				repoRoot = s
			}
		}
	}
	gitCommonDir, commonErr := review.ResolveGitCommonDir(ctx, env.Runner, cwd)

	for _, u := range updates {
		// 1. Refuse direct push or deletion of default branch.
		if defaultRefs[u.RemoteRef] {
			msg := fmt.Sprintf("direct push to default branch %q is refused", u.RemoteRef)
			recordGateEventBestEffort(ctx, env, "gate_pre_push", false, msg)
			r.failure = &failure{
				code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused,
				message: msg,
				next:    "Push your changes to a feature branch and open a pull request instead.",
			}
			return report(env, asJSON, r)
		}
		// Pure feature-branch deletion needs no diff/review checks.
		if u.LocalOID == zeroGitOID || u.LocalOID == "" {
			continue
		}

		// Always resolve merge-base against the default branch for the PR added-line budget and base verification.
		mergeBase := resolveDefaultMergeBase(ctx, env.Runner, cwd, remoteName, u.LocalOID)

		// 2. Gitleaks secret scan strictly over newly pushed commits (never scanning entire history on no-op push).
		if runGitleaks && env.Runner != nil {
			if logOpts, ok := resolveGitleaksLogOpts(ctx, env.Runner, cwd, mergeBase, u); ok {
				glArgs := []string{"git", "--no-banner", "--redact", "--log-opts", logOpts}
				if repoRoot != "" {
					glArgs = append(glArgs, repoRoot)
				}
				if out, err := env.Runner.Run(ctx, "gitleaks", glArgs...); err != nil {
					detail := strings.TrimSpace(string(out))
					if len(detail) > 200 {
						detail = detail[:200]
					}
					msg := fmt.Sprintf("gitleaks blocked push of %s: %v", shortSHA(u.LocalOID), err)
					if detail != "" {
						msg += " (" + detail + ")"
					}
					recordGateEventBestEffort(ctx, env, "gate_pre_push", false, msg)
					r.failure = &failure{
						code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused,
						message: msg,
						next:    "Remove any secrets from the pushed commits (or fix gitleaks availability) and retry push.",
					}
					return report(env, asJSON, r)
				}
			}
		}

		// 3. Added-line budget check against target default branch merge-base
		//    (prevents incremental 300+300 line bypass and force-push rebase miscounts).
		//    No inline env-var bypass; over-budget requires HEAD-bound large_diff approval in SQLite.
		if budget > 0 {
			addedLines, ok := measureRangeDiffAddedLines(ctx, env.Runner, cwd, mergeBase, u.LocalOID)
			if ok && addedLines > budget {
				approved := false
				_ = store.Read(ctx, d.root, func(s *store.Snapshot) error {
					if _, err := s.Enrollment(d.seed()); err != nil {
						return err
					}
					if _, err := s.CheckApprovalByOperation("large_diff", u.LocalOID); err == nil {
						approved = true
					}
					return nil
				})
				if !approved {
					msg := fmt.Sprintf("push refused: diff has %d added lines (budget %d)", addedLines, budget)
					recordGateEventBestEffort(ctx, env, "gate_pre_push", false, msg)
					r.failure = &failure{
						code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused,
						message: msg,
						next:    fmt.Sprintf("Split the PR to stay within %d added lines, or record approval via 'herdarchy decision record --key <key> --operation large_diff --head %s approved'.", budget, u.LocalOID),
					}
					return report(env, asJSON, r)
				}
			}
		}

		// 4. Public / unknown-visibility repo requires latest ACCEPT review (or range-diff carry-over)
		//    on the exact pushed branch and merge-base.
		if isPublic {
			if commonErr != nil || gitCommonDir == "" {
				msg := fmt.Sprintf("cannot resolve git_common_dir for review check: %v", commonErr)
				recordGateEventBestEffort(ctx, env, "gate_pre_push", false, msg)
				r.failure = &failure{
					code: store.CodeReviewRequired, scope: "gate", exit: ExitRefused,
					message: msg,
					next:    "Run 'herdarchy review' inside the git repository before pushing.",
				}
				return report(env, asJSON, r)
			}
			pushedBranch := strings.TrimPrefix(u.LocalRef, "refs/heads/")
			if pushedBranch == u.LocalRef {
				pushedBranch = ""
			}
			_, _, revFail := verifyAcceptedReviewOrRangeDiff(ctx, env, d, gitCommonDir, cwd, pushedBranch, "", u.LocalOID)
			if revFail != nil {
				recordGateEventBestEffort(ctx, env, "gate_pre_push", false, revFail.message)
				r.failure = revFail
				return report(env, asJSON, r)
			}
		}
	}

	recordGateEventBestEffort(ctx, env, "gate_pre_push", true, fmt.Sprintf("allowed (%d ref(s), public=%v)", len(updates), isPublic))
	r.outcome = OutcomeOK
	r.data = map[string]any{
		"decision": "allow",
		"public":   isPublic,
		"refs":     len(updates),
	}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintln(w, "gate pre-push: ALLOW")
		return err
	}
	return report(env, asJSON, r)
}

func resolveDefaultBranchRefs(ctx context.Context, runner command.Runner, cwd, remoteName string) map[string]bool {
	refs := map[string]bool{
		"refs/heads/main":   true,
		"refs/heads/master": true,
	}
	if runner == nil {
		return refs
	}
	out, err := runner.Run(ctx, "git", prePushGitArgs(cwd, "symbolic-ref", "--quiet", fmt.Sprintf("refs/remotes/%s/HEAD", remoteName))...)
	if err == nil {
		target := strings.TrimSpace(string(out))
		prefix := fmt.Sprintf("refs/remotes/%s/", remoteName)
		if strings.HasPrefix(target, prefix) {
			branch := strings.TrimPrefix(target, prefix)
			if branch != "" {
				refs["refs/heads/"+branch] = true
			}
		}
	}
	return refs
}

func resolveDefaultMergeBase(ctx context.Context, runner command.Runner, cwd, remoteName, localOID string) string {
	if runner == nil || localOID == "" {
		return ""
	}
	for _, ref := range []string{remoteName + "/HEAD", remoteName + "/main", remoteName + "/master", "main", "master"} {
		if out, err := runner.Run(ctx, "git", prePushGitArgs(cwd, "merge-base", ref, localOID)...); err == nil {
			if sha := strings.TrimSpace(string(out)); sha != "" {
				return sha
			}
		}
	}
	return ""
}

func resolveGitleaksLogOpts(ctx context.Context, runner command.Runner, cwd, mergeBase string, u prePushRefUpdate) (string, bool) {
	if u.LocalOID == "" || u.LocalOID == zeroGitOID {
		return "", false
	}
	if u.RemoteOID != "" && u.RemoteOID != zeroGitOID {
		if u.RemoteOID == u.LocalOID {
			// No-op push: 0 new commits.
			return "", false
		}
		if _, err := runner.Run(ctx, "git", prePushGitArgs(cwd, "merge-base", "--is-ancestor", u.RemoteOID, u.LocalOID)...); err == nil {
			return fmt.Sprintf("%s..%s", u.RemoteOID, u.LocalOID), true
		}
	}
	if mergeBase != "" {
		if mergeBase == u.LocalOID {
			// Tip equals default branch base: 0 new commits.
			return "", false
		}
		return fmt.Sprintf("%s..%s", mergeBase, u.LocalOID), true
	}
	return u.LocalOID, true
}

func measureRangeDiffAddedLines(ctx context.Context, runner command.Runner, cwd, baseSHA, headSHA string) (int, bool) {
	if runner == nil || headSHA == "" {
		return 0, false
	}
	var rangeSpec string
	if baseSHA != "" && baseSHA != headSHA {
		rangeSpec = fmt.Sprintf("%s..%s", baseSHA, headSHA)
	} else {
		rangeSpec = headSHA + "~1.." + headSHA
	}
	out, err := runner.Run(ctx, "git", prePushGitArgs(cwd, "diff", "--numstat", rangeSpec)...)
	if err != nil {
		return 0, false
	}
	total := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		add, err1 := strconv.Atoi(fields[0])
		if err1 == nil {
			total += add
		}
	}
	return total, true
}

func prePushGitArgs(cwd string, rest ...string) []string {
	if strings.TrimSpace(cwd) != "" {
		return append([]string{"-C", cwd}, rest...)
	}
	return rest
}
