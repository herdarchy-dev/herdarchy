package cli

import (
	"fmt"
	"time"

	"github.com/spf13/cobra"
)

const patrolLong = `Check local (and enabled remote) herdr hosts once and write all open
findings as persistent rows to the herdarchy-patrol Inbox feed
($HOME/.local/state/inbox/feeds/herdarchy-patrol.json).

Findings stay visible in Inbox until cleared on a subsequent pass and also
wake meta once per episode unless --notify-meta=false is passed.

Exit status: 0 done, 1 error (or any finding/host error with --check-clean), 75 local herdr unavailable (with --local-snapshot).`

func newPatrolCmd(env Env) *cobra.Command {
	var dryRun, asJSON, remotes, localOnly, localSnapshot, checkClean bool
	notifyMeta := true
	var every time.Duration
	cmd := &cobra.Command{
		Use:   "patrol",
		Short: "Check local and remote herdr hosts and refresh the herdarchy-patrol Inbox feed",
		Long:  patrolLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if localSnapshot {
				return done(runPatrolLocalSnapshot(cmd.Context(), env))
			}
			includeRemotes := remotes && !localOnly
			return done(runPatrolRemotes(cmd.Context(), env, every, dryRun, asJSON, notifyMeta, includeRemotes, checkClean))
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false,
		"inspect hosts and print findings without writing the Inbox feed or notifying meta")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print the result as JSON")
	cmd.Flags().BoolVar(&remotes, "remotes", true,
		"also inspect enabled remote herdr hosts over SSH (default true)")
	cmd.Flags().BoolVar(&localOnly, "local-only", false,
		"inspect only the local host without SSHing to remote machines")
	cmd.Flags().BoolVar(&notifyMeta, "notify-meta", true,
		"file one waking note to meta per active patrol episode")
	cmd.Flags().DurationVar(&every, "every", 0,
		"expected interval between passes; declares feed liveness (2x interval)")
	cmd.Flags().BoolVar(&checkClean, "check-clean", false,
		"inspect local and remote hosts, print per-host finding counts, and exit non-zero if any finding exists")
	cmd.Flags().BoolVar(&localSnapshot, "local-snapshot", false,
		"print a JSON health snapshot of the local host for remote patrol aggregation")
	cmd.MarkFlagsMutuallyExclusive("remotes", "local-snapshot")
	cmd.MarkFlagsMutuallyExclusive("local-only", "local-snapshot")
	cmd.MarkFlagsMutuallyExclusive("check-clean", "local-snapshot")
	return cmd
}

func fail(env Env, code int, err error) int {
	fmt.Fprintf(env.Stderr, "herdarchy patrol: %v\n", err)
	return code
}
