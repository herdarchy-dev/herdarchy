package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/inboxfeed"
	"github.com/herdarchy-dev/herdarchy/internal/remote"
)

const (
	remoteSweepTimeout = 15 * time.Second
)

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func listRemoteMachines(ctx context.Context, env Env) []remote.Machine {
	machines, err := remote.ListMachinesStrict(ctx, env.Runner, env.Stderr)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy mail sweep --remotes: %v\n", err)
		return nil
	}
	return machines
}

func remoteSweepCommand(every time.Duration, source, display string) string {
	var b strings.Builder
	b.WriteString(remote.PathSetup)
	b.WriteString(" mail sweep")
	if every > 0 {
		b.WriteString(" --every ")
		b.WriteString(shellQuote(every.String()))
	}
	b.WriteString(" --source ")
	b.WriteString(shellQuote(source))
	b.WriteString(" --display-name ")
	b.WriteString(shellQuote(display))
	b.WriteString(" --print-feed")
	return b.String()
}

func sweepRemotes(ctx context.Context, env Env, every time.Duration) {
	feedsDir, err := inboxfeed.Dir(env.Getenv)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy mail sweep --remotes: %v\n", err)
		return
	}
	machines := listRemoteMachines(ctx, env)
	if len(machines) == 0 {
		return
	}
	// Sync relays FIRST so pending meta-bound messages on remote hosts are pulled
	// and closed via ack-relay before generating the mirrored remote sweep feeds.
	syncRemotesQuiet(ctx, env, machines)

	var errMu sync.Mutex
	logf := func(format string, args ...any) {
		errMu.Lock()
		defer errMu.Unlock()
		fmt.Fprintf(env.Stderr, "herdarchy mail sweep --remotes: "+format+"\n", args...)
	}
	remote.ForEachBounded(machines, remote.SweepConcurrency, func(_ int, m remote.Machine) {
		sweepOneRemote(ctx, env, feedsDir, every, m, logf)
	})
}

func sweepOneRemote(ctx context.Context, env Env, feedsDir string, every time.Duration, m remote.Machine, logf func(string, ...any)) {
	source := "herdarchy-mail-" + m.Label
	display := "Herdarchy (" + m.Label + ")"
	if len(display) > 80 {
		display = display[:80]
	}
	remoteCmd := remoteSweepCommand(every, source, display)
	out, err := remote.RunSSH(ctx, env.Runner, env.Getenv, m.Target, remoteCmd, remoteSweepTimeout)
	if err != nil {
		var exitErr *command.ExitError
		if !errors.As(err, &exitErr) || exitErr.Code != ExitTempFail {
			logf("%s: %v", m.Label, err)
			return
		}
	}
	if err := inboxfeed.WriteSnapshot(feedsDir, source, out); err != nil {
		logf("%s: %v", m.Label, err)
	}
}
