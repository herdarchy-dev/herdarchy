package cli

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const maxHandoffNotesBytes = 128 * 1024

func newHandoffCmd(env Env) *cobra.Command {
	return newParent(
		"handoff",
		"Manage transactional role handoffs for Meta rotation and Lead engine switching",
		newHandoffPrepareCmd(env),
		newHandoffSpawnCmd(env),
		newHandoffRecoverCmd(env),
		newHandoffStageCmd(env),
		newHandoffCommitCmd(env),
		newHandoffAbortCmd(env),
		newHandoffStatusCmd(env),
		newHandoffArrangeMetaCmd(env),
	)
}

func newHandoffPrepareCmd(env Env) *cobra.Command {
	var role, targetKind, notesFile string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "prepare --role ROLE --target-kind KIND [--notes-file PATH]",
		Short: "Snapshot role state and open asks when the target engine is allowed (state=preparing)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHandoffPrepare(cmd.Context(), env, role, targetKind, notesFile, asJSON))
		},
	}
	cmd.Flags().StringVar(&role, "role", store.Meta, "role being handed off (e.g. meta or a lead name)")
	cmd.Flags().StringVar(&targetKind, "target-kind", "", "incoming agent kind: claude, codex, or agy (must be allowed for the role tier)")
	cmd.Flags().StringVar(&notesFile, "notes-file", "", "optional file with operator/agent handoff notes")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	_ = cmd.MarkFlagRequired("target-kind")
	return writesResult(cmd)
}

