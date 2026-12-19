package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/notify"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

const patrolLong = `Check each Lead listed in patrol.leads once and report:
  due_passed   its due token holds a time that has passed
  stalled      it is idle, done or blocked with no due time, or no live agent
               has its name (status missing)
  invalid_due  its due token is not a UTC time like 2030-01-31T09:00:00Z
Also report each agent that herdr lists, Lead or not, with none of the above:
  blocked      its status is blocked: it waits for someone at its pane. An
               agent with no name is shown as pane:PANE_ID.

Each condition is notified once per episode, while the state file can be
written. A stalled Lead and a blocked agent are notified after
patrol.confirm_passes passes; the other conditions on the first pass.

Config: $XDG_CONFIG_HOME/herdarchy/herdarchy.toml, then private.toml.
State:  $XDG_STATE_HOME/herdarchy/patrol.json (the patrol state file).
Exit status: 0 done, 1 error, 75 herdr unavailable or a notification failed.
`

// output is the --json document.
type output struct {
	CheckedAt string `json:"checked_at"`
	DryRun    bool   `json:"dry_run"`
	patrol.Report
}

func newPatrolCmd(env Env) *cobra.Command {
	var dryRun, asJSON, remotes, localSnapshot bool
	notifyMeta := true
	var every time.Duration
	cmd := &cobra.Command{
		Use:   "patrol",
		Short: "Check the configured Leads and blocked agents once and notify about what needs attention",
		Long:  patrolLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if localSnapshot {
				return done(runPatrolLocalSnapshot(cmd.Context(), env))
			}
			if remotes {
				return done(runPatrolRemotes(cmd.Context(), env, every, dryRun, asJSON, notifyMeta))
			}
			return done(runPatrol(cmd.Context(), env, dryRun, asJSON))
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false,
		"show what a pass would do, given the stored episodes: no notification, no state written")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().BoolVar(&remotes, "remotes", false,
		"inspect local and enabled remote herdr hosts over SSH and write the herdarchy-patrol Inbox feed")
	cmd.Flags().BoolVar(&notifyMeta, "notify-meta", true,
		"file one waking note to meta per active patrol episode when running --remotes")
	cmd.Flags().DurationVar(&every, "every", 0,
		"expected interval between --remotes passes; declares feed liveness (2x interval)")
	cmd.Flags().BoolVar(&localSnapshot, "local-snapshot", false,
		"print a JSON health snapshot of the local host for remote patrol aggregation")
	cmd.MarkFlagsMutuallyExclusive("remotes", "local-snapshot")
	return cmd
}

func runPatrol(ctx context.Context, env Env, dryRun, asJSON bool) int {
	dir, err := xdg.ConfigDir(env.Getenv)
	if err != nil {
		return fail(env, ExitError, err)
	}
	cfg, err := config.Load(dir)
	if err != nil {
		return fail(env, ExitError, err)
	}
	if len(cfg.Patrol.Leads) == 0 {
		// A pass that checks nothing must not pass, or a scheduled job that
		// reads the wrong config reports success forever. A preview only shows.
		code := ExitError
		if dryRun {
			code = ExitOK
		}
		return fail(env, code, fmt.Errorf(
			"no Leads to check; list agent names in patrol.leads in %s, "+
				"or run patrol with the XDG_CONFIG_HOME that holds it",
			filepath.Join(dir, config.PrivateFile)))
	}

	stateDir, err := xdg.StateDir(env.Getenv)
	if err != nil {
		return fail(env, ExitError, err)
	}
	state := patrol.StateFile{Dir: stateDir}
	agents := herdr.Client{Runner: env.Runner}
	if dryRun {
		// The preview reads the stored episodes without the lock and writes nothing.
		open, err := state.Read()
		if err != nil {
			return fail(env, ExitError, fmt.Errorf("cannot preview without the stored episodes: %w", err))
		}
		now := env.Now()
		list, err := agents.AgentList(ctx)
		if err != nil {
			return fail(env, ExitTempFail, err)
		}
		rep := patrol.Plan(cfg.Patrol, open, list, now)
		out := output{CheckedAt: now.UTC().Format(patrol.DueLayout), DryRun: true, Report: rep}
		return emit(env, out, asJSON, ExitOK)
	}

	var notifier patrol.Notifier = notify.Herdr{Runner: env.Runner, Title: cfg.Notify.Title}
	if cfg.Notify.QueueCommand != "" {
		notifier = notify.Queue{Runner: env.Runner, Command: cfg.Notify.QueueCommand}
	}
	p := patrol.Patrol{Config: cfg.Patrol, Agents: agents, Store: state, Notifier: notifier}
	// The pass reads the clock once it holds the state lock.
	var checkedAt time.Time
	rep, err := p.Pass(ctx, func() time.Time {
		checkedAt = env.Now()
		return checkedAt
	})
	out := output{CheckedAt: checkedAt.UTC().Format(patrol.DueLayout), Report: rep}
	switch {
	case err == nil:
		return emit(env, out, asJSON, ExitOK)
	case errors.Is(err, patrol.ErrDelivery):
		// A failed write of the report (exit 1) takes precedence over the
		// failed delivery (exit 75).
		return fail(env, emit(env, out, asJSON, ExitTempFail), err)
	case errors.Is(err, herdr.ErrUnavailable):
		return fail(env, ExitTempFail, err)
	default:
		return fail(env, ExitError, err)
	}
}

func fail(env Env, code int, err error) int {
	fmt.Fprintf(env.Stderr, "herdarchy patrol: %v\n", err)
	return code
}

func emit(env Env, out output, asJSON bool, code int) int {
	// A failed write returns ExitError; Run reports the write error.
	if asJSON {
		data, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return fail(env, ExitError, err)
		}
		if _, err := env.Stdout.Write(append(data, '\n')); err != nil {
			return ExitError
		}
		return code
	}
	w := tabwriter.NewWriter(env.Stdout, 0, 0, 2, ' ', 0)
	for i, f := range out.Findings {
		pane := patrol.Printable(f.PaneID)
		if pane == "" {
			pane = "-"
		}
		cols := []string{string(f.Kind), patrol.Printable(f.Lead), pane, patrol.Printable(f.Status)}
		if f.Due != "" {
			cols = append(cols, "due="+patrol.Printable(f.Due))
		}
		if f.Status == patrol.StatusMissing && len(out.UnnamedPanes) > 0 {
			unnamed := make([]string, len(out.UnnamedPanes))
			for j, p := range out.UnnamedPanes {
				unnamed[j] = patrol.Printable(p)
			}
			cols = append(cols, "unnamed="+strings.Join(unnamed, ","))
		}
		cols = append(cols, out.Episodes[i].Outcome)
		fmt.Fprintln(w, strings.Join(cols, "\t"))
	}
	for _, key := range out.Closed {
		fmt.Fprintf(w, "closed\t%s\n", patrol.Printable(key))
	}
	if len(out.Findings)+len(out.Closed) == 0 {
		fmt.Fprintln(w, "nothing to report")
	}
	if err := w.Flush(); err != nil {
		return ExitError
	}
	return code
}
