package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/policy"
	"github.com/herdarchy-dev/herdarchy/internal/reconcile"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/tabtitle"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

func newWorkerCmd(env Env) *cobra.Command {
	return newParent(
		"worker",
		"Spawn, adopt, inspect, and collect roles in the agent hierarchy",
		newWorkerSpawnCmd(env),
		newWorkerAdoptCmd(env),
		newWorkerListCmd(env),
		newWorkerCollectCmd(env),
	)
}

type workerSpawnOpts struct {
	name                string
	nameSet             bool
	kind                string
	kindSet             bool
	profile             string
	profileSet          bool
	tier                string
	workflow            string
	maxRework           int
	maxReworkSet        bool
	task                string
	project             string
	engine              string
	implementation      bool
	repo                string
	branch              string
	base                string
	workspace           string
	cwd                 string
	ask                 string
	askSet              bool
	promptFile          string
	due                 string
	after               []string
	taskLinkID          string
	timeout             time.Duration
	allowPolicyOverride bool
	asJSON              bool
	extraArgs           []string
}

func newWorkerSpawnCmd(env Env) *cobra.Command {
	var o workerSpawnOpts
	cmd := &cobra.Command{
		Use:   "spawn [NAME] [flags] [-- AGENT_ARGS...]",
		Short: "Spawn a Worker or sub-Lead in a herdr tab or dedicated Git worktree workspace",
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			nameEnd := len(args)
			if dashAt := cmd.Flags().ArgsLenAtDash(); dashAt >= 0 {
				nameEnd = dashAt
				o.extraArgs = args[dashAt:]
			}
			if nameEnd > 0 {
				o.name, o.nameSet = args[0], true
				if cmd.Flags().ArgsLenAtDash() < 0 && nameEnd > 1 {
					o.extraArgs = args[1:]
				}
			}
			o.kindSet = cmd.Flags().Changed("kind")
			o.profileSet = cmd.Flags().Changed("profile")
			o.askSet = cmd.Flags().Changed("ask")
			o.maxReworkSet = cmd.Flags().Changed("max-rework")
			return done(runWorkerSpawn(cmd.Context(), env, o))
		},
	}
	cmd.Flags().StringVar(&o.kind, "kind", "", "agent kind: claude, codex, or agy (required for workers; lead kinds must be in spawn.lead_allowed_kinds)")
	cmd.Flags().StringVar(&o.profile, "profile", "", "named launch profile from private [spawn.profiles]")
	cmd.Flags().StringVar(&o.tier, "as", store.TierWorker, "hierarchy tier for the new role: worker or lead")
	cmd.Flags().StringVar(&o.workflow, "workflow", "", "bounded implementation workflow: impl-review or impl-review-pr")
	cmd.Flags().IntVar(&o.maxRework, "max-rework", 0, "maximum REJECT reviews before escalation (requires --workflow; defaults to 3)")
	cmd.Flags().StringVar(&o.task, "task", "", "short task slug used to generate a worker name")
	cmd.Flags().StringVar(&o.project, "project", "", "project slug used to generate a lead name (defaults from the caller's working directory, not --repo)")
	cmd.Flags().StringVar(&o.engine, "engine", "", "worker engine name when it cannot be inferred from the selected model")
	cmd.Flags().BoolVar(&o.implementation, "implementation", false, "create a dedicated Git worktree workspace (requires --repo and --branch)")
	cmd.Flags().StringVar(&o.repo, "repo", "", "Git repository root (required with --as lead and with --implementation)")
	cmd.Flags().StringVar(&o.branch, "branch", "", "branch name for --implementation worktree creation")
	cmd.Flags().StringVar(&o.base, "base", "", "optional base ref for --implementation worktree creation")
	cmd.Flags().StringVar(&o.workspace, "workspace", "", "herdr workspace for a lead when the repository has multiple main workspaces")
	cmd.Flags().StringVar(&o.cwd, "cwd", "", "working directory for non-implementation tab (defaults to parent CWD)")
	cmd.Flags().StringVar(&o.ask, "ask", "", "optional initial ask body to file immediately after startup")
	cmd.Flags().StringVar(&o.promptFile, "prompt-file", "", "optional file containing the initial ask body")
	cmd.Flags().StringVar(&o.due, "due", "+30m", "due time for the initial ask (+DURATION or RFC 3339)")
	cmd.Flags().StringArrayVar(&o.after, "after", nil, "dependency reference that must complete before the initial ask wakes its recipient (repeatable)")
	cmd.Flags().StringVar(&o.taskLinkID, "task-id", "", "optional external task ID linked to the initial ask")
	cmd.Flags().DurationVar(&o.timeout, "timeout", 60*time.Second, "startup timeout, applied to the wait for the new pane's shell and then to herdr agent start")
	cmd.Flags().BoolVar(&o.allowPolicyOverride, "allow-policy-override", false, "allow explicit agent args that differ from configured [worker] defaults")
	cmd.Flags().BoolVar(&o.asJSON, "json", false, "write the result as JSON")
	cmd.MarkFlagsMutuallyExclusive("ask", "prompt-file")
	return writesResult(cmd)
}

func newWorkerListCmd(env Env) *cobra.Command {
	var tree, all, asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List tracked roles and their live herdr state",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runWorkerList(cmd.Context(), env, tree, all, asJSON))
		},
	}
	cmd.Flags().BoolVar(&tree, "tree", false, "display the parent-child hierarchy as an indented tree")
	cmd.Flags().BoolVar(&all, "all", false, "include collected and closed roles")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func newWorkerCollectCmd(env Env) *cobra.Command {
	var keepOpen, closePane, removeWorktree, force, asJSON bool
	cmd := &cobra.Command{
		Use:   "collect NAME",
		Short: "Collect a finished role and close its tab or clean worktree after safety checks",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runWorkerCollect(cmd.Context(), env, args[0], keepOpen, closePane, removeWorktree, force, asJSON))
		},
	}
	cmd.Flags().BoolVar(&keepOpen, "keep-open", false, "mark the role collected without closing its herdr tab or removing its linked worktree")
	cmd.Flags().BoolVar(&closePane, "close", false, "close the role's herdr tab or workspace (default for tab roles unless --keep-open)")
	cmd.Flags().BoolVar(&removeWorktree, "remove-worktree", false, "remove a clean linked Git worktree workspace (default for worktree roles unless --keep-open)")
	cmd.Flags().BoolVar(&force, "force", false, "override open-ask and active-child refusals; a worktree with uncommitted changes is never removed (commit or stash first, or use --keep-open)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.MarkFlagsMutuallyExclusive("keep-open", "close")
	cmd.MarkFlagsMutuallyExclusive("keep-open", "remove-worktree")
	return writesResult(cmd)
}

type workerAdoptOpts struct {
	name      string
	rename    string
	project   string
	paneID    string
	tier      string
	tierSet   bool
	parent    string
	parentSet bool
	kind      string
	repo      string
	worktree  string
	asJSON    bool
}