func newHandoffSpawnCmd(env Env) *cobra.Command {
	var id, workspace, cwd, profile string
	var timeout time.Duration
	var allowPolicyOverride, freshSession, asJSON bool
	cmd := &cobra.Command{
		Use:   "spawn --id HANDOFF_ID [--profile NAME] [--workspace WORKSPACE_ID] [--cwd PATH] [--timeout DURATION] [--allow-policy-override] [--fresh-session] [--json] [-- AGENT_ARGS...]",
		Short: "Start a replacement agent and stage a preparing handoff",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runHandoffSpawn(cmd.Context(), env, id, profile, cmd.Flags().Changed("profile"), workspace, cwd, cmd.Flags().Changed("cwd"), timeout, allowPolicyOverride, freshSession, args, asJSON))
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "preparing handoff ID returned by handoff prepare")
	cmd.Flags().StringVar(&profile, "profile", "", "named launch profile from private [spawn.profiles]")
	cmd.Flags().StringVar(&workspace, "workspace", "", "target live herdr workspace (defaults to the outgoing role's workspace)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "working directory for the replacement tab (defaults to the outgoing agent's CWD)")
	cmd.Flags().DurationVar(&timeout, "timeout", 60*time.Second, "startup timeout for the pane shell and agent")
	cmd.Flags().BoolVar(&allowPolicyOverride, "allow-policy-override", false, "allow explicit agent args that differ from configured [worker] defaults")
	cmd.Flags().BoolVar(&freshSession, "fresh-session", false, "start a fresh agent session instead of resuming the outgoing agy conversation")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	_ = cmd.MarkFlagRequired("id")
	return writesResult(cmd)
}

func runHandoffSpawn(ctx context.Context, env Env, id, profile string, profileSet bool, workspace, cwd string, cwdSet bool, timeout time.Duration, allowPolicyOverride, freshSession bool, extraArgs []string, asJSON bool) int {
	r := reply{command: "handoff spawn", outcome: OutcomeError}
	fail := func(f *failure) int { r.failure = f; return report(env, asJSON, r) }
	if strings.TrimSpace(id) == "" {
		return fail(&failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: "--id must not be empty", next: "Pass a handoff ID returned by handoff prepare."})
	}
	id = strings.TrimSpace(id)
	if timeout < 5*time.Second || timeout > 5*time.Minute {
		return fail(&failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: fmt.Sprintf("--timeout must be between 5s and 5m (got %s)", timeout), next: "Pass a startup timeout between 5s and 5m."})
	}
	if cwdSet {
		abs, err := filepath.Abs(cwd)
		if err != nil {
			return fail(&failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: fmt.Sprintf("resolve --cwd %q: %v", cwd, err), next: "Pass a valid working directory path."})
		}
		cwd = abs
	}

	d, f := loadDeployment(env)
	if f != nil {
		return fail(f)
	}
	var current store.HandoffRecord
	var roleRecord store.RoleRecord
	var roleTurn store.RoleTurn
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		rec, ok, err := s.Handoff(id)
		if err != nil {
			return err
		}
		if !ok {
			return &store.Error{Code: store.CodeHandoffInvalid, Err: fmt.Errorf("handoff %q not found", id)}
		}
		current = rec
		if rec.State != store.HandoffPreparing {
			return &store.Error{Code: store.CodeHandoffInvalid, Err: fmt.Errorf("handoff %s is %s; only preparing handoffs can be spawned", id, rec.State)}
		}
		roleRecord, _, err = s.Role(rec.Role)
		if err != nil {
			return err
		}
		roleTurn, err = s.Turn(rec.Role)
		return err
	}); err != nil {
		return fail(storeFailure(err))
	}
	tier := handoffTier(current.Role, roleRecord)
	if tier != "" && !d.cfg.Spawn.AllowsKind(tier, current.TargetKind) {
		return fail(tierEnginePolicyRefusal(tier, current.TargetKind, fmt.Sprintf("spawn.%s_allowed_kinds", tier)))
	}
	selection, launchFailure := resolveSpawnLaunch(d.cfg.Spawn, current.TargetKind, true, profile, profileSet, tier)
	if launchFailure != nil {
		return fail(launchFailure)
	}
	if selection.launcher != "" {
		if launcherFailure := validateLauncherExecutable(selection.path, selection.launcher); launcherFailure != nil {
			return fail(launcherFailure)
		}
	}
	tierArgs, tierArgsKey := selection.tierArgs(d.cfg.Spawn, tier)
	effectiveArgs, argFailure := resolveSpawnArgs(ctx, env, "handoff_spawn_policy", selection, tierArgs, extraArgs, tierArgsKey, current.TargetKind, d.cfg.Worker, allowPolicyOverride)
	if argFailure != nil {
		return fail(argFailure)
	}
	selection.expandTierArgs(effectiveArgs, len(tierArgs), current.Role)

	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		return fail(&failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(), next: "Retry when herdr agent list answers."})
	}
	workspaces, err := client.WorkspaceList(ctx)
	if err != nil {
		return fail(&failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(), next: "Retry when herdr workspace list answers."})
	}

	var outgoing *herdr.Agent
	for i := range agents {
		if a := &agents[i]; a.Name == current.Role {
			outgoing = a
			break
		}
	}
	if !freshSession && current.TargetKind == "agy" && outgoing != nil && outgoing.Agent == "agy" && !hasResumeArg(effectiveArgs) {
		session := roleTurn.Session
		if session == "" && outgoing.AgentSession != nil && outgoing.AgentSession.Agent == "agy" {
			session = outgoing.AgentSession.Value
		}
		session = strings.TrimSpace(session)
		if safeSessionID(session) {
			effectiveArgs = append(effectiveArgs, "--resume", session)
		}
	}
	workspaceID := strings.TrimSpace(workspace)
	if workspaceID == "" && outgoing != nil {
		workspaceID = strings.TrimSpace(outgoing.WorkspaceID)
	}
	if workspaceID == "" {
		workspaceID = strings.TrimSpace(roleRecord.WorkspaceID)
	}
	liveWorkspace := workspaceID != "" && slices.ContainsFunc(workspaces, func(w herdr.Workspace) bool { return w.WorkspaceID == workspaceID })
	if !liveWorkspace {
		return fail(&failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused, message: fmt.Sprintf("workspace %q is empty or not live in herdr", workspaceID), next: "Pass a live --workspace or restore the outgoing role's workspace."})
	}
	if !cwdSet && outgoing != nil {
		cwd = outgoing.CWD
	}
	if err := runSpawnPreCommand(ctx, env.Runner, selection.launch, timeout); err != nil {
		return fail(&failure{code: "spawn_pre_command_failed", scope: "spawn", exit: ExitTempFail,
			message: fmt.Sprintf("%s.pre_command failed: %v", selection.path, err),
			next:    "Check the pre_command program and what it prepares, then retry."})
	}

	ref, err := client.TabCreate(ctx, workspaceID, cwd, current.Role, spawnPaneEnv(selection.launch))
	if err != nil {
		return fail(&failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(), next: "Check that herdr is running and the workspace is available."})
	}
	cleanupOnFail := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		_ = client.TabClose(cctx, ref.TabID)
	}
	if cwd == "" && len(d.cfg.Spawn.TrustedRoots) > 0 {
		panes, err := client.PaneList(ctx, "")
		if err != nil {
			cleanupOnFail()
			return fail(tabConsultHerdrFailure("pane list", err))
		}
		for _, pane := range panes {
			if pane.PaneID == ref.PaneID {
				cwd = pane.CWD
				break
			}
		}
	}

	effectiveArgs, r.failure = prepareSpawnTrust(current.TargetKind, cwd, d.cfg.Spawn.TrustedRoots, effectiveArgs, env.Getenv)
	if r.failure != nil {
		cleanupOnFail()
		return report(env, asJSON, r)
	}
	tempName := uniqueHandoffAgentName(id, agents)
	shellReady, err := selection.start(ctx, client, tempName, current.TargetKind, ref.PaneID, timeout, effectiveArgs)
	if err != nil {
		cleanupOnFail()
		message := err.Error()
		next := "Inspect the agent CLI availability and startup logs, then retry."
		if !shellReady {
			message = fmt.Sprintf("the shell in pane %s was not available within %s: %v", ref.PaneID, timeout, err)
			next = "Check that the shell's startup files finish without waiting for input, or pass a longer --timeout, then retry."
		}
		return fail(&failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: message, next: next})
	}
	if err := client.AgentClearName(ctx, ref.PaneID); err != nil {
		cleanupOnFail()
		return fail(&failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(), next: "Retry after herdr can clear the temporary agent name."})
	}

	var staged store.HandoffRecord
	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		staged, werr = tx.StageHandoff(id, ref.PaneID)
		return werr
	}); err != nil {
		cleanupOnFail()
		return fail(storeFailure(err))
	}
	r.outcome, r.data = OutcomeOK, staged
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "staged handoff %s for %s -> pane %s (%s)\n", staged.HandoffID, staged.Role, staged.ToPaneID, staged.TargetKind)
		return err
	}
	return report(env, asJSON, r)
}

