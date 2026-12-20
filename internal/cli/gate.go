package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"mvdan.cc/sh/v3/syntax"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/lint"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

func newGateCmd(env Env) *cobra.Command {
	return newParent("gate", "Deterministic pre-action command and outbound text enforcers",
		newGateBashCmd(env),
		newGateTextCmd(env),
		newGatePrePushCmd(env),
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
	var commandStr, cwd, approvalKey, denylist, host string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "bash [--command CMD] [--cwd DIR] [--approval-key KEY] [--host claude|codex|agy]",
		Short: "Enforce orchestration, approval, diff-budget, and outbound lint rules on a shell command",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runGateBash(cmd.Context(), env, commandStr, cwd, approvalKey, denylist, host, asJSON))
		},
	}
	cmd.Flags().StringVar(&commandStr, "command", "", "shell command to inspect (if omitted, reads PreToolUse JSON from stdin)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory for git HEAD and diff budget checks")
	cmd.Flags().StringVar(&approvalKey, "approval-key", "", "explicit decision key to verify on approval-gated commands")
	cmd.Flags().StringVar(&denylist, "denylist", "", "override configured [lint].denylist_file path")
	cmd.Flags().StringVar(&host, "host", "", "agent host PreToolUse format: claude, codex, or agy")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type preToolUsePayload struct {
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command     string `json:"command"`
		CommandLine string `json:"CommandLine"`
	} `json:"tool_input"`
	// Antigravity camelCase PreToolUse fields.
	ToolCall struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
	ToolInputCamel struct {
		Command     string `json:"command"`
		CommandLine string `json:"CommandLine"`
	} `json:"toolInput"`
	Cwd           string `json:"cwd"`
	WorkspacePath string `json:"workspacePath"`
}

func extractPreToolUseCommandAndCwd(p preToolUsePayload) (cmd, cwd string) {
	for _, c := range []string{
		p.ToolInput.Command,
		p.ToolInput.CommandLine,
		p.ToolInputCamel.CommandLine,
		p.ToolInputCamel.Command,
	} {
		if strings.TrimSpace(c) != "" {
			cmd = c
			break
		}
	}
	if cmd == "" && p.ToolCall.Args != nil {
		for _, key := range []string{"CommandLine", "command"} {
			if v, ok := p.ToolCall.Args[key].(string); ok && strings.TrimSpace(v) != "" {
				cmd = v
				break
			}
		}
	}
	if p.ToolCall.Args != nil {
		for _, key := range []string{"Cwd", "cwd"} {
			if v, ok := p.ToolCall.Args[key].(string); ok && strings.TrimSpace(v) != "" {
				cwd = v
				break
			}
		}
	}
	if cwd == "" {
		if strings.TrimSpace(p.Cwd) != "" {
			cwd = p.Cwd
		} else if strings.TrimSpace(p.WorkspacePath) != "" {
			cwd = p.WorkspacePath
		}
	}
	return cmd, cwd
}

func reportGateBash(env Env, host string, asJSON bool, r reply) int {
	switch host {
	case "":
		return report(env, asJSON, r)
	case hostAgy:
		if r.outcome == OutcomeOK {
			_, _ = io.WriteString(env.Stdout, "{\"decision\":\"allow\"}\n")
			return ExitOK
		}
		reason := "command refused by herdarchy gate bash"
		if r.failure != nil {
			reason = r.failure.message
			if r.failure.next != "" {
				reason += " " + r.failure.next
			}
		}
		_ = json.NewEncoder(env.Stdout).Encode(map[string]string{
			"decision": "deny",
			"reason":   reason,
		})
		return ExitOK
	default: // claude, codex
		if r.outcome == OutcomeOK {
			return ExitOK
		}
		if r.failure != nil && env.Stderr != nil {
			fmt.Fprintln(env.Stderr, r.failure.message)
			if r.failure.next != "" {
				fmt.Fprintln(env.Stderr, r.failure.next)
			}
		}
		return ExitRefused
	}
}