func newWorkerAdoptCmd(env Env) *cobra.Command {
	var o workerAdoptOpts
	cmd := &cobra.Command{
		Use:   "adopt NAME [--rename NEW] [--pane PANE_ID] [--as lead|worker|meta] [--parent ROLE]",
		Short: "Register an already-running herdr agent (such as a manually started orchestrator) into the store",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			o.name = args[0]
			o.tierSet = cmd.Flags().Changed("as")
			o.parentSet = cmd.Flags().Changed("parent")
			return done(runWorkerAdopt(cmd.Context(), env, o))
		},
	}
	cmd.Flags().StringVar(&o.paneID, "pane", "", "herdr pane ID (defaults to live herdr agent named NAME)")
	cmd.Flags().StringVar(&o.tier, "as", "", "hierarchy tier: meta, lead, or worker (defaults to meta for meta, worker when --parent is set, else lead)")
	cmd.Flags().StringVar(&o.parent, "parent", "", "parent role name (required for --as worker; defaults to meta for --as lead)")
	cmd.Flags().StringVar(&o.kind, "kind", "", "agent kind override when herdr does not report it: claude, codex, or agy")
	cmd.Flags().StringVar(&o.rename, "rename", "", "rename the adopted role to NEW")
	cmd.Flags().StringVar(&o.project, "project", "", "project name recorded for the role")
	cmd.Flags().StringVar(&o.repo, "repo", "", "optional Git repository root for worktree-backed roles")
	cmd.Flags().StringVar(&o.worktree, "worktree", "", "optional linked Git worktree checkout path")
	cmd.Flags().BoolVar(&o.asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runWorkerAdopt(ctx context.Context, env Env, o workerAdoptOpts) int {
	r := reply{command: "worker adopt", outcome: OutcomeError}
	if err := store.ValidRole(o.name); err != nil {
		r.failure = storeFailure(err)
		return report(env, o.asJSON, r)
	}
	newRole := o.name
	if o.rename != "" {
		newRole = o.rename
	}
	if err := validAdoptName(newRole); err != nil {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitRefused,
			message: err.Error(), next: "Use a role name matching herdr's lowercase name grammar."}
		return report(env, o.asJSON, r)
	}
	if o.rename != "" && newRole == o.name {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: "--rename must differ from the current role name", next: "Omit --rename or pass a different destination name."}
		return report(env, o.asJSON, r)
	}
	tier := strings.TrimSpace(o.tier)
	if o.tierSet && tier == "" {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: "--as cannot be empty",
			next:    "Pass --as meta, --as lead, or --as worker, or omit --as."}
		return report(env, o.asJSON, r)
	}
	parent := strings.TrimSpace(o.parent)
	if o.kind != "" && o.kind != "claude" && o.kind != "codex" && o.kind != "agy" {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("--kind must be claude, codex, or agy (got %q)", o.kind),
			next:    "Pass --kind claude, --kind codex, or --kind agy."}
		return report(env, o.asJSON, r)
	}
	var repoAbs, wtAbs string
	if strings.TrimSpace(o.repo) != "" {
		var err error
		repoAbs, err = filepath.Abs(o.repo)
		if err != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("resolve --repo %q: %v", o.repo, err),
				next:    "Pass a valid path for --repo."}
			return report(env, o.asJSON, r)
		}
	}
	if strings.TrimSpace(o.worktree) != "" {
		var err error
		wtAbs, err = filepath.Abs(o.worktree)
		if err != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("resolve --worktree %q: %v", o.worktree, err),
				next:    "Pass a valid path for --worktree."}
			return report(env, o.asJSON, r)
		}
	}

	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, o.asJSON, r)
	}

	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Retry when 'herdr agent list' answers."}
		return report(env, o.asJSON, r)
	}

	wantPane := strings.TrimSpace(o.paneID)
	var matches []herdr.Agent
	for _, a := range agents {
		if wantPane != "" {
			if a.PaneID == wantPane {
				matches = append(matches, a)
			}
		} else if a.Name == o.name {
			matches = append(matches, a)
		}
	}
	if len(matches) == 0 {
		msg := fmt.Sprintf("no live herdr agent named %q found", o.name)
		if wantPane != "" {
			msg = fmt.Sprintf("pane %q is not a live agent in herdr", wantPane)
		}
		r.failure = &failure{code: store.CodeRoleNotFound, scope: "orchestration", exit: ExitRefused,
			message: msg,
			next:    "Verify 'herdr agent list' and pass --pane <pane_id> if the agent is unnamed."}
		return report(env, o.asJSON, r)
	}
	if len(matches) > 1 {
		r.failure = &failure{code: store.CodeHierarchyRefused, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("multiple live herdr agents match %q; disambiguate with --pane", o.name),
			next:    "Re-run with --pane <pane_id> selecting the exact pane to adopt."}
		return report(env, o.asJSON, r)
	}
	target := matches[0]
	if target.Name != "" && target.Name != o.name {
		r.failure = &failure{code: store.CodeHierarchyRefused, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("pane %s is already named %q in herdr, cannot adopt as %q", target.PaneID, target.Name, o.name),
			next:    "Adopt it under its existing herdr name or rename it explicitly first."}
		return report(env, o.asJSON, r)
	}
	for _, a := range agents {
		if a.Name == o.name && a.PaneID != target.PaneID {
			r.failure = &failure{code: store.CodeHierarchyRefused, scope: "orchestration", exit: ExitRefused,
				message: fmt.Sprintf("another live herdr pane (%s) is already named %q", a.PaneID, o.name),
				next:    "Choose a distinct role name or adopt the existing named pane instead."}
			return report(env, o.asJSON, r)
		}
		if o.rename != "" && a.Name == newRole && a.PaneID != target.PaneID {
			r.failure = &failure{code: store.CodeHierarchyRefused, scope: "orchestration", exit: ExitRefused,
				message: fmt.Sprintf("another live herdr pane (%s) is already named %q", a.PaneID, newRole),
				next:    "Choose a distinct destination role name."}
			return report(env, o.asJSON, r)
		}
	}
	if o.rename != "" && target.Status != "idle" && target.Status != "done" {
		r.failure = &failure{code: "rename_busy", scope: "orchestration", exit: ExitTempFail,
			message: fmt.Sprintf("pane %s is %s; rename requires an idle or done agent", target.PaneID, target.Status),
			next:    "Wait until the agent is idle or done, then retry the adopt."}
		return report(env, o.asJSON, r)
	}

	detected := strings.TrimSpace(target.Agent)
	if detected == "unknown" {
		detected = ""
	}
	if o.kind != "" && detected != "" && o.kind != detected {
		r.failure = &failure{code: store.CodeHierarchyRefused, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("pane %s runs %q in herdr, conflicting with --kind %q", target.PaneID, detected, o.kind),
			next:    "Omit --kind or pass the matching agent kind."}
		return report(env, o.asJSON, r)
	}
	kind := detected
	if kind == "" {
		kind = o.kind
	}
	if kind != "claude" && kind != "codex" && kind != "agy" {
		r.failure = &failure{code: store.CodeHierarchyRefused, scope: "orchestration", exit: ExitRefused,
			message: fmt.Sprintf("pane %s has unrecognized agent kind %q", target.PaneID, kind),
			next:    "Pass --kind claude|codex|agy if herdr did not detect the agent kind."}
		return report(env, o.asJSON, r)
	}

	var adoptRec store.RoleRecord
	var warnings []string
	liveMetaWS := ""
	for _, a := range agents {
		if a.Name == store.Meta && a.WorkspaceID != "" {
			liveMetaWS = a.WorkspaceID
			break
		}
	}
	// Pre-validate against the store before mutating herdr (e.g. renaming an unnamed pane).
	// On an idempotent same-pane re-adopt with omitted --as/--parent, preserve stored values.
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		effTier := tier
		effParent := parent
		sameActivePane := false
		if existing, ok, err := s.Role(o.name); err != nil {
			return err
		} else if ok && existing.State == store.RoleActive && existing.PaneID == target.PaneID {
			sameActivePane = true
			if !o.tierSet {
				effTier = existing.Tier
			}
			if !o.parentSet {
				effParent = existing.ParentRole
			}
		}
		if effTier == "" {
			switch {
			case o.name == store.Meta:
				effTier = store.TierMeta
			case effParent != "":
				effTier = store.TierWorker
			default:
				effTier = store.TierLead
			}
		}
		if effTier == store.TierLead {
			if o.parentSet && parent == "" {
				return &store.Error{
					Code: store.CodeHierarchyRefused,
					Err:  fmt.Errorf("--parent cannot be empty for --as lead"),
					Next: "Omit --parent to default to meta for a new lead, or use 'herdarchy role move <ROLE> --parent meta' for an already tracked lead.",
				}
			}
			if effParent == "" && !sameActivePane {
				effParent = store.Meta
			}
			if target.WorkspaceID != "" {
				metaWS := liveMetaWS
				if metaWS == "" {
					metaRec, metaOK, err := s.Role(store.Meta)
					if err != nil {
						return err
					}
					if metaOK && metaRec.State == store.RoleActive {
						metaWS = metaRec.WorkspaceID
					}
				}
				if target.WorkspaceID == metaWS {
					if d.cfg.Hierarchy.Mode == policy.ModeEnforce {
						return &store.Error{
							Code: store.CodeHierarchyRefused,
							Err:  fmt.Errorf("cannot adopt lead %q in meta's active workspace %q when [hierarchy] mode = enforce", newRole, target.WorkspaceID),
							Next: "Open the lead in its own workspace via 'herdarchy worker spawn --as lead --kind <claude|codex|agy> --repo <PATH>' (or, if already tracked, move it with 'herdarchy role move <ROLE> --workspace <WS_ID>').",
						}
					}
					warnings = append(warnings, fmt.Sprintf("lead %q is in meta's active workspace %q; relocate it with 'herdarchy role move %s --workspace <WS_ID>'", newRole, target.WorkspaceID, newRole))
				}
			}
		}
		adoptRec = store.RoleRecord{
			Role:         o.name,
			ParentRole:   effParent,
			Tier:         effTier,
			Machine:      d.local.MachineID,
			PaneID:       target.PaneID,
			TabID:        target.TabID,
			WorkspaceID:  target.WorkspaceID,
			WorktreePath: wtAbs,
			RepoRoot:     repoAbs,
			Project:      o.project,
			AgentKind:    kind,
		}
		if err := s.CanAdopt(adoptRec); err != nil {
			return err
		}
		if o.rename != "" {
			if newRole != o.name {
				if existing, ok, err := s.Role(newRole); err != nil {
					return err
				} else if ok {
					state := reconcile.NormalizeRoleState(existing, env.Now())
					if state != reconcile.RoleClosed && state != reconcile.RoleCollected {
						return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("role %q already exists as %s", newRole, existing.State)}
					}
					children, err := s.ActiveChildren(newRole)
					if err != nil {
						return err
					}
					if len(children) > 0 {
						return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("role %q still has active child role(s): %s", newRole, strings.Join(children, ", "))}
					}
					if _, open, err := s.OpenHandoffForRole(newRole); err != nil {
						return err
					} else if open {
						return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("role %q has an open handoff", newRole)}
					}
				}
			}
			if _, open, err := s.OpenHandoffForRole(o.name); err != nil {
				return err
			} else if open {
				return &store.Error{Code: store.CodeHandoffInvalid, Err: fmt.Errorf("role %q has an open handoff", o.name)}
			}
		}
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, o.asJSON, r)
	}

	// If adopting an unnamed pane by --pane, name it in herdr so mail hooks resolve its role.
	if target.Name == "" {
		if err := client.AgentRename(ctx, target.PaneID, o.name); err != nil {
			r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
				message: err.Error(),
				next:    "Retry when herdr can rename the pane."}
			return report(env, o.asJSON, r)
		}
	}

	var saved store.RoleRecord
	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var werr error
		saved, werr = tx.AdoptRole(adoptRec)
		return werr
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, o.asJSON, r)
	}
	if o.rename != "" {
		err := renameHerdrWithRollback(ctx, client, target.PaneID, o.name, newRole, func(beforeApply func() error) error {
			return store.RenameRole(ctx, d.root, d.seed(), env.Now(), o.name, newRole, beforeApply)
		})
		if err != nil {
			r.failure = &failure{code: "role_rename_failed", scope: "orchestration", exit: ExitTempFail,
				message: err.Error(), next: "Retry after herdr and the role store are available."}
			return report(env, o.asJSON, r)
		}
		if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
			var ok bool
			var err error
			saved, ok, err = s.Role(newRole)
			if err != nil {
				return err
			}
			if !ok {
				return fmt.Errorf("renamed role %q is missing", newRole)
			}
			return nil
		}); err != nil {
			r.failure = storeFailure(err)
			return report(env, o.asJSON, r)
		}
	}
	if d.cfg.Handoff.LeadFirstTab && saved.State == store.RoleActive && saved.Tier == store.TierLead {
		arranged, arrangeErr := arrangeRoleTab(ctx, env, d.root, d.local.MachineID, saved.Role, saved.PaneID, true, "")
		tabID, workspaceID := arranged.TabID, arranged.WorkspaceID
		if tabID == "" {
			tabID = saved.TabID
		}
		if workspaceID == "" {
			workspaceID = saved.WorkspaceID
		}
		if tabID != saved.TabID || workspaceID != saved.WorkspaceID {
			if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
				return tx.RebindRolePane(saved.Role, saved.PaneID, tabID, workspaceID, saved.AgentKind)
			}); err != nil {
				r.failure = storeFailure(err)
				return report(env, o.asJSON, r)
			}
			saved.TabID, saved.WorkspaceID = tabID, workspaceID
		}
		if arrangeErr != nil {
			warnings = append(warnings, fmt.Sprintf("lead %q first-tab layout warning: %v", saved.Role, arrangeErr))
		} else {
			syncPaneTabTitle(ctx, env, saved.PaneID)
		}
	} else {
		syncPaneTabTitle(ctx, env, saved.PaneID)
	}
	syncDedicatedWorkspaceLabel(ctx, client, d.root, saved)

	r.outcome = OutcomeOK
	r.data = struct {
		store.RoleRecord
		Warnings []string `json:"warnings,omitempty"`
	}{RoleRecord: saved, Warnings: warnings}
	r.human = func(w io.Writer) error {
		if env.Stderr != nil {
			for _, msg := range warnings {
				fmt.Fprintf(env.Stderr, "warning: %s\n", msg)
			}
		}
		_, err := fmt.Fprintf(w, "adopted %s (%s, %s) on pane %s tab %s\n",
			saved.Role, saved.Tier, saved.AgentKind, saved.PaneID, saved.TabID)
		return err
	}
	return report(env, o.asJSON, r)
}