func uniqueHandoffAgentName(id string, agents []herdr.Agent) string {
	hash := sha256.Sum256([]byte(id))
	base := fmt.Sprintf("handoff-%x", hash[:4])
	for suffix := 1; ; suffix++ {
		name := base
		if suffix > 1 {
			name = fmt.Sprintf("%s-%d", base, suffix)
		}
		if !slices.ContainsFunc(agents, func(a herdr.Agent) bool { return a.Name == name }) {
			return name
		}
	}
}

func hasResumeArg(args []string) bool {
	for _, arg := range args {
		for _, flag := range []string{"--resume", "--conversation", "-r", "--continue", "-c"} {
			if arg == flag || strings.HasPrefix(arg, flag+"=") {
				return true
			}
		}
	}
	return false
}

func safeSessionID(session string) bool {
	session = strings.TrimSpace(session)
	return session != "" && !strings.HasPrefix(session, "-") && !strings.ContainsFunc(session, unicode.IsControl)
}

func newHandoffStageCmd(env Env) *cobra.Command {
	var id, paneID string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "stage --id HANDOFF_ID --pane PANE_ID",
		Short: "Verify the replacement pane is live in herdr and mark the handoff staged",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHandoffStage(cmd.Context(), env, id, paneID, asJSON))
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "handoff ID returned by handoff prepare")
	cmd.Flags().StringVar(&paneID, "pane", "", "replacement herdr pane ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	_ = cmd.MarkFlagRequired("id")
	_ = cmd.MarkFlagRequired("pane")
	return writesResult(cmd)
}

func newHandoffCommitCmd(env Env) *cobra.Command {
	var id string
	var asJSON, keepOld bool
	cmd := &cobra.Command{
		Use:   "commit --id HANDOFF_ID",
		Short: "Atomically rebind the role to the staged pane and complete the handoff",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHandoffCommit(cmd.Context(), env, id, asJSON, keepOld))
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "staged handoff ID to commit")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.Flags().BoolVar(&keepOld, "keep-old", false, "leave the outgoing pane open after committing")
	_ = cmd.MarkFlagRequired("id")
	return writesResult(cmd)
}

func newHandoffAbortCmd(env Env) *cobra.Command {
	var id string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "abort --id HANDOFF_ID",
		Short: "Abort an open preparing or staged handoff without modifying the role",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHandoffAbort(cmd.Context(), env, id, asJSON))
		},
	}
	cmd.Flags().StringVar(&id, "id", "", "open handoff ID to abort")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	_ = cmd.MarkFlagRequired("id")
	return writesResult(cmd)
}

func newHandoffStatusCmd(env Env) *cobra.Command {
	var role string
	var all, asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show open (or all) handoff records",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHandoffStatus(cmd.Context(), env, role, all, asJSON))
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "filter handoffs to one role")
	cmd.Flags().BoolVar(&all, "all", false, "include committed and aborted handoffs")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type handoffBundle struct {
	Version        int           `json:"version"`
	HandoffID      string        `json:"handoff_id"`
	Role           string        `json:"role"`
	FromPaneID     string        `json:"from_pane_id,omitempty"`
	TargetKind     string        `json:"target_kind"`
	PreparedAt     string        `json:"prepared_at"`
	ActiveChildren []string      `json:"active_children"`
	OpenAsks       []messageJSON `json:"open_asks"`
	Notes          string        `json:"notes,omitempty"`
}

type handoffStatusJSON struct {
	Handoffs []store.HandoffRecord `json:"handoffs"`
}

func handoffTier(role string, rec store.RoleRecord) string {
	if rec.Tier == store.TierMeta || rec.Tier == store.TierLead {
		return rec.Tier
	}
	switch {
	case role == store.Meta:
		return store.TierMeta
	case strings.HasPrefix(role, "lead-"):
		return store.TierLead
	default:
		return rec.Tier
	}
}

