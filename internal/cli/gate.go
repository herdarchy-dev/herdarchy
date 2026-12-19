package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/lint"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

func newGateCmd(env Env) *cobra.Command {
	return newParent("gate", "Deterministic pre-action command and outbound text enforcers",
		newGateBashCmd(env),
		newGateTextCmd(env),
	)
}

func newGateTextCmd(env Env) *cobra.Command {
	var filePath, baseDir, denylist string
	var noHardWrap, asJSON bool
	cmd := &cobra.Command{
		Use:   "text [--file PATH | -] [--base-dir DIR] [--denylist PATH]",
		Short: "Lint outbound PR, commit, or report text for quality and denylist violations",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runGateText(cmd.Context(), env, filePath, baseDir, denylist, !noHardWrap, asJSON))
		},
	}
	cmd.Flags().StringVar(&filePath, "file", "-", "file path to read, or '-' for stdin")
	cmd.Flags().StringVar(&baseDir, "base-dir", "", "base directory for checking relative Markdown links")
	cmd.Flags().StringVar(&denylist, "denylist", "", "override configured [lint].denylist_file path")
	cmd.Flags().BoolVar(&noHardWrap, "no-hard-wrap-check", false, "skip mid-sentence hard line-break detection")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runGateText(ctx context.Context, env Env, filePath, baseDir, denylistOverride string, checkHardWrap, asJSON bool) int {
	r := reply{command: "gate text", outcome: OutcomeError}
	var raw []byte
	var err error
	if filePath == "" || filePath == "-" {
		if env.Stdin == nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: "stdin is not available", next: "Provide --file PATH or pass input on stdin."}
			return report(env, asJSON, r)
		}
		raw, err = io.ReadAll(env.Stdin)
	} else {
		raw, err = os.ReadFile(filePath)
	}
	if err != nil {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: err.Error(), next: "Provide a readable --file or stdin text."}
		return report(env, asJSON, r)
	}
	denylist := strings.TrimSpace(denylistOverride)
	if denylist == "" {
		cfg, cf := loadGateConfig(env)
		if cf != nil {
			r.failure = cf
			return report(env, asJSON, r)
		}
		denylist = strings.TrimSpace(cfg.Lint.DenylistFile)
	}
	findings := lint.CheckText(string(raw), lint.Options{
		BaseDir:       baseDir,
		DenylistFile:  denylist,
		CheckHardWrap: checkHardWrap,
	})
	recordGateEventBestEffort(ctx, env, "gate_text", len(findings) == 0, formatLintSummary(findings))
	if len(findings) > 0 {
		r.failure = &failure{
			code:    store.CodePolicyRefused,
			scope:   "gate",
			exit:    ExitRefused,
			message: formatLintSummary(findings),
			next:    "Fix the listed outbound text or denylist violations and re-run 'herdarchy gate text'.",
		}
		return report(env, asJSON, r)
	}
	r.outcome = OutcomeOK
	r.data = map[string]any{"findings": []lint.Finding{}}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintln(w, "gate text: OK (0 findings)")
		return err
	}
	return report(env, asJSON, r)
}

func newGateBashCmd(env Env) *cobra.Command {
	var commandStr, cwd, approvalKey, denylist string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "bash [--command CMD] [--cwd DIR] [--approval-key KEY]",
		Short: "Enforce orchestration, approval, diff-budget, and outbound lint rules on a shell command",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runGateBash(cmd.Context(), env, commandStr, cwd, approvalKey, denylist, asJSON))
		},
	}
	cmd.Flags().StringVar(&commandStr, "command", "", "shell command to inspect (if omitted, reads PreToolUse JSON from stdin)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory for git HEAD and diff budget checks")
	cmd.Flags().StringVar(&approvalKey, "approval-key", "", "explicit decision key to verify on approval-gated commands")
	cmd.Flags().StringVar(&denylist, "denylist", "", "override configured [lint].denylist_file path")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type preToolUsePayload struct {
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command string `json:"command"`
	} `json:"tool_input"`
	Cwd string `json:"cwd"`
}

