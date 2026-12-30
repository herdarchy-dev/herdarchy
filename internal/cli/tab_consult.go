package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/tabtitle"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

const consultStartupTimeout = 60 * time.Second

type tabConsultOptions struct {
	workspace     string
	cwd           string
	kind          string
	label         string
	launcher      string
	launcherSet   bool
	prompt        string
	promptSet     bool
	promptFile    string
	promptFileSet bool
	blank         bool
	blankSet      bool
	pane          string
	mark          string
	clear         bool
	asJSON        bool
	extraArgs     []string
	parseError    string
}

type tabConsultJSON struct {
	Mode        string `json:"mode"`
	WorkspaceID string `json:"workspace_id,omitempty"`
	TabID       string `json:"tab_id,omitempty"`
	PaneID      string `json:"pane_id"`
	Kind        string `json:"kind,omitempty"`
}

func newTabConsultCmd(env Env) *cobra.Command {
	var o tabConsultOptions
	cmd := &cobra.Command{
		Use:   "consult [--workspace ID|LABEL] --cwd DIR --kind KIND (--prompt TEXT | --prompt-file PATH | --blank) [--label TITLE] [--launcher PATH] [-- AGENT_ARGS...] | --pane PANE_ID --kind KIND (--prompt TEXT | --prompt-file PATH | --blank) [--launcher PATH] [-- AGENT_ARGS...] | --mark PANE_ID [--label TITLE] [--clear]",
		Short: "Open or relaunch a consultation pane with context, or mark a pane without launching",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			o.launcherSet = cmd.Flags().Changed("launcher")
			o.promptSet = cmd.Flags().Changed("prompt")
			o.promptFileSet = cmd.Flags().Changed("prompt-file")
			o.blankSet = cmd.Flags().Changed("blank")
			if dashAt := cmd.Flags().ArgsLenAtDash(); dashAt > 0 {
				o.parseError = "agent arguments must follow --"
			} else if dashAt < 0 && len(args) > 0 {
				o.parseError = "agent arguments must follow --"
			} else if dashAt >= 0 {
				o.extraArgs = slices.Clone(args[dashAt:])
			}
			return done(runTabConsult(cmd.Context(), env, o))
		},
	}
	cmd.Flags().StringVar(&o.workspace, "workspace", "", "target workspace ID or label (defaults to HERDR_WORKSPACE_ID)")
	cmd.Flags().StringVar(&o.cwd, "cwd", "", "working directory for a new consultation tab")
	cmd.Flags().StringVar(&o.kind, "kind", "", "agent kind: agy, claude, or codex")
	cmd.Flags().StringVar(&o.label, "label", "", "optional tab title")
	cmd.Flags().StringVar(&o.launcher, "launcher", "", "explicit launcher path; skips configured spawn defaults")
	cmd.Flags().StringVar(&o.prompt, "prompt", "", "text to deliver after the consultation agent is ready")
	cmd.Flags().StringVar(&o.promptFile, "prompt-file", "", "file containing text to deliver after the consultation agent is ready")
	cmd.Flags().BoolVar(&o.blank, "blank", false, "explicitly open or relaunch without sending a prompt")
	cmd.Flags().StringVar(&o.pane, "pane", "", "existing pane to mark and relaunch")
	cmd.Flags().StringVar(&o.mark, "mark", "", "pane to mark or clear without launching")
	cmd.Flags().BoolVar(&o.clear, "clear", false, "clear herdarchy-consult=1 from the --mark pane")
	cmd.Flags().BoolVar(&o.asJSON, "json", false, "write the result as JSON")
	cmd.AddCommand(newTabConsultHandoffCmd(env))
	return writesResult(cmd)
}