func runHandoffPrepare(ctx context.Context, env Env, role, targetKind, notesFile string, asJSON bool) int {
	r := reply{command: "handoff prepare", outcome: OutcomeError}
	if err := store.ValidRole(role); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if targetKind != "claude" && targetKind != "codex" && targetKind != "agy" {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("--target-kind must be claude, codex, or agy (got %q)", targetKind),
			next:    "Pass --target-kind claude, --target-kind codex, or --target-kind agy."}
		return report(env, asJSON, r)
	}

	var notes string
	if notesFile != "" {
		nf, err := os.Open(notesFile)
		if err != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("open --notes-file %s: %v", notesFile, err),
				next:    "Check that --notes-file exists and is readable."}
			return report(env, asJSON, r)
		}
		raw, rerr := io.ReadAll(io.LimitReader(nf, maxHandoffNotesBytes+1))
		_ = nf.Close()
		if rerr != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("read --notes-file %s: %v", notesFile, rerr),
				next:    "Check that --notes-file is a readable file."}
			return report(env, asJSON, r)
		}
		if len(raw) > maxHandoffNotesBytes {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("--notes-file %s exceeds %d bytes", notesFile, maxHandoffNotesBytes),
				next:    "Keep handoff notes concise (under 128 KiB)."}
			return report(env, asJSON, r)
		}
		notes = strings.TrimSpace(string(raw))
	}

	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	if tier := handoffTier(role, store.RoleRecord{}); tier != "" && !d.cfg.Spawn.AllowsKind(tier, targetKind) {
		r.failure = tierEnginePolicyRefusal(tier, targetKind, fmt.Sprintf("spawn.%s_allowed_kinds", tier))
		return report(env, asJSON, r)
	}

	var fromPane string
	var roleRecord store.RoleRecord
	var children []string
	var openAsks []store.Message
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		if open, ok, err := s.OpenHandoffForRole(role); err != nil {
			return err
		} else if ok {
			return &store.Error{
				Code: store.CodeHandoffInvalid,
				Err:  fmt.Errorf("role %q already has an open handoff %s (state=%s)", role, open.HandoffID, open.State),
			}
		}
		if rec, ok, err := s.Role(role); err != nil {
			return err
		} else if ok {
			roleRecord = rec
			fromPane = rec.PaneID
		}
		var err error
		children, err = s.ActiveChildren(role)
		if err != nil {
			return err
		}
		openAsks, err = s.OpenAsksForRole(role)
		if err != nil {
			return err
		}
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if tier := handoffTier(role, roleRecord); tier != "" && !d.cfg.Spawn.AllowsKind(tier, targetKind) {
		r.failure = tierEnginePolicyRefusal(tier, targetKind, fmt.Sprintf("spawn.%s_allowed_kinds", tier))
		return report(env, asJSON, r)
	}

	if agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx); err == nil {
		for _, a := range agents {
			if a.Name == role && a.PaneID != "" {
				fromPane = a.PaneID
				break
			}
		}
	}

	handoffID := uuid.NewString()
	bundleDir := filepath.Join(d.root, "handoffs")
	if err := safefs.PrivateDir(bundleDir); err != nil {
		r.failure = &failure{code: "store_unsafe_path", scope: "store", exit: ExitError,
			message: err.Error(),
			next:    "Ensure the state root is owner-only (0700) without symlinks."}
		return report(env, asJSON, r)
	}
	bundlePath := filepath.Join(bundleDir, handoffID+".json")
	now := env.Now()
	askJSON := make([]messageJSON, 0, len(openAsks))
	for _, m := range openAsks {
		askJSON = append(askJSON, toMessageJSON(m))
	}
	if children == nil {
		children = []string{}
	}
	bundle := handoffBundle{
		Version:        1,
		HandoffID:      handoffID,
		Role:           role,
		FromPaneID:     fromPane,
		TargetKind:     targetKind,
		PreparedAt:     now.UTC().Format(time.RFC3339Nano),
		ActiveChildren: children,
		OpenAsks:       askJSON,
		Notes:          notes,
	}
	rawBundle, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		r.failure = &failure{code: "handoff_bundle_error", scope: "handoff", exit: ExitError,
			message: err.Error(),
			next:    "Retry handoff prepare."}
		return report(env, asJSON, r)
	}
	rawBundle = append(rawBundle, '\n')
	if err := safefs.WritePrivateFile(bundlePath, ".handoff.*.tmp", rawBundle); err != nil {
		r.failure = &failure{code: "handoff_bundle_error", scope: "handoff", exit: ExitError,
			message: err.Error(),
			next:    "Verify write permissions in the state root."}
		return report(env, asJSON, r)
	}

	var rec store.HandoffRecord
	if err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		var werr error
		rec, werr = tx.PrepareHandoff(handoffID, role, fromPane, targetKind, bundlePath)
		return werr
	}); err != nil {
		_ = os.Remove(bundlePath)
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}

	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "prepared handoff %s for %s -> %s (bundle %s)\n",
			rec.HandoffID, rec.Role, rec.TargetKind, rec.BundlePath)
		return err
	}
	return report(env, asJSON, r)
}

func runHandoffStage(ctx context.Context, env Env, id, paneID string, asJSON bool) int {
	r := reply{command: "handoff stage", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var current store.HandoffRecord
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		rec, ok, err := s.Handoff(id)
		if err != nil {
			return err
		}
		if !ok {
			return &store.Error{Code: store.CodeHandoffInvalid, Err: fmt.Errorf("handoff %q not found", id)}
		}
		current = rec
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}

	if current.State != store.HandoffPreparing {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("handoff %s is %s; only preparing handoffs can be staged", id, current.State),
			next:    "Check 'herdarchy handoff status --all' before staging."}
		return report(env, asJSON, r)
	}

	agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx)
	if err != nil {
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Retry when 'herdr agent list' answers."}
		return report(env, asJSON, r)
	}
	var target *herdr.Agent
	for i := range agents {
		if agents[i].PaneID == paneID {
			target = &agents[i]
			break
		}
	}
	if target == nil {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("pane %q is not a live agent in herdr", paneID),
			next:    "Start the replacement agent in herdr before staging the handoff."}
		return report(env, asJSON, r)
	}
	if target.Agent != current.TargetKind {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("pane %s runs %q, expected target kind %q", paneID, target.Agent, current.TargetKind),
			next:    "Stage a pane running the prepared --target-kind, or abort and re-prepare."}
		return report(env, asJSON, r)
	}
	if target.Name != "" && target.Name != current.Role {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("pane %s is already named %q, cannot stage for role %q", paneID, target.Name, current.Role),
			next:    "Use a fresh replacement pane for the target role."}
		return report(env, asJSON, r)
	}

	var staged store.HandoffRecord
	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		staged, werr = tx.StageHandoff(id, paneID)
		return werr
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}

	r.outcome, r.data = OutcomeOK, staged
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "staged handoff %s for %s -> pane %s (%s)\n",
			staged.HandoffID, staged.Role, staged.ToPaneID, staged.TargetKind)
		return err
	}
	return report(env, asJSON, r)
}