var (
	reHerdrAgentStart   = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*herdr\s+agent\s+start\b`)
	reGitWorktreeAdd    = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*git(?:\s+-C(?:\s+|=)(?:"[^"]+"|'[^']+'|\S+))?\s+worktree\s+add\b`)
	reGHPRCreate        = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*gh\s+pr\s+create\b`)
	reChezmoiApply      = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*chezmoi\b[^;&|\n]*\bapply\b`)
	reOutboundWrite     = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*(?:gh\s+pr\s+(?:create|edit|comment|review)|gh\s+issue\s+(?:create|edit|comment)|gh\s+release\s+(?:create|edit)|git(?:\s+-C(?:\s+|=)(?:"[^"]+"|'[^']+'|\S+))?\s+commit)\b`)
	reGitDashC          = regexp.MustCompile(`\bgit\s+-C(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))\s+([A-Za-z0-9_-]+)\b`)
	reChezmoiSourceDir  = regexp.MustCompile(`\bchezmoi\b[^;&|\n]*(?:--source|-S)(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))`)
	reHookBypassNoVer   = regexp.MustCompile(`\bgit\b[^;&|\n]*\b(?:commit|push)\b[^;&|\n]*(?:--no-verify\b|(?:^|\s)-[A-Za-z]*n[A-Za-z]*(?:\s|$))`)
	reHookBypassCfgPath = regexp.MustCompile(`(?i)(?:-c\s*["']?core\.hooksPath\s*=|\bgit\b[^;&|\n]*\bconfig\b[^;&|\n]*\bcore\.hooksPath\b|GIT_CONFIG_PARAMETERS\s*=[^;&|\n]*hooksPath|GIT_CONFIG_KEY_\d+\s*=\s*["']?core\.hooksPath|GIT_CONFIG_GLOBAL\s*=|\bHUSKY\s*=\s*0\b)`)
	reHookBypassEnvU    = regexp.MustCompile(`(?:\benv\b[^;&|\n]*(?:-u|--unset)(?:\s+|=)|\bunset\s+[^;&|\n]*)(?:HERDR_PANE_ID|CLAUDECODE|CODEX_THREAD_ID|CODEX_CI|CODEX_SANDBOX|ANTIGRAVITY_CLI|ANTIGRAVITY_AGENT|HERDARCHY_ENFORCE_PRE_PUSH)\b`)
)

const mergeBaseVerifyTimeout = 5 * time.Second

func runGateBash(ctx context.Context, env Env, commandStr, cwd, approvalKey, denylistOverride, host string, asJSON bool) int {
	r := reply{command: "gate bash", outcome: OutcomeError}
	if host != "" {
		if err := validHost(host); err != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: err.Error(), next: "Pass --host claude, codex, or agy."}
			return report(env, asJSON, r)
		}
	}
	finish := func() int {
		return reportGateBash(env, host, asJSON, r)
	}
	record := func(allowed bool, detail string) {
		recordGateEventForHostBestEffort(ctx, env, host, "gate_bash", allowed, detail)
	}
	if strings.TrimSpace(commandStr) == "" {
		if env.Stdin == nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: "--command is required when stdin is unavailable", next: "Pass --command CMD or pipe PreToolUse JSON on stdin."}
			return finish()
		}
		raw, err := io.ReadAll(env.Stdin)
		if err != nil {
			msg := fmt.Sprintf("read PreToolUse stdin failed: %v", err)
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg, next: "Provide valid PreToolUse JSON on stdin or pass --command CMD."}
			return finish()
		}
		if len(strings.TrimSpace(string(raw))) > 0 {
			var payload preToolUsePayload
			if jerr := json.Unmarshal(raw, &payload); jerr != nil {
				msg := fmt.Sprintf("malformed PreToolUse JSON on stdin: %v", jerr)
				record(false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg, next: "Provide valid PreToolUse JSON on stdin or pass --command CMD."}
				return finish()
			}
			extractedCmd, extractedCwd := extractPreToolUseCommandAndCwd(payload)
			if extractedCmd != "" {
				commandStr = extractedCmd
			}
			if cwd == "" && extractedCwd != "" {
				cwd = extractedCwd
			}
		}
	}
	cmdText := strings.TrimSpace(commandStr)
	if cmdText == "" {
		r.outcome = OutcomeOK
		r.data = map[string]any{"decision": "allow"}
		return finish()
	}

	// Load config strictly so malformed config files never fail open.
	cfg, cf := loadGateConfig(env)
	if cf != nil {
		r.failure = cf
		return finish()
	}

	// 1. Refuse direct `herdr agent start` or `git worktree add` unless invoked internally by herdarchy.
	if env.Getenv("HERDARCHY_INTERNAL") != "1" {
		if reHerdrAgentStart.MatchString(cmdText) {
			msg := "direct 'herdr agent start' is refused; spawn workers through 'herdarchy worker spawn' so hierarchy, worktree, and model/effort policies are enforced"
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Use 'herdarchy worker spawn NAME --as worker --kind claude|codex|agy [--implementation --repo PATH --branch BRANCH]'."}
			return finish()
		}
		if reGitWorktreeAdd.MatchString(cmdText) {
			msg := "direct 'git worktree add' is refused; use 'herdarchy worker spawn --implementation --repo PATH --branch BRANCH' so herdr manages the worktree lifecycle"
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Use 'herdarchy worker spawn --implementation --repo PATH --branch BRANCH'."}
			return finish()
		}
	}

	// 1b. Refuse git hook bypasses (--no-verify, -n/-anm, core.hooksPath override, GIT_CONFIG_GLOBAL, HUSKY=0, env -u/unset of agent vars).
	if reHookBypassNoVer.MatchString(cmdText) || reHookBypassCfgPath.MatchString(cmdText) || reHookBypassEnvU.MatchString(cmdText) {
		msg := "git hook or pre-push bypass (--no-verify / core.hooksPath / GIT_CONFIG_GLOBAL / HUSKY=0 / agent-env unset) is refused"
		record(false, msg)
		r.failure = &failure{
			code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused,
			message: msg,
			next:    "Run git commit/push normally so pre-commit and pre-push gates execute.",
		}
		return finish()
	}

	// 2. Approval & review gate on `gh pr merge` and `chezmoi apply` (strictly bound to current HEAD).
	type gatedOp struct {
		op  string
		dir string
	}
	var gatedOps []gatedOp
	if hasGHPRMerge(cmdText) {
		gatedOps = append(gatedOps, gatedOp{op: "merge", dir: cwd})
	}
	if reChezmoiApply.MatchString(cmdText) {
		gatedOps = append(gatedOps, gatedOp{op: "apply", dir: extractChezmoiSourceDir(cmdText, cwd)})
	}
	if len(gatedOps) > 0 {
		d, f := loadDeployment(env)
		if f != nil {
			record(false, "cannot verify approval: "+f.message)
			r.failure = f
			return finish()
		}
		for _, gop := range gatedOps {
			headSHA := resolveGitHead(ctx, env.Runner, gop.dir)
			if headSHA == "" {
				err := &store.Error{
					Code: store.CodeApprovalStaleHead,
					Err:  fmt.Errorf("%s approval requires a resolvable git HEAD SHA", gop.op),
				}
				record(false, err.Error())
				r.failure = storeFailure(err)
				return finish()
			}
			// For `gh pr merge`, require EVERY `gh pr merge` segment in cmdText to carry
			// `--match-head-commit <HEAD_SHA>` to prevent remote TOCTOU and chained bypasses.
			if gop.op == "merge" {
				merges, parseErr := parseMergeInvocations(cmdText)
				if parseErr != nil {
					msg := "gh pr merge refused: cannot verify command segments: " + parseErr.Error()
					record(false, msg)
					r.failure = mergeRefusal(msg, "Fix the command syntax, then retry.")
					return finish()
				}
				for _, inv := range merges {
					matchedSHA := inv.headSHA
					if matchedSHA == "" {
						msg := fmt.Sprintf("gh pr merge refused: --match-head-commit %s is required to prevent remote HEAD drift", headSHA)
						record(false, msg)
						r.failure = &failure{
							code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused,
							message: msg,
							next:    fmt.Sprintf("Pass --match-head-commit %s to 'gh pr merge'.", headSHA),
						}
						return finish()
					}
					if matchedSHA != headSHA {
						msg := fmt.Sprintf("gh pr merge refused: --match-head-commit %s does not match current HEAD %s", shortSHA(matchedSHA), shortSHA(headSHA))
						record(false, msg)
						r.failure = &failure{
							code: store.CodeApprovalStaleHead, scope: "gate", exit: ExitRefused,
							message: msg,
							next:    fmt.Sprintf("Verify the exact approved HEAD and pass --match-head-commit %s.", headSHA),
						}
						return finish()
					}
				}
				if len(merges) == 0 {
					msg := "gh pr merge refused: cannot verify command segments"
					record(false, msg)
					r.failure = mergeRefusal(msg, "Pass a directly resolvable 'gh pr merge' command.")
					return finish()
				}
				mergeCtx, cancel := context.WithTimeout(ctx, mergeBaseVerifyTimeout)
				for _, inv := range merges {
					if mergeCtx.Err() != nil {
						msg := "gh pr merge refused: cannot verify PR base status; GitHub query timed out"
						record(false, msg)
						r.failure = mergeRefusal(msg, "Retry after GitHub responds.")
						cancel()
						return finish()
					}
					if fail := verifyPRMergeBase(mergeCtx, env, inv); fail != nil {
						record(false, fail.message)
						r.failure = fail
						cancel()
						return finish()
					}
				}
				cancel()
				// Verify latest ACCEPT independent review (or range-diff carry-over) for HEAD.
				commonDir, _ := review.ResolveGitCommonDir(ctx, env.Runner, gop.dir)
				if commonDir != "" {
					if _, _, revFail := verifyAcceptedReviewOrRangeDiff(ctx, env, d, commonDir, gop.dir, "", "", headSHA); revFail != nil {
						record(false, revFail.message)
						r.failure = revFail
						return finish()
					}
				} else {
					var revOK bool
					if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
						if _, err := s.Enrollment(d.seed()); err != nil {
							return err
						}
						var rerr error
						revOK, _, rerr = s.HasAcceptedReview("", headSHA)
						return rerr
					}); err != nil {
						r.failure = storeFailure(err)
						return finish()
					}
					if !revOK {
						msg := fmt.Sprintf("gh pr merge refused: no ACCEPT independent review recorded for HEAD %s", shortSHA(headSHA))
						record(false, msg)
						r.failure = &failure{
							code: store.CodeReviewRequired, scope: "gate", exit: ExitRefused,
							message: msg,
							next:    "Run 'herdarchy review' for the current HEAD before merging.",
						}
						return finish()
					}
				}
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
				return finish()
			}
			if checkErr != nil {
				record(false, checkErr.Error())
				r.failure = storeFailure(checkErr)
				return finish()
			}
		}
	}

	// 3. Outbound text lint on `gh pr/issue/release` writes and `git commit`,
	//    followed by PR-body draft hash verification on public `gh pr create`.
	if reOutboundWrite.MatchString(cmdText) {
		denylist := strings.TrimSpace(denylistOverride)
		if denylist == "" {
			denylist = strings.TrimSpace(cfg.Lint.DenylistFile)
		}
		outboundDir := extractGitDir(cmdText, "commit", cwd)
		texts, readErr := extractOutboundTexts(cmdText, outboundDir)
		if readErr != nil {
			msg := fmt.Sprintf("cannot read outbound text for lint: %v", readErr)
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Ensure the --body-file path is readable before running the command."}
			return finish()
		}
		for _, txt := range texts {
			findings := lint.CheckText(txt, lint.Options{
				BaseDir:       outboundDir,
				DenylistFile:  denylist,
				CheckHardWrap: false, // commit messages and PR titles may wrap intentionally
			})
			if len(findings) > 0 {
				msg := "outbound text lint refused command: " + formatLintSummary(findings)
				record(false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Fix the outbound text or remove denylisted terms before creating/editing the PR or commit."}
				return finish()
			}
		}
	}
	if reGHPRCreate.MatchString(cmdText) {
		if pf := verifyPublicPRBodyDraft(ctx, env, cfg, cmdText, cwd); pf != nil {
			record(false, pf.message)
			r.failure = pf
			return finish()
		}
	}

	record(true, "allowed")
	r.outcome = OutcomeOK
	r.data = map[string]any{"decision": "allow"}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintln(w, "gate bash: ALLOW")
		return err
	}
	return finish()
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
	recordGateEventForHostBestEffort(ctx, env, "", enforcer, allowed, detail)
}