func runTabConsult(ctx context.Context, env Env, o tabConsultOptions) int {
	r := reply{command: "tab consult", outcome: OutcomeError}
	mode := "new"
	if o.mark != "" {
		mode = "mark"
	}
	if o.pane != "" {
		mode = "relaunch"
	}
	if err := authorizeTabConsult(ctx, env); err != nil {
		r.failure = err
		return report(env, o.asJSON, r)
	}
	promptText, err := validateTabConsultOptions(o, mode)
	if err != nil {
		r.failure = invalidTabArg(err.Error())
		return report(env, o.asJSON, r)
	}
	client := herdr.Client{Runner: env.Runner}
	if mode == "mark" {
		value := "1"
		if o.clear {
			value = ""
		}
		if err := client.PaneReportMetadata(ctx, strings.TrimSpace(o.mark), consultToken, value); err != nil {
			r.failure = tabConsultHerdrFailure("pane metadata", err)
			return report(env, o.asJSON, r)
		}
		if o.clear {
			if err := client.PaneReportMetadata(ctx, strings.TrimSpace(o.mark), consultTitleToken, ""); err != nil {
				r.failure = tabConsultHerdrFailure("pane metadata", err)
				return report(env, o.asJSON, r)
			}
		} else if strings.TrimSpace(o.label) != "" {
			title := tabtitle.CleanText(o.label)
			if err := client.PaneReportMetadata(ctx, strings.TrimSpace(o.mark), consultTitleToken, title); err != nil {
				r.failure = tabConsultHerdrFailure("pane metadata", err)
				return report(env, o.asJSON, r)
			}
		}
		if o.clear {
			clearConsultTabTitle(ctx, client, strings.TrimSpace(o.mark))
		} else {
			syncPaneTabTitle(ctx, env, strings.TrimSpace(o.mark))
		}
		action := "marked"
		if o.clear {
			action = "cleared"
		}
		return finishTabConsult(env, r, o.asJSON, tabConsultJSON{Mode: action, PaneID: strings.TrimSpace(o.mark)}, action+" consultation mark on pane "+strings.TrimSpace(o.mark))
	}

	cwd := strings.TrimSpace(o.cwd)
	workspaceID := ""
	if mode == "new" {
		abs, err := filepath.Abs(cwd)
		if err != nil {
			r.failure = invalidTabArg(fmt.Sprintf("resolve --cwd %q: %v", cwd, err))
			return report(env, o.asJSON, r)
		}
		cwd = abs
		workspaceID, err = resolveConsultWorkspace(ctx, env, client, o.workspace)
		if err != nil {
			if errors.Is(err, herdr.ErrUnavailable) {
				r.failure = tabConsultHerdrFailure("workspace list", err)
			} else {
				r.failure = invalidTabArg(err.Error())
			}
			return report(env, o.asJSON, r)
		}
	}

	launch := config.SpawnLaunch{}
	args := slices.Clone(o.extraArgs)
	configDir, err := xdg.ConfigDir(env.Getenv)
	if err != nil {
		r.failure = &failure{code: "config_unavailable", scope: "config", exit: ExitError, message: err.Error(), next: "Check the Herdarchy config directory."}
		return report(env, o.asJSON, r)
	}
	cfg, err := config.Load(configDir)
	if err != nil {
		r.failure = &failure{code: "config_invalid", scope: "config", exit: ExitError, message: err.Error(), next: "Fix the Herdarchy config before launching a consultation agent."}
		return report(env, o.asJSON, r)
	}
	trustedRoots := cfg.Spawn.TrustedRoots
	if !o.launcherSet {
		launch = cfg.Spawn.For(o.kind)
		args = append(slices.Clone(launch.ExtraArgs), o.extraArgs...)
	}
	if !o.launcherSet && len(launch.ExtraArgs) > 0 && len(o.extraArgs) > 0 {
		last := launch.ExtraArgs[len(launch.ExtraArgs)-1]
		if strings.HasPrefix(last, "-") && !strings.Contains(last, "=") && !strings.HasPrefix(o.extraArgs[0], "-") {
			r.failure = invalidTabArg(fmt.Sprintf("spawn.%s.extra_args ends with %s, which could take agent argument %q as its own", o.kind, last, o.extraArgs[0]))
			return report(env, o.asJSON, r)
		}
	}
	paneEnv := make([]string, 0, len(launch.Env))
	for key, value := range launch.Env {
		paneEnv = append(paneEnv, key+"="+value)
	}
	slices.Sort(paneEnv)
	for _, arg := range args {
		if strings.ContainsFunc(arg, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			r.failure = invalidTabArg("agent arguments must not contain control characters")
			return report(env, o.asJSON, r)
		}
	}

	if len(launch.PreCommand) > 0 {
		preCtx, cancel := context.WithTimeout(ctx, consultStartupTimeout)
		_, err := env.Runner.Run(preCtx, launch.PreCommand[0], launch.PreCommand[1:]...)
		cancel()
		if err != nil {
			r.failure = &failure{code: "spawn_pre_command_failed", scope: "spawn", exit: ExitTempFail,
				message: fmt.Sprintf("spawn.%s.pre_command failed: %v", o.kind, err),
				next:    "Check the configured pre_command and retry."}
			return report(env, o.asJSON, r)
		}
	}

	paneID := strings.TrimSpace(o.pane)
	tabID := ""
	consultTitle := ""
	if mode == "new" {
		initialLabel := ""
		if strings.TrimSpace(o.label) != "" {
			consultTitle = tabtitle.CleanText(o.label)
			initialLabel, _ = tabtitle.Project(tabtitle.Input{
				Consult: true, ConsultTitle: consultTitle, CWD: cwd, AgentStatus: string(herdr.Idle),
			})
		}
		ref, createErr := client.TabCreate(ctx, workspaceID, cwd, initialLabel, paneEnv)
		if createErr != nil {
			r.failure = tabConsultHerdrFailure("tab create", createErr)
			return report(env, o.asJSON, r)
		}
		paneID, tabID = ref.PaneID, ref.TabID
	}
	consultWasMarked := false
	if mode == "relaunch" {
		panes, err := client.PaneList(ctx, "")
		if err != nil {
			r.failure = tabConsultHerdrFailure("pane list", err)
			return report(env, o.asJSON, r)
		}
		for _, pane := range panes {
			if pane.PaneID == paneID {
				consultWasMarked = pane.Tokens[consultToken] == "1"
				cwd = pane.CWD
				break
			}
		}
	}
	rollbackLaunch := func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		switch {
		case mode == "new" && tabID != "":
			if err := client.TabClose(cleanupCtx, tabID); err != nil && r.failure != nil {
				r.failure.message += "; closing the new consultation tab also failed: " + err.Error()
			}
		case mode == "relaunch" && !consultWasMarked:
			if err := client.PaneReportMetadata(cleanupCtx, paneID, consultToken, ""); err != nil && r.failure != nil {
				r.failure.message += "; clearing the consultation mark also failed: " + err.Error()
			}
		}
	}
	if err := client.PaneReportMetadata(ctx, paneID, consultToken, "1"); err != nil {
		r.failure = tabConsultHerdrFailure("pane metadata", err)
		rollbackLaunch()
		return report(env, o.asJSON, r)
	}
	if consultTitle != "" {
		if err := client.PaneReportMetadata(ctx, paneID, consultTitleToken, consultTitle); err != nil {
			r.failure = tabConsultHerdrFailure("pane metadata", err)
			rollbackLaunch()
			return report(env, o.asJSON, r)
		}
	}
	args, r.failure = prepareSpawnTrust(o.kind, cwd, trustedRoots, args, env.Getenv)
	if r.failure != nil {
		rollbackLaunch()
		return report(env, o.asJSON, r)
	}

	launchCtx, cancel := context.WithTimeout(ctx, consultStartupTimeout*2)
	defer cancel()
	if o.launcherSet {
		shellReady, err := runPaneLauncher(launchCtx, launchCtx, client, paneID, o.launcher, args)
		if err != nil {
			step := "wait for shell"
			if shellReady {
				step = "explicit launcher"
			}
			r.failure = tabConsultHerdrFailure(step, err)
			rollbackLaunch()
			return report(env, o.asJSON, r)
		}
	} else {
		startEnv := paneEnv
		if mode == "new" {
			startEnv = nil
		}
		if _, err := startAgentWithEnv(launchCtx, client, consultAgentName(paneID), o.kind, paneID, consultStartupTimeout, startEnv, args); err != nil {
			r.failure = tabConsultHerdrFailure("agent start", err)
			rollbackLaunch()
			return report(env, o.asJSON, r)
		}
	}
	if promptText != "" {
		if o.launcherSet {
			readyCtx, readyCancel := context.WithTimeout(launchCtx, consultStartupTimeout)
			_, err := waitForPaneAgent(readyCtx, client, paneID, o.kind)
			readyCancel()
			if err != nil {
				r.failure = tabConsultHerdrFailure("wait for consultation agent in pane "+paneID, err)
				rollbackLaunch()
				return report(env, o.asJSON, r)
			}
		}
		if err := client.AgentPrompt(launchCtx, paneID, promptText); err != nil {
			r.failure = tabConsultHerdrFailure("agent prompt for pane "+paneID, err)
			rollbackLaunch()
			return report(env, o.asJSON, r)
		}
	}
	syncPaneTabTitle(ctx, env, paneID)

	data := tabConsultJSON{Mode: mode, WorkspaceID: workspaceID, TabID: tabID, PaneID: paneID, Kind: o.kind}
	return finishTabConsult(env, r, o.asJSON, data, fmt.Sprintf("launched %s consultation agent in pane %s", o.kind, paneID))
}