var (
	reHerdrAgentStart  = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*herdr\s+agent\s+start\b`)
	reGitWorktreeAdd   = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*git(?:\s+-C(?:\s+|=)(?:"[^"]+"|'[^']+'|\S+))?\s+worktree\s+add\b`)
	reGHPRMerge        = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*gh\s+pr\s+merge\b`)
	reChezmoiApply     = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*chezmoi\b[^;&|\n]*\bapply\b`)
	reGitPush          = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*git(?:\s+-C(?:\s+|=)(?:"[^"]+"|'[^']+'|\S+))?\s+push\b`)
	reOutboundWrite    = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*(?:gh\s+pr\s+(?:create|edit)|git(?:\s+-C(?:\s+|=)(?:"[^"]+"|'[^']+'|\S+))?\s+commit)\b`)
	reGitDashC         = regexp.MustCompile(`\bgit\s+-C(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))\s+([A-Za-z0-9_-]+)\b`)
	reChezmoiSourceDir = regexp.MustCompile(`\bchezmoi\b[^;&|\n]*(?:--source|-S)(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))`)
)

func runGateBash(ctx context.Context, env Env, commandStr, cwd, approvalKey, denylistOverride string, asJSON bool) int {
	r := reply{command: "gate bash", outcome: OutcomeError}
	if strings.TrimSpace(commandStr) == "" {
		if env.Stdin == nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: "--command is required when stdin is unavailable", next: "Pass --command CMD or pipe PreToolUse JSON on stdin."}
			return report(env, asJSON, r)
		}
		raw, err := io.ReadAll(env.Stdin)
		if err != nil {
			msg := fmt.Sprintf("read PreToolUse stdin failed: %v", err)
			recordGateEventBestEffort(ctx, env, "gate_bash", false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg, next: "Provide valid PreToolUse JSON on stdin or pass --command CMD."}
			return report(env, asJSON, r)
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var payload preToolUsePayload
			if jerr := json.Unmarshal(raw, &payload); jerr != nil {
				msg := fmt.Sprintf("malformed PreToolUse JSON on stdin: %v", jerr)
				recordGateEventBestEffort(ctx, env, "gate_bash", false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg, next: "Provide valid PreToolUse JSON on stdin or pass --command CMD."}
				return report(env, asJSON, r)
			}
			if payload.ToolInput.Command != "" {
				commandStr = payload.ToolInput.Command
			}
			if cwd == "" && payload.Cwd != "" {
				cwd = payload.Cwd
			}
		}
	}
	cmdText := strings.TrimSpace(commandStr)
	if cmdText == "" {
		r.outcome = OutcomeOK
		r.data = map[string]any{"decision": "allow"}
		return report(env, asJSON, r)
	}

	// Load config strictly so malformed config files never fail open.
	cfg, cf := loadGateConfig(env)
	if cf != nil {
		r.failure = cf
		return report(env, asJSON, r)
	}

	// 1. Refuse direct `herdr agent start` or `git worktree add` unless invoked internally by herdarchy.
	if env.Getenv("HERDARCHY_INTERNAL") != "1" {
		if reHerdrAgentStart.MatchString(cmdText) {
			msg := "direct 'herdr agent start' is refused; spawn workers through 'herdarchy worker spawn' so hierarchy, worktree, and model/effort policies are enforced"
			recordGateEventBestEffort(ctx, env, "gate_bash", false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Use 'herdarchy worker spawn NAME --tier worker --kind claude|codex|agy [--implementation --repo PATH --branch BRANCH]'."}
			return report(env, asJSON, r)
		}
		if reGitWorktreeAdd.MatchString(cmdText) {
			msg := "direct 'git worktree add' is refused; use 'herdarchy worker spawn --implementation --repo PATH --branch BRANCH' so herdr manages the worktree lifecycle"
			recordGateEventBestEffort(ctx, env, "gate_bash", false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Use 'herdarchy worker spawn --implementation --repo PATH --branch BRANCH'."}
			return report(env, asJSON, r)
		}
	}

	// 2. Approval gate on `gh pr merge` and `chezmoi apply` (strictly bound to current HEAD).
	type gatedOp struct {
		op  string
		dir string
	}
	var gatedOps []gatedOp
	if reGHPRMerge.MatchString(cmdText) {
		gatedOps = append(gatedOps, gatedOp{op: "merge", dir: cwd})
	}
	if reChezmoiApply.MatchString(cmdText) {
		gatedOps = append(gatedOps, gatedOp{op: "apply", dir: extractChezmoiSourceDir(cmdText, cwd)})
	}
	if len(gatedOps) > 0 {
		d, f := loadDeployment(env)
		if f != nil {
			recordGateEventBestEffort(ctx, env, "gate_bash", false, "cannot verify approval: "+f.message)
			r.failure = f
			return report(env, asJSON, r)
		}
		for _, gop := range gatedOps {
			headSHA := resolveGitHead(ctx, env.Runner, gop.dir)
			if headSHA == "" {
				err := &store.Error{
					Code: store.CodeApprovalStaleHead,
					Err:  fmt.Errorf("%s approval requires a resolvable git HEAD SHA", gop.op),
				}
				recordGateEventBestEffort(ctx, env, "gate_bash", false, err.Error())
				r.failure = storeFailure(err)
				return report(env, asJSON, r)
			}
			var checkErr error
			if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
				if _, err := s.Enrollment(d.seed()); err != nil {
					return err
				}
				if key := strings.TrimSpace(approvalKey); key != "" {
					rec, err := s.CheckApproval(key, headSHA)
					if err != nil {
						checkErr = err
						return nil
					}
					if rec.Kind != store.DecisionApproval || !strings.EqualFold(strings.TrimSpace(rec.Operation), gop.op) {
						checkErr = &store.Error{
							Code: store.CodeApprovalRequired,
							Err: fmt.Errorf("approval key %q (kind=%s, operation=%q) does not authorize operation %q",
								key, rec.Kind, rec.Operation, gop.op),
						}
					}
					return nil
				}
				_, checkErr = s.CheckApprovalByOperation(gop.op, headSHA)
				return nil
			}); err != nil {
				r.failure = storeFailure(err)
				return report(env, asJSON, r)
			}
			if checkErr != nil {
				recordGateEventBestEffort(ctx, env, "gate_bash", false, checkErr.Error())
				r.failure = storeFailure(checkErr)
				return report(env, asJSON, r)
			}
		}
	}

	// 3. Diff budget gate on `git push`.
	if reGitPush.MatchString(cmdText) && env.Getenv("HERDARCHY_ALLOW_LARGE_DIFF") != "1" {
		budget := cfg.Worker.DiffBudget
		if cfg.Lint.MaxDiffLines > 0 {
			budget = cfg.Lint.MaxDiffLines
		}
		if budget > 0 {
			pushDir := extractGitDir(cmdText, "push", cwd)
			changedLines, ok := measurePushDiffLines(ctx, env.Runner, pushDir)
			if ok && changedLines > budget {
				// Allow only if an explicit HEAD-bound approval with operation="large_diff" exists.
				approved := false
				if d, f := loadDeployment(env); f == nil {
					headSHA := resolveGitHead(ctx, env.Runner, pushDir)
					if headSHA != "" {
						_ = store.Read(ctx, d.root, func(s *store.Snapshot) error {
							if _, err := s.Enrollment(d.seed()); err != nil {
								return err
							}
							if _, err := s.CheckApprovalByOperation("large_diff", headSHA); err == nil {
								approved = true
							}
							return nil
						})
					}
				}
				if !approved {
					msg := fmt.Sprintf("git push refused: diff size is %d lines (budget %d); split the PR or record a 'large_diff' approval for current HEAD", changedLines, budget)
					recordGateEventBestEffort(ctx, env, "gate_bash", false, msg)
					r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
						next: "Split into smaller PRs or obtain user approval via 'herdarchy decision record --key ... --operation large_diff --head <HEAD> approved'."}
					return report(env, asJSON, r)
				}
			}
		}
	}

	// 4. Outbound text lint on `gh pr create`, `gh pr edit`, and `git commit`.
	if reOutboundWrite.MatchString(cmdText) {
		denylist := strings.TrimSpace(denylistOverride)
		if denylist == "" {
			denylist = strings.TrimSpace(cfg.Lint.DenylistFile)
		}
		outboundDir := extractGitDir(cmdText, "commit", cwd)
		texts, readErr := extractOutboundTexts(cmdText, outboundDir)
		if readErr != nil {
			msg := fmt.Sprintf("cannot read outbound text for lint: %v", readErr)
			recordGateEventBestEffort(ctx, env, "gate_bash", false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Ensure the --body-file path is readable before running the command."}
			return report(env, asJSON, r)
		}
		for _, txt := range texts {
			findings := lint.CheckText(txt, lint.Options{
				BaseDir:       outboundDir,
				DenylistFile:  denylist,
				CheckHardWrap: false, // commit messages and PR titles may wrap intentionally
			})
			if len(findings) > 0 {
				msg := "outbound text lint refused command: " + formatLintSummary(findings)
				recordGateEventBestEffort(ctx, env, "gate_bash", false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Fix the outbound text or remove denylisted terms before creating/editing the PR or commit."}
				return report(env, asJSON, r)
			}
		}
	}

	recordGateEventBestEffort(ctx, env, "gate_bash", true, "allowed")
	r.outcome = OutcomeOK
	r.data = map[string]any{"decision": "allow"}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintln(w, "gate bash: ALLOW")
		return err
	}
	return report(env, asJSON, r)
}