// renameHerdrWithRollback supplies the live rename only after the store has
// reserved the name. If the store move fails, it restores the prior herdr name.
func renameHerdrWithRollback(ctx context.Context, client herdr.Client, paneID, oldName, newName string, updateStore func(func() error) error) error {
	renamed := false
	err := updateStore(func() error {
		if err := client.AgentRename(ctx, paneID, newName); err != nil {
			return err
		}
		renamed = true
		return nil
	})
	if err != nil && renamed {
		if rollbackErr := client.AgentRename(ctx, paneID, oldName); rollbackErr != nil {
			return fmt.Errorf("store role rename failed: %w; herdr rollback failed: %v", err, rollbackErr)
		}
	}
	return err
}

func validAdoptName(name string) error {
	if len(name) < 1 || len(name) > 32 || name[0] < 'a' || name[0] > 'z' {
		return fmt.Errorf("role name %q must start with a lowercase letter and be at most 32 characters", name)
	}
	for _, c := range name[1:] {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			return fmt.Errorf("role name %q contains a character outside herdr's lowercase name grammar", name)
		}
	}
	return nil
}

type workerSpawnJSON struct {
	Role      store.RoleRecord `json:"role"`
	InitialID string           `json:"initial_ask_id,omitempty"`
}

func validGitRefArg(s string) bool {
	if s == "" || s[0] == '-' {
		return false
	}
	for _, r := range s {
		if r <= 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

func namePolicyFailure(err error) *failure {
	next := "Pass --task and either a configured model or --engine for a worker, or pass --project for a lead."
	if strings.Contains(err.Error(), "NAME ") {
		next = "Pass the generated role name shown in the error, or omit NAME."
	}
	return &failure{code: "name_policy", scope: "policy", exit: ExitRefused,
		message: err.Error(), next: next}
}

func selectedModel(args []string, fallback string) string {
	model := ""
	for i := 0; i < len(args); i++ {
		switch {
		case args[i] == "-m" || args[i] == "--model":
			if i+1 < len(args) {
				model = args[i+1]
				i++
			}
		case strings.HasPrefix(args[i], "-m="):
			model = strings.TrimPrefix(args[i], "-m=")
		case strings.HasPrefix(args[i], "--model="):
			model = strings.TrimPrefix(args[i], "--model=")
		}
	}
	if model == "" {
		return fallback
	}
	return model
}

func generatedWorkerName(ctx context.Context, env Env, o workerSpawnOpts, cfg config.Config, parentCWD string) (string, error) {
	var generated string
	switch o.tier {
	case store.TierWorker:
		if o.project != "" {
			return "", errors.New("--project applies only to --as lead")
		}
		engine := o.engine
		if engine == "" {
			model := selectedModel(o.extraArgs, cfg.Worker.DefaultModel)
			var err error
			engine, err = policy.Engine(model, cfg.Naming.Engines)
			if err != nil {
				return "", err
			}
		}
		var err error
		generated, err = policy.WorkerName(engine, o.task, cfg.Naming.Engines)
		if err != nil {
			return "", err
		}
	case store.TierLead:
		if o.task != "" || o.engine != "" {
			return "", errors.New("--task and --engine apply only to worker names")
		}
		dir := parentCWD
		if o.cwd != "" {
			dir = o.cwd
		}
		origin := ""
		if dir != "" && o.project == "" {
			if out, err := env.Runner.Run(ctx, "git", "-C", dir, "remote", "get-url", "origin"); err == nil {
				origin = strings.TrimSpace(string(out))
			}
		}
		project, err := policy.Project(o.project, origin, dir)
		if err != nil {
			return "", err
		}
		generated, err = policy.LeadName(project)
		if err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("--as must be %q or %q", store.TierWorker, store.TierLead)
	}
	if o.nameSet && o.name != generated {
		return "", fmt.Errorf("NAME %q does not match generated name %q", o.name, generated)
	}
	return generated, nil
}

func gitWorktreeCWD(ctx context.Context, runner command.Runner, cwd string) bool {
	if cwd == "" {
		return false
	}
	out, err := runner.Run(ctx, "git", "-C", cwd, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func primaryWorkspace(ctx context.Context, client herdr.Client, repo, requested string) (string, bool, error) {
	workspaces, err := client.WorkspaceList(ctx)
	if err != nil {
		return "", false, err
	}
	var matches []herdr.Workspace
	repoRoot := canonicalPath(repo)
	for _, workspace := range workspaces {
		if workspace.Worktree != nil {
			if workspace.Worktree.IsLinkedWorktree {
				continue
			}
			if slices.Contains(repoPathIdentities(workspace.Worktree.RepoRoot, workspace.Worktree.CheckoutPath), repoRoot) {
				matches = append(matches, workspace)
			}
			continue
		}
		if workspace.WorkspaceID == "" {
			continue
		}
		panes, err := client.PaneList(ctx, workspace.WorkspaceID)
		if err != nil {
			return "", false, err
		}
		for _, pane := range panes {
			if pane.WorkspaceID != "" && pane.WorkspaceID != workspace.WorkspaceID {
				continue
			}
			if mainCheckoutCWD(ctx, client.Runner, repoRoot, pane.CWD) ||
				mainCheckoutCWD(ctx, client.Runner, repoRoot, pane.ForegroundCWD) {
				matches = append(matches, workspace)
				break
			}
		}
	}
	if requested != "" {
		for _, workspace := range matches {
			if workspace.WorkspaceID == requested {
				return workspace.WorkspaceID, false, nil
			}
		}
		return "", false, fmt.Errorf("workspace %q is not a main workspace for repository %q", requested, repo)
	}
	switch len(matches) {
	case 0:
		return "", true, nil
	case 1:
		if matches[0].WorkspaceID == "" {
			return "", false, errors.New("main workspace has no workspace ID")
		}
		return matches[0].WorkspaceID, false, nil
	default:
		return "", false, fmt.Errorf("repository %q has multiple main workspaces", repo)
	}
}

func mainCheckoutCWD(ctx context.Context, runner command.Runner, repoRoot, cwd string) bool {
	repoRoot, cwd = canonicalPath(repoRoot), canonicalPath(cwd)
	if !pathWithin(repoRoot, cwd) {
		return false
	}
	out, err := runner.Run(ctx, "git", "-C", cwd, "rev-parse", "--show-toplevel")
	return err == nil && canonicalPath(string(out)) == repoRoot
}

func ensureLeadDirectory(dir string) error {
	if err := safefs.PrivateDir(dir); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	return safefs.PrivateDir(dir)
}

func placementRefusal(message, next string) *failure {
	return &failure{code: "placement_refused", scope: "placement", exit: ExitRefused, message: message, next: next}
}

func spawnProfileOrder(spawn config.SpawnConfig, tier string) []string {
	switch tier {
	case store.TierWorker:
		return spawn.WorkerProfileOrder
	case store.TierLead:
		return spawn.LeadProfileOrder
	default:
		return nil
	}
}

func spawnProfileTierName(tier string) string {
	if tier == store.TierLead {
		return "lead"
	}
	return "worker"
}

func runWorkerSpawn(ctx context.Context, env Env, o workerSpawnOpts) int {
	r := reply{command: "worker spawn", outcome: OutcomeError}
	reject := func(message, next string) int {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: message, next: next}
		return report(env, o.asJSON, r)
	}
	if o.workflow != "" && o.workflow != store.WorkflowImplReview && o.workflow != store.WorkflowImplReviewPR {
		return reject(fmt.Sprintf("--workflow must be impl-review or impl-review-pr (got %q)", o.workflow), "Pass --workflow impl-review or --workflow impl-review-pr.")
	}
	if o.maxRework < 0 {
		return reject("--max-rework must not be negative", "Pass a non-negative --max-rework value.")
	}
	if o.workflow == "" && o.maxReworkSet {
		return reject("--max-rework requires --workflow", "Pass --workflow impl-review or --workflow impl-review-pr with --max-rework.")
	}
	if o.workflow != "" && !o.maxReworkSet {
		o.maxRework = store.DefaultMaxRework
	}
	for _, ref := range o.after {
		if _, err := store.ParseDepRef(ref); err != nil {
			r.failure = storeFailure(err)
			return report(env, o.asJSON, r)
		}
	}
	if o.kind != "" && o.kind != "claude" && o.kind != "codex" && o.kind != "agy" {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("--kind must be claude, codex, or agy (got %q)", o.kind),
			next:    "Pass --kind claude, --kind codex, or --kind agy."}
		return report(env, o.asJSON, r)
	}
	if o.timeout < 5*time.Second || o.timeout > 5*time.Minute {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("--timeout must be between 5s and 5m (got %s)", o.timeout),
			next:    "Pass a startup timeout between 5s and 5m."}
		return report(env, o.asJSON, r)
	}
	isLead := o.tier == policy.TierLead
	if o.implementation {
		if o.workspace != "" {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--workspace cannot be combined with --implementation",
				next:    "Implementation workers use the worktree workspace created by herdr."}
			return report(env, o.asJSON, r)
		}
		if isLead {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--implementation cannot be combined with --as lead",
				next:    "Spawn leads in the repository's main workspace; reserve --implementation for worker roles."}
			return report(env, o.asJSON, r)
		}
		if strings.TrimSpace(o.repo) == "" || strings.TrimSpace(o.branch) == "" {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--implementation requires both --repo and --branch",
				next:    "Pass --repo <git-repo-path> --branch <branch-name> so implementation workers always run in their own worktree workspace."}
			return report(env, o.asJSON, r)
		}
		if strings.TrimSpace(o.cwd) != "" {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--cwd cannot be combined with --implementation",
				next:    "Remove --cwd; herdr manages the worktree checkout path for --implementation workers."}
			return report(env, o.asJSON, r)
		}
		if !validGitRefArg(o.branch) {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("invalid --branch %q", o.branch),
				next:    "Pass a branch name without leading '-', whitespace, or control characters."}
			return report(env, o.asJSON, r)
		}
		if o.base != "" && !validGitRefArg(o.base) {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("invalid --base %q", o.base),
				next:    "Pass a base ref without leading '-', whitespace, or control characters."}
			return report(env, o.asJSON, r)
		}
	} else {
		if o.branch != "" || o.base != "" || o.repo != "" && !isLead {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--branch and --base require --implementation; --repo without --implementation is for --as lead",
				next:    "Use --implementation --repo <repo> --branch <branch> for a worker, or --as lead --repo <repo> for a lead."}
			return report(env, o.asJSON, r)
		}
		if isLead && strings.TrimSpace(o.repo) == "" {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--as lead requires --repo",
				next:    "Pass --repo <git-repository> so the lead can use its main herdr workspace."}
			return report(env, o.asJSON, r)
		}
		if isLead && strings.TrimSpace(o.cwd) != "" {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--cwd cannot be combined with --as lead",
				next:    "The lead runs from its private directory under the Herdarchy state directory."}
			return report(env, o.asJSON, r)
		}
		if o.workspace != "" && !isLead {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--workspace requires --as lead",
				next:    "Pass --as lead or remove --workspace."}
			return report(env, o.asJSON, r)
		}
	}

	var repoAbs, cwdAbs string
	if o.implementation || isLead {
		var absErr error
		repoAbs, absErr = filepath.Abs(o.repo)
		if absErr != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("resolve --repo %q: %v", o.repo, absErr),
				next:    "Pass a valid Git repository path."}
			return report(env, o.asJSON, r)
		}
	} else if o.cwd != "" {
		var absErr error
		cwdAbs, absErr = filepath.Abs(o.cwd)
		if absErr != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("resolve --cwd %q: %v", o.cwd, absErr),
				next:    "Pass a valid working directory path."}
			return report(env, o.asJSON, r)
		}
	}
	var leadPlacement policy.Placement
	var leadProject string
	if isLead {
		origin := ""
		if out, err := env.Runner.Run(ctx, "git", "-C", repoAbs, "config", "--get", "remote.origin.url"); err == nil {
			origin = strings.TrimSpace(string(out))
		}
		stateDir, err := xdg.StateDir(env.Getenv)
		if err == nil {
			leadProject, err = policy.Project(o.project, origin, repoAbs)
			if err == nil {
				leadPlacement, err = policy.Place(o.tier, o.implementation, stateDir, leadProject)
			}
		}
		if err != nil {
			r.failure = placementRefusal(err.Error(), "Pass a valid repository and ensure the Herdarchy state directory is available.")
			return report(env, o.asJSON, r)
		}
	}

	initialBody := strings.TrimSpace(o.ask)
	if o.askSet && initialBody == "" {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: "--ask cannot be empty",
			next:    "Pass a non-empty ask body or omit --ask."}
		return report(env, o.asJSON, r)
	}
	if o.promptFile != "" {
		raw, err := os.ReadFile(o.promptFile)
		if err != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("read --prompt-file %s: %v", o.promptFile, err),
				next:    "Check that --prompt-file exists and is readable."}
			return report(env, o.asJSON, r)
		}
		initialBody = strings.TrimSpace(string(raw))
		if initialBody == "" {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("--prompt-file %s is empty", o.promptFile),
				next:    "Write a non-empty ask body in the prompt file."}
			return report(env, o.asJSON, r)
		}
	}
	if len(o.after) > 0 && initialBody == "" {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: "--after requires an initial ask", next: "Pass --ask or --prompt-file with --after, or omit --after."}
		return report(env, o.asJSON, r)
	}
	if o.taskLinkID != "" {
		if initialBody == "" {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "--task-id requires --ask or --prompt-file",
				next:    "Provide an initial ask with --ask/--prompt-file, or omit --task-id."}
			return report(env, o.asJSON, r)
		}
		if err := store.ValidTaskID(o.taskLinkID); err != nil {
			r.failure = storeFailure(err)
			return report(env, o.asJSON, r)
		}
	}
	now := env.Now()
	var dueAt *time.Time
	var dueAfterSec int64
	if initialBody != "" {
		t, err := parseDue(o.due, now)
		if err == nil {
			err = store.CheckAskDue(t, now)
		}
		if err != nil {
			r.failure = &failure{code: store.CodeMailDue, scope: "mail", exit: ExitRefused,
				message: fmt.Sprintf("invalid --due %q for initial ask", o.due),
				next:    storeNext[store.CodeMailDue]}
			return report(env, o.asJSON, r)
		}
		dueAt = &t
		if len(o.after) > 0 {
			dueAfterSec = dueAfterSeconds(t, now)
			dueAt = nil
		}
	}

	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, o.asJSON, r)
	}
	explicitProfile := o.profileSet
	order := spawnProfileOrder(d.cfg.Spawn, o.tier)
	var cooldowns map[string]profileCooldown
	selectionTime := env.Now()
	if (!o.profileSet && !o.kindSet && len(order) > 0) || explicitProfile {
		var err error
		cooldowns, err = readProfileCooldowns(d.root, selectionTime)
		if err != nil {
			r.failure = profileCooldownFailure(err)
			return report(env, o.asJSON, r)
		}
	}
	if !o.profileSet && !o.kindSet && len(order) > 0 {
		for _, name := range order {
			profile := d.cfg.Spawn.Profiles[name]
			if profile.RequireExplicit {
				if env.Stderr != nil {
					_, _ = fmt.Fprintf(env.Stderr, "%s profile %q skipped: require_explicit is true; pass --profile to select it explicitly\n", spawnProfileTierName(o.tier), name)
				}
				continue
			}
			if entry := cooldowns[name]; entry.Until.After(selectionTime) {
				if env.Stderr != nil {
					_, _ = fmt.Fprintf(env.Stderr, "%s profile %q skipped: paused until %s\n", spawnProfileTierName(o.tier), name, entry.Until.Format(time.RFC3339))
				}
				continue
			}
			o.profile, o.profileSet = name, true
			break
		}
		if !o.profileSet {
			r.failure = &failure{code: store.CodePolicyRefused, scope: "policy", exit: ExitRefused,
				message: fmt.Sprintf("no eligible profile remains in spawn.%s_profile_order", o.tier),
				next:    "Resume a paused profile or pass --profile <name> to select a profile explicitly."}
			return report(env, o.asJSON, r)
		}
	}
	selection, launchFailure := resolveSpawnLaunch(d.cfg.Spawn, o.kind, o.kindSet, o.profile, o.profileSet, o.tier)
	if launchFailure != nil {
		r.failure = launchFailure
		return report(env, o.asJSON, r)
	}
	if explicitProfile && cooldowns[o.profile].Until.After(selectionTime) && env.Stderr != nil {
		_, _ = fmt.Fprintf(env.Stderr, "%s profile %q is paused until %s; continuing because it was explicitly selected\n", spawnProfileTierName(o.tier), o.profile, cooldowns[o.profile].Until.Format(time.RFC3339))
	}
	if selection.launcher != "" {
		if launcherFailure := validateLauncherExecutable(selection.path, selection.launcher); launcherFailure != nil {
			r.failure = launcherFailure
			return report(env, o.asJSON, r)
		}
	}
	o.kind = selection.kind
	launch := selection.launch
	if o.kind == "" {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: "--kind is required unless a lead kind is configured",
			next:    "Pass --kind claude, --kind codex, or --kind agy; leads may configure [spawn].lead_default_kind."}
		return report(env, o.asJSON, r)
	}
	if isLead && !d.cfg.Spawn.AllowsKind(o.tier, o.kind) {
		r.failure = tierEnginePolicyRefusal(o.tier, o.kind, "spawn.lead_allowed_kinds")
		return report(env, o.asJSON, r)
	}
	if f := enforceWorkerSpawnConcurrency(ctx, env, d.root, d.seed(), selection, o.kind); f != nil {
		r.failure = f
		return report(env, o.asJSON, r)
	}
	caller, agents, f := callerRoleAndAgents(ctx, env)
	if f != nil {
		r.failure = f
		return report(env, o.asJSON, r)
	}

	var parentAgent herdr.Agent
	for _, a := range agents {
		if a.PaneID == env.Getenv("HERDR_PANE_ID") {
			parentAgent = a
		}
	}
	callerArgs := slices.Clone(o.extraArgs)
	tierArgs, tierArgsKey := selection.tierArgs(d.cfg.Spawn, o.tier)
	effectiveArgs, argFailure := resolveSpawnArgs(ctx, env, "worker_spawn_policy", selection, tierArgs, callerArgs, tierArgsKey, o.kind, d.cfg.Worker, o.allowPolicyOverride)
	if argFailure != nil {
		r.failure = argFailure
		return report(env, o.asJSON, r)
	}
	o.extraArgs = effectiveArgs
	if !o.implementation && gitWorktreeCWD(ctx, env.Runner, cwdAbs) {
		r.failure = &failure{code: "placement_refused", scope: "placement", exit: ExitRefused,
			message: fmt.Sprintf("--cwd %q is inside a Git working tree", o.cwd),
			next:    "Pass a directory outside a Git working tree for a non-implementation role."}
		return report(env, o.asJSON, r)
	}
	name, nameErr := generatedWorkerName(ctx, env, o, d.cfg, parentAgent.CWD)
	if nameErr != nil {
		r.failure = namePolicyFailure(nameErr)
		return report(env, o.asJSON, r)
	}
	o.name = name
	selection.expandTierArgs(o.extraArgs, len(tierArgs), o.name)
	// Refuse if a live herdr agent already uses this name (even if untracked in store).
	for _, a := range agents {
		if a.Name == o.name {
			r.failure = &failure{code: store.CodeHierarchyRefused, scope: "hierarchy", exit: ExitRefused,
				message: fmt.Sprintf("herdr already has a live agent named %q (pane %s)", o.name, a.PaneID),
				next:    "Choose a different role name or stop the existing agent first."}
			return report(env, o.asJSON, r)
		}
	}

	// Enforce D-1 Option A BEFORE creating any pane or worktree.
	var hierarchyWarning string
	var hierarchyRefusal *failure
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		if err := s.CanSpawn(caller, o.name, o.tier); err != nil {
			return err
		}
		parentTier := store.TierLead
		if caller == store.Meta {
			parentTier = store.TierMeta
		} else if parent, ok, err := s.Role(caller); err != nil {
			return err
		} else if ok {
			parentTier = parent.Tier
		}
		rule := ""
		if parentTier == store.TierMeta && o.tier == store.TierWorker && o.implementation {
			rule = "meta cannot directly spawn an implementation worker"
		} else if parentTier == store.TierLead && o.tier == store.TierLead {
			rule = "a lead cannot spawn another lead"
		}
		if rule != "" {
			if d.cfg.Hierarchy.Mode == policy.ModeEnforce {
				hierarchyRefusal = &failure{code: store.CodeHierarchyRefused, scope: "hierarchy", exit: ExitRefused,
					message: rule, next: "Spawn this role under a lead or choose a permitted tier."}
			} else {
				hierarchyWarning = rule
			}
		}
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, o.asJSON, r)
	}
	if hierarchyRefusal != nil {
		r.failure = hierarchyRefusal
		return report(env, o.asJSON, r)
	}
	if hierarchyWarning != "" {
		fmt.Fprintf(env.Stderr, "herdarchy worker spawn: warning: %s\n", hierarchyWarning)
	}

	if err := runSpawnPreCommand(ctx, env.Runner, launch, o.timeout); err != nil {
		r.failure = &failure{code: "spawn_pre_command_failed", scope: "spawn", exit: ExitTempFail,
			message: fmt.Sprintf("%s.pre_command failed: %v", selection.path, err),
			next:    "Check the pre_command program and what it prepares, then retry."}
		return report(env, o.asJSON, r)
	}
	paneEnv := spawnPaneEnv(launch)

	client := herdr.Client{Runner: env.Runner}
	var ref herdr.PaneRef
	var leadTabID string
	var createdWorkspaceID string
	leadArrangeAttempted := false
	var err error
	if o.implementation {
		ref, err = client.WorktreeCreate(ctx, repoAbs, o.branch, o.base, o.name)
		if err == nil && ref.RepoRoot == "" {
			ref.RepoRoot = repoAbs
		}
		if err == nil && len(paneEnv) > 0 {
			// herdr worktree create takes no environment, so the agent
			// runs in a new tab of the worktree workspace that has it.
			var tab herdr.PaneRef
			tab, err = client.TabCreate(ctx, ref.WorkspaceID, ref.WorktreePath, o.name, paneEnv)
			if err != nil {
				cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
				_ = client.WorktreeRemove(cctx, ref.WorkspaceID)
				cancel()
			} else {
				_ = client.TabClose(ctx, ref.TabID)
				ref.TabID, ref.PaneID = tab.TabID, tab.PaneID
			}
		}
	} else if isLead {
		workspaceID, createWorkspace, workspaceErr := primaryWorkspace(ctx, client, repoAbs, o.workspace)
		if workspaceErr != nil {
			if errors.Is(workspaceErr, herdr.ErrUnavailable) {
				r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
					message: workspaceErr.Error(), next: "Check that herdr is running and retry."}
			} else {
				r.failure = placementRefusal(workspaceErr.Error(), "Pass --workspace with the main workspace for this repository.")
			}
			return report(env, o.asJSON, r)
		}
		if err = ensureLeadDirectory(leadPlacement.Dir); err != nil {
			r.failure = placementRefusal(fmt.Sprintf("prepare lead directory %s: %v", leadPlacement.Dir, err),
				"Repair the lead directory path and permissions, then retry.")
			return report(env, o.asJSON, r)
		}
		if createWorkspace {
			created, createErr := client.WorkspaceCreate(ctx, repoAbs, leadProject)
			if createErr != nil {
				err = createErr
			} else if created.WorkspaceID == "" {
				err = fmt.Errorf("%w: workspace create: missing workspace ID in output", herdr.ErrUnavailable)
			} else {
				workspaceID = created.WorkspaceID
				createdWorkspaceID = created.WorkspaceID
			}
		}
		if err == nil {
			ref, err = client.TabCreate(ctx, workspaceID, leadPlacement.Dir, "", paneEnv)
			if err == nil {
				leadTabID = ref.TabID
				ref.RepoRoot = repoAbs
			}
		}
	} else {
		cwd := cwdAbs
		if cwd == "" {
			cwd = parentAgent.CWD
		}
		ref, err = client.TabCreate(ctx, parentAgent.WorkspaceID, cwd, o.name, paneEnv)
	}
	if err != nil {
		if createdWorkspaceID != "" {
			cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
			_ = client.WorkspaceClose(cctx, createdWorkspaceID)
			cancel()
		}
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Check that herdr is running and the workspace/repository is valid."}
		return report(env, o.asJSON, r)
	}

	cleanupOnFail := func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		if o.implementation && ref.WorkspaceID != "" {
			_ = client.WorktreeRemove(cctx, ref.WorkspaceID)
		} else if isLead && leadTabID != "" {
			if leadArrangeAttempted {
				_ = client.PaneMoveToTab(cctx, ref.PaneID, leadTabID, "right")
			}
			_ = client.TabClose(cctx, leadTabID)
		} else if ref.TabID != "" {
			_ = client.TabClose(cctx, ref.TabID)
		}
		if createdWorkspaceID != "" {
			_ = client.WorkspaceClose(cctx, createdWorkspaceID)
		}
	}

	trustCWD := cwdAbs
	if o.implementation {
		trustCWD = ref.WorktreePath
	} else if isLead {
		trustCWD = leadPlacement.Dir
	} else if trustCWD == "" {
		trustCWD = parentAgent.CWD
	}
	o.extraArgs, r.failure = prepareSpawnTrust(o.kind, trustCWD, d.cfg.Spawn.TrustedRoots, o.extraArgs, env.Getenv)
	if r.failure != nil {
		cleanupOnFail()
		return report(env, o.asJSON, r)
	}
	shellReady, err := selection.start(ctx, client, o.name, o.kind, ref.PaneID, o.timeout, o.extraArgs)
	if err != nil {
		cleanupOnFail()
		f := &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Inspect the agent CLI availability and startup logs, then retry."}
		if !shellReady {
			f.message = fmt.Sprintf("the shell in pane %s was not available within %s: %v", ref.PaneID, o.timeout, err)
			f.next = "Check that the shell's startup files finish without waiting for input, or pass a longer --timeout, then retry."
		}
		r.failure = f
		return report(env, o.asJSON, r)
	}
	if o.kind == "codex" {
		paneText, readErr := client.PaneRead(ctx, ref.PaneID)
		if readErr != nil {
			cleanupOnFail()
			r.failure = &failure{
				code:    "codex_startup_inspection_failed",
				scope:   "worker",
				exit:    ExitTempFail,
				message: "Could not inspect Codex startup output; worker spawn stopped.",
				next:    "Check Herdr pane-read access, then retry worker spawn.",
			}
			return report(env, o.asJSON, r)
		}
		if patrol.DetectCodexHookApprovalFailure(paneText) {
			cleanupOnFail()
			r.failure = &failure{
				code:    "codex_hook_approval_required",
				scope:   "worker",
				exit:    ExitTempFail,
				message: "Codex hooks need approval; worker spawn stopped before role registration.",
				next:    "Approve the hooks in a separate Codex session, then retry worker spawn to start a fresh session.",
			}
			return report(env, o.asJSON, r)
		}
	}
	if isLead {
		leadArrangeAttempted = true
		arranged, arrangeErr := arrangeRoleTab(ctx, env, d.root, d.local.MachineID, o.name, ref.PaneID, true, "")
		if arrangeErr != nil {
			cleanupOnFail()
			r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
				message: fmt.Sprintf("arrange lead in the first tab: %v", arrangeErr),
				next:    "Check that the lead workspace is available and retry."}
			return report(env, o.asJSON, r)
		}
		ref.TabID = arranged.TabID
		ref.WorkspaceID = arranged.WorkspaceID
	}

	var saved store.RoleRecord
	var initialMsg store.Message
	var taskStatus string
	committed := func() []string {
		notifyTask(ctx, env, d.taskCommand, taskStatus, &initialMsg)
		return nil
	}
	err = writeAndWake(ctx, env, d, env.Now(), wakeOpts{committed: committed}, func(tx *store.Tx) error {
		if err := checkWorkerSpawnConcurrency(tx, env.Now(), selection, o.kind); err != nil {
			return err
		}
		var werr error
		saved, werr = tx.RegisterRole(store.RoleRecord{
			Role:         o.name,
			ParentRole:   caller,
			Tier:         o.tier,
			Machine:      "local",
			PaneID:       ref.PaneID,
			TabID:        ref.TabID,
			WorkspaceID:  ref.WorkspaceID,
			WorktreePath: ref.WorktreePath,
			RepoRoot:     ref.RepoRoot,
			AgentKind:    o.kind,
			Workflow:     o.workflow,
			MaxRework:    o.maxRework,
			SpawnProfile: selection.profileName,
		})
		if werr != nil {
			return werr
		}
		if initialBody != "" {
			ask := store.Message{From: caller, To: o.name, Kind: store.KindAsk, Body: initialBody, Due: dueAt, TaskID: o.taskLinkID}
			ask.DueAfterSec, ask.Prerequisites = dueAfterSec, o.after
			initialMsg, werr = tx.Send(ask, "worker spawn")
			if werr != nil {
				return werr
			}
			// writeAndWake reports a gated ask, once it is released.
			if initialMsg.TaskID != "" && len(o.after) == 0 {
				taskStatus = taskStatusWorking
			}
		}
		return nil
	})
	if err != nil {
		cleanupOnFail()
		r.failure = storeFailure(err)
		return report(env, o.asJSON, r)
	}

	syncPaneTabTitle(ctx, env, saved.PaneID)
	syncDedicatedWorkspaceLabel(ctx, client, d.root, saved)
	sortWorkspacesQuiet(ctx, env, false)

	data := workerSpawnJSON{Role: saved, InitialID: initialMsg.ID}
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		line := fmt.Sprintf("spawned %s (%s, %s) in pane %s", saved.Role, saved.Tier, saved.AgentKind, saved.PaneID)
		if saved.WorktreePath != "" {
			line += " worktree " + saved.WorktreePath
		}
		if initialMsg.ID != "" {
			line += " ask " + initialMsg.ID
		}
		_, err := fmt.Fprintln(w, line)
		return err
	}
	return report(env, o.asJSON, r)
}