func recordGateEventForHostBestEffort(ctx context.Context, env Env, host, enforcer string, allowed bool, detail string) {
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
			Host:     host,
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

type mergeInvocation struct {
	selector string
	repo     string
	headSHA  string
}

func hasGHPRMerge(input string) bool {
	merges, err := parseMergeInvocations(input)
	return err != nil || len(merges) > 0
}

func mergeRefusal(message, next string) *failure {
	return &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: message, next: next}
}

func parseMergeInvocations(input string) ([]mergeInvocation, error) {
	file, err := syntax.NewParser(syntax.Variant(syntax.LangBash)).Parse(strings.NewReader(input), "")
	if err != nil {
		if strings.Contains(input, "gh pr merge") {
			return nil, err
		}
		return nil, nil
	}
	var merges []mergeInvocation
	var parseErr error
	syntax.Walk(file, func(node syntax.Node) bool {
		call, ok := node.(*syntax.CallExpr)
		if !ok || parseErr != nil {
			return parseErr == nil
		}
		inv, ok, err := parseMergeCall(call)
		if err != nil {
			parseErr = err
		} else if ok {
			merges = append(merges, inv)
		}
		return parseErr == nil
	})
	return merges, parseErr
}

func parseMergeCall(call *syntax.CallExpr) (mergeInvocation, bool, error) {
	args := make([]string, len(call.Args))
	literal := make([]bool, len(call.Args))
	for i, arg := range call.Args {
		args[i], literal[i] = shellWordLiteral(arg)
	}
	if len(args) < 3 || !literal[0] || args[0] != "gh" {
		return mergeInvocation{}, false, nil
	}
	var inv mergeInvocation
	for _, assignment := range call.Assigns {
		if assignment.Name != nil && assignment.Name.Value == "GH_REPO" {
			value, ok := shellWordLiteral(assignment.Value)
			if !ok {
				return inv, false, fmt.Errorf("GH_REPO cannot be resolved")
			}
			inv.repo = value
		}
	}
	i := 1
	for i < len(args) && (args[i] == "-R" || args[i] == "--repo" || strings.HasPrefix(args[i], "--repo=") || strings.HasPrefix(args[i], "-R=")) {
		if strings.Contains(args[i], "=") {
			inv.repo = strings.SplitN(args[i], "=", 2)[1]
		} else if i+1 < len(args) && literal[i+1] {
			i++
			inv.repo = args[i]
		} else {
			return inv, false, fmt.Errorf("repository flag cannot be resolved")
		}
		i++
	}
	if i+1 >= len(args) || !literal[i] || !literal[i+1] || args[i] != "pr" || args[i+1] != "merge" {
		return mergeInvocation{}, false, nil
	}
	for i += 2; i < len(args); i++ {
		arg := args[i]
		if !literal[i] {
			if inv.selector == "" {
				return inv, false, fmt.Errorf("PR selector cannot be resolved")
			}
			continue
		}
		switch {
		case arg == "-R" || arg == "--repo":
			if i+1 >= len(args) || !literal[i+1] {
				return inv, false, fmt.Errorf("repository flag cannot be resolved")
			}
			i++
			inv.repo = args[i]
		case strings.HasPrefix(arg, "--repo=") || strings.HasPrefix(arg, "-R="):
			inv.repo = strings.SplitN(arg, "=", 2)[1]
		case arg == "--match-head-commit":
			if i+1 >= len(args) || !literal[i+1] {
				return inv, false, fmt.Errorf("--match-head-commit cannot be resolved")
			}
			i++
			inv.headSHA = args[i]
		case arg == "-A" || arg == "--author-email" || arg == "-b" || arg == "--body" || arg == "-F" || arg == "--body-file" || arg == "-t" || arg == "--subject":
			i++
			if i >= len(args) {
				return inv, false, fmt.Errorf("%s has no value", arg)
			}
		case strings.HasPrefix(arg, "--match-head-commit="):
			inv.headSHA = strings.TrimPrefix(arg, "--match-head-commit=")
		case strings.HasPrefix(arg, "-"):
		case inv.selector == "":
			inv.selector = arg
		}
	}
	return inv, true, nil
}