func loadGateConfig(env Env) (config.Config, *failure) {
	dir, err := xdg.ConfigDir(env.Getenv)
	if err != nil {
		return config.Config{}, &failure{
			code: "config_missing", scope: "config", exit: ExitError,
			message: err.Error(),
			next:    "Set XDG_CONFIG_HOME or HOME to an absolute path.",
		}
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return config.Config{}, &failure{
			code: "config_invalid", scope: "config", exit: ExitError,
			message: err.Error(),
			next:    "Fix the syntax or invalid key in herdarchy.toml / private.toml.",
		}
	}
	return cfg, nil
}

func extractGitDir(cmdText, subcmd, cwd string) string {
	for _, m := range reGitDashC.FindAllStringSubmatch(cmdText, -1) {
		if m[4] != subcmd {
			continue
		}
		dir := m[1]
		if dir == "" {
			dir = m[2]
		}
		if dir == "" {
			dir = m[3]
		}
		if dir == "" {
			continue
		}
		if cwd != "" && !filepath.IsAbs(dir) {
			return filepath.Join(cwd, dir)
		}
		return dir
	}
	return cwd
}

func extractChezmoiSourceDir(cmdText, cwd string) string {
	if m := reChezmoiSourceDir.FindStringSubmatch(cmdText); len(m) >= 4 {
		dir := m[1]
		if dir == "" {
			dir = m[2]
		}
		if dir == "" {
			dir = m[3]
		}
		if dir != "" {
			if cwd != "" && !filepath.IsAbs(dir) {
				return filepath.Join(cwd, dir)
			}
			return dir
		}
	}
	return cwd
}