// shellPollInterval is how often worker spawn asks herdr whether the new
// pane's shell is available.
var shellPollInterval = 200 * time.Millisecond

// startAgent starts the role's agent in paneID once the pane's shell is
// available, the state herdr agent start requires. It waits up to --timeout
// for the shell, then gives herdr agent start its own --timeout. herdr
// refuses a busy pane before it writes input, so a start that loses a race
// with a startup command is retried while the shell wait lasts. shellReady
// is false when the shell never became available.
func startAgent(ctx context.Context, client herdr.Client, name, kind, paneID string, timeout time.Duration, extraArgs []string) (shellReady bool, err error) {
	return startAgentWithEnv(ctx, client, name, kind, paneID, timeout, nil, extraArgs)
}

func startAgentWithEnv(ctx context.Context, client herdr.Client, name, kind, paneID string, timeout time.Duration, env, extraArgs []string) (shellReady bool, err error) {
	extraArgs = codexLaunchArgs(kind, extraArgs)
	shellCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		if err := client.WaitShellAvailable(shellCtx, paneID, shellPollInterval); err != nil {
			return false, err
		}
		startCtx, cancelStart := context.WithTimeout(ctx, timeout+10*time.Second)
		err := client.AgentStartWithEnv(startCtx, name, kind, paneID, int(timeout.Milliseconds()), env, extraArgs)
		cancelStart()
		if !errors.Is(err, herdr.ErrPaneBusy) {
			return true, err
		}
		select {
		case <-shellCtx.Done():
			return true, err
		case <-time.After(shellPollInterval):
		}
	}
}