func runHandoffCommit(ctx context.Context, env Env, id string, asJSON, keepOld bool) int {
	r := reply{command: "handoff commit", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var current store.HandoffRecord
	var roleRecord store.RoleRecord
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		rec, ok, err := s.Handoff(id)
		if err != nil {
			return err
		}
		if !ok {
			return &store.Error{Code: store.CodeHandoffInvalid, Err: fmt.Errorf("handoff %q not found", id)}
		}
		current = rec
		roleRecord, _, err = s.Role(rec.Role)
		return err
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if current.State != store.HandoffStaged || current.ToPaneID == "" {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("handoff %s is %s; stage a replacement pane before committing", id, current.State),
			next:    "Run 'herdarchy handoff stage --id " + id + " --pane <pane_id>' first."}
		return report(env, asJSON, r)
	}
	// The outgoing agent is working while it runs this command, so it can never pass the check below.
	if current.FromPaneID != "" && env.Getenv("HERDR_PANE_ID") == current.FromPaneID {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("the outgoing agent (pane %s) cannot commit its own handoff", current.FromPaneID),
			next:    "End your turn; the incoming agent (after it reads the bundle) or the parent runs 'herdarchy handoff commit --id " + id + "'."}
		return report(env, asJSON, r)
	}
	agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx)
	if err != nil {
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Retry when 'herdr agent list' answers."}
		return report(env, asJSON, r)
	}
	var target *herdr.Agent
	for i := range agents {
		if agents[i].PaneID == current.ToPaneID {
			target = &agents[i]
			break
		}
	}
	if target == nil {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("staged pane %q is no longer live in herdr", current.ToPaneID),
			next:    "Abort this handoff or restart the replacement pane before committing."}
		return report(env, asJSON, r)
	}
	if target.Agent != current.TargetKind {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("staged pane %s now runs %q, expected %q", current.ToPaneID, target.Agent, current.TargetKind),
			next:    "Abort this handoff or restart the expected agent kind in the staged pane."}
		return report(env, asJSON, r)
	}
	if target.Name != "" && target.Name != current.Role {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("staged pane %s is now named %q, cannot commit for role %q", current.ToPaneID, target.Name, current.Role),
			next:    "Abort this handoff and prepare a new one with a dedicated pane."}
		return report(env, asJSON, r)
	}

	var outgoing *herdr.Agent
	for i := range agents {
		if current.FromPaneID != "" && agents[i].PaneID == current.FromPaneID {
			outgoing = &agents[i]
			break
		}
	}
	if outgoing != nil && herdr.State(outgoing.Status) == herdr.Working {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("outgoing pane %s is working; commit needs it idle, done, blocked or unknown", outgoing.PaneID),
			next:    "Wait until the outgoing agent ends its turn, then commit again from the incoming pane or the parent."}
		return report(env, asJSON, r)
	}

	// The role is the herdr agent name: move it from the outgoing pane to the
	// staged one before the store rebind, and put it back if anything fails.
	client := herdr.Client{Runner: env.Runner}
	clearFrom := outgoing != nil && outgoing.Name == current.Role
	nameTo := target.Name != current.Role
	undoNames := func(toNamed bool) string {
		var errs []string
		if toNamed {
			if err := client.AgentClearName(ctx, target.PaneID); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if clearFrom {
			if err := client.AgentRename(ctx, outgoing.PaneID, current.Role); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if len(errs) == 0 {
			return ""
		}
		return "; restoring agent names failed: " + strings.Join(errs, "; ")
	}
	renameFailure := func(err error, undo string) *failure {
		return &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error() + undo,
			next:    "The role binding is unchanged. Check 'herdr agent list', then retry the commit."}
	}
	if clearFrom {
		if err := client.AgentClearName(ctx, outgoing.PaneID); err != nil {
			r.failure = renameFailure(err, "")
			return report(env, asJSON, r)
		}
	}
	if nameTo {
		if err := client.AgentRename(ctx, target.PaneID, current.Role); err != nil {
			r.failure = renameFailure(err, undoNames(false))
			return report(env, asJSON, r)
		}
	}

	finalTabID := target.TabID
	finalWorkspaceID := target.WorkspaceID
	leadArrangementFailed := false
	if current.Role == store.Meta && (d.cfg.Handoff.MetaFirstTab || strings.TrimSpace(d.cfg.Handoff.MetaTabLabel) != "") {
		arr, arrErr := arrangeMetaTab(ctx, env, d.root, d.local.MachineID, target.PaneID, d.cfg.Handoff.MetaFirstTab, d.cfg.Handoff.MetaTabLabel)
		if arr.TabID != "" {
			finalTabID = arr.TabID
		}
		if arr.WorkspaceID != "" {
			finalWorkspaceID = arr.WorkspaceID
		}
		if arrErr != nil && env.Stderr != nil {
			_, _ = fmt.Fprintf(env.Stderr, "handoff commit: meta tab layout warning: %v\n", arrErr)
		}
	} else if current.Role != store.Meta && d.cfg.Handoff.LeadFirstTab {
		var activeLead bool
		if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
			role, ok, err := s.Role(current.Role)
			activeLead = ok && role.State == store.RoleActive && role.Tier == store.TierLead
			return err
		}); err != nil {
			r.failure = storeFailure(err)
			return report(env, asJSON, r)
		}
		if activeLead {
			arr, arrErr := arrangeRoleTab(ctx, env, d.root, d.local.MachineID, current.Role, target.PaneID, true, "")
			if arr.TabID != "" {
				finalTabID = arr.TabID
			}
			if arr.WorkspaceID != "" {
				finalWorkspaceID = arr.WorkspaceID
			}
			if arrErr != nil && env.Stderr != nil {
				_, _ = fmt.Fprintf(env.Stderr, "handoff commit: lead tab layout warning: %v\n", arrErr)
			}
			leadArrangementFailed = arrErr != nil
		}
	}

	var committed store.HandoffRecord
	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		keep := ""
		if target.AgentSession != nil {
			keep = target.AgentSession.Value
		}
		committed, werr = tx.CommitHandoff(id, finalTabID, finalWorkspaceID, keep)
		return werr
	}); err != nil {
		r.failure = storeFailure(err)
		r.failure.message += undoNames(nameTo)
		return report(env, asJSON, r)
	}
	roleRecord.PaneID = target.PaneID
	if !leadArrangementFailed {
		syncPaneTabTitle(ctx, env, roleRecord.PaneID)
	}
	if !keepOld && current.FromPaneID != "" && current.FromPaneID != target.PaneID {
		if err := closeHandoffOutgoingPane(ctx, client, current.FromPaneID); err != nil {
			r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
				message: fmt.Sprintf("handoff %s committed, but outgoing pane cleanup failed: %v", id, err),
				next:    "Inspect 'herdr pane list' and close the remaining outgoing pane without closing the replacement."}
			return report(env, asJSON, r)
		}
	}

	r.outcome, r.data = OutcomeOK, committed
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "committed handoff %s: %s bound to pane %s (%s)\n",
			committed.HandoffID, committed.Role, committed.ToPaneID, committed.TargetKind)
		return err
	}
	return report(env, asJSON, r)
}

