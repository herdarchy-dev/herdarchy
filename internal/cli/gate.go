package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/config"
	gatecore "github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/lint"
	"github.com/herdarchy-dev/herdarchy/internal/policy"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/vcs"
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
		Short: "Enforce orchestration, approval, and outbound lint rules on a shell command",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runGateBash(cmd.Context(), env, commandStr, cwd, approvalKey, denylist, host, asJSON))
		},
	}
	cmd.Flags().StringVar(&commandStr, "command", "", "shell command to inspect (if omitted, reads PreToolUse JSON from stdin)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory for git and pull-request checks")
	cmd.Flags().StringVar(&approvalKey, "approval-key", "", "explicit decision key to verify on approval-gated commands")
	cmd.Flags().StringVar(&denylist, "denylist", "", "override configured [lint].denylist_file path")
	cmd.Flags().StringVar(&host, "host", "", "agent host PreToolUse format: claude, codex, or agy")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type preToolUsePayload struct {
	ToolName  string `json:"tool_name"`
	ToolInput struct {
		Command         string `json:"command"`
		CommandLine     string `json:"CommandLine"`
		Cwd             string `json:"Cwd"`
		CwdLower        string `json:"cwd"`
		RunInBackground bool   `json:"run_in_background"`
	} `json:"tool_input"`
	// Antigravity camelCase PreToolUse fields.
	ToolCall struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
	ToolInputCamel struct {
		Command         string `json:"command"`
		CommandLine     string `json:"CommandLine"`
		Cwd             string `json:"Cwd"`
		CwdLower        string `json:"cwd"`
		RunInBackground bool   `json:"run_in_background"`
	} `json:"toolInput"`
	Cwd           string `json:"cwd"`
	WorkspacePath string `json:"workspacePath"`
}

func extractPreToolUseCommandAndCwd(p preToolUsePayload) (cmd, cwd string, runInBackground bool) {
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
	for _, v := range []string{
		payloadArgString(p.ToolCall.Args, "Cwd", "cwd"),
		p.ToolInputCamel.Cwd,
		p.ToolInputCamel.CwdLower,
		p.ToolInput.Cwd,
		p.ToolInput.CwdLower,
	} {
		if strings.TrimSpace(v) != "" {
			cwd = v
			break
		}
	}
	if cwd == "" {
		if strings.TrimSpace(p.Cwd) != "" {
			cwd = p.Cwd
		} else if strings.TrimSpace(p.WorkspacePath) != "" {
			cwd = p.WorkspacePath
		}
	}
	runInBackground = p.ToolInput.RunInBackground || p.ToolInputCamel.RunInBackground || p.ToolCall.Args["run_in_background"] == true
	return cmd, cwd, runInBackground
}