func codexLaunchArgs(kind string, args []string) []string {
	if kind != "codex" || codexDaemonBehaviorConfigured(args) {
		return args
	}
	return append(slices.Clone(args), "--no-daemon")
}

func codexDaemonBehaviorConfigured(args []string) bool {
	for i, arg := range args {
		switch {
		case arg == "--no-daemon", arg == "--remote" || strings.HasPrefix(arg, "--remote="):
			return true
		case arg == "--enable":
			if i+1 < len(args) && args[i+1] == "daemon_auto_start" {
				return true
			}
		case arg == "--enable=daemon_auto_start":
			return true
		case arg == "-c" || arg == "--config":
			if i+1 < len(args) && codexDaemonAutoStartEnabled(args[i+1]) {
				return true
			}
		case strings.HasPrefix(arg, "--config="):
			if codexDaemonAutoStartEnabled(strings.TrimPrefix(arg, "--config=")) {
				return true
			}
		case strings.HasPrefix(arg, "-c="):
			if codexDaemonAutoStartEnabled(strings.TrimPrefix(arg, "-c=")) {
				return true
			}
		case strings.HasPrefix(arg, "-c") && len(arg) > 2:
			if codexDaemonAutoStartEnabled(strings.TrimPrefix(arg, "-c")) {
				return true
			}
		}
	}
	return false
}