func closeHandoffOutgoingPane(ctx context.Context, client herdr.Client, oldPaneID string) error {
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return fmt.Errorf("resolve outgoing pane %s before closing: %w", oldPaneID, err)
	}
	var oldPane *herdr.Pane
	for i := range panes {
		if panes[i].PaneID == oldPaneID {
			oldPane = &panes[i]
			break
		}
	}
	if oldPane == nil {
		return nil
	}
	if oldPane.TabID == "" {
		return fmt.Errorf("outgoing pane %s is still live with no tab ID; cannot close it safely", oldPaneID)
	}

	// Close by pane ID so a pane that moves into this tab after PaneList is
	// preserved. Herdr removes the tab when this was its last pane.
	closeErr := client.PaneClose(ctx, oldPaneID)

	remaining, verifyErr := client.PaneList(ctx, "")
	if verifyErr != nil {
		if closeErr != nil {
			return fmt.Errorf("close outgoing pane %s in tab %s failed: %v; post-close verification failed: %w", oldPaneID, oldPane.TabID, closeErr, verifyErr)
		}
		return fmt.Errorf("could not verify outgoing pane %s in tab %s after close: %w", oldPaneID, oldPane.TabID, verifyErr)
	}
	for _, pane := range remaining {
		if pane.PaneID != oldPaneID {
			continue
		}
		remainingTabID := pane.TabID
		if remainingTabID == "" {
			remainingTabID = "unknown"
		}
		if closeErr != nil {
			return fmt.Errorf("outgoing pane %s remains in tab %s after close attempt: %v", oldPaneID, remainingTabID, closeErr)
		}
		return fmt.Errorf("outgoing pane %s remains in tab %s after close", oldPaneID, remainingTabID)
	}
	return nil
}

func runHandoffAbort(ctx context.Context, env Env, id string, asJSON bool) int {
	r := reply{command: "handoff abort", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var aborted store.HandoffRecord
	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		aborted, werr = tx.AbortHandoff(id)
		return werr
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, aborted
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "aborted handoff %s (%s)\n", aborted.HandoffID, aborted.Role)
		return err
	}
	return report(env, asJSON, r)
}

func runHandoffStatus(ctx context.Context, env Env, role string, all, asJSON bool) int {
	r := reply{command: "handoff status", outcome: OutcomeError}
	if role != "" {
		if err := store.ValidRole(role); err != nil {
			r.failure = storeFailure(err)
			return report(env, asJSON, r)
		}
	}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var rows []store.HandoffRecord
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		rows, err = s.Handoffs(role, all)
		return err
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, handoffStatusJSON{Handoffs: rows}
	r.human = func(w io.Writer) error {
		if len(rows) == 0 {
			_, err := fmt.Fprintln(w, "no handoffs")
			return err
		}
		for _, h := range rows {
			if _, err := fmt.Fprintf(w, "%-36s %-14s %-10s %-6s from=%-8s to=%s\n",
				h.HandoffID, h.Role, h.State, h.TargetKind, h.FromPaneID, h.ToPaneID); err != nil {
				return err
			}
		}
		return nil
	}
	return report(env, asJSON, r)
}