func recordGateEventBestEffort(ctx context.Context, env Env, enforcer string, allowed bool, detail string) {
	d, f := loadDeployment(env)
	if f != nil {
		return
	}
	role := resolveEvidenceRole(ctx, env, "")
	dec := "allow"
	if !allowed {
		dec = "refuse"
	}
	if r := []rune(detail); len(r) > 200 {
		detail = string(r[:200])
	}
	_ = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: enforcer,
			Role:     role,
			Decision: dec,
			Detail:   detail,
		})
		return err
	})
}

func formatLintSummary(findings []lint.Finding) string {
	if len(findings) == 0 {
		return "ok"
	}
	parts := make([]string, 0, len(findings))
	for _, f := range findings {
		parts = append(parts, fmt.Sprintf("[%s] %s", f.Rule, f.Message))
	}
	return strings.Join(parts, "; ")
}

func measurePushDiffLines(ctx context.Context, runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}, cwd string) (int, bool) {
	if runner == nil {
		return 0, false
	}
	gitArgs := func(rest ...string) []string {
		if cwd != "" {
			return append([]string{"-C", cwd}, rest...)
		}
		return rest
	}
	out, err := runner.Run(ctx, "git", gitArgs("diff", "--numstat", "@{u}..HEAD")...)
	if err != nil {
		out, err = runner.Run(ctx, "git", gitArgs("diff", "--numstat", "origin/HEAD...HEAD")...)
		if err != nil {
			out, err = runner.Run(ctx, "git", gitArgs("diff", "--numstat", "HEAD~1..HEAD")...)
			if err != nil {
				return 0, false
			}
		}
	}
	total := 0
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		add, err1 := strconv.Atoi(fields[0])
		del, err2 := strconv.Atoi(fields[1])
		if err1 == nil && err2 == nil {
			total += add + del
		}
	}
	return total, true
}

var (
	reFlagDoubleQuoted = regexp.MustCompile(`(?:--body|-b|--title|-t|-[A-Za-z]*m|--message)(?:\s+|=)"((?:[^"\\]|\\.)*)"`)
	reFlagSingleQuoted = regexp.MustCompile(`(?:--body|-b|--title|-t|-[A-Za-z]*m|--message)(?:\s+|=)'([^']*)'`)
	reBodyFile         = regexp.MustCompile(`(?:--body-file|--file|-F)(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))`)
)

func extractOutboundTexts(cmd, cwd string) ([]string, error) {
	var texts []string
	for _, m := range reFlagDoubleQuoted.FindAllStringSubmatch(cmd, -1) {
		texts = append(texts, strings.ReplaceAll(m[1], `\"`, `"`))
	}
	for _, m := range reFlagSingleQuoted.FindAllStringSubmatch(cmd, -1) {
		texts = append(texts, m[1])
	}
	sawStdinFile := false
	for _, m := range reBodyFile.FindAllStringSubmatch(cmd, -1) {
		path := m[1]
		if path == "" {
			path = m[2]
		}
		if path == "" {
			path = m[3]
		}
		if path == "" {
			continue
		}
		if path == "-" {
			sawStdinFile = true
			continue
		}
		if cwd != "" && !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		texts = append(texts, string(raw))
	}
	// Also lint raw command text when no inline flags matched OR when heredocs,
	// stdin body files (`-F -`/`--body-file -`), or command substitutions are used
	// so inner quotes or mixed flags cannot hide denylisted terms or pane IDs.
	if len(texts) == 0 || sawStdinFile || strings.Contains(cmd, "<<") || strings.Contains(cmd, "$(") || strings.Contains(cmd, "`") {
		texts = append(texts, cmd)
	}
	return texts, nil
}