func codexDaemonAutoStartEnabled(setting string) bool {
	key, value, ok := strings.Cut(setting, "=")
	return ok && strings.TrimSpace(key) == "features.daemon_auto_start" &&
		strings.EqualFold(strings.TrimSpace(value), "true")
}

type workerListRow struct {
	store.RoleRecord
	LiveState string `json:"live_state"`
	OpenAsks  int    `json:"open_asks"`
}

type workerListJSON struct {
	Roles []workerListRow `json:"roles"`
}

func runWorkerList(ctx context.Context, env Env, tree, all, asJSON bool) int {
	r := reply{command: "worker list", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var roles []store.RoleRecord
	openCounts := map[string]int{}
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		roles, err = s.Roles()
		if err != nil {
			return err
		}
		for _, rl := range roles {
			n, err := s.OpenAsksCount(rl.Role)
			if err != nil {
				return err
			}
			openCounts[rl.Role] = n
		}
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}

	liveRoles := herdr.Roles{}
	if agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx); err == nil {
		liveRoles = herdr.RolesOf(agents)
	}

	rows := make([]workerListRow, 0, len(roles))
	for _, rl := range roles {
		if !all && rl.State != store.RoleActive {
			continue
		}
		rows = append(rows, workerListRow{
			RoleRecord: rl,
			LiveState:  string(liveRoles.State(rl.Role)),
			OpenAsks:   openCounts[rl.Role],
		})
	}
	r.outcome, r.data = OutcomeOK, workerListJSON{Roles: rows}
	r.human = func(w io.Writer) error {
		if len(rows) == 0 {
			_, err := fmt.Fprintln(w, "no tracked roles")
			return err
		}
		if tree {
			return printRoleTree(w, rows)
		}
		for _, row := range rows {
			if _, err := fmt.Fprintf(w, "%-20s %-6s %-9s live=%-7s asks=%d pane=%s\n",
				row.Role, row.Tier, row.State, row.LiveState, row.OpenAsks, row.PaneID); err != nil {
				return err
			}
		}
		return nil
	}
	return report(env, asJSON, r)
}

