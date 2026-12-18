package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/inboxfeed"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

const (
	patrolFeedSource      = "herdarchy-patrol"
	patrolFeedDisplayName = "Herdarchy patrol"
	maxPaneReadsPerHost   = 12
	remotePatrolTimeout   = 15 * time.Second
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

// localPatrolSnapshot is emitted by `herdarchy patrol --local-snapshot --json`
// and consumed by `herdarchy patrol --remotes`.
type localPatrolSnapshot struct {
	CheckedAt  string        `json:"checked_at"`
	AgentCount int           `json:"agent_count"`
	Issues     []patrolIssue `json:"issues"`
	Error      string        `json:"error,omitempty"`
}

type remotePatrolHostSummary struct {
	Machine    string `json:"machine"`
	OK         bool   `json:"ok"`
	AgentCount int    `json:"agent_count"`
	IssueCount int    `json:"issue_count"`
	ErrorCode  string `json:"error_code,omitempty"`
	Error      string `json:"error,omitempty"`
}

type remotePatrolReport struct {
	CheckedAt string                    `json:"checked_at"`
	DryRun    bool                      `json:"dry_run"`
	Feed      string                    `json:"feed,omitempty"`
	Hosts     []remotePatrolHostSummary `json:"hosts"`
	Issues    []patrolIssue             `json:"issues"`
}

func collectLocalPatrolSnapshot(ctx context.Context, env Env, machineLabel string) localPatrolSnapshot {
	now := env.Now().UTC()
	snap := localPatrolSnapshot{
		CheckedAt: now.Format(patrol.DueLayout),
		Issues:    make([]patrolIssue, 0),
	}

	var patrolCfg config.Patrol
	if dir, err := xdg.ConfigDir(env.Getenv); err == nil {
		if cfg, cerr := config.Load(dir); cerr == nil {
			patrolCfg = cfg.Patrol
		}
	}

	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		snap.Error = err.Error()
		snap.Issues = append(snap.Issues, patrolIssue{
			Machine: machineLabel,
			Kind:    "herdr_unavailable",
			Subject: machineLabel,
			Title:   fmt.Sprintf("[%s] herdr unavailable", machineLabel),
			Detail:  patrol.Printable(err.Error()),
		})
		return snap
	}
	snap.AgentCount = len(agents)

	// Evaluate configured Leads + all blocked agents using patrol.Evaluate.
	evalRes := patrol.Evaluate(patrolCfg, agents, now)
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

	// Inspect bottom visible lines of idle/unknown/blocked panes (bounded) for API/quota/reconnect stops.
	inspected := 0
	for _, a := range agents {
		if inspected >= maxPaneReadsPerHost {
			break
		}
		if a.PaneID == "" {
			continue
		}
		st := herdr.State(a.Status)
		if st != herdr.Idle && st != herdr.Unknown && st != herdr.Blocked && st != herdr.Done {
			continue
		}
		inspected++
		raw, rerr := client.PaneRead(ctx, a.PaneID)
		if rerr != nil {
			continue
		}
		if code, excerpt, hit := patrol.DetectQuotaOrAPIStop(raw); hit {
			subject := patrol.Printable(a.Name)
			if subject == "" {
				subject = "pane:" + patrol.Printable(a.PaneID)
			}
			snap.Issues = append(snap.Issues, patrolIssue{
				Machine: machineLabel,
				Kind:    code,
				Subject: subject,
				PaneID:  patrol.Printable(a.PaneID),
				Title:   fmt.Sprintf("[%s] %s stopped (%s)", machineLabel, subject, code),
				Detail:  excerpt,
			})
		}
	}
	return snap
}

