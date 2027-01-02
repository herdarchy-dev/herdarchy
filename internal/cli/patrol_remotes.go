package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/inboxfeed"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/reconcile"
	"github.com/herdarchy-dev/herdarchy/internal/remote"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

const (
	patrolFeedSource      = "herdarchy-patrol"
	patrolFeedDisplayName = "Herdarchy patrol"
	maxPaneReadsPerHost   = 64
	maxRemoteIssues       = 100
	remotePatrolTimeout   = 15 * time.Second
	leadStaleAfter        = 72 * time.Hour
)

// patrolIssue is one actionable observation across local or remote hosts.
type patrolIssue struct {
	Machine string `json:"machine"`
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	PaneID  string `json:"pane_id,omitempty"`
	Title   string `json:"title"`
	Detail  string `json:"detail"`
}

// localPatrolSnapshot is emitted by `herdarchy patrol --local-snapshot`
// and consumed by `herdarchy patrol --remotes`.
type localPatrolSnapshot struct {
	CheckedAt  string        `json:"checked_at"`
	AgentCount int           `json:"agent_count"`
	Issues     []patrolIssue `json:"issues"`
	Error      string        `json:"error,omitempty"`
	// PolicyOverrides summarizes each unexpired override; it is not a finding.
	PolicyOverrides []string `json:"policy_overrides,omitempty"`
}

type remotePatrolHostSummary struct {
	Machine    string `json:"machine"`
	OK         bool   `json:"ok"`
	AgentCount int    `json:"agent_count"`
	IssueCount int    `json:"issue_count"`
	ErrorCode  string `json:"error_code,omitempty"`
	Error      string `json:"error,omitempty"`

	PolicyOverrides []string `json:"policy_overrides,omitempty"`
}

type remotePatrolReport struct {
	CheckedAt    string                    `json:"checked_at"`
	DryRun       bool                      `json:"dry_run"`
	Feed         string                    `json:"feed,omitempty"`
	MetaNotified int                       `json:"meta_notified,omitempty"`
	Hosts        []remotePatrolHostSummary `json:"hosts"`
	Issues       []patrolIssue             `json:"issues"`
}

func patrolSessionCollisionIssue(machine string, collision roleSessionCollision) patrolIssue {
	roles := make([]string, 0, len(collision.Refs))
	descriptions := make([]string, 0, len(collision.Refs))
	seenRoles, seenDescriptions := map[string]bool{}, map[string]bool{}
	paneID := ""
	for _, ref := range collision.Refs {
		role := patrol.Printable(ref.Role)
		if !seenRoles[role] {
			seenRoles[role] = true
			roles = append(roles, role)
		}
		description := patrol.Printable(describeRoleSessionRef(ref))
		if !seenDescriptions[description] {
			seenDescriptions[description] = true
			descriptions = append(descriptions, description)
		}
		if paneID == "" && ref.Source == "live pane" {
			paneID = patrol.Printable(ref.PaneID)
		}
	}
	subject := strings.Join(roles, ", ")
	return patrolIssue{
		Machine: machine,
		Kind:    "agent_session_collision",
		Subject: subject,
		PaneID:  paneID,
		Title:   fmt.Sprintf("[%s] agent_session_collision: %s", machine, subject),
		Detail:  "The same non-empty agent_session is associated with " + strings.Join(descriptions, "; ") + ". Resolve the duplicate session association between active roles.",
	}
}

func normalizeAgentState(raw string) herdr.State {
	switch herdr.State(raw) {
	case herdr.Working, herdr.Idle, herdr.Done, herdr.Blocked, herdr.Unknown:
		return herdr.State(raw)
	default:
		return herdr.Unknown
	}
}

func recordQuotaProfileCooldown(root, profile string, until, now time.Time) error {
	if !until.After(now) {
		until = now.Add(defaultProfileCooldown)
	}
	entries, err := readProfileCooldowns(root, now)
	if err != nil {
		return err
	}
	if current := entries[profile]; !current.Until.Before(until) {
		return nil
	}
	entries[profile] = profileCooldown{Until: until, Reason: "patrol quota limit"}
	return writeProfileCooldowns(root, entries, now)
}