func worktreeDirty(ctx context.Context, env Env, dir string) (bool, error) {
	if dir == "" {
		return false, nil
	}
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		return false, nil
	}
	out, err := env.Runner.Run(ctx, "git", "-C", dir, "status", "--porcelain", "--untracked-files=normal")
	if err != nil {
		return true, err
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// removeWorktreeWithFallback closes missing worktree workspaces and prunes stale Git metadata.
func removeWorktreeWithFallback(ctx context.Context, env Env, client herdr.Client, rl store.RoleRecord) (bool, error) {
	worktreeMissing := rl.WorktreePath == ""
	pruneStaleMetadata := true
	if rl.WorktreePath != "" {
		if _, statErr := os.Stat(rl.WorktreePath); statErr != nil {
			if !os.IsNotExist(statErr) {
				return false, fmt.Errorf("could not inspect worktree %s: %w", rl.WorktreePath, statErr)
			}
			worktreeMissing = true
		}
	}
	if rl.RepoRoot == "" && !worktreeMissing {
		return false, fmt.Errorf("worktree checkout still exists at %s but role %s: repo_root is empty; repair the role's repository root, then retry 'herdarchy worker collect' or 'herdarchy cleanup --apply'", rl.WorktreePath, rl.Role)
	}

	removeErr := client.WorktreeRemove(ctx, rl.WorkspaceID)
	if removeErr == nil && !worktreeMissing {
		return true, nil
	}
	if !worktreeMissing && !errors.Is(removeErr, herdr.ErrNotFound) && !isWorktreeNotWorkingTreeError(removeErr) {
		return false, removeErr
	}
	if !worktreeMissing && errors.Is(removeErr, herdr.ErrNotFound) {
		if _, err := env.Runner.Run(ctx, "git", "-C", rl.RepoRoot, "worktree", "remove", "--", rl.WorktreePath); err != nil {
			return false, fmt.Errorf("herdr workspace %s not found; git worktree remove fallback failed: %w", rl.WorkspaceID, err)
		}
		if _, err := os.Stat(rl.WorktreePath); err == nil {
			return false, fmt.Errorf("git worktree remove succeeded but checkout still exists at %s; repair the worktree registration, then retry 'herdarchy worker collect' or 'herdarchy cleanup --apply'", rl.WorktreePath)
		} else if !os.IsNotExist(err) {
			return false, fmt.Errorf("could not verify worktree %s is absent after Git removal: %w", rl.WorktreePath, err)
		}
		pruneStaleMetadata = false
	}
	closed, closeErr := closeWorktreeWorkspaceFallback(ctx, env, client, rl, pruneStaleMetadata)
	if closeErr != nil {
		return false, closeErr
	}
	if rl.WorktreePath != "" {
		if _, statErr := os.Stat(rl.WorktreePath); statErr == nil {
			if rl.RepoRoot == "" {
				return false, fmt.Errorf("herdr workspace %s was closed, but worktree checkout still exists at %s and role %s: repo_root is empty; repair the role's repository root or checkout, then retry 'herdarchy worker collect' or 'herdarchy cleanup --apply'", rl.WorkspaceID, rl.WorktreePath, rl.Role)
			}
			return false, fmt.Errorf("herdr workspace %s was closed, but worktree checkout still exists at %s; repair the worktree registration, then retry 'herdarchy worker collect' or 'herdarchy cleanup --apply'", rl.WorkspaceID, rl.WorktreePath)
		} else if !os.IsNotExist(statErr) {
			return false, fmt.Errorf("could not verify worktree %s is absent after closing herdr workspace %s: %w", rl.WorktreePath, rl.WorkspaceID, statErr)
		}
	}
	return removeErr == nil || closed, nil
}

func isWorktreeNotWorkingTreeError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "worktree_remove_failed") && strings.Contains(err.Error(), "is not a working tree")
}

