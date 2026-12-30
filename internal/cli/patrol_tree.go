package cli

import (
	"cmp"
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/reconcile"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type launchValues struct{ engine, model, effort string }

// liveRoleAgents maps each live agent name, and each active role bound to a
// live pane on machineID, to its agent. It also returns those roles by pane.
func liveRoleAgents(machineID string, agents []herdr.Agent, roles []store.RoleRecord) (map[string]herdr.Agent, map[string]store.RoleRecord) {
	live, activeRolesByPane := map[string]herdr.Agent{}, map[string]store.RoleRecord{}
	for _, a := range agents {
		if a.Name != "" {
			live[a.Name] = a
		}
	}
	for _, r := range roles {
		if r.State == store.RoleActive && r.PaneID != "" && r.Machine == machineID {
			activeRolesByPane[r.PaneID] = r
		}
	}
	for _, a := range agents {
		if r, ok := activeRolesByPane[a.PaneID]; ok {
			live[r.Role] = a
		}
	}
	return live, activeRolesByPane
}

func roleAuditIssues(ctx context.Context, client herdr.Client, machine, machineID string, agents []herdr.Agent, roles []store.RoleRecord, cfg config.Config, now time.Time) []patrolIssue {
	issues, tracked, rolesByName, rolesByPane := []patrolIssue{}, map[string]bool{}, map[string]store.RoleRecord{}, map[string]store.RoleRecord{}
	nameCounts := map[string]int{}
	for _, a := range agents {
		if name := strings.TrimSpace(a.Name); name != "" {
			nameCounts[name]++
		}
	}
	engineRoles := make([]patrol.TierEngineRole, 0)
	live, activeRolesByPane := liveRoleAgents(machineID, agents, roles)
	workspaces, _ := client.WorkspaceList(ctx)
	wsByID := make(map[string]herdr.Workspace, len(workspaces))
	for _, ws := range workspaces {
		wsByID[ws.WorkspaceID] = ws
	}
	tabLabels := map[string]string{}
	if tabs, terr := client.TabList(ctx, ""); terr == nil {
		for _, t := range tabs {
			tabLabels[t.TabID] = t.Label
		}
	}
	metaWS := activeMetaWorkspace(agents, roles)
	mainWSByRepo := repoMainWorkspaces(workspaces)
	for _, r := range roles {
		rolesByName[r.Role] = r
		tracked[r.Role] = true
		if r.Machine == machineID && r.PaneID != "" && r.State != store.RoleActive {
			rolesByPane[r.PaneID] = r
		}
	}
	for _, a := range agents {
		r, knownRole := activeRolesByPane[a.PaneID]
		if !knownRole {
			r, knownRole = rolesByName[a.Name]
		}
		if !knownRole {
			r, knownRole = rolesByPane[a.PaneID]
			knownRole = knownRole && (a.Name == "" || a.Name == r.Role)
		}
		if knownRole {
			roleState := reconcile.NormalizeRoleState(r, now)
			if roleState == reconcile.RoleCollected || roleState == reconcile.RoleClosed {
				liveState := reconcile.NormalizeLiveState(a.Status, true, nameCounts[strings.TrimSpace(a.Name)] > 1)
				decision := reconcile.Decide(roleState, liveState, reconcile.WorktreeNone, reconcile.RoleFacts{
					Tier: r.Tier, DuplicateName: nameCounts[strings.TrimSpace(a.Name)] > 1,
				})
				if decision.PatrolKind != "" {
					subject := patrol.Printable(r.Role)
					paneID := patrol.Printable(a.PaneID)
					issues = append(issues, patrolIssue{
						Machine: machine, Kind: decision.PatrolKind, Subject: subject, PaneID: paneID,
						Title:  fmt.Sprintf("[%s] %s: %s", machine, decision.PatrolKind, subject),
						Detail: fmt.Sprintf("The tracked role is %s while pane %s remains live; inspect or close the pane.", roleState, paneID),
					})
				}
				continue
			}
		}
		if strings.TrimSpace(a.Name) == "" {
			if a.PaneID != "" {
				if r, ok := activeRolesByPane[a.PaneID]; ok {
					role := patrol.Printable(r.Role)
					pane := patrol.Printable(a.PaneID)
					command := fmt.Sprintf("herdarchy worker adopt %s --pane %s", shellQuote(r.Role), shellQuote(a.PaneID))
					issues = append(issues, patrolIssue{
						Machine: machine,
						Kind:    "name_dropped",
						Subject: role,
						PaneID:  pane,
						Title:   fmt.Sprintf("[%s] Re-adopt tracked role %s on pane %s? [name_dropped]", machine, role, pane),
						Detail:  fmt.Sprintf("The Herdr name is empty for tracked active role %s on pane %s; this is a known role pane, not an unknown pane. Restore the name with '%s'.", role, pane, command),
					})
					continue
				}
				subject := "pane:" + patrol.Printable(a.PaneID)
				issues = append(issues, patrolIssue{
					Machine: machine,
					Kind:    "unregistered",
					Subject: subject,
					PaneID:  patrol.Printable(a.PaneID),
					Title:   fmt.Sprintf("Adopt or close %s? [unregistered]", subject),
					Detail:  "This unnamed agent pane has no role record. Adopt it with 'herdarchy worker adopt' or close it with 'herdarchy cleanup --apply --include-untracked'.",
				})
			}
			continue
		}
		if a.Name != store.Meta && !tracked[a.Name] {
			issues = append(issues, roleQuestion(machine, a, "unregistered", "This named agent has no role record. Adopt it, relaunch through Herdarchy, or keep it outside the role tree?"))
		}
	}
	for _, r := range roles {
		a, ok := live[r.Role]
		if r.State != store.RoleActive || !ok {
			continue
		}
		if r.Tier == store.TierMeta || r.Tier == store.TierLead {
			engineRoles = append(engineRoles, patrol.TierEngineRole{
				Role: r.Role, Tier: r.Tier, Engine: a.Agent, PaneID: a.PaneID,
			})
		}
		if r.Tier == store.TierMeta || r.Tier == store.TierLead {
			tabID := cmp.Or(a.TabID, r.TabID)
			if lbl, hasTab := tabLabels[tabID]; hasTab &&
				!strings.HasPrefix(strings.TrimSpace(lbl), "🤖") {
				subject := patrol.Printable(r.Role)
				issues = append(issues, patrolIssue{
					Machine: machine,
					Kind:    "tab_title_missing_prefix",
					Subject: subject,
					PaneID:  patrol.Printable(cmp.Or(a.PaneID, r.PaneID)),
					Title:   fmt.Sprintf("[%s] tab_title_missing_prefix: %s", machine, subject),
					Detail:  fmt.Sprintf("tab_id=%s label=%q is missing the leading robot prefix; run 'herdarchy role tab-title --herdr-event' to restore.", patrol.Printable(tabID), patrol.Printable(lbl)),
				})
			}
		}
		if r.Role == store.Meta {
			continue
		}
		if !roleNameMatchesRule(r.Role, r.Tier) {
			issues = append(issues, roleQuestion(machine, a, "misnamed", "The role name does not match its tier. Rename it, relaunch it, or keep it?"))
		}
		locDrift := rolePlacementDrift(r, a)
		pDrift := detectRolePlacementDrift(r, a, metaWS, mainWSByRepo, rolesByName, wsByID)
		if locDrift || len(pDrift.Reasons) > 0 {
			var parts []string
			if locDrift {
				parts = append(parts, "The live pane location differs from its recorded placement.")
			}
			if len(pDrift.Reasons) > 0 {
				label := "Role placement drift"
				if r.Tier == store.TierLead {
					label = "Lead placement drift"
				}
				parts = append(parts, fmt.Sprintf("%s (%s): run `%s`.", label, strings.Join(pDrift.Reasons, ", "), pDrift.FixCommand))
			}
			parts = append(parts, "Rename, relaunch, or keep it?")
			issues = append(issues, roleQuestion(machine, a, "misplaced", strings.Join(parts, " ")))
		}
		model, effort := roleLaunchPolicy(cfg, r)
		if model == "" && effort == "" {
			continue
		}
		actual := launchValues{"unknown", "unknown", "unknown"}
		if a.PaneID != "" {
			if processes, err := client.PaneProcessInfo(ctx, a.PaneID); err == nil {
				actual = readLaunchValues(processes)
			}
		}
		if roleLaunchDrift(cfg, r, actual) {
			detail := fmt.Sprintf("argv: engine=%s model=%s effort=%s; policy: model=%s effort=%s. Rename, relaunch, or keep it?", patrol.Printable(actual.engine), patrol.Printable(cmp.Or(actual.model, "unknown")), patrol.Printable(cmp.Or(actual.effort, "unknown")), patrol.Printable(cmp.Or(model, "unknown")), patrol.Printable(cmp.Or(effort, "unknown")))
			issues = append(issues, roleQuestion(machine, a, "launch_drift", detail))
		}
	}
	for _, li := range patrol.CheckTierEnginePolicy(cfg.Spawn, engineRoles) {
		issues = append(issues, patrolIssue{
			Machine: machine,
			Kind:    li.Kind,
			Subject: li.Subject,
			PaneID:  li.PaneID,
			Title:   fmt.Sprintf("[%s] %s", machine, li.Title),
			Detail:  li.Detail,
		})
	}
	return issues
}

func roleQuestion(machine string, a herdr.Agent, kind, detail string) patrolIssue {
	subject := patrol.Printable(a.Name)
	return patrolIssue{Machine: machine, Kind: kind, Subject: subject, PaneID: patrol.Printable(a.PaneID), Title: fmt.Sprintf("Rename, relaunch, or keep %s? [%s]", subject, kind), Detail: detail}
}

// roleNameMatchesRule keeps the hierarchy name rule local until the shared policy package exists.
func roleNameMatchesRule(name, tier string) bool {
	switch tier {
	case store.TierLead:
		return strings.HasPrefix(name, "lead-") && validNamePart(strings.TrimPrefix(name, "lead-"))
	case store.TierWorker:
		parts := strings.SplitN(name, "-", 3)
		return len(parts) == 3 && parts[0] == "worker" && validNamePart(parts[1]) && validNamePart(parts[2])
	default:
		return false
	}
}

func validNamePart(s string) bool {
	return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" && !strings.HasPrefix(s, "-") && !strings.HasSuffix(s, "-")
}

func rolePlacementDrift(r store.RoleRecord, a herdr.Agent) bool {
	return r.WorkspaceID != "" && a.WorkspaceID != "" && r.WorkspaceID != a.WorkspaceID ||
		r.TabID != "" && a.TabID != "" && r.TabID != a.TabID ||
		r.PaneID != "" && a.PaneID != "" && r.PaneID != a.PaneID ||
		r.WorktreePath != "" && a.CWD != "" && filepath.Clean(r.WorktreePath) != filepath.Clean(a.CWD)
}

func roleLaunchPolicy(cfg config.Config, r store.RoleRecord) (string, string) {
	if r.Tier == store.TierWorker {
		return strings.TrimSpace(cfg.Worker.DefaultModel), strings.TrimSpace(cfg.Worker.DefaultEffort)
	}
	args := roleLaunchArgs(cfg, r, cfg.Spawn.For(r.AgentKind).ExtraArgs, false)
	return optionValue(args, "--model", "-m"), effortValue(args)
}

func roleLaunchDrift(cfg config.Config, r store.RoleRecord, actual launchValues) bool {
	model, effort := roleLaunchPolicy(cfg, r)
	if model == "" && effort == "" {
		return false
	}
	if (model == "" || actual.model == model) && (effort == "" || actual.effort == effort) {
		return false
	}
	for _, profile := range cfg.Spawn.Profiles {
		if profile.Kind != r.AgentKind || actual.engine != r.AgentKind {
			continue
		}
		launch := profile.Launch()
		args := roleLaunchArgs(cfg, r, launch.ExtraArgs, profile.SkipTierArgs)
		if actual.model == optionValue(args, "--model", "-m") &&
			actual.effort == effortValue(args) {
			return false
		}
	}
	return true
}

func roleLaunchArgs(cfg config.Config, r store.RoleRecord, args []string, skipTierArgs bool) []string {
	args = slices.Clone(args)
	if skipTierArgs || r.Tier != store.TierMeta && r.Tier != store.TierLead {
		return args
	}
	return append(args, cfg.Spawn.TierArgs[r.Tier][r.AgentKind]...)
}

func readLaunchValues(processes []herdr.Process) launchValues {
	for _, p := range processes {
		if engine := argvEngine(p.Argv); engine != "" {
			return launchValues{engine, optionValue(p.Argv, "--model", "-m"), effortValue(p.Argv)}
		}
	}
	return launchValues{"unknown", "unknown", "unknown"}
}

func argvEngine(argv []string) string {
	for _, arg := range argv[:min(2, len(argv))] {
		name := strings.TrimSuffix(filepath.Base(arg), ".js")
		if strings.Contains("|claude|codex|agy|", "|"+name+"|") {
			return name
		}
	}
	return ""
}

func optionValue(argv []string, options ...string) string {
	value := ""
	for i, arg := range argv {
		for _, option := range options {
			if arg == option {
				value = ""
				if i+1 < len(argv) {
					value = argv[i+1]
				}
				break
			}
			if optionValue, ok := strings.CutPrefix(arg, option+"="); ok {
				value = optionValue
				break
			}
		}
	}
	return value
}

func effortValue(argv []string) string {
	if value := optionValue(argv, "--effort", "--reasoning-effort", "--reasoning_effort"); value != "" {
		return value
	}
	for i, arg := range argv {
		if arg == "-c" || arg == "--config" {
			if i+1 < len(argv) {
				arg = argv[i+1]
			}
		} else if strings.HasPrefix(arg, "-c=") {
			arg = strings.TrimPrefix(arg, "-c=")
		}
		if value, ok := strings.CutPrefix(arg, "model_reasoning_effort="); ok {
			return value
		}
	}
	return ""
}
