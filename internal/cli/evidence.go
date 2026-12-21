package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const defaultEvidenceTimeout = 30 * time.Minute

func newEvidenceCmd(env Env) *cobra.Command {
	return newParent("evidence", "Record and inspect verifiable execution, PR, deploy, render, or waiver evidence",
		newEvidenceRunCmd(env),
		newEvidencePRCmd(env),
		newEvidenceDeployCmd(env),
		newEvidenceRenderCmd(env),
		newEvidenceWaiverCmd(env),
		newEvidenceListCmd(env),
	)
}

func newEvidenceRunCmd(env Env) *cobra.Command {
	var taskID, cwd, headSHA, role string
	var timeout time.Duration
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "run [--task ID] [--cwd PATH] [--head SHA] [--role ROLE] -- CMD [ARGS...]",
		Short: "Run a real verification command and bind its result to current HEAD",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateEvidenceTimeout(timeout); err != nil {
				return err
			}
			return done(runEvidenceExec(cmd.Context(), env, store.EvidenceRun, "", taskID, cwd, headSHA, role, timeout, args, asJSON))
		},
	}
	cmd.Flags().StringVar(&taskID, "task", "", "task ID to bind this evidence to")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory (and git repository) for the command")
	cmd.Flags().StringVar(&headSHA, "head", "", "explicit git HEAD SHA (auto-detected from --cwd or current directory if omitted)")
	cmd.Flags().StringVar(&role, "role", "", "role recording the evidence (auto-detected from HERDR_PANE_ID if omitted)")
	cmd.Flags().DurationVar(&timeout, "timeout", defaultEvidenceTimeout, "maximum command runtime (must be greater than 0)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func newEvidenceDeployCmd(env Env) *cobra.Command {
	var targets, taskID, cwd, headSHA, role string
	var timeout time.Duration
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "deploy --targets HOST[,HOST...] [--task ID] [--cwd PATH] -- CMD [ARGS...]",
		Short: "Run a deployment verification command across targets and record evidence",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateEvidenceTimeout(timeout); err != nil {
				return err
			}
			if strings.TrimSpace(targets) == "" {
				return errors.New("--targets must not be empty")
			}
			return done(runEvidenceExec(cmd.Context(), env, store.EvidenceDeploy, targets, taskID, cwd, headSHA, role, timeout, args, asJSON))
		},
	}
	cmd.Flags().StringVar(&targets, "targets", "", "comma-separated deployment targets verified")
	cmd.Flags().StringVar(&taskID, "task", "", "task ID to bind this evidence to")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory (and git repository) for the command")
	cmd.Flags().StringVar(&headSHA, "head", "", "explicit git HEAD SHA (auto-detected if omitted)")
	cmd.Flags().StringVar(&role, "role", "", "role recording the evidence (auto-detected if omitted)")
	cmd.Flags().DurationVar(&timeout, "timeout", defaultEvidenceTimeout, "maximum command runtime (must be greater than 0)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func validateEvidenceTimeout(timeout time.Duration) error {
	if timeout <= 0 {
		return errors.New("--timeout must be greater than 0")
	}
	return nil
}