func shellWordLiteral(word *syntax.Word) (string, bool) {
	if word == nil {
		return "", false
	}
	return shellPartsLiteral(word.Parts)
}

func shellPartsLiteral(parts []syntax.WordPart) (string, bool) {
	var value strings.Builder
	for _, part := range parts {
		switch part := part.(type) {
		case *syntax.Lit:
			value.WriteString(part.Value)
		case *syntax.SglQuoted:
			value.WriteString(part.Value)
		case *syntax.DblQuoted:
			inner, ok := shellPartsLiteral(part.Parts)
			if !ok {
				return "", false
			}
			value.WriteString(inner)
		default:
			return "", false
		}
	}
	return value.String(), true
}

func verifyPRMergeBase(ctx context.Context, env Env, inv mergeInvocation) *failure {
	cannotVerify := func(reason string) *failure {
		msg := "gh pr merge refused: cannot verify PR base status"
		if reason != "" {
			msg += ": " + reason
		}
		return mergeRefusal(msg, "Resolve the PR and repository, then retry when GitHub is available.")
	}
	if ctx.Err() != nil {
		return cannotVerify("GitHub query timed out")
	}
	viewArgs := []string{"pr", "view"}
	if inv.selector != "" {
		viewArgs = append(viewArgs, inv.selector)
	}
	if inv.repo != "" {
		viewArgs = append(viewArgs, "--repo", inv.repo)
	}
	viewArgs = append(viewArgs, "--json", "number,baseRefName,headRefName,headRepository,headRepositoryOwner,isCrossRepository,url")
	viewJSON, err := env.Runner.Run(ctx, "gh", viewArgs...)
	if err != nil {
		if ctx.Err() != nil {
			return cannotVerify("PR lookup timed out")
		}
		return cannotVerify("could not resolve the pull request or repository")
	}
	if ctx.Err() != nil {
		return cannotVerify("PR lookup timed out")
	}
	var pr struct {
		Number              int    `json:"number"`
		BaseRefName         string `json:"baseRefName"`
		HeadRefName         string `json:"headRefName"`
		URL                 string `json:"url"`
		IsCrossRepository   bool   `json:"isCrossRepository"`
		HeadRepositoryOwner *struct {
			Login string `json:"login"`
		} `json:"headRepositoryOwner"`
		HeadRepository *struct {
			NameWithOwner string `json:"nameWithOwner"`
		} `json:"headRepository"`
	}
	if err := json.Unmarshal(viewJSON, &pr); err != nil || pr.Number < 1 || pr.BaseRefName == "" || pr.HeadRefName == "" {
		return cannotVerify("PR details were missing or invalid")
	}
	u, err := url.Parse(pr.URL)
	if err != nil || u.Hostname() == "" {
		return cannotVerify("the base repository could not be resolved")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	pullAt := -1
	for i, part := range parts {
		if part == "pull" && i >= 2 && i+1 < len(parts) {
			pullAt = i
			break
		}
	}
	if pullAt < 0 {
		return cannotVerify("the base repository could not be resolved")
	}
	baseRepo := parts[pullAt-2] + "/" + parts[pullAt-1]
	head := url.PathEscape(pr.HeadRefName)
	if pr.IsCrossRepository {
		if pr.HeadRepositoryOwner == nil || pr.HeadRepositoryOwner.Login == "" || pr.HeadRepository == nil || pr.HeadRepository.NameWithOwner == "" {
			return cannotVerify("the PR head repository could not be resolved")
		}
		head = pr.HeadRepositoryOwner.Login + ":" + head
	}
	endpoint := "repos/" + baseRepo + "/compare/" + url.PathEscape(pr.BaseRefName) + "..." + head
	comparisonJSON, err := env.Runner.Run(ctx, "gh", "api", endpoint, "--hostname", u.Hostname())
	if err != nil {
		if ctx.Err() != nil {
			return cannotVerify("GitHub compare request timed out")
		}
		return cannotVerify("GitHub compare request failed")
	}
	if ctx.Err() != nil {
		return cannotVerify("GitHub compare request timed out")
	}
	var comparison struct {
		BehindBy *int `json:"behind_by"`
	}
	if err := json.Unmarshal(comparisonJSON, &comparison); err != nil || comparison.BehindBy == nil || *comparison.BehindBy < 0 {
		return cannotVerify("GitHub compare response was missing behind_by")
	}
	if *comparison.BehindBy == 0 {
		return nil
	}
	behind := *comparison.BehindBy
	unit := "commits"
	if behind == 1 {
		unit = "commit"
	}
	msg := fmt.Sprintf("gh pr merge #%d refused: PR is %d %s behind base branch %q", pr.Number, behind, unit, pr.BaseRefName)
	return mergeRefusal(msg, "Update the branch, re-run checks, and obtain a review on the new HEAD before merging.")
}

func verifyPublicPRBodyDraft(ctx context.Context, env Env, cfg config.Config, cmdText, cwd string) *failure {
	if env.Runner == nil {
		return nil
	}
	remoteURL := ""
	if out, err := env.Runner.Run(ctx, "git", prePushGitArgs(cwd, "remote", "get-url", "origin")...); err == nil {
		remoteURL = strings.TrimSpace(string(out))
	}
	if !review.IsPublicRepo(remoteURL, cfg.Review.PublicRepoRules, cfg.Review.PrivateRepoRules) {
		return nil
	}
	d, f := loadDeployment(env)
	if f != nil {
		return f
	}
	headSHA := resolveGitHead(ctx, env.Runner, cwd)
	commonDir, err := review.ResolveGitCommonDir(ctx, env.Runner, cwd)
	if err != nil || headSHA == "" || commonDir == "" {
		return &failure{
			code: store.CodeReviewRequired, scope: "gate", exit: ExitRefused,
			message: "gh pr create on public repo refused: cannot resolve git repository HEAD/common-dir to verify reviewed PR body draft",
			next:    "Run 'herdarchy review --pr-body <draft-file>' inside the repository before creating the PR.",
		}
	}
	rev, _, revFail := verifyAcceptedReviewOrRangeDiff(ctx, env, d, commonDir, cwd, "", "", headSHA)
	if revFail != nil {
		return revFail
	}
	if rev.PRBodyHash == "" {
		return &failure{
			code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused,
			message: "gh pr create on public repo refused: latest ACCEPT review did not inspect a PR body draft (--pr-body)",
			next:    "Run 'herdarchy review --pr-body <draft-file>' and pass that exact file via 'gh pr create --body-file <draft-file>'.",
		}
	}
	bodyText, found, readErr := extractPRBodyOnly(cmdText, cwd)
	if readErr != nil {
		return &failure{
			code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused,
			message: fmt.Sprintf("cannot verify reviewed PR body draft: %v", readErr),
			next:    "Pass the reviewed --body-file or re-run 'herdarchy review --pr-body <file>'.",
		}
	}
	if !found || review.HashText(bodyText) != rev.PRBodyHash {
		return &failure{
			code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused,
			message: "gh pr create refused: PR body does not match the pr_body_hash reviewed in the latest ACCEPT",
			next:    "Pass the exact reviewed draft via --body-file, or re-run 'herdarchy review --pr-body <file>'.",
		}
	}
	return nil
}

var (
	reBodyOnlyDouble = regexp.MustCompile(`(?:--body|-b)(?:\s+|=)"((?:[^"\\]|\\.)*)"`)
	reBodyOnlySingle = regexp.MustCompile(`(?:--body|-b)(?:\s+|=)'([^']*)'`)
)

func extractPRBodyOnly(cmd, cwd string) (string, bool, error) {
	if m := reBodyFile.FindStringSubmatch(cmd); len(m) >= 4 {
		p := m[1]
		if p == "" {
			p = m[2]
		}
		if p == "" {
			p = m[3]
		}
		if p != "" && p != "-" {
			if cwd != "" && !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			raw, err := os.ReadFile(p)
			if err != nil {
				return "", false, err
			}
			return string(raw), true, nil
		}
	}
	if m := reBodyOnlyDouble.FindStringSubmatch(cmd); len(m) >= 2 {
		return strings.ReplaceAll(m[1], `\"`, `"`), true, nil
	}
	if m := reBodyOnlySingle.FindStringSubmatch(cmd); len(m) >= 2 {
		return m[1], true, nil
	}
	return "", false, nil
}

var (
	reFlagDoubleQuoted = regexp.MustCompile(`(?:--body|-b|--title|-t|--notes|-[A-Za-z]*m|--message)(?:\s+|=)"((?:[^"\\]|\\.)*)"`)
	reFlagSingleQuoted = regexp.MustCompile(`(?:--body|-b|--title|-t|--notes|-[A-Za-z]*m|--message)(?:\s+|=)'([^']*)'`)
	reBodyFile         = regexp.MustCompile(`(?:--body-file|--notes-file|--file|-F)(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))`)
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