func validateTabConsultOptions(o tabConsultOptions, mode string) (string, error) {
	if o.parseError != "" {
		return "", errors.New(o.parseError)
	}
	kindValid := o.kind == "agy" || o.kind == "claude" || o.kind == "codex"
	if mode == "mark" {
		if o.promptSet || o.promptFileSet || o.blankSet {
			return "", errors.New("--mark cannot be combined with --prompt, --prompt-file, or --blank")
		}
		if strings.TrimSpace(o.mark) == "" || o.pane != "" || o.workspace != "" || o.cwd != "" || o.kind != "" || o.launcherSet || len(o.extraArgs) > 0 {
			return "", errors.New("--mark accepts a pane ID, optional --label, and optional --clear")
		}
		if strings.HasPrefix(strings.TrimSpace(o.label), "-") || strings.ContainsFunc(o.label, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return "", errors.New("--label must be plain title text")
		}
		if o.clear && strings.TrimSpace(o.label) != "" {
			return "", errors.New("--label cannot be combined with --clear")
		}
		return "", nil
	}
	selected := 0
	if o.promptSet {
		selected++
	}
	if o.promptFileSet {
		selected++
	}
	if o.blankSet {
		if !o.blank {
			return "", errors.New("--blank must be enabled when specified")
		}
		selected++
	}
	if selected == 0 {
		return "", errors.New("new or relaunched consultation requires exactly one of --prompt, --prompt-file, or --blank")
	}
	if selected > 1 {
		return "", errors.New("choose exactly one of --prompt, --prompt-file, or --blank")
	}
	var promptText string
	switch {
	case o.promptSet:
		if strings.TrimSpace(o.prompt) == "" {
			return "", errors.New("--prompt must contain non-whitespace text")
		}
		promptText = o.prompt
	case o.promptFileSet:
		if strings.TrimSpace(o.promptFile) == "" {
			return "", errors.New("--prompt-file requires a path")
		}
	}
	if o.clear {
		return "", errors.New("--clear requires --mark <pane_id>")
	}
	if !kindValid {
		return "", errors.New("--kind must be agy, claude, or codex")
	}
	if mode == "relaunch" {
		if o.mark != "" || o.workspace != "" || o.cwd != "" || o.label != "" {
			return "", errors.New("--pane cannot be combined with --workspace, --cwd, or --label")
		}
	} else if strings.TrimSpace(o.cwd) == "" {
		return "", errors.New("a new consultation tab requires --cwd")
	}
	if o.launcherSet && strings.TrimSpace(o.launcher) == "" {
		return "", errors.New("--launcher requires a path")
	}
	for _, value := range []string{o.workspace, o.cwd, o.label, o.pane, o.mark, o.launcher} {
		if strings.HasPrefix(strings.TrimSpace(value), "-") || strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return "", errors.New("consult values must not start with '-' or contain control characters")
		}
	}
	if o.promptFileSet {
		content, err := os.ReadFile(o.promptFile)
		if err != nil {
			return "", fmt.Errorf("read --prompt-file %q: %w", o.promptFile, err)
		}
		if strings.TrimSpace(string(content)) == "" {
			return "", fmt.Errorf("--prompt-file %q must contain non-whitespace text", o.promptFile)
		}
		promptText = string(content)
	}
	return promptText, nil
}