func runEvidenceExec(
	ctx context.Context,
	env Env,
	kind, target, taskID, cwd, headSHA, explicitRole string,
	timeout time.Duration,
	cmdArgs []string,
	asJSON bool,
) int {
	cmdName := "evidence " + kind
	r := reply{command: cmdName, outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	role := resolveEvidenceRole(ctx, env, explicitRole)
	if headSHA == "" {
		headSHA = resolveGitHead(ctx, env.Runner, cwd)
	}
	if target == "" {
		target = strings.Join(cmdArgs, " ")
	}

	var out []byte
	var runErr error
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if cwd != "" {
		shArgs := append([]string{"-c", `cd -- "$1" && shift && exec "$@"`, "_", cwd}, cmdArgs...)
		out, runErr = env.Runner.Run(runCtx, "sh", shArgs...)
	} else {
		out, runErr = env.Runner.Run(runCtx, cmdArgs[0], cmdArgs[1:]...)
	}

	hashInput := out
	status := store.EvidencePass
	summary := fmt.Sprintf("command passed: %s", strings.Join(cmdArgs, " "))
	if runErr != nil {
		status = store.EvidenceFail
		summary = fmt.Sprintf("command failed: %s (%v)", strings.Join(cmdArgs, " "), runErr)
		if errors.Is(runErr, context.DeadlineExceeded) {
			summary = fmt.Sprintf("command timed out after %s: %s (%v)", timeout, strings.Join(cmdArgs, " "), runErr)
		}
		var ee *command.ExitError
		if errors.As(runErr, &ee) && ee.Stderr != "" {
			hashInput = append(append([]byte{}, out...), []byte("\n"+ee.Stderr)...)
		}
	}
	sum := sha256.Sum256(hashInput)
	outputHash := "sha256:" + hex.EncodeToString(sum[:])

	var rec store.EvidenceRecord
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		rec, werr = tx.RecordEvidence(store.EvidenceRecord{
			TaskID:     taskID,
			Role:       role,
			Kind:       kind,
			Target:     target,
			HeadSHA:    headSHA,
			Status:     status,
			Summary:    summary,
			OutputHash: outputHash,
		})
		if werr != nil {
			return werr
		}
		decision := "ok"
		if status != store.EvidencePass {
			decision = "refuse"
		}
		_, _ = tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "evidence_" + kind,
			Role:     role,
			Decision: decision,
			Detail:   summary,
		})
		return nil
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if status != store.EvidencePass {
		r.failure = &failure{
			code:    store.CodeEvidenceMissing,
			scope:   "evidence",
			exit:    ExitRefused,
			message: summary,
			next:    "Fix the failing verification command and re-run 'herdarchy evidence " + kind + "'.",
		}
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "evidence %s (%s) PASS head=%s hash=%s\n", rec.EvidenceID, rec.Kind, shortSHA(rec.HeadSHA), rec.OutputHash)
		return err
	}
	return report(env, asJSON, r)
}

func newEvidencePRCmd(env Env) *cobra.Command {
	var repo, taskID, role, neverStartedSignoffContext string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "pr PR [--repo OWNER/REPO] [--task ID] [--role ROLE] [--never-started-signoff-context NAME]",
		Short: "Verify a pull request's live GitHub checks and bind evidence to its HEAD SHA",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runEvidencePR(cmd.Context(), env, args[0], repo, taskID, role, neverStartedSignoffContext, asJSON))
		},
	}
	cmd.Flags().StringVar(&repo, "repo", "", "GitHub repository in OWNER/REPO format")
	cmd.Flags().StringVar(&taskID, "task", "", "task ID to bind this evidence to")
	cmd.Flags().StringVar(&role, "role", "", "role recording the evidence (auto-detected if omitted)")
	cmd.Flags().StringVar(&neverStartedSignoffContext, "never-started-signoff-context", "", "status context required to accept a never-started failed Actions check (disabled when empty)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type ghPRView struct {
	Number            int                `json:"number"`
	URL               string             `json:"url"`
	State             string             `json:"state"`
	HeadRefOID        string             `json:"headRefOid"`
	MergeStateStatus  string             `json:"mergeStateStatus"`
	ReviewDecision    string             `json:"reviewDecision"`
	StatusCheckRollup []ghStatusCheckRow `json:"statusCheckRollup"`
}