func collectLocalPatrolSnapshot(ctx context.Context, env Env, machineLabel string, auditRoles, allowRestore bool) localPatrolSnapshot {
	observedAt := env.Now()
	now := observedAt.UTC()
	snap := localPatrolSnapshot{
		CheckedAt: now.Format(patrol.DueLayout),
		Issues:    make([]patrolIssue, 0),
	}
	id, _ := readIdentity(ctx, env)
	for _, o := range id.PolicyOverrides {
		snap.PolicyOverrides = append(snap.PolicyOverrides, policyOverrideSummary(o))
	}

	patrolCfg := config.Default().Patrol
	roleCfg := config.Default()
	if dir, err := xdg.ConfigDir(env.Getenv); err == nil {
		cfg, cerr := config.Load(dir)
		if cerr != nil {
			fmt.Fprintf(env.Stderr, "herdarchy patrol: config load warning: %v\n", cerr)
		} else {
			patrolCfg, roleCfg = cfg.Patrol, cfg
		}
	}

	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		snap.Error = patrol.Printable(err.Error())
		snap.Issues = append(snap.Issues, patrolIssue{
			Machine: machineLabel,
			Kind:    "herdr_unavailable",
			Subject: machineLabel,
			Title:   fmt.Sprintf("[%s] herdr unavailable", machineLabel),
			Detail:  patrol.Printable(err.Error()),
		})
		return snap
	}
	panes, err := client.PaneList(ctx, "")
	if err != nil {
		snap.Error = patrol.Printable(err.Error())
		snap.Issues = append(snap.Issues, patrolIssue{
			Machine: machineLabel,
			Kind:    "herdr_unavailable",
			Subject: machineLabel,
			Title:   fmt.Sprintf("[%s] herdr pane list unavailable", machineLabel),
			Detail:  patrol.Printable(err.Error()),
		})
		return snap
	}
	consult := indexConsultPanes(agents, panes)
	patrolAgents := filterConsultAgents(agents, consult)
	snap.AgentCount = len(patrolAgents)
	d, deploymentErr := loadDeployment(env)
	hasDeployment := deploymentErr == nil
	if allowRestore && hasDeployment {
		for i := range patrolAgents {
			if strings.TrimSpace(patrolAgents[i].Name) == "" {
				restoreDroppedAgentName(ctx, client, d, &patrolAgents[i], agents)
			}
		}
	}

	// Evaluate configured Leads + all blocked agents using patrol.Evaluate.
	evalCfg := patrolCfg
	evalCfg.Leads = slices.DeleteFunc(slices.Clone(patrolCfg.Leads), func(lead string) bool {
		return consult.roles[lead]
	})
	evalRes := patrol.Evaluate(evalCfg, patrolAgents, now)
	for _, f := range evalRes.Findings {
		title := fmt.Sprintf("[%s] %s: %s", machineLabel, f.Kind, patrol.Printable(f.Lead))
		detail := fmt.Sprintf("status=%s", patrol.Printable(f.Status))
		if f.PaneID != "" {
			detail += " pane=" + patrol.Printable(f.PaneID)
		}
		if f.Due != "" {
			detail += " due=" + patrol.Printable(f.Due)
		}
		snap.Issues = append(snap.Issues, patrolIssue{
			Machine: machineLabel,
			Kind:    string(f.Kind),
			Subject: patrol.Printable(f.Lead),
			PaneID:  patrol.Printable(f.PaneID),
			Title:   title,
			Detail:  detail,
		})
	}

	// Inspect bottom visible lines of non-working and working panes (bounded by
	// maxPaneReadsPerHost, prioritizing non-working panes first) for API, quota,
	// hook-approval, and stalled reconnect stops.
	inspected := 0
	paneTextByID := make(map[string]string)
	for _, workingPass := range []bool{false, true} {
		for _, a := range patrolAgents {
			if inspected >= maxPaneReadsPerHost {
				break
			}
			if a.PaneID == "" {
				continue
			}
			isWorking := normalizeAgentState(a.Status) == herdr.Working
			if isWorking != workingPass {
				continue
			}
			inspected++
			raw, rerr := client.PaneRead(ctx, a.PaneID)
			if rerr != nil {
				continue
			}
			paneTextByID[patrol.Printable(a.PaneID)] = raw
			if a.Agent == "codex" && patrol.DetectCodexHookApprovalFailure(raw) {
				subject := cmp.Or(patrol.Printable(a.Name), "pane:"+patrol.Printable(a.PaneID))
				snap.Issues = append(snap.Issues, patrolIssue{
					Machine: machineLabel,
					Kind:    "enforcer_down",
					Subject: subject,
					PaneID:  patrol.Printable(a.PaneID),
					Title:   fmt.Sprintf("[%s] %s's Codex hooks need approval; restart the session", machineLabel, subject),
					Detail:  "The pane shows Codex's hook review screen or a hook approval failure. Approve the hooks and restart this session so they can run.",
				})
			} else if a.Agent == "codex" && patrol.DetectCodexHookScriptMissing(raw) {
				subject := cmp.Or(patrol.Printable(a.Name), "pane:"+patrol.Printable(a.PaneID))
				snap.Issues = append(snap.Issues, patrolIssue{
					Machine: machineLabel,
					Kind:    "enforcer_down",
					Subject: subject,
					PaneID:  patrol.Printable(a.PaneID),
					Title:   fmt.Sprintf("[%s] %s's Codex hooks reference a missing script; restart the session", machineLabel, subject),
					Detail:  "The pane shows a hook failure referencing a missing or deleted hook script (can't open file / No such file or directory). Restart this session so it loads the current hooks.",
				})
			}
			code, excerpt, hit := patrol.DetectQuotaOrAPIStop(raw)
			if !hit && a.Agent == "codex" && a.AgentSession != nil && a.AgentSession.Value != "" {
				code, excerpt, hit = patrol.DetectCodexRolloutAPIStop(env.Getenv("HOME"), env.Getenv("CODEX_HOME"), a.AgentSession.Value, now)
			}
			if hit {
				subject := patrol.Printable(a.Name)
				if subject == "" {
					subject = "pane:" + patrol.Printable(a.PaneID)
				}
				detail := excerpt
				if code == patrol.InfraAPIQuotaLimit {
					until, resetHint, hasResetHint := patrol.DetectQuotaResetHint(raw, observedAt)
					if hasResetHint {
						detail += "\n" + resetHint
					}
					if allowRestore && hasDeployment {
						if resolved, err := resolveActorForPane(ctx, d, a.PaneID, agents, panes); err == nil && resolved.Record != nil && resolved.Record.SpawnProfile != "" {
							if err := recordQuotaProfileCooldown(d.root, resolved.Record.SpawnProfile, until, now); err != nil && env.Stderr != nil {
								fmt.Fprintf(env.Stderr, "herdarchy patrol: could not record quota cooldown: %v\n", err)
							}
						}
					}
				}
				snap.Issues = append(snap.Issues, patrolIssue{
					Machine: machineLabel,
					Kind:    code,
					Subject: subject,
					PaneID:  patrol.Printable(a.PaneID),
					Title:   fmt.Sprintf("[%s] %s stopped (%s)", machineLabel, subject, code),
					Detail:  detail,
				})
			}
		}
	}
	for i := range snap.Issues {
		iss := &snap.Issues[i]
		if iss.Kind != string(patrol.Blocked) {
			continue
		}
		if excerpt := patrol.SanitizedTailExcerpt(paneTextByID[iss.PaneID], 4, 200); excerpt != "" {
			iss.Detail += " tail=" + excerpt
		}
	}

	// R3 liveness checks: Codex plugin hook trust and silent/unrecorded active roles.
	for _, li := range patrol.CheckCodexPluginHookTrust(env.Getenv("HOME"), env.Getenv("CODEX_HOME")) {
		snap.Issues = append(snap.Issues, patrolIssue{
			Machine: machineLabel,
			Kind:    li.Kind,
			Subject: li.Subject,
			PaneID:  li.PaneID,
			Title:   fmt.Sprintf("[%s] %s", machineLabel, li.Title),
			Detail:  li.Detail,
		})
	}
	trackedKnown := map[string]bool{}
	consultRoles := map[string]bool{}
	var activeRoles []store.RoleRecord
	if hasDeployment {
		var tracked []patrol.TrackedRoleLiveness
		var seen map[string]time.Time
		openAsks := map[string]int{}
		activeKids := map[string]int{}
		lastActivity := map[string]time.Time{}
		hasReceivedMsg := map[string]bool{}
		var allRoles []store.RoleRecord
		turns := make(map[string]store.RoleTurn)
		if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
			roles, err := s.Roles()
			if err != nil {
				return err
			}
			for _, r := range roles {
				trackedKnown[r.Role] = true
				if consult.marksRole(r.Role, r.PaneID) {
					consultRoles[r.Role] = true
					continue
				}
				allRoles = append(allRoles, r)
				if r.State != store.RoleActive {
					continue
				}
				activeRoles = append(activeRoles, r)
				turn, err := s.Turn(r.Role)
				if err != nil {
					return err
				}
				turns[r.Role] = turn
				createdAt, _ := time.Parse(time.RFC3339Nano, r.CreatedAt)
				tracked = append(tracked, patrol.TrackedRoleLiveness{
					Role:      r.Role,
					PaneID:    r.PaneID,
					CreatedAt: createdAt,
				})
				if n, aerr := s.OpenAsksCount(r.Role); aerr == nil {
					openAsks[r.Role] = n
				}
				if kids, kerr := s.ActiveChildren(r.Role); kerr == nil {
					activeKids[r.Role] = len(kids)
				}
				if received, rerr := s.HasReceivedMessage(r.Role); rerr == nil {
					hasReceivedMsg[r.Role] = received
				}
				lastActivity[r.Role] = roleLastActivity(s, r)
			}
			leadIssues, err := leadStaleIssues(s, machineLabel, d.local.MachineID, now, patrolAgents, allRoles)
			if err != nil {
				return err
			}
			snap.Issues = append(snap.Issues, leadIssues...)
			seen, err = s.EnforcerSeenRoles(time.Time{})
			return err
		}); err == nil {
			for _, collision := range findRoleSessionCollisions(activeRoleSessionRefs(activeRoles, turns, patrolAgents, d.local.MachineID)) {
				snap.Issues = append(snap.Issues, patrolSessionCollisionIssue(machineLabel, collision))
			}
			for _, iss := range noWaiterIssues(ctx, d.root, machineLabel, now, patrolCfg.NoWaiterAfter) {
				if !consultRoles[iss.Subject] {
					snap.Issues = append(snap.Issues, iss)
				}
			}
			snap.Issues = append(snap.Issues, roleAuditIssues(ctx, client, machineLabel, d.local.MachineID, patrolAgents, allRoles, roleCfg, now)...)
			enforcerIssues := patrol.CheckLiveRoleEnforcers(patrolAgents, tracked, seen, now)
			enforcerDownRoles := map[string]bool{}
			for _, li := range enforcerIssues {
				if li.Kind == "enforcer_down" {
					enforcerDownRoles[li.Subject] = true
				}
				snap.Issues = append(snap.Issues, patrolIssue{
					Machine: machineLabel,
					Kind:    li.Kind,
					Subject: li.Subject,
					PaneID:  li.PaneID,
					Title:   fmt.Sprintf("[%s] %s", machineLabel, li.Title),
					Detail:  li.Detail,
				})
			}
			// P06 leftover tab reconciliation: uses the exact same eligibility
			// helper as `cleanup` so patrol and cleanup never disagree.
			liveByName, _ := liveRoleAgents(d.local.MachineID, patrolAgents, allRoles)
			for _, r := range activeRoles {
				if reconcile.NormalizeRoleState(r, now) != reconcile.RoleActive {
					continue
				}
				ag, live := liveByName[r.Role]
				turn := turns[r.Role]
				if !live || turn.Turn != store.TurnBusy {
					continue
				}
				liveState := reconcile.NormalizeLiveState(ag.Status, true, false)
				if liveState != reconcile.LiveWorking {
					continue
				}
				changedAt, err := time.Parse(time.RFC3339Nano, turn.ChangedAt)
				if err != nil {
					continue
				}
				turnAge := now.Sub(changedAt)
				if turnAge < 0 {
					turnAge = 0
				}
				decision := reconcile.Decide(reconcile.RoleActive, liveState, reconcile.WorktreeNone, reconcile.RoleFacts{
					Tier: r.Tier, TurnAge: turnAge,
				})
				if decision.PatrolKind == "stuck_working" {
					subject, paneID := patrol.Printable(r.Role), patrol.Printable(ag.PaneID)
					snap.Issues = append(snap.Issues, patrolIssue{
						Machine: machineLabel, Kind: decision.PatrolKind, Subject: subject, PaneID: paneID,
						Title:  fmt.Sprintf("[%s] stuck_working: %s", machineLabel, subject),
						Detail: fmt.Sprintf("status=working turn_age=%s", turnAge.Round(time.Minute)),
					})
				}
			}
			for _, r := range activeRoles {
				// Meta and leads are resident and never leftovers.
				if r.Role == store.Meta || r.Tier == store.TierMeta || r.Tier == store.TierLead {
					continue
				}
				if !hasReceivedMsg[r.Role] && !enforcerDownRoles[r.Role] {
					continue
				}
				ag, live := liveByName[r.Role]
				if !live {
					continue
				}
				st := normalizeAgentState(ag.Status)
				agentKind := r.AgentKind
				if ag.Agent == "agy" {
					agentKind = "agy"
				}
				paneID := ag.PaneID
				if paneID == "" {
					paneID = r.PaneID
				}
				isLeftover, _ := classifyLeftoverTrackedRole(ctx, client, agentKind, paneID,
					st, openAsks[r.Role], activeKids[r.Role], lastActivity[r.Role], now)
				if !isLeftover {
					continue
				}
				detail := fmt.Sprintf("status=%s with 0 open asks and 0 active children; collect with 'herdarchy worker collect %s --close' or 'herdarchy cleanup --apply'", st, patrol.Printable(r.Role))
				if !hasReceivedMsg[r.Role] {
					detail = fmt.Sprintf("status=%s with 0 open asks, 0 active children, and 0 hook events (never received a message); collect with 'herdarchy worker collect %s --close' or 'herdarchy cleanup --apply --force'", st, patrol.Printable(r.Role))
				}
				snap.Issues = append(snap.Issues, patrolIssue{
					Machine: machineLabel,
					Kind:    "leftover_tab",
					Subject: patrol.Printable(r.Role),
					PaneID:  patrol.Printable(paneID),
					Title:   fmt.Sprintf("[%s] leftover_tab: %s", machineLabel, patrol.Printable(r.Role)),
					Detail:  detail,
				})
			}
		}
	}

	// Aggregate untracked done agents (not in herdarchy active/collected roles) into one summary row.
	var untrackedDone []string
	for _, a := range patrolAgents {
		if a.Name == "" || a.Name == store.Meta || trackedKnown[a.Name] {
			continue
		}
		if normalizeAgentState(a.Status) == herdr.Done {
			untrackedDone = append(untrackedDone, patrol.Printable(a.Name))
		}
	}
	if len(untrackedDone) > 0 {
		slices.Sort(untrackedDone)
		sample := untrackedDone
		suffix := ""
		if len(sample) > 10 {
			suffix = fmt.Sprintf(" (+%d more)", len(sample)-10)
			sample = sample[:10]
		}
		snap.Issues = append(snap.Issues, patrolIssue{
			Machine: machineLabel,
			Kind:    "untracked_tabs",
			Subject: "tabs",
			Title:   fmt.Sprintf("[%s] %d untracked done tab(s)", machineLabel, len(untrackedDone)),
			Detail:  fmt.Sprintf("Not tracked in herdarchy store: %s%s. Audit with 'herdarchy cleanup --dry-run'.", strings.Join(sample, ", "), suffix),
		})
	}
	snap.Issues = append(snap.Issues, localConfigDriftIssues(ctx, env, client, machineLabel, patrolAgents)...)
	snap.Issues = append(snap.Issues, workspaceAuditIssues(ctx, client, machineLabel, patrolAgents, activeRoles, consult)...)
	snap.Issues = append(snap.Issues, emptyShellAuditIssues(ctx, client, machineLabel, patrolAgents, activeRoles, panes, consult)...)
	return snap
}