func payloadArgString(args map[string]any, keys ...string) string {
	for _, key := range keys {
		if v, ok := args[key].(string); ok && strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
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
	reHerdarchyXDG          = regexp.MustCompile(`\bXDG_(?:CONFIG|STATE)_HOME=(?:"[^"]*"|'[^']*'|[^\s;&|)]*)(?:\s+|;\s*)(?:command\s+)?["']?(?:[^\s;&|]*/)?herdarchy["']?(?:\s|$|[;&|)])`)
	reHerdrAgentStart       = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*herdr\s+agent\s+start\b`)
	reHerdrTabCreate        = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*herdr\s+tab\s+create\b`)
	reHerdrTabRename        = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*(?:\S*/)?herdr\s+tab\s+(?:rename|set-title)\b`)
	reHerdrWorkspaceCreate  = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*herdr\s+workspace\s+create\b`)
	reHerdrWorkspaceRename  = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*(?:\S*/)?herdr\s+workspace\s+rename\b`)
	reHerdrPaneMoveWS       = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*(?:\S*/)?herdr\s+pane\s+move\b[^;&|\n]*\s--(?:workspace(?:=|\s)|new-workspace(?:\s|$|[;&|]))`)
	reHerdrAgentRename      = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*herdr\s+agent\s+rename\b`)
	reGitWorktreeAdd        = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*git(?:\s+-C(?:\s+|=)(?:"[^"]+"|'[^']+'|\S+))?\s+worktree\s+add\b`)
	reGHPRMerge             = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*gh\s+pr\s+merge\b`)
	reGHPRMergeCommand      = regexp.MustCompile(`\bgh\s+pr\s+merge\b`)
	reGHPRCreate            = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*gh\s+pr\s+create\b`)
	reGHPrIssueWrite        = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*(?:\S*/)?gh\s+(?:(?:--repo|-R|--hostname)(?:\s+\S+|=\S+)\s+)*(?:pr|issue)\s+(?:(?:--repo|-R|--hostname)(?:\s+\S+|=\S+)\s+)*(?:create|edit|comment)\b`)
	reChezmoiApply          = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*chezmoi\b[^;&|\n]*\bapply\b`)
	reOutboundWrite         = regexp.MustCompile(`(^|[;&|\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*(?:gh\s+pr\s+(?:create|edit|comment|review)|gh\s+issue\s+(?:create|edit|comment)|gh\s+release\s+(?:create|edit)|git(?:\s+-C(?:\s+|=)(?:"[^"]+"|'[^']+'|\S+))?\s+commit)\b`)
	reGitDashC              = regexp.MustCompile(`\bgit\s+-C(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))\s+([A-Za-z0-9_-]+)\b`)
	reChezmoiSourceDir      = regexp.MustCompile(`\bchezmoi\b[^;&|\n]*(?:--source|-S)(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))`)
	reHookBypassNoVer       = regexp.MustCompile(`\bgit\b[^;&|\n]*\b(?:commit|push)\b[^;&|\n]*--no-verify\b`)
	reHookBypassShortN      = regexp.MustCompile(`\bgit\b[^;&|\n]*\bcommit\b[^;&|\n]*(?:[\s']-[` + gatecore.CommitBoolShortFlags + `]*n[A-Za-z]*(?:$|[\s'=;|&)}` + "`" + `])|"-[` + gatecore.CommitBoolShortFlags + `]*n[A-Za-z]*")`)
	reHookBypassAliasN      = regexp.MustCompile(`\bgit\b[^;&|\n]*\b(?i:alias)\.[^\s=;&|\n]+(?:=|\s+["'])[^\n]*\bcommit\b[^;&|\n]*[\s'"]-[` + gatecore.CommitBoolShortFlags + `]*n`)
	reHookBypassNoVerPrefix = regexp.MustCompile(`\bgit\b[^\n;|&]*?[\s'"]--no-v(?:e(?:r(?:i(?:f(?:y)?)?)?)?)?(?:$|[\s'"=;|&)}` + "`" + `])`)
	reHookBypassCfgPath     = regexp.MustCompile(`(?i)(?:-c\s*["']?core\.hooksPath\s*=|\bgit\b[^;&|\n]*\bconfig\b[^;&|\n]*\bcore\.hooksPath\b|GIT_CONFIG_PARAMETERS\s*=[^;&|\n]*hooksPath|GIT_CONFIG_KEY_\d+\s*=\s*["']?core\.hooksPath|GIT_CONFIG_GLOBAL\s*=|\bHUSKY\s*=\s*0\b)`)
	reHookBypassHookCfg     = regexp.MustCompile(`(?i)\bgit\b[^\n;|&]*(?:(?:(?:-c[ \t]+|--config-env(?:=|[ \t]+))["']?(?:core\.hooksPath|hook\.[^\s"'=]+)|-c["']?(?:core\.hooksPath|hook\.[^\s"'=]+=))|\bconfig\b[^\n;|&]*(?:\bhook\.[^\s"'=]+|[\s'"](?:--ed(?:i(?:t)?)?|-e|edit)(?:$|[\s'";|&)}` + "`" + `])))`)
	reGitGrepExecOpt        = regexp.MustCompile(`\bgit\b[^\n;|&]*\bgrep\b[^\n;|&]*(?:[\s'"]-[A-Za-z0-9]*O|[\s'"]--(?:op|textc))`)
	reHookBypassMention     = regexp.MustCompile(`(?i)(?:core\.hooksPath|\bhook\.[^\s"'=]+|--no-v(?:e(?:r(?:i(?:f(?:y)?)?)?)?)?)`)
	reHookBypassSkipEnv     = regexp.MustCompile(`(?:^|[\s;|&({` + "`" + `'"])(?:PREK_SKIP\+?=|(?:export|declare|typeset)\b[^\n;|&]*\sSKIP(?:$|[\s+=;|&)}` + "`" + `'"])|SKIP\+?=\S*[^\n;|&]*\b(?:git|prek|pre-commit)\b|GIT_CONFIG(?:_[A-Z0-9_]+)?\+?=)`)
	reHookBypassEnvU        = regexp.MustCompile(`(?:\benv\b[^;&|\n]*(?:-u|--unset)(?:\s+|=)|\bunset\s+[^;&|\n]*)(?:HERDR_PANE_ID|CLAUDECODE|CODEX_THREAD_ID|CODEX_CI|CODEX_SANDBOX|ANTIGRAVITY_CLI|ANTIGRAVITY_AGENT|HERDARCHY_ENFORCE_PRE_PUSH)\b`)
	reMatchHeadCommit       = regexp.MustCompile(`--match-head-commit(?:\s+|=)(?:"([^"]+)"|'([^']+)'|(\S+))`)
	reGHPRMergeNumber       = regexp.MustCompile(`(?i)\bgh\s+pr\s+merge\s+["']?([0-9]+)["']?(?:\s|$)`)
	reGHPRMergeRepo         = regexp.MustCompile(`(?:--repo|-R)(?:\s+|=)(?:"([^"]+)"|'([^']+)'|([^\s;&|]+))`)
	reCmdSplit              = regexp.MustCompile(`&&|\|\||[;\n|]`)
)