type ghStatusCheckRow struct {
	TypeName   string `json:"__typename"`
	Name       string `json:"name"`
	Context    string `json:"context"`
	DetailsURL string `json:"detailsUrl"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
}

type ghActionJob struct {
	ID       int64              `json:"id"`
	HeadSHA  string             `json:"head_sha"`
	RunnerID *int64             `json:"runner_id"`
	Steps    *[]json.RawMessage `json:"steps"`
}

func runEvidencePR(ctx context.Context, env Env, prRef, repo, taskID, explicitRole, neverStartedSignoffContext string, asJSON bool) int {
	r := reply{command: "evidence pr", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	role := resolveEvidenceRole(ctx, env, explicitRole)

	ghArgs := []string{"pr", "view", prRef, "--json", "number,url,state,headRefOid,mergeStateStatus,reviewDecision,statusCheckRollup"}
	if repo != "" {
		ghArgs = append(ghArgs, "--repo", repo)
	}
	raw, runErr := env.Runner.Run(ctx, "gh", ghArgs...)
	if runErr != nil {
		r.failure = &failure{
			code:    store.CodeEvidenceMissing,
			scope:   "evidence",
			exit:    ExitRefused,
			message: fmt.Sprintf("gh pr view %s failed: %v", prRef, runErr),
			next:    "Ensure 'gh' is authenticated and the PR reference is valid.",
		}
		return report(env, asJSON, r)
	}
	var view ghPRView
	if err := json.Unmarshal(raw, &view); err != nil {
		r.failure = &failure{
			code:    store.CodeEvidenceMissing,
			scope:   "evidence",
			exit:    ExitRefused,
			message: fmt.Sprintf("decode gh pr view output: %v", err),
			next:    "Re-run 'herdarchy evidence pr' after checking 'gh pr view'.",
		}
		return report(env, asJSON, r)
	}

	var problems, acceptedNeverStarted []string
	var actionJobResponses []json.RawMessage
	signoffSuccess := false
	if neverStartedSignoffContext != "" {
		for _, chk := range view.StatusCheckRollup {
			if (strings.EqualFold(chk.TypeName, "StatusContext") || (chk.Conclusion == "" && chk.State != "")) &&
				chk.Context == neverStartedSignoffContext && strings.EqualFold(chk.State, "SUCCESS") {
				signoffSuccess = true
				break
			}
		}
	}
	if strings.EqualFold(view.State, "CLOSED") {
		problems = append(problems, "PR is CLOSED")
	}
	if strings.EqualFold(view.MergeStateStatus, "DIRTY") {
		problems = append(problems, "mergeState=DIRTY")
	}
	if strings.EqualFold(view.ReviewDecision, "CHANGES_REQUESTED") {
		problems = append(problems, "review=CHANGES_REQUESTED")
	}
	if strings.TrimSpace(view.HeadRefOID) == "" {
		problems = append(problems, "PR headRefOid is empty")
	}
	for _, chk := range view.StatusCheckRollup {
		label := chk.Name
		if label == "" {
			label = chk.Context
		}
		if label == "" {
			label = "check"
		}
		isStatusCtx := strings.EqualFold(chk.TypeName, "StatusContext") || (chk.Conclusion == "" && chk.State != "")
		if isStatusCtx {
			if !strings.EqualFold(chk.State, "SUCCESS") {
				problems = append(problems, fmt.Sprintf("%s=%s", label, chk.State))
			}
			continue
		}
		if !strings.EqualFold(chk.Status, "COMPLETED") {
			problems = append(problems, fmt.Sprintf("%s=%s", label, chk.Status))
			continue
		}
		switch strings.ToUpper(chk.Conclusion) {
		case "SUCCESS", "NEUTRAL", "SKIPPED":
		default:
			if strings.EqualFold(chk.Conclusion, "FAILURE") && neverStartedSignoffContext != "" {
				jobResponse, neverStarted, reason := verifyNeverStartedCheck(ctx, env, view, chk)
				if len(jobResponse) > 0 {
					actionJobResponses = append(actionJobResponses, jobResponse)
				}
				if neverStarted {
					if signoffSuccess {
						acceptedNeverStarted = append(acceptedNeverStarted, fmt.Sprintf(
							"%s (Actions jobs API reported runner_id=0 and no steps; %s=SUCCESS at head %s)",
							label, neverStartedSignoffContext, shortSHA(view.HeadRefOID),
						))
						continue
					}
					reason = fmt.Sprintf("job never started, but %s is not SUCCESS at head %s", neverStartedSignoffContext, shortSHA(view.HeadRefOID))
				}
				if reason != "" {
					problems = append(problems, fmt.Sprintf("%s=%s (%s)", label, chk.Conclusion, reason))
				} else {
					problems = append(problems, fmt.Sprintf("%s=%s", label, chk.Conclusion))
				}
				continue
			}
			problems = append(problems, fmt.Sprintf("%s=%s", label, chk.Conclusion))
		}
	}

	status := store.EvidencePass
	summary := fmt.Sprintf("PR #%d (%s) checks green (%d checks, mergeState=%s)", view.Number, view.State, len(view.StatusCheckRollup), view.MergeStateStatus)
	if len(problems) > 0 {
		status = store.EvidenceFail
		summary = fmt.Sprintf("PR #%d checks not green: %s", view.Number, strings.Join(problems, ", "))
	}
	if len(acceptedNeverStarted) > 0 {
		summary += "; accepted as never started: " + strings.Join(acceptedNeverStarted, "; ")
	}
	target := view.URL
	if target == "" {
		target = prRef
	}
	hashInput := append([]byte(nil), raw...)
	for _, jobResponse := range actionJobResponses {
		hashInput = append(hashInput, '\n')
		hashInput = append(hashInput, jobResponse...)
	}
	sum := sha256.Sum256(hashInput)
	outputHash := "sha256:" + hex.EncodeToString(sum[:])

	var rec store.EvidenceRecord
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		rec, werr = tx.RecordEvidence(store.EvidenceRecord{
			TaskID:     taskID,
			Role:       role,
			Kind:       store.EvidencePR,
			Target:     target,
			HeadSHA:    view.HeadRefOID,
			Status:     status,
			Summary:    summary,
			OutputHash: outputHash,
		})
		if werr != nil {
			return werr
		}
		decision := "ok"
		if status != store.EvidencePass {
			decision = "refuse"
		}
		_, _ = tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "evidence_pr",
			Role:     role,
			Decision: decision,
			Detail:   summary,
		})
		return nil
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if status != store.EvidencePass {
		r.failure = &failure{
			code:    store.CodeEvidenceMissing,
			scope:   "evidence",
			exit:    ExitRefused,
			message: summary,
			next:    "Wait for all PR checks to pass (and fix any failures), then re-run 'herdarchy evidence pr'.",
		}
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "evidence %s (pr) PASS %s head=%s\n", rec.EvidenceID, rec.Target, shortSHA(rec.HeadSHA))
		return err
	}
	return report(env, asJSON, r)
}

func verifyNeverStartedCheck(ctx context.Context, env Env, view ghPRView, chk ghStatusCheckRow) (json.RawMessage, bool, string) {
	ownerRepo, _, err := repositoryFromPRURL(view.URL)
	if err != nil {
		return nil, false, "cannot identify the PR repository"
	}
	jobID, err := actionJobIDFromDetailsURL(chk.DetailsURL, view.URL)
	if err != nil {
		return nil, false, "cannot identify an Actions job from the check URL"
	}
	endpoint := fmt.Sprintf("repos/%s/actions/jobs/%d", ownerRepo, jobID)
	raw, runErr := env.Runner.Run(ctx, "gh", "api", endpoint)
	if runErr != nil {
		return nil, false, "could not verify never-started status through the Actions jobs API"
	}
	var job ghActionJob
	if err := json.Unmarshal(raw, &job); err != nil {
		return nil, false, "Actions jobs API response could not be read"
	}
	if job.ID != jobID || job.HeadSHA == "" || job.HeadSHA != view.HeadRefOID || job.RunnerID == nil || job.Steps == nil {
		return json.RawMessage(raw), false, "Actions jobs API did not provide matching job, head, runner, and steps data"
	}
	if *job.RunnerID != 0 || len(*job.Steps) != 0 {
		return json.RawMessage(raw), false, "Actions jobs API shows the job started or has steps"
	}
	return json.RawMessage(raw), true, ""
}

func repositoryFromPRURL(rawURL string) (ownerRepo, host string, err error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("invalid PR URL")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i := 0; i+3 < len(parts); i++ {
		if parts[i+2] == "pull" && parts[i] != "" && parts[i+1] != "" {
			return parts[i] + "/" + parts[i+1], u.Host, nil
		}
	}
	return "", "", fmt.Errorf("PR URL has no repository path")
}

func actionJobIDFromDetailsURL(detailsURL, prURL string) (int64, error) {
	pr, err := url.Parse(prURL)
	if err != nil || pr.Host == "" {
		return 0, fmt.Errorf("invalid PR URL")
	}
	details, err := url.Parse(detailsURL)
	if err != nil || details.Host == "" || !strings.EqualFold(details.Host, pr.Host) {
		return 0, fmt.Errorf("invalid check details URL")
	}
	ownerRepo, _, err := repositoryFromPRURL(prURL)
	if err != nil {
		return 0, err
	}
	repoParts := strings.Split(ownerRepo, "/")
	parts := strings.Split(strings.Trim(details.Path, "/"), "/")
	for i := 0; i+6 < len(parts); i++ {
		if parts[i] == repoParts[0] && parts[i+1] == repoParts[1] && parts[i+2] == "actions" &&
			parts[i+3] == "runs" && parts[i+4] != "" && parts[i+5] == "job" && i+6 == len(parts)-1 {
			jobID, parseErr := strconv.ParseInt(parts[i+6], 10, 64)
			if parseErr == nil && jobID > 0 {
				return jobID, nil
			}
		}
	}
	return 0, fmt.Errorf("check details URL is not a repository Actions job URL")
}

func newEvidenceRenderCmd(env Env) *cobra.Command {
	var taskID, cwd, headSHA, role string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "render FILE [--task ID] [--cwd PATH] [--head SHA] [--role ROLE]",
		Short: "Verify a rendered artifact exists, is non-empty, and is not older than HEAD",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runEvidenceRender(cmd.Context(), env, args[0], taskID, cwd, headSHA, role, asJSON))
		},
	}
	cmd.Flags().StringVar(&taskID, "task", "", "task ID to bind this evidence to")
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository directory (defaults to artifact parent directory)")
	cmd.Flags().StringVar(&headSHA, "head", "", "explicit git HEAD SHA (auto-detected if omitted)")
	cmd.Flags().StringVar(&role, "role", "", "role recording the evidence (auto-detected if omitted)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runEvidenceRender(ctx context.Context, env Env, filePath, taskID, cwd, headSHA, explicitRole string, asJSON bool) int {
	r := reply{command: "evidence render", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	role := resolveEvidenceRole(ctx, env, explicitRole)
	absPath, err := filepath.Abs(filePath)
	if err != nil {
		r.failure = &failure{code: store.CodeEvidenceMissing, scope: "evidence", exit: ExitRefused, message: err.Error(), next: "Provide a valid file path."}
		return report(env, asJSON, r)
	}
	info, err := os.Stat(absPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		r.failure = &failure{
			code:    store.CodeEvidenceMissing,
			scope:   "evidence",
			exit:    ExitRefused,
			message: fmt.Sprintf("rendered artifact %s does not exist or is empty", absPath),
			next:    "Render the artifact and verify it is non-empty before recording evidence.",
		}
		return report(env, asJSON, r)
	}
	fHandle, err := os.Open(absPath)
	if err != nil {
		r.failure = &failure{code: store.CodeEvidenceMissing, scope: "evidence", exit: ExitRefused, message: err.Error(), next: "Ensure the artifact is readable."}
		return report(env, asJSON, r)
	}
	hasher := sha256.New()
	_, copyErr := io.Copy(hasher, fHandle)
	_ = fHandle.Close()
	if copyErr != nil {
		r.failure = &failure{code: store.CodeEvidenceMissing, scope: "evidence", exit: ExitRefused, message: copyErr.Error(), next: "Ensure the artifact is readable."}
		return report(env, asJSON, r)
	}
	gitDir := cwd
	if gitDir == "" {
		gitDir = filepath.Dir(absPath)
	}
	if headSHA == "" {
		headSHA = resolveGitHead(ctx, env.Runner, gitDir)
	}
	status := store.EvidencePass
	summary := fmt.Sprintf("rendered artifact verified: %s (%d bytes)", filepath.Base(absPath), info.Size())
	if commitUnix, ok := resolveGitHeadUnix(ctx, env.Runner, gitDir); ok && info.ModTime().Unix() < commitUnix {
		status = store.EvidenceFail
		summary = fmt.Sprintf("rendered artifact %s (mtime=%d) is older than HEAD commit (%d)", filepath.Base(absPath), info.ModTime().Unix(), commitUnix)
	}
	outputHash := "sha256:" + hex.EncodeToString(hasher.Sum(nil))

	var rec store.EvidenceRecord
	err = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		rec, werr = tx.RecordEvidence(store.EvidenceRecord{
			TaskID:       taskID,
			Role:         role,
			Kind:         store.EvidenceRender,
			Target:       filepath.Base(absPath),
			HeadSHA:      headSHA,
			Status:       status,
			Summary:      summary,
			OutputHash:   outputHash,
			ArtifactPath: absPath,
		})
		if werr != nil {
			return werr
		}
		decision := "ok"
		if status != store.EvidencePass {
			decision = "refuse"
		}
		_, _ = tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "evidence_render",
			Role:     role,
			Decision: decision,
			Detail:   summary,
		})
		return nil
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if status != store.EvidencePass {
		r.failure = &failure{
			code:    store.CodeEvidenceMissing,
			scope:   "evidence",
			exit:    ExitRefused,
			message: summary,
			next:    "Re-render the artifact after the latest commit and run 'herdarchy evidence render' again.",
		}
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "evidence %s (render) PASS %s head=%s hash=%s\n", rec.EvidenceID, rec.ArtifactPath, shortSHA(rec.HeadSHA), rec.OutputHash)
		return err
	}
	return report(env, asJSON, r)
}

func newEvidenceWaiverCmd(env Env) *cobra.Command {
	var reason, taskID, cwd, headSHA, role string
	var noRunnableTarget, asJSON bool
	cmd := &cobra.Command{
		Use:   "waiver --reason TEXT [--no-runnable-target] [--task ID] [--cwd PATH] [--head SHA] [--role ROLE]",
		Short: "Record an explicit waiver when no runnable target exists (surfaces to parent/meta)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(reason) == "" {
				return errors.New("--reason must not be empty")
			}
			if !noRunnableTarget {
				return errors.New("waivers require --no-runnable-target=true; if a runnable target exists, run 'herdarchy evidence run|pr|deploy|render' instead")
			}
			return done(runEvidenceWaiver(cmd.Context(), env, reason, taskID, cwd, headSHA, role, asJSON))
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why runnable verification is not applicable for this change")
	cmd.Flags().BoolVar(&noRunnableTarget, "no-runnable-target", true, "explicitly declare that no runnable target exists for this change")
	cmd.Flags().StringVar(&taskID, "task", "", "task ID to bind this waiver to")
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository directory to read HEAD SHA from")
	cmd.Flags().StringVar(&headSHA, "head", "", "explicit git HEAD SHA (auto-detected if omitted)")
	cmd.Flags().StringVar(&role, "role", "", "role recording the waiver (auto-detected if omitted)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runEvidenceWaiver(ctx context.Context, env Env, reason, taskID, cwd, headSHA, explicitRole string, asJSON bool) int {
	r := reply{command: "evidence waiver", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	role := resolveEvidenceRole(ctx, env, explicitRole)
	if headSHA == "" {
		headSHA = resolveGitHead(ctx, env.Runner, cwd)
	}
	var rec store.EvidenceRecord
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		rec, werr = tx.RecordEvidence(store.EvidenceRecord{
			TaskID:  taskID,
			Role:    role,
			Kind:    store.EvidenceWaiver,
			Target:  "no-runnable-target",
			HeadSHA: headSHA,
			Status:  store.EvidenceWaived,
			Summary: strings.TrimSpace(reason),
		})
		if werr != nil {
			return werr
		}
		_, _ = tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "evidence_waiver",
			Role:     role,
			Decision: "allow",
			Detail:   strings.TrimSpace(reason),
		})
		// Surface the waiver to the caller's parent (or meta) so waivers are never silent.
		if role != store.Meta && store.ValidRole(role) == nil {
			parent, perr := tx.ParentOf(role)
			if perr != nil {
				return perr
			}
			if parent != "" && parent != role {
				body := fmt.Sprintf("[evidence waiver] %s waived runnable verification for HEAD %s: %s",
					role, shortSHA(headSHA), strings.TrimSpace(reason))
				if _, serr := tx.Send(store.Message{
					From:   role,
					To:     parent,
					Kind:   store.KindNote,
					TaskID: taskID,
					Body:   body,
					Wakes:  true,
				}, "evidence waiver"); serr != nil {
					return serr
				}
			}
		}
		return nil
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "evidence %s (waiver) WAIVED head=%s reason=%q\n", rec.EvidenceID, shortSHA(rec.HeadSHA), rec.Summary)
		return err
	}
	return report(env, asJSON, r)
}

var headPrefixPattern = regexp.MustCompile(`^[0-9a-f]{7,64}$`)

func newEvidenceListCmd(env Env) *cobra.Command {
	var taskID, role, kind, headSHA string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list [--task ID] [--role ROLE] [--kind KIND] [--head SHA]",
		Short: "List recorded evidence rows",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runEvidenceList(cmd.Context(), env, store.EvidenceFilter{
				TaskID:     taskID,
				Role:       role,
				Kind:       kind,
				HeadPrefix: headSHA,
				Limit:      limit,
			}, asJSON))
		},
	}
	cmd.Flags().StringVar(&taskID, "task", "", "filter by task ID")
	cmd.Flags().StringVar(&role, "role", "", "filter by role")
	cmd.Flags().StringVar(&kind, "kind", "", "filter by kind (pr, run, deploy, render, waiver)")
	cmd.Flags().StringVar(&headSHA, "head", "", "filter by HEAD SHA or a hex prefix of at least 7 characters")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rows to return")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runEvidenceList(ctx context.Context, env Env, filter store.EvidenceFilter, asJSON bool) int {
	r := reply{command: "evidence list", outcome: OutcomeError}
	if filter.HeadPrefix != "" {
		prefix := strings.ToLower(strings.TrimSpace(filter.HeadPrefix))
		if !headPrefixPattern.MatchString(prefix) {
			r.failure = &failure{code: "invalid_invocation", scope: "evidence", exit: ExitRefused,
				message: fmt.Sprintf("--head %q must be hexadecimal and at least 7 characters", filter.HeadPrefix),
				next:    "Pass a full commit SHA or a prefix of at least 7 hex characters."}
			return report(env, asJSON, r)
		}
		filter.HeadPrefix = prefix
	}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var list []store.EvidenceRecord
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var rerr error
		list, rerr = s.ListEvidence(filter)
		return rerr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if list == nil {
		list = []store.EvidenceRecord{}
	}
	r.outcome = OutcomeOK
	r.data = map[string]any{"evidence": list}
	r.human = func(w io.Writer) error {
		if len(list) == 0 {
			_, err := fmt.Fprintln(w, "no evidence records")
			return err
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		if _, err := fmt.Fprintln(tw, "CREATED\tKIND\tSTATUS\tROLE\tHEAD\tSUMMARY"); err != nil {
			return err
		}
		for _, ev := range list {
			if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
				ev.CreatedAt.UTC().Format(patrol.DueLayout), ev.Kind, ev.Status, ev.Role, shortSHA(ev.HeadSHA), ev.Summary); err != nil {
				return err
			}
		}
		return tw.Flush()
	}
	return report(env, asJSON, r)
}

func resolveEvidenceRole(ctx context.Context, env Env, explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	if role, f := callerRole(ctx, env); f == nil && role != "" {
		return role
	}
	return "local"
}

func resolveGitHead(ctx context.Context, runner command.Runner, dir string) string {
	if runner == nil {
		return ""
	}
	var args []string
	if dir != "" {
		args = []string{"-C", dir, "rev-parse", "HEAD"}
	} else {
		args = []string{"rev-parse", "HEAD"}
	}
	out, err := runner.Run(ctx, "git", args...)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func resolveGitHeadUnix(ctx context.Context, runner command.Runner, dir string) (int64, bool) {
	if runner == nil {
		return 0, false
	}
	var args []string
	if dir != "" {
		args = []string{"-C", dir, "show", "-s", "--format=%ct", "HEAD"}
	} else {
		args = []string{"show", "-s", "--format=%ct", "HEAD"}
	}
	out, err := runner.Run(ctx, "git", args...)
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// resolveRoleWorktreeHead inspects the store for role's tracked worktree_path
// and, if present, resolves its git HEAD SHA outside any SQLite write lock.
// Any store read error is returned so callers fail closed rather than silently
// bypassing the evidence gate.
func resolveRoleWorktreeHead(ctx context.Context, env Env, root, role string) (isImpl bool, headSHA string, err error) {
	var wt string
	if rerr := store.Read(ctx, root, func(s *store.Snapshot) error {
		rec, ok, err := s.Role(role)
		if err != nil {
			return err
		}
		if ok {
			wt = strings.TrimSpace(rec.WorktreePath)
		}
		return nil
	}); rerr != nil {
		return false, "", rerr
	}
	if wt == "" {
		return false, "", nil
	}
	return true, resolveGitHead(ctx, env.Runner, wt), nil
}

// checkDoneEvidenceInTx enforces the real-target evidence gate for tracked
// implementation roles reporting completion on an open ask.
// For an implementation role, an unresolved git HEAD fails closed.
func checkDoneEvidenceInTx(tx *store.Tx, role, taskID string, isImpl bool, headSHA string) error {
	if !isImpl {
		return nil
	}
	headSHA = strings.TrimSpace(headSHA)
	if headSHA == "" {
		return &store.Error{
			Code: store.CodeEvidenceMissing,
			Err:  fmt.Errorf("DONE refused for %s: could not resolve git HEAD for implementation worktree", role),
		}
	}
	ok, _, err := tx.HasFreshEvidence(role, taskID, headSHA)
	if err != nil {
		return err
	}
	if ok {
		return nil
	}
	return &store.Error{
		Code: store.CodeEvidenceMissing,
		Err:  fmt.Errorf("DONE refused for %s: no fresh passing or waived evidence recorded for HEAD %s", role, shortSHA(headSHA)),
	}
}

func isOpenAskToRole(orig *store.Message, role string) bool {
	if orig == nil || orig.To != role {
		return false
	}
	if orig.Kind != store.KindAsk && orig.Kind != store.KindForward {
		return false
	}
	return orig.State == store.StateSent || orig.State == store.StateDelivered
}

func recordDoneGateBlock(ctx context.Context, env Env, d deployment, role, detail string) {
	_ = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "done_evidence_gate",
			Role:     role,
			Decision: "block",
			Detail:   detail,
		})
		return err
	})
}