func runPatrolLocalSnapshot(ctx context.Context, env Env, dryRun bool) int {
	snap := collectLocalPatrolSnapshot(ctx, env, "local", false, !dryRun)
	data, err := json.Marshal(snap)
	if err != nil {
		return fail(env, ExitError, err)
	}
	if _, err := env.Stdout.Write(append(data, '\n')); err != nil {
		return ExitError
	}
	if snap.Error != "" {
		return ExitTempFail
	}
	return ExitOK
}

func runPatrolRemotes(ctx context.Context, env Env, every time.Duration, dryRun, asJSON, notifyMeta, includeRemotes, checkClean bool) int {
	if every < 0 {
		return fail(env, ExitError, fmt.Errorf("--every %s must not be negative", every))
	}
	effectiveDryRun := dryRun || checkClean
	now := env.Now().UTC()
	rep := remotePatrolReport{
		CheckedAt: now.Format(patrol.DueLayout),
		DryRun:    effectiveDryRun,
		Hosts:     make([]remotePatrolHostSummary, 0),
		Issues:    make([]patrolIssue, 0),
	}

	// 1. Inspect local host first.
	localSnap := collectLocalPatrolSnapshot(ctx, env, "local", true, !effectiveDryRun)
	localHost := remotePatrolHostSummary{
		Machine:    "local",
		OK:         localSnap.Error == "",
		AgentCount: localSnap.AgentCount,
		IssueCount: len(localSnap.Issues),
		Error:      localSnap.Error,

		PolicyOverrides: localSnap.PolicyOverrides,
	}
	if localSnap.Error != "" {
		localHost.ErrorCode = "herdr_unavailable"
	}
	rep.Issues = append(rep.Issues, localSnap.Issues...)

	// 2. Discover and inspect enabled remote hosts concurrently over hardened SSH.
	// Surface discovery failure as a patrol issue so remote alerts are never silently cleared.
	var machines []remote.Machine
	var machineListComplete bool
	if includeRemotes {
		var listErr error
		machines, listErr = remote.ListMachinesStrict(ctx, env.Runner, env.Stderr)
		if listErr != nil {
			fmt.Fprintf(env.Stderr, "herdarchy patrol --remotes: %v\n", listErr)
			localHost.OK = false
			if localHost.ErrorCode == "" {
				localHost.ErrorCode = "machine_list_failed"
				localHost.Error = patrol.Printable(listErr.Error())
			}
			localHost.IssueCount++
			rep.Issues = append(rep.Issues, patrolIssue{
				Machine: "local",
				Kind:    "machine_list_failed",
				Subject: "remotes",
				Title:   "[local] failed to list remote machines",
				Detail:  patrol.Printable(listErr.Error()),
			})
		} else {
			machineListComplete = true
		}
	}
	rep.Hosts = append(rep.Hosts, localHost)

	if len(machines) > 0 {
		remoteHosts := make([]remotePatrolHostSummary, len(machines))
		remoteIssues := make([][]patrolIssue, len(machines))
		remote.ForEachBounded(machines, remote.SweepConcurrency, func(idx int, rm remote.Machine) {
			h, issues := inspectRemoteHost(ctx, env, rm, effectiveDryRun)
			remoteHosts[idx] = h
			remoteIssues[idx] = issues
		})
		rep.Hosts = append(rep.Hosts, remoteHosts...)
		for _, list := range remoteIssues {
			rep.Issues = append(rep.Issues, list...)
		}
	}

	// Sort issues deterministically by machine, kind, subject, pane.
	slices.SortFunc(rep.Issues, func(a, b patrolIssue) int {
		if a.Machine != b.Machine {
			return strings.Compare(a.Machine, b.Machine)
		}
		if a.Kind != b.Kind {
			return strings.Compare(a.Kind, b.Kind)
		}
		if a.Subject != b.Subject {
			return strings.Compare(a.Subject, b.Subject)
		}
		return strings.Compare(a.PaneID, b.PaneID)
	})

	// 3. Write F2 Inbox feed unless --dry-run or --check-clean.
	if !effectiveDryRun {
		feedsDir, err := inboxfeed.Dir(env.Getenv)
		if err != nil {
			return fail(env, ExitError, err)
		}
		rows := make([]inboxfeed.Row, 0, len(rep.Issues))
		seenKeys := map[string]bool{}
		for _, iss := range rep.Issues {
			idParts := []string{
				sanitizeFeedToken(iss.Machine),
				sanitizeFeedToken(iss.Subject),
			}
			if iss.PaneID != "" {
				idParts = append(idParts, sanitizeFeedToken(iss.PaneID))
			}
			row := inboxfeed.Row{
				MessageID: strings.Join(idParts, ":"),
				Cause:     sanitizeFeedToken(iss.Kind),
				Title:     iss.Title,
				Detail:    iss.Detail,
			}
			if seenKeys[row.Key()] {
				continue
			}
			seenKeys[row.Key()] = true
			rows = append(rows, row)
		}
		opts := inboxfeed.Options{
			Source:      patrolFeedSource,
			DisplayName: patrolFeedDisplayName,
			StaleAfter:  2 * every,
		}
		rawFeed, err := inboxfeed.Marshal(now, opts, rows)
		if err != nil {
			return fail(env, ExitError, err)
		}
		if err := inboxfeed.WriteSnapshot(feedsDir, patrolFeedSource, rawFeed); err != nil {
			return fail(env, ExitError, err)
		}
		rep.Feed = filepath.Join(feedsDir, patrolFeedSource+".json")

		if notifyMeta {
			scope := &store.PatrolNoticeScope{MachineListComplete: machineListComplete}
			if localSnap.Error == "" {
				scope.InspectedMachines = append(scope.InspectedMachines, "local")
			}
			for _, host := range rep.Hosts {
				if host.Machine != "local" {
					scope.ListedMachines = append(scope.ListedMachines, host.Machine)
					if host.OK {
						scope.InspectedMachines = append(scope.InspectedMachines, host.Machine)
					}
				}
			}
			rep.MetaNotified = notifyMetaPatrolIssues(ctx, env, now, rep.Issues, scope)
		}
	}

	unclean := len(rep.Issues) > 0
	for _, h := range rep.Hosts {
		if !h.OK {
			unclean = true
			break
		}
	}
	if asJSON {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return fail(env, ExitError, err)
		}
		if _, err := env.Stdout.Write(append(data, '\n')); err != nil {
			return ExitError
		}
		if checkClean && unclean {
			return ExitError
		}
		return ExitOK
	}

	for _, h := range rep.Hosts {
		for _, o := range h.PolicyOverrides {
			fmt.Fprintf(env.Stdout, "%-24s %-18s %s\n", h.Machine, "policy_override", o)
		}
	}
	if checkClean {
		for _, h := range rep.Hosts {
			status := "ok"
			if !h.OK {
				status = "error" + map[bool]string{true: "(" + h.ErrorCode + ")"}[h.ErrorCode != ""]
			}
			fmt.Fprintf(env.Stdout, "%-24s %-18s agents=%-4d findings=%d\n", h.Machine, status, h.AgentCount, h.IssueCount)
		}
		fmt.Fprintf(env.Stdout, "total: %d host(s), %d finding(s)\n", len(rep.Hosts), len(rep.Issues))
	} else if len(rep.Issues) == 0 {
		fmt.Fprintf(env.Stdout, "patrol ok across %d host(s)\n", len(rep.Hosts))
		return ExitOK
	}
	for _, iss := range rep.Issues {
		fmt.Fprintf(env.Stdout, "%-24s %-18s %-18s %s\n", iss.Machine, iss.Kind, iss.Subject, iss.Detail)
	}
	if checkClean && unclean {
		return ExitError
	}
	return ExitOK
}