func authorizeTabConsult(ctx context.Context, env Env) *failure {
	refused := func(message string) *failure {
		return &failure{code: store.CodeHierarchyRefused, scope: "hierarchy", exit: ExitRefused,
			message: message,
			next:    "Run this command from an operator shell or the meta pane."}
	}
	paneID := ""
	if env.Getenv != nil {
		paneID = strings.TrimSpace(env.Getenv("HERDR_PANE_ID"))
	}
	if paneID == "" {
		return nil
	}
	agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx)
	if err != nil {
		return tabConsultHerdrFailure("caller identity", err)
	}
	for _, agent := range agents {
		if agent.PaneID != paneID {
			continue
		}
		if agent.Name == store.Meta {
			return nil
		}
		return refused("only an operator shell or meta may open or relaunch consultation agents")
	}
	d, f := loadDeployment(env)
	if f != nil {
		return f
	}
	var trackedRole bool
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		roles, err := s.Roles()
		if err != nil {
			return err
		}
		for _, role := range roles {
			if role.PaneID != paneID || role.Role == store.Meta || role.Tier == store.TierMeta {
				continue
			}
			if role.State == store.RoleActive || role.State == store.RoleCollected {
				trackedRole = true
			}
		}
		return nil
	}); err != nil {
		return storeFailure(err)
	}
	if trackedRole {
		return refused("tracked role panes cannot open or relaunch consultation agents")
	}
	return nil
}