func runPatrolLocalSnapshot(ctx context.Context, env Env) int {
	snap := collectLocalPatrolSnapshot(ctx, env, "local")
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

func runPatrolRemotes(ctx context.Context, env Env, every time.Duration, dryRun, asJSON bool) int {
	if every < 0 {
		return fail(env, ExitError, fmt.Errorf("--every %s must not be negative", every))
	}
	now := env.Now().UTC()
	rep := remotePatrolReport{
		CheckedAt: now.Format(patrol.DueLayout),
		DryRun:    dryRun,
		Hosts:     make([]remotePatrolHostSummary, 0),
		Issues:    make([]patrolIssue, 0),
	}

	// 1. Inspect local host first.
	localSnap := collectLocalPatrolSnapshot(ctx, env, "local")
	localHost := remotePatrolHostSummary{
		Machine:    "local",
		OK:         localSnap.Error == "",
		AgentCount: localSnap.AgentCount,
		IssueCount: len(localSnap.Issues),
		Error:      localSnap.Error,
	}
	if localSnap.Error != "" {
		localHost.ErrorCode = "herdr_unavailable"
	}
	rep.Hosts = append(rep.Hosts, localHost)
	rep.Issues = append(rep.Issues, localSnap.Issues...)

	// 2. Inspect enabled remote hosts concurrently over hardened SSH.
	machines := listRemoteMachines(ctx, env)
	if len(machines) > 0 {
		remoteHosts := make([]remotePatrolHostSummary, len(machines))
		remoteIssues := make([][]patrolIssue, len(machines))
		workers := min(remoteSweepConcurrency, len(machines))
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		for i, m := range machines {
			wg.Add(1)
			sem <- struct{}{}
			go func(idx int, rm remoteMachine) {
				defer wg.Done()
				defer func() { <-sem }()
				h, issues := inspectRemoteHost(ctx, env, rm)
				remoteHosts[idx] = h
				remoteIssues[idx] = issues
			}(i, m)
		}
		wg.Wait()
		rep.Hosts = append(rep.Hosts, remoteHosts...)
		for _, list := range remoteIssues {
			rep.Issues = append(rep.Issues, list...)
		}
	}

	// Sort issues deterministically by machine, kind, subject.
	slices.SortFunc(rep.Issues, func(a, b patrolIssue) int {
		if a.Machine != b.Machine {
			return strings.Compare(a.Machine, b.Machine)
		}
		if a.Kind != b.Kind {
			return strings.Compare(a.Kind, b.Kind)
		}
		return strings.Compare(a.Subject, b.Subject)
	})

	// 3. Write F2 Inbox feed unless --dry-run.
	if !dryRun {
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
	}

	if asJSON {
		data, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			return fail(env, ExitError, err)
		}
		if _, err := env.Stdout.Write(append(data, '\n')); err != nil {
			return ExitError
		}
		return ExitOK
	}

	if len(rep.Issues) == 0 {
		fmt.Fprintf(env.Stdout, "patrol ok across %d host(s)\n", len(rep.Hosts))
		return ExitOK
	}
	for _, iss := range rep.Issues {
		fmt.Fprintf(env.Stdout, "%-24s %-18s %-18s %s\n", iss.Machine, iss.Kind, iss.Subject, iss.Detail)
	}
	return ExitOK
}

func inspectRemoteHost(ctx context.Context, env Env, rm remoteMachine) (remotePatrolHostSummary, []patrolIssue) {
	summary := remotePatrolHostSummary{Machine: rm.Label}
	out, err := runRemoteSSH(ctx, env, rm.Target, remotePathSetup+" patrol --local-snapshot", remotePatrolTimeout)
	var snap localPatrolSnapshot
	decErr := json.Unmarshal(out, &snap)
	if err != nil && (decErr != nil || snap.CheckedAt == "") {
		code, headline, next := patrol.ClassifySSHError(err.Error())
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
	if decErr != nil {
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
	const maxRemoteIssues = 100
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
	summary.OK = snap.Error == ""
	summary.AgentCount = snap.AgentCount
	summary.IssueCount = len(issues)
	summary.Error = snap.Error
	if snap.Error != "" {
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

func patrolRemotesQuiet(ctx context.Context, env Env, every time.Duration) {
	qEnv := env
	qEnv.Stdout = ioDiscard{}
	_ = runPatrolRemotes(ctx, qEnv, every, false, false)
}

type ioDiscard struct{}

func (ioDiscard) Write(p []byte) (int, error) { return len(p), nil }