func inspectRemoteHost(ctx context.Context, env Env, rm remote.Machine, dryRun bool) (remotePatrolHostSummary, []patrolIssue) {
	summary := remotePatrolHostSummary{Machine: rm.Label}
	command := remote.PathSetup + " patrol --local-snapshot"
	if dryRun {
		command += " --dry-run"
	}
	out, err := remote.RunSSH(ctx, env.Runner, env.Getenv, rm.Target, command, remotePatrolTimeout)
	var snap localPatrolSnapshot
	decErr := json.Unmarshal(out, &snap)
	if err != nil && (decErr != nil || snap.CheckedAt == "") {
		code, headline, next := patrol.ClassifyRemoteError(err)
		if errors.Is(err, remote.ErrConfig) {
			code, headline = "config_invalid", "herdarchy config is invalid"
			next = "Fix herdarchy.toml or private.toml on this host; see the config error on stderr."
		}
		summary.OK = false
		summary.ErrorCode = code
		summary.Error = headline
		summary.IssueCount = 1
		return summary, []patrolIssue{{
			Machine: rm.Label,
			Kind:    code,
			Subject: rm.Label,
			Title:   fmt.Sprintf("[%s] %s", rm.Label, headline),
			Detail:  next,
		}}
	}
	if decErr != nil || snap.CheckedAt == "" {
		summary.OK = false
		summary.ErrorCode = "invalid_snapshot"
		summary.Error = "invalid remote patrol snapshot JSON"
		summary.IssueCount = 1
		return summary, []patrolIssue{{
			Machine: rm.Label,
			Kind:    "invalid_snapshot",
			Subject: rm.Label,
			Title:   fmt.Sprintf("[%s] invalid remote patrol output", rm.Label),
			Detail:  "Ensure the remote host runs a matching version of herdarchy.",
		}}
	}

	// Re-label and sanitize remote issues so an untrusted remote cannot break feed marshaling.
	limit := min(len(snap.Issues), maxRemoteIssues)
	issues := make([]patrolIssue, 0, limit)
	for _, iss := range snap.Issues[:limit] {
		iss.Machine = rm.Label
		iss.Kind = sanitizeFeedToken(iss.Kind)
		iss.Subject = sanitizeFeedToken(iss.Subject)
		if iss.Subject == "local" {
			iss.Subject = rm.Label
		}
		iss.PaneID = patrol.Printable(iss.PaneID)
		iss.Title = strings.TrimSpace(patrol.Printable(strings.Replace(iss.Title, "[local]", "["+rm.Label+"]", 1)))
		if iss.Title == "" {
			iss.Title = fmt.Sprintf("[%s] %s: %s", rm.Label, iss.Kind, iss.Subject)
		}
		iss.Detail = patrol.Printable(iss.Detail)
		issues = append(issues, iss)
	}
	agentCount := snap.AgentCount
	if agentCount < 0 {
		agentCount = 0
	}
	snapErr := strings.TrimSpace(patrol.Printable(snap.Error))
	summary.OK = snapErr == ""
	summary.AgentCount = agentCount
	summary.IssueCount = len(issues)
	summary.Error = snapErr
	for _, o := range snap.PolicyOverrides[:min(len(snap.PolicyOverrides), maxRemoteIssues)] {
		summary.PolicyOverrides = append(summary.PolicyOverrides, patrol.Printable(o))
	}
	if snapErr != "" {
		summary.ErrorCode = "herdr_unavailable"
	}
	return summary, issues
}