func runGateBash(ctx context.Context, env Env, commandStr, cwd, approvalKey, denylistOverride, host string, asJSON bool) int {
	r := reply{command: "gate bash", outcome: OutcomeError}
	runInBackground := false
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
			extractedCmd, extractedCwd, extractedBackground := extractPreToolUseCommandAndCwd(payload)
			if extractedCmd != "" {
				commandStr = extractedCmd
			}
			if cwd == "" && extractedCwd != "" {
				cwd = extractedCwd
			}
			runInBackground = extractedBackground
		}
	}
	cmdText := strings.TrimSpace(commandStr)
	if cmdText == "" {
		r.outcome = OutcomeOK
		r.data = map[string]any{"decision": "allow"}
		return finish()
	}

	// The regex rules decide; a refusal is lifted only for one allowlisted command whose match is inert data.
	normCmd := gatecore.ReLineContinuation.ReplaceAllString(cmdText, "")
	refuses := func(re *regexp.Regexp) bool { return re.MatchString(cmdText) && !gatecore.LiftsRefusal(cmdText, re) }
	refusesNorm := func(re *regexp.Regexp) bool { return re.MatchString(normCmd) && !gatecore.LiftsRefusal(cmdText, re) }

	// Load config strictly so malformed config files never fail open.
	cfg, cf := loadGateConfig(env)
	if cf != nil {
		r.failure = cf
		return finish()
	}
	if gatecore.RefusesLongForegroundSleep(cmdText, runInBackground) {
		capability, identityErr := gateBashCallerTier(ctx, env)
		if identityErr != nil {
			r.failure = callerIdentityFailure(identityErr)
			return finish()
		}
		if capability == actor.GateMeta || capability == actor.GateLead {
			msg := "foreground sleep waits totaling at least 60 seconds are refused for Lead and Meta roles"
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Wait for the next Herdarchy notification or schedule a timer instead of keeping a foreground sleep running."}
			return finish()
		}
	}
	if gatecore.RefusesGitWorktreeRemove(cmdText, env.Getenv("HOME")) {
		msg := "raw 'git worktree remove' requires an existing absolute target outside Herdr-managed worktree roots"
		record(false, msg)
		r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
			next: "Pass an existing absolute path for an unmanaged worktree. Use 'herdarchy worker collect' or 'herdarchy cleanup --apply' to clean up managed worktrees and their workspace state."}
		return finish()
	}

	// 1. Refuse direct `herdr agent start` or `git worktree add` unless invoked internally by herdarchy.
	if env.Getenv("HERDARCHY_INTERNAL") != "1" {
		if refusesNorm(reHerdarchyXDG) {
			msg := "overriding XDG_CONFIG_HOME or XDG_STATE_HOME for herdarchy is refused"
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Run herdarchy with the configured policy and state directories."}
			return finish()
		}
		if refuses(reHerdrAgentStart) {
			msg := "direct 'herdr agent start' is refused; spawn workers through 'herdarchy worker spawn' so hierarchy, worktree, and model/effort policies are enforced"
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Use 'herdarchy worker spawn NAME --as worker --kind claude|codex|agy [--implementation --repo PATH --branch BRANCH]'."}
			return finish()
		}
		if gatecore.RefusesHerdrPaneRunAgent(cmdText) {
			msg := "direct agent CLI launch via 'herdr pane run' is refused"
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Use 'herdarchy worker spawn' for workers and leads, or 'herdarchy review' for isolated read-only reviews."}
			return finish()
		}
		if refuses(reGitWorktreeAdd) {
			msg := "direct 'git worktree add' is refused; use 'herdarchy worker spawn --implementation --repo PATH --branch BRANCH' so herdr manages the worktree lifecycle"
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Use 'herdarchy worker spawn --implementation --repo PATH --branch BRANCH'.\n" +
					"To compare with origin/main, read it in place: 'git diff origin/main...HEAD' or 'git show origin/main:<path>'.\n" +
					"To run the old code, use 'git switch --detach origin/main' inside your own clean worktree, then switch back."}
			return finish()
		}
		if refuses(reHerdrTabRename) {
			msg := "manual 'herdr tab rename' or 'herdr tab set-title' is refused; managed tab title hooks handle tab labels"
			record(false, msg)
			r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
				next: "Let the tab title hook update the tab label instead of renaming it manually."}
			return finish()
		}
		if strings.EqualFold(strings.TrimSpace(cfg.Hierarchy.Mode), policy.ModeEnforce) {
			if refuses(reHerdrTabCreate) {
				msg := "direct 'herdr tab create' is refused when [hierarchy] mode = enforce; use 'herdarchy worker spawn' for agents or 'herdarchy tab create' for non-agent shell tabs"
				record(false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Use 'herdarchy worker spawn' to open a managed agent tab, or 'herdarchy tab create' for a non-agent shell tab."}
				return finish()
			}
			if refuses(reHerdrWorkspaceCreate) {
				msg := "direct 'herdr workspace create' is refused when [hierarchy] mode = enforce; create workspaces through 'herdarchy worker spawn' so placement and naming policies are enforced"
				record(false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Use 'herdarchy worker spawn' to open a managed workspace."}
				return finish()
			}
			if refuses(reHerdrWorkspaceRename) {
				msg := "direct 'herdr workspace rename' is refused when [hierarchy] mode = enforce; rename roles through 'herdarchy role rename' or open worktrees through 'herdarchy worker spawn' so workspace labels stay in sync with tracked role names"
				record(false, msg)
				r.failure = &failure{
					code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Use 'herdarchy role rename OLD NEW' to rename a role and its dedicated workspace, or 'herdarchy worker spawn' to create a managed worktree workspace.",
				}
				return finish()
			}
			if refusesNorm(reHerdrPaneMoveWS) {
				msg := "direct 'herdr pane move --workspace/--new-workspace' is refused when [hierarchy] mode = enforce; move roles through 'herdarchy role move' so workspace/tab placement stays in sync with SQLite roles"
				record(false, msg)
				r.failure = &failure{
					code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Use 'herdarchy role move ROLE --workspace WS_ID' to move a tracked role across workspaces.",
				}
				return finish()
			}
			if refuses(reHerdrAgentRename) {
				msg := "direct 'herdr agent rename' is refused when [hierarchy] mode = enforce; rename roles through 'herdarchy role rename' so SQLite roles and herdr stay in sync"
				record(false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Use 'herdarchy role rename OLD NEW' to rename a role atomically."}
				return finish()
			}
			if sub, ok := gatecore.RefusesLeadGitWrite(cmdText); ok {
				capability, identityErr := gateBashCallerTier(ctx, env)
				if identityErr != nil {
					r.failure = callerIdentityFailure(identityErr)
					return finish()
				}
				if capability == actor.GateLead {
					msg := fmt.Sprintf("direct 'git %s' is refused for Lead roles when [hierarchy] mode = enforce; implementation Workers commit and push", sub)
					record(false, msg)
					r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
						next: "Use 'herdarchy worker spawn --implementation --repo PATH --branch BRANCH' to give the change to a Worker."}
					return finish()
				}
			}
		}
	}

	// 1b. Refuse git hook bypasses (--no-verify/prefix, -n/-anm, core.hooksPath or hook.* overrides, git config --edit, GIT_CONFIG_*, SKIP/PREK_SKIP, HUSKY=0, env -u/unset of agent vars).
	if reHookBypassNoVer.MatchString(normCmd) ||
		refusesNorm(reHookBypassShortN) ||
		refusesNorm(reHookBypassAliasN) ||
		gatecore.HasGitHookSkipAST(cmdText) ||
		refusesNorm(reHookBypassNoVerPrefix) ||
		(refusesNorm(reHookBypassCfgPath) && !gatecore.HooksPathReadOnly(commandStr)) ||
		(refusesNorm(reHookBypassHookCfg) && !gatecore.HooksPathReadOnly(commandStr)) ||
		(reGitGrepExecOpt.MatchString(normCmd) && reHookBypassMention.MatchString(normCmd)) ||
		refusesNorm(reHookBypassSkipEnv) ||
		reHookBypassEnvU.MatchString(normCmd) {
		msg := "git hook or pre-push bypass (--no-verify / core.hooksPath / hook.* / git config --edit / GIT_CONFIG_* / SKIP / PREK_SKIP / HUSKY=0 / agent-env unset) is refused"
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
		op          string
		dir         string
		command     string
		approvalKey string
	}
	var gatedOps []gatedOp
	var autoMergeAudits []string
	localCommandText := gatecore.MaskSSHRemoteCommandArgs(cmdText)
	if refuses(reGHPRMerge) {
		effectiveDir := gatecore.LeadingCdCwd(cmdText, cwd)
		for _, seg := range reCmdSplit.Split(cmdText, -1) {
			if !reGHPRMerge.MatchString(seg) {
				continue
			}
			gatedOps = append(gatedOps, gatedOp{op: "merge", dir: effectiveDir, command: seg})
		}
	}
	if reChezmoiApply.MatchString(localCommandText) {
		gatedOps = append(gatedOps, gatedOp{
			op:  "apply",
			dir: extractChezmoiSourceDir(localCommandText, cwd, cfg.Gate.ChezmoiSources, env.Getenv("HOME")),
		})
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
				where := "the current directory"
				if gop.dir != "" {
					where = gop.dir
				}
				err := &store.Error{
					Code: store.CodeApprovalStaleHead,
					Err:  fmt.Errorf("%s approval needs the HEAD of a git checkout, but HEAD could not be resolved in %s", gop.op, where),
					Next: "Run the command from the repository, or pass --cwd <repo>.",
				}
				record(false, err.Error())
				r.failure = storeFailure(err)
				return finish()
			}
			if gop.op == "merge" {
				key, err := mergeApprovalKey(ctx, env.Runner, gop.command, gop.dir)
				if err != nil {
					msg := fmt.Sprintf("gh pr merge refused: cannot determine approval key: %v", err)
					record(false, msg)
					r.failure = &failure{code: store.CodeApprovalRequired, scope: "gate", exit: ExitRefused, message: msg,
						next: "Pass a PR number and use a git repository with an origin remote, or pass --repo OWNER/REPO."}
					return finish()
				}
				gop.approvalKey = key
			}
			var autoMeta mergePRMetadata
			autoMetaFound := false
			autoMetaFailure := "PR number cannot be determined"
			// For `gh pr merge`, require EVERY `gh pr merge` segment in cmdText to carry
			// `--match-head-commit <HEAD_SHA>` to prevent remote TOCTOU and chained bypasses.
			if gop.op == "merge" {
				var reviewBranches []string
				for _, seg := range reCmdSplit.Split(cmdText, -1) {
					if !reGHPRMerge.MatchString(seg) {
						continue
					}
					matchedSHA := extractMatchHeadCommit(seg)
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
					branchOverride := ""
					prRef := extractGHPRMergeRef(seg)
					currentSegment := strings.TrimSpace(seg) == strings.TrimSpace(gop.command)
					if prRef != "" {
						segmentKey, err := mergeApprovalKey(ctx, env.Runner, seg, gop.dir)
						if err != nil {
							msg := fmt.Sprintf("gh pr merge refused: cannot determine approval key: %v", err)
							record(false, msg)
							r.failure = &failure{code: store.CodeApprovalRequired, scope: "gate", exit: ExitRefused, message: msg,
								next: "Pass a PR number and use a git repository with an origin remote, or pass --repo OWNER/REPO."}
							return finish()
						}
						repoRef, _, _ := strings.Cut(segmentKey, ":pr-")
						meta, err := fetchMergePRMetadata(ctx, env.Runner, gop.dir, prRef, repoRef)
						if err != nil {
							if currentSegment {
								autoMetaFailure = "live PR metadata is unavailable: " + err.Error()
							}
						} else {
							if meta.HeadRefOid != headSHA {
								msg := fmt.Sprintf("gh pr merge refused: PR headRefOid %q does not match current HEAD %s", meta.HeadRefOid, headSHA)
								record(false, msg)
								r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
									next: "Check out the exact PR head commit before merging."}
								return finish()
							}
							branchOverride = meta.HeadRefName
							if currentSegment {
								autoMeta, autoMetaFound = meta, true
								autoMetaFailure = ""
							}
						}
					}
					reviewBranches = append(reviewBranches, branchOverride)
				}
				if len(reviewBranches) == 0 {
					reviewBranches = []string{""}
				}
				// Verify latest ACCEPT independent review (or range-diff carry-over) for HEAD.
				commonDir, _ := review.ResolveGitCommonDir(ctx, env.Runner, gop.dir)
				if commonDir != "" {
					for _, branchOverride := range reviewBranches {
						if _, _, err := gatecore.VerifyAcceptedReviewOrRangeDiff(ctx, env.Runner, d.root, d.seed(), commonDir, gop.dir, branchOverride, "", headSHA, env.Getenv("HERDR_PANE_ID"), d.cfg.Review.RequireDifferentFamily); err != nil {
							record(false, err.Error())
							r.failure = reviewGateFailure(err)
							return finish()
						}
					}
				} else if d.cfg.Review.RequireDifferentFamily {
					err := gatecore.ReviewFamilyUnavailableError("cannot resolve the Git common directory")
					record(false, err.Error())
					r.failure = reviewGateFailure(err)
					return finish()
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
			autoMergeAudit := ""
			if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
				if _, err := s.Enrollment(d.seed()); err != nil {
					return err
				}
				key := strings.TrimSpace(approvalKey)
				if gop.op == "merge" {
					key = gop.approvalKey
				}
				_, checkErr = gatecore.CheckOperationApproval(s, key, approvalKey, gop.op, headSHA, gop.op == "merge")
				if checkErr != nil && gop.op == "merge" &&
					(strings.TrimSpace(approvalKey) == "" || strings.TrimSpace(approvalKey) == gop.approvalKey) {
					var se *store.Error
					if errors.As(checkErr, &se) && (se.Code == store.CodeApprovalRequired || se.Code == store.CodeApprovalStaleHead) {
						rec, found, err := s.GetDecision(gop.approvalKey)
						if err != nil {
							return err
						}
						answered := found && rec.Kind == store.DecisionApproval && rec.Status == store.DecisionAnswered && rec.HeadSHA == headSHA
						if answered {
							checkErr = &store.Error{Code: se.Code, Err: fmt.Errorf("%s; auto-merge will not override an answered decision for this HEAD", checkErr), Next: se.Next}
						} else {
							repo, _, _ := strings.Cut(gop.approvalKey, ":pr-")
							var reason string
							autoMergeAudit, reason = autoMergeDecision(s, cfg.Gate.AutoMerge, repo, extractGHPRMergeRef(gop.command), headSHA, autoMeta, autoMetaFound)
							if autoMergeAudit == "" {
								if reason == "live PR metadata is unavailable" && !autoMetaFound && autoMetaFailure != "" {
									reason = autoMetaFailure
								}
								checkErr = &store.Error{Code: se.Code, Err: fmt.Errorf("%s; auto-merge not applied: %s", checkErr, reason), Next: se.Next}
							} else {
								checkErr = nil
							}
						}
					}
				}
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
			if autoMergeAudit != "" {
				autoMergeAudits = append(autoMergeAudits, autoMergeAudit)
			}
		}
	}

	// 3. Outbound text lint on `gh pr/issue/release` writes and `git commit`,
	//    followed by PR-body draft hash verification on public `gh pr create`.
	effectiveDir := gatecore.LeadingCdCwd(cmdText, cwd)
	if reOutboundWrite.MatchString(cmdText) {
		denylist := strings.TrimSpace(denylistOverride)
		if denylist == "" {
			denylist = strings.TrimSpace(cfg.Lint.DenylistFile)
		}
		outboundDir := extractGitDir(cmdText, "commit", effectiveDir)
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
	if refuses(reGHPrIssueWrite) {
		for _, body := range extractInlineGHBodyValues(cmdText) {
			if strings.Contains(body, `\n`) {
				msg := "inline --body/-b containing literal '\\n' is refused; write Markdown to a file and pass --body-file"
				record(false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Write the Markdown text to a temp file and pass --body-file."}
				return finish()
			}
			if strings.Contains(body, "/Users/") || strings.Contains(body, "/home/") {
				msg := "inline --body/-b containing local absolute paths (/Users/ or /home/) is refused; use repository-relative paths"
				record(false, msg)
				r.failure = &failure{code: store.CodePolicyRefused, scope: "gate", exit: ExitRefused, message: msg,
					next: "Replace local absolute paths with repository-relative paths."}
				return finish()
			}
		}
	}
	if refuses(reGHPRCreate) {
		if pf := verifyPublicPRBodyDraft(ctx, env, cfg, cmdText, effectiveDir); pf != nil {
			record(false, pf.message)
			r.failure = pf
			return finish()
		}
	}

	for _, detail := range autoMergeAudits {
		recordGateEventBestEffort(ctx, env, "auto_merge", true, detail)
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

func extractGHPRMergeRef(segment string) string {
	command := reGHPRMergeCommand.FindStringIndex(segment)
	if command == nil {
		return ""
	}
	args := strings.Fields(segment[command[1]:])
	valueFlags := map[string]bool{
		"--body": true, "--body-file": true, "--match-head-commit": true,
		"--repo": true, "--subject": true,
	}
	for i := 0; i < len(args); i++ {
		arg := strings.Trim(args[i], `"'`)
		if !strings.HasPrefix(arg, "-") {
			return arg
		}
		if valueFlags[strings.SplitN(arg, "=", 2)[0]] && !strings.Contains(arg, "=") {
			i++
		}
	}
	return ""
}

type mergePRMetadata struct {
	HeadRefName  string `json:"headRefName"`
	HeadRefOid   string `json:"headRefOid"`
	URL          string `json:"url"`
	Additions    *int64 `json:"additions"`
	Deletions    *int64 `json:"deletions"`
	ChangedFiles *int   `json:"changedFiles"`
	Files        []struct {
		Path string `json:"path"`
	} `json:"files"`
}

func fetchMergePRMetadata(ctx context.Context, runner command.Runner, cwd, prRef, repo string) (mergePRMetadata, error) {
	fields := "additions,changedFiles,deletions,files,headRefName,headRefOid,url"
	out, err := vcs.PRView(ctx, runner, cwd, prRef, repo, fields)
	if err != nil {
		return mergePRMetadata{}, fmt.Errorf("gh pr view %s failed: %w", prRef, err)
	}
	var meta mergePRMetadata
	if err := json.Unmarshal(out, &meta); err != nil {
		return mergePRMetadata{}, fmt.Errorf("parse gh pr view JSON: %w", err)
	}
	return meta, nil
}

func autoMergeDecision(s *store.Snapshot, policy config.AutoMergeGate, repo, pr, head string, meta mergePRMetadata, metadataFound bool) (string, string) {
	_, repo = review.NormalizeRepoRef(repo)
	listed := false
	for _, candidate := range policy.Repos {
		if _, candidate = review.NormalizeRepoRef(candidate); candidate == repo {
			listed = true
			break
		}
	}
	if !listed {
		return "", "repository is not listed in gate.auto_merge.repos"
	}
	if !metadataFound {
		return "", "live PR metadata is unavailable"
	}
	if meta.HeadRefOid != head || meta.URL == "" || meta.Additions == nil || meta.Deletions == nil || meta.ChangedFiles == nil {
		return "", "live PR metadata is incomplete or does not match HEAD"
	}
	if *meta.Additions < 0 || *meta.Deletions < 0 || *meta.Additions > int64(^uint64(0)>>1)-*meta.Deletions {
		return "", "changed-line count is invalid"
	}
	changedLines := *meta.Additions + *meta.Deletions
	if *meta.ChangedFiles <= 0 || len(meta.Files) != *meta.ChangedFiles {
		return "", "changed-file list is incomplete"
	}
	if policy.MaxChangedLines > 0 && changedLines > int64(policy.MaxChangedLines) {
		return "", fmt.Sprintf("changed lines %d exceed max_changed_lines %d", changedLines, policy.MaxChangedLines)
	}
	docsOnly := true
	for _, file := range meta.Files {
		denied, err := policy.DeniesPath(file.Path)
		if err != nil {
			return "", fmt.Sprintf("cannot determine policy for changed path: %v", err)
		}
		if denied {
			return "", fmt.Sprintf("changed path %q matches gate.auto_merge.deny_paths", file.Path)
		}
		lower := strings.ToLower(file.Path)
		if !(strings.HasPrefix(lower, "docs/") || strings.HasPrefix(lower, "site/") || strings.HasSuffix(lower, ".md")) {
			docsOnly = false
		}
	}
	requireRun := policy.RequireLiveEvidenceForCode == nil || *policy.RequireLiveEvidenceForCode
	if !docsOnly && requireRun {
		ok, err := s.HasPassingEvidence(store.EvidenceRun, head)
		if err != nil {
			return "", fmt.Sprintf("cannot query run evidence: %v", err)
		}
		if !ok {
			return "", "no passing run evidence exists for this HEAD"
		}
	}
	ok, _, err := s.HasFreshPREvidence(meta.URL, head)
	if err != nil {
		return "", fmt.Sprintf("cannot query PR evidence: %v", err)
	}
	if !ok {
		return "", "no fresh passing PR evidence exists for this PR and HEAD"
	}
	checks := "pr_evidence,review,files,paths,line_limit"
	if !docsOnly && requireRun {
		checks += ",run_evidence"
	}
	return fmt.Sprintf("auto_merge repo=%s pr=%s head=%s lines=%d conditions=%s", repo, pr, head, changedLines, checks), ""
}

func gateBashCallerTier(ctx context.Context, env Env) (actor.GateBash, error) {
	d, f := loadDeployment(env)
	if f != nil {
		return actor.GateStandard, nil
	}
	resolved, err := resolveCallerActorByPane(ctx, env, d)
	if err != nil {
		return actor.GateStandard, err
	}
	return actor.CapabilitiesOf(resolved.Kind).GateBash, nil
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

func extractChezmoiSourceDir(cmdText, cwd string, sources map[string]string, home string) string {
	if m := reChezmoiSourceDir.FindStringSubmatch(cmdText); len(m) >= 4 {
		source := m[1]
		if source == "" {
			source = m[2]
		}
		if source == "" {
			source = m[3]
		}
		if source != "" {
			if !strings.ContainsAny(source, `/\\`) {
				if dir, ok := sources[source]; ok {
					if home != "" {
						if dir == "~" {
							dir = home
						} else if strings.HasPrefix(dir, "~/") || strings.HasPrefix(dir, `~\`) {
							dir = filepath.Join(home, dir[2:])
						}
					}
					if cwd != "" && !filepath.IsAbs(dir) {
						return filepath.Join(cwd, dir)
					}
					return dir
				}
			}
			if cwd != "" && !filepath.IsAbs(source) {
				return filepath.Join(cwd, source)
			}
			return source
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
	limit := 200
	if enforcer == "auto_merge" {
		limit = 512
	}
	if r := []rune(detail); len(r) > limit {
		detail = string(r[:limit])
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

func extractMatchHeadCommit(cmd string) string {
	if sha, ok := gatecore.MatchHeadArg(cmd); ok {
		return sha
	}
	m := reMatchHeadCommit.FindStringSubmatch(cmd)
	if len(m) < 4 {
		return ""
	}
	for _, g := range m[1:4] {
		if strings.TrimSpace(g) != "" {
			return strings.TrimSpace(g)
		}
	}
	return ""
}

func mergeApprovalKey(ctx context.Context, runner command.Runner, cmd, cwd string) (string, error) {
	match := reGHPRMergeNumber.FindStringSubmatch(cmd)
	if len(match) < 2 {
		return "", fmt.Errorf("a numeric PR number is required")
	}

	repoRef := ""
	if match := reGHPRMergeRepo.FindStringSubmatch(cmd); len(match) >= 4 {
		for _, value := range match[1:4] {
			if strings.TrimSpace(value) != "" {
				repoRef = strings.TrimSpace(value)
				break
			}
		}
	}
	if repoRef == "" {
		if runner == nil {
			return "", fmt.Errorf("git repository remote is unavailable")
		}
		out, err := runner.Run(ctx, "git", prePushGitArgs(cwd, "remote", "get-url", "origin")...)
		if err != nil {
			return "", fmt.Errorf("resolve origin remote: %w", err)
		}
		repoRef = strings.TrimSpace(string(out))
	}
	_, repo := review.NormalizeRepoRef(repoRef)
	if strings.Count(repo, "/") != 1 {
		return "", fmt.Errorf("repository %q must identify OWNER/REPO", repoRef)
	}
	return fmt.Sprintf("%s:pr-%s:merge", repo, match[1]), nil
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
	rev, _, err := gatecore.VerifyAcceptedReviewOrRangeDiff(ctx, env.Runner, d.root, d.seed(), commonDir, cwd, "", "", headSHA, env.Getenv("HERDR_PANE_ID"), d.cfg.Review.RequireDifferentFamily)
	if err != nil {
		return reviewGateFailure(err)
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
	reBodyOnlyDouble   = regexp.MustCompile(`(?:--body|-b)(?:\s+|=)"((?:[^"\\]|\\.)*)"`)
	reBodyOnlySingle   = regexp.MustCompile(`(?:--body|-b)(?:\s+|=)'([^']*)'`)
	reBodyOnlyUnquoted = regexp.MustCompile(`(?:^|[\s;|&])(?:--body|-b)(?:\s+|=)([^\s"'&|;]+)`)
)

func extractInlineGHBodyValues(cmd string) []string {
	var vals []string
	for _, m := range reBodyOnlyDouble.FindAllStringSubmatch(cmd, -1) {
		vals = append(vals, strings.ReplaceAll(m[1], `\"`, `"`))
	}
	for _, m := range reBodyOnlySingle.FindAllStringSubmatch(cmd, -1) {
		vals = append(vals, m[1])
	}
	for _, m := range reBodyOnlyUnquoted.FindAllStringSubmatch(cmd, -1) {
		vals = append(vals, m[1])
	}
	return vals
}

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