type arrangeMetaResult struct {
	PaneID      string `json:"pane_id"`
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Moved       bool   `json:"moved"`
	Label       string `json:"label,omitempty"`
	Renamed     bool   `json:"renamed"`
}

func newHandoffArrangeMetaCmd(env Env) *cobra.Command {
	var paneID, label string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "arrange-meta [--pane PANE_ID] [--label LABEL]",
		Short: "Place active role tabs first in Meta and Lead order and apply Meta's tab label",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHandoffArrangeMeta(cmd.Context(), env, paneID, label, asJSON))
		},
	}
	cmd.Flags().StringVar(&paneID, "pane", "", "meta pane ID (defaults to live meta agent in herdr or roles table)")
	cmd.Flags().StringVar(&label, "label", "", "tab label override (defaults to handoff.meta_tab_label in config)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func validateMetaTabLabel(label string) error {
	if strings.ContainsFunc(label, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
		return fmt.Errorf("tab label contains control character")
	}
	trimmed := strings.TrimSpace(label)
	if trimmed == "" {
		return nil
	}
	if strings.HasPrefix(trimmed, "-") {
		return fmt.Errorf("tab label must not start with '-'")
	}
	return nil
}

func runHandoffArrangeMeta(ctx context.Context, env Env, paneFlag, labelFlag string, asJSON bool) int {
	r := reply{command: "handoff arrange-meta", outcome: OutcomeError}
	if err := validateMetaTabLabel(labelFlag); err != nil {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("invalid --label: %v", err),
			next:    "Pass a non-option tab label without control characters."}
		return report(env, asJSON, r)
	}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	effectiveLabel := strings.TrimSpace(labelFlag)
	if effectiveLabel == "" {
		effectiveLabel = strings.TrimSpace(d.cfg.Handoff.MetaTabLabel)
	}
	if err := validateMetaTabLabel(effectiveLabel); err != nil {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("invalid meta tab label: %v", err),
			next:    "Fix handoff.meta_tab_label in config or pass a valid --label."}
		return report(env, asJSON, r)
	}
	var stored store.RoleRecord
	var hasStored bool
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var rerr error
		stored, hasStored, rerr = s.Role(store.Meta)
		return rerr
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}

	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Retry when 'herdr agent list' answers."}
		return report(env, asJSON, r)
	}

	wantPane := strings.TrimSpace(paneFlag)
	var target *herdr.Agent
	for i := range agents {
		if wantPane != "" {
			if agents[i].PaneID == wantPane {
				target = &agents[i]
				break
			}
		} else if agents[i].Name == store.Meta {
			target = &agents[i]
			break
		}
	}
	if target == nil && wantPane == "" && hasStored && stored.PaneID != "" {
		for i := range agents {
			if agents[i].PaneID == stored.PaneID {
				target = &agents[i]
				break
			}
		}
	}
	if target == nil {
		r.failure = &failure{code: store.CodeRoleNotFound, scope: "orchestration", exit: ExitRefused,
			message: "meta pane is not live in herdr",
			next:    "Pass --pane <pane_id> or start meta in herdr first."}
		return report(env, asJSON, r)
	}
	if target.Name != "" && target.Name != store.Meta {
		r.failure = &failure{code: store.CodeHandoffInvalid, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("pane %s is named %q, cannot arrange as %q", target.PaneID, target.Name, store.Meta),
			next:    "Pass the meta pane ID or omit --pane to target the live meta agent."}
		return report(env, asJSON, r)
	}

	agentKind := target.Agent
	if agentKind == "" && hasStored {
		agentKind = stored.AgentKind
	}

	res, err := arrangeMetaTab(ctx, env, d.root, d.local.MachineID, target.PaneID, true, effectiveLabel)
	if err != nil {
		if res.TabID != "" {
			_ = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
				return tx.RebindRolePane(store.Meta, res.PaneID, res.TabID, res.WorkspaceID, agentKind)
			})
		}
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Check herdr tab/pane state and retry."}
		return report(env, asJSON, r)
	}

	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		return tx.RebindRolePane(store.Meta, res.PaneID, res.TabID, res.WorkspaceID, agentKind)
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}

	r.outcome, r.data = OutcomeOK, res
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "meta pane %s placed in tab %s (moved=%t label=%q)\n",
			res.PaneID, res.TabID, res.Moved, res.Label)
		return err
	}
	return report(env, asJSON, r)
}

func arrangeMetaTab(ctx context.Context, env Env, storeRoot, machineID, paneID string, arrange bool, label string) (arrangeMetaResult, error) {
	return arrangeRoleTab(ctx, env, storeRoot, machineID, store.Meta, paneID, arrange, label)
}