func sanitizeFeedToken(s string) string {
	s = strings.TrimSpace(patrol.Printable(s))
	s = strings.ReplaceAll(s, "/", "_")
	if s == "" {
		return "unknown"
	}
	return s
}

func patrolRemotesQuiet(ctx context.Context, env Env, every time.Duration, notifyMeta bool) {
	qEnv := env
	qEnv.Stdout = io.Discard
	_ = runPatrolRemotes(ctx, qEnv, every, false, false, notifyMeta, true, false)
}

func notifyMetaPatrolIssues(ctx context.Context, env Env, now time.Time, issues []patrolIssue, scope *store.PatrolNoticeScope) int {
	d, f := loadDeployment(env)
	if f != nil {
		return 0
	}
	notices := make([]store.PatrolNoticeInput, 0, len(issues))
	for _, iss := range issues {
		if iss.Subject == store.Meta {
			continue
		}
		keyParts := []string{
			sanitizeFeedToken(iss.Machine),
			sanitizeFeedToken(iss.Subject),
		}
		episodeKind := sanitizeFeedToken(store.PatrolEpisodeKind(iss.Kind))
		if iss.PaneID != "" && episodeKind != "orphan_workspace" {
			keyParts = append(keyParts, sanitizeFeedToken(iss.PaneID))
		}
		epKey := "patrol:" + strings.Join(keyParts, ":") + "/" + episodeKind
		body := iss.Title
		if iss.Detail != "" {
			body += "\n" + iss.Detail
		}
		notices = append(notices, store.PatrolNoticeInput{
			EpisodeKey: epKey,
			Machine:    iss.Machine,
			Kind:       iss.Kind,
			Subject:    iss.Subject,
			PaneID:     iss.PaneID,
			Body:       body,
		})
	}
	var sent []store.Message
	err := writeAndWake(ctx, env, d, now, wakeOpts{}, func(tx *store.Tx) error {
		var serr error
		sent, serr = tx.SyncPatrolNotices("patrol:", notices, scope)
		return serr
	})
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy patrol: notify meta warning: %v\n", err)
		return 0
	}
	metaNotified := 0
	for _, msg := range sent {
		if msg.To == store.Meta {
			metaNotified++
		}
	}
	return metaNotified
}