func resolveConsultWorkspace(ctx context.Context, env Env, client herdr.Client, requested string) (string, error) {
	requested = strings.TrimSpace(requested)
	if requested == "" && env.Getenv != nil {
		requested = strings.TrimSpace(env.Getenv("HERDR_WORKSPACE_ID"))
	}
	if requested == "" {
		return "", errors.New("--workspace or HERDR_WORKSPACE_ID is required")
	}
	workspaces, err := client.WorkspaceList(ctx)
	if err != nil {
		return "", err
	}
	for _, workspace := range workspaces {
		if workspace.WorkspaceID == requested {
			return workspace.WorkspaceID, nil
		}
	}
	var matches []string
	for _, workspace := range workspaces {
		if workspace.Label == requested {
			matches = append(matches, workspace.WorkspaceID)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("workspace %q did not match an ID or label", requested)
	default:
		return "", fmt.Errorf("workspace label %q is ambiguous", requested)
	}
}

func consultAgentName(paneID string) string {
	sum := sha256.Sum256([]byte(paneID))
	return "consult-" + hex.EncodeToString(sum[:4])
}

func tabConsultHerdrFailure(operation string, err error) *failure {
	code, exit := "herdr_unavailable", ExitTempFail
	if errors.Is(err, herdr.ErrNotFound) {
		code = "pane_not_found"
		exit = ExitError
	} else if errors.Is(err, herdr.ErrPaneBusy) {
		code = "pane_busy"
		exit = ExitError
	}
	return &failure{code: code, scope: "herdr", exit: exit,
		message: fmt.Sprintf("%s: %v", operation, err),
		next:    "Check the pane and Herdr state, then retry."}
}

func finishTabConsult(env Env, r reply, asJSON bool, data tabConsultJSON, summary string) int {
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintln(w, summary)
		return err
	}
	return report(env, asJSON, r)
}