func arrangeRoleTab(ctx context.Context, env Env, storeRoot, machineID, roleName, paneID string, arrange bool, label string) (arrangeMetaResult, error) {
	res := arrangeMetaResult{PaneID: paneID}
	trimmedLabel := strings.TrimSpace(label)
	if !arrange && trimmedLabel == "" {
		return res, nil
	}
	if env.Runner == nil {
		return res, fmt.Errorf("herdr runner unavailable")
	}
	var activeRoles []store.RoleRecord
	if arrange {
		if err := store.Read(ctx, storeRoot, func(s *store.Snapshot) error {
			var err error
			activeRoles, err = s.Roles()
			return err
		}); err != nil {
			return res, fmt.Errorf("read active roles before arranging tabs: %w", err)
		}
	}
	client := herdr.Client{Runner: env.Runner}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		return res, err
	}
	paneByID := make(map[string]herdr.Pane, len(panes))
	for _, pane := range panes {
		paneByID[pane.PaneID] = pane
		if pane.PaneID == paneID {
			res.TabID, res.WorkspaceID = pane.TabID, pane.WorkspaceID
		}
	}
	if res.TabID == "" || res.WorkspaceID == "" {
		return res, fmt.Errorf("pane %s is missing a live tab or workspace", paneID)
	}
	if arrange {
		tabs, err := client.TabList(ctx, res.WorkspaceID)
		if err != nil {
			return res, err
		}
		ranks := make(map[string]int, len(tabs))
		for _, role := range activeRoles {
			if role.State != store.RoleActive || (role.Tier != store.TierMeta && role.Tier != store.TierLead) ||
				(role.Machine != "" && role.Machine != "local" && role.Machine != machineID) || role.Role == roleName || role.PaneID == "" {
				continue
			}
			pane, ok := paneByID[role.PaneID]
			if !ok || pane.WorkspaceID != res.WorkspaceID {
				continue
			}
			rank := -1
			if role.Tier == store.TierMeta || role.Role == store.Meta {
				rank = -2
			}
			ranks[pane.TabID] = min(ranks[pane.TabID], rank)
		}
		rank := -1
		if roleName == store.Meta {
			rank = -2
		}
		ranks[res.TabID] = min(ranks[res.TabID], rank)
		ordered := slices.Clone(tabs)
		slices.SortStableFunc(ordered, func(a, b herdr.Tab) int { return ranks[a.TabID] - ranks[b.TabID] })
		socketPath := herdr.ResolveSocketPath(env.Getenv)
		for i, want := range ordered {
			if tabs[i].TabID == want.TabID {
				continue
			}
			from := slices.IndexFunc(tabs, func(tab herdr.Tab) bool { return tab.TabID == want.TabID })
			if err := herdr.MoveTab(ctx, socketPath, want.TabID, i); err != nil {
				return res, err
			}
			copy(tabs[i+1:from+1], tabs[i:from])
			tabs[i] = want
			res.Moved = true
		}
	}
	if trimmedLabel != "" && res.TabID != "" {
		if err := client.TabRename(ctx, res.TabID, trimmedLabel); err != nil {
			return res, err
		}
		res.Label = trimmedLabel
		res.Renamed = true
	}
	return res, nil
}

func arrangeRoleOnStart(ctx context.Context, env Env, h hook) {
	roleName := h.role
	enforceFirstTab := false
	label := ""
	if roleName == store.Meta {
		enforceFirstTab = h.d.cfg.Handoff.MetaFirstTab
		label = h.d.cfg.Handoff.MetaTabLabel
	} else {
		if !h.d.cfg.Handoff.LeadFirstTab {
			return
		}
		var activeLead bool
		if err := store.Read(ctx, h.d.root, func(s *store.Snapshot) error {
			role, ok, err := s.Role(roleName)
			activeLead = ok && role.State == store.RoleActive && role.Tier == store.TierLead
			return err
		}); err != nil || !activeLead {
			return
		}
		enforceFirstTab = true
	}
	if !enforceFirstTab && strings.TrimSpace(label) == "" {
		return
	}
	paneID := strings.TrimSpace(h.paneID)
	if paneID == "" {
		paneID = strings.TrimSpace(env.Getenv("HERDR_PANE_ID"))
	}
	if paneID == "" || env.Runner == nil {
		return
	}
	mctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	agents, err := (herdr.Client{Runner: env.Runner}).AgentList(mctx)
	if err != nil {
		return
	}
	var target *herdr.Agent
	for i := range agents {
		if agents[i].PaneID == paneID {
			target = &agents[i]
			break
		}
	}
	if target == nil {
		return
	}
	res, err := arrangeRoleTab(mctx, env, h.d.root, h.d.local.MachineID, roleName, target.PaneID, enforceFirstTab, label)
	if res.TabID == "" {
		return
	}
	var arrangedRole store.RoleRecord
	_ = h.write(mctx, env, func(tx *store.Tx) error {
		cur, ok, rerr := tx.Role(roleName)
		if rerr != nil {
			return rerr
		}
		if roleName != store.Meta && (!ok || cur.State != store.RoleActive || cur.Tier != store.TierLead) {
			return nil
		}
		arrangedRole = cur
		arrangedRole.PaneID = res.PaneID
		arrangedRole.TabID = res.TabID
		arrangedRole.WorkspaceID = res.WorkspaceID
		if ok && cur.PaneID == res.PaneID && cur.TabID == res.TabID && cur.WorkspaceID == res.WorkspaceID {
			return nil
		}
		agentKind := target.Agent
		if agentKind == "" && ok {
			agentKind = cur.AgentKind
		}
		return tx.RebindRolePane(roleName, res.PaneID, res.TabID, res.WorkspaceID, agentKind)
	})
	if err == nil && roleName != store.Meta && arrangedRole.Tier == store.TierLead {
		syncPaneTabTitle(mctx, env, arrangedRole.PaneID)
	}
}