func closeWorktreeWorkspaceFallback(ctx context.Context, env Env, client herdr.Client, rl store.RoleRecord, pruneStaleMetadata bool) (bool, error) {
	closeErr := client.WorkspaceClose(ctx, rl.WorkspaceID)
	closed := closeErr == nil
	if errors.Is(closeErr, herdr.ErrNotFound) {
		closeErr = nil
	}
	if pruneStaleMetadata && rl.RepoRoot != "" {
		if _, err := env.Runner.Run(ctx, "git", "-C", rl.RepoRoot, "worktree", "prune"); err != nil {
			return false, fmt.Errorf("git worktree prune failed for %s: %w", rl.RepoRoot, err)
		}
	}
	if closeErr != nil {
		return false, closeErr
	}
	return closed, nil
}

func verifyWorktreeWorkspaceClosed(ctx context.Context, client herdr.Client, workspaceID string) error {
	workspaces, err := client.WorkspaceList(ctx)
	if err != nil {
		return fmt.Errorf("verify herdr workspace %s is closed: %w", workspaceID, err)
	}
	for _, workspace := range workspaces {
		if workspace.WorkspaceID == workspaceID {
			return fmt.Errorf("herdr workspace %s is still present after worktree removal", workspaceID)
		}
	}
	return nil
}

func runWorkerCollect(ctx context.Context, env Env, name string, keepOpen, closePane, removeWorktree, force, asJSON bool) int {
	r := reply{command: "worker collect", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var rec store.RoleRecord
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		if name == store.Meta {
			return &store.Error{Code: store.CodeHierarchyRefused, Err: fmt.Errorf("cannot collect reserved role %q", store.Meta)}
		}
		var ok bool
		var err error
		rec, ok, err = s.Role(name)
		if err != nil {
			return err
		}
		if !ok {
			return &store.Error{Code: store.CodeRoleNotFound, Err: fmt.Errorf("role %q is not tracked in the store", name)}
		}
		return nil
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	actor := closeNoticeActor(ctx, env, d)

	if removeWorktree && rec.WorktreePath == "" {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("role %q does not have a linked worktree; refusing --remove-worktree", name),
			next:    "Use bare 'herdarchy worker collect' or --close to close a tab role without touching the parent workspace."}
		return report(env, asJSON, r)
	}

	// Default behavior unless --keep-open is set: tear down the finished role
	// automatically (remove clean worktree for worktree roles; close tab for
	// tab roles). Explicit --close without --remove-worktree on a worktree role
	// preserves workspace-only close semantics.
	if !keepOpen && !closePane && !removeWorktree {
		if rec.WorktreePath != "" {
			removeWorktree = true
		} else {
			closePane = true
		}
	}

	// Verify worktree cleanliness before collecting a worktree role. --force
	// skips the check only when the worktree stays on disk; a worktree with
	// uncommitted changes (or one whose check fails) is never removed.
	if rec.WorktreePath != "" && (removeWorktree || !force) {
		dirty, err := worktreeDirty(ctx, env, rec.WorktreePath)
		if err != nil || dirty {
			msg := fmt.Sprintf("worktree %s has uncommitted changes", rec.WorktreePath)
			if err != nil {
				msg = fmt.Sprintf("could not verify cleanliness of worktree %s: %v", rec.WorktreePath, err)
			}
			next := "Commit or stash the changes first, or pass --force to collect the role and keep the worktree."
			if removeWorktree {
				msg += "; refusing to remove it"
				next = fmt.Sprintf("Commit or stash the changes in %s first, or pass --keep-open --force to collect the role and keep the worktree.", rec.WorktreePath)
			}
			r.failure = &failure{code: "worktree_dirty", scope: "git", exit: ExitRefused, message: msg, next: next}
			return report(env, asJSON, r)
		}
	}

	// Step 1: mark role as collected first (never closed before herdr teardown succeeds).
	var updated store.RoleRecord
	if err := writeAndWake(ctx, env, d, env.Now(), wakeOpts{}, func(tx *store.Tx) error {
		var err error
		updated, err = tx.CollectRole(name, false, force)
		return err
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	client := herdr.Client{Runner: env.Runner}
	if keepOpen && env.Getenv != nil && env.Getenv("HERDR_ENV") == "1" {
		label, _ := tabtitle.Project(tabtitle.Input{Tier: updated.Tier, Role: updated.Role, RoleState: updated.State})
		renameTabTitleIfNeeded(ctx, client, updated.TabID, label)
	}

	// Step 2: execute requested herdr teardown using the freshly updated record,
	// then mark closed only when no unremoved worktree remains on disk.
	shouldMarkClosed := false
	if removeWorktree && updated.WorktreePath != "" && updated.WorkspaceID != "" {
		closedSurface, err := removeWorktreeWithFallback(ctx, env, client, updated)
		if err != nil {
			r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
				message: err.Error(),
				next:    fmt.Sprintf("Role state was recorded as collected; retry 'herdarchy worker collect %s' to remove the worktree.", name)}
			return report(env, asJSON, r)
		}
		if err := verifyWorktreeWorkspaceClosed(ctx, client, updated.WorkspaceID); err != nil {
			r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
				message: err.Error(),
				next:    fmt.Sprintf("Role state was recorded as collected; close the remaining workspace and retry 'herdarchy worker collect %s'.", name)}
			return report(env, asJSON, r)
		}
		if closedSurface {
			notifySurfaceCloseBestEffort(ctx, env, d, client, surfaceCloseNotice{
				Source: "worker collect", Surface: "worktree", Target: updated.WorktreePath,
				Role: updated.Role, Actor: actor, Reason: "collected worker; removed clean worktree",
			})
		}
		shouldMarkClosed = true
	} else if closePane {
		var closeErr error
		var closedSurface bool
		surface, target, reason := "", "", ""
		if updated.WorktreePath != "" && updated.WorkspaceID != "" {
			// WorkspaceClose closes the UI workspace but leaves the Git worktree on disk,
			// so keep state=collected for later cleanup --apply / --remove-worktree.
			closeErr = client.WorkspaceClose(ctx, updated.WorkspaceID)
			if errors.Is(closeErr, herdr.ErrNotFound) {
				closeErr = nil
			} else if closeErr == nil {
				closedSurface = true
			}
			surface, target, reason = "workspace", updated.WorkspaceID, "collected worker; closed workspace"
		} else {
			if updated.TabID != "" {
				closeErr = client.TabClose(ctx, updated.TabID)
				if errors.Is(closeErr, herdr.ErrNotFound) {
					closeErr = nil
				} else if closeErr == nil {
					closedSurface = true
				}
			}
			surface, target, reason = "tab", updated.TabID, "collected worker; closed tab"
			if closeErr == nil {
				shouldMarkClosed = true
			}
		}
		if closeErr != nil {
			r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
				message: closeErr.Error(),
				next:    "Role state was recorded as collected; retry 'herdarchy cleanup --apply' to finish closing."}
			return report(env, asJSON, r)
		}
		if closedSurface {
			notifySurfaceCloseBestEffort(ctx, env, d, client, surfaceCloseNotice{
				Source: "worker collect", Surface: surface, Target: target,
				Role: updated.Role, Actor: actor, Reason: reason,
			})
		}
	}

	worktreeState := reconcile.WorktreeNone
	if updated.WorktreePath != "" && !shouldMarkClosed {
		// ApplyWorktree's dirty-worktree path represents a retained worktree here.
		worktreeState = reconcile.WorktreeDirty
	}
	decision := reconcile.ApplyWorktree(reconcile.Decision{CleanupAction: reconcile.CleanupMarkClosed},
		reconcile.NormalizeRoleState(updated, env.Now()), reconcile.LiveAbsent, worktreeState, force)
	if keepOpen {
		// --keep-open also retains tab roles, which have no worktree state to encode that choice.
		decision.NextRoleState = reconcile.RoleCollected
	}
	if decision.NextRoleState == reconcile.RoleClosed {
		if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
			var err error
			updated, err = tx.CollectRole(name, true, force)
			return err
		}); err != nil {
			r.failure = storeFailure(err)
			return report(env, asJSON, r)
		}
	}

	r.outcome, r.data = OutcomeOK, updated
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "collected %s (state=%s)\n", updated.Role, updated.State)
		return err
	}
	return report(env, asJSON, r)
}
