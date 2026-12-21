package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/inboxfeed"
)

const (
	remoteSweepTimeout     = 15 * time.Second
	remoteSweepConcurrency = 6
)

var safeRemoteLabelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

type remoteMachine struct {
	Label   string `json:"label"`
	Target  string `json:"target"`
	Enabled bool   `json:"enabled"`
}

func validSSHTarget(s string) bool {
	if s == "" || strings.HasPrefix(s, "-") {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

func listRemoteMachinesStrict(ctx context.Context, env Env) ([]remoteMachine, error) {
	out, err := env.Runner.Run(ctx, herdr.Binary(env.Getenv), "machine", "list", "--json")
	if err != nil {
		return nil, fmt.Errorf("herdr machine list failed: %w", err)
	}
	var rows []remoteMachine
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("invalid machine list JSON: %w", err)
	}
	seen := map[string]bool{}
	var machines []remoteMachine
	for _, m := range rows {
		if !m.Enabled {
			continue
		}
		label := strings.TrimSpace(m.Label)
		target := strings.TrimSpace(m.Target)
		if target == "" {
			target = label
		}
		if !safeRemoteLabelRe.MatchString(label) {
			fmt.Fprintf(env.Stderr, "herdarchy: skipping unsafe machine label %q\n", label)
			continue
		}
		if !validSSHTarget(target) {
			fmt.Fprintf(env.Stderr, "herdarchy: skipping %q with unsafe ssh target %q\n", label, target)
			continue
		}
		if seen[label] {
			continue
		}
		seen[label] = true
		machines = append(machines, remoteMachine{Label: label, Target: target, Enabled: true})
	}
	return machines, nil
}

func listRemoteMachines(ctx context.Context, env Env) []remoteMachine {
	machines, err := listRemoteMachinesStrict(ctx, env)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy mail sweep --remotes: %v\n", err)
		return nil
	}
	return machines
}

func remoteSweepCommand(every time.Duration, source, display string) string {
	var b strings.Builder
	b.WriteString(remotePathSetup)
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

	workers := min(remoteSweepConcurrency, len(machines))
	sem := make(chan struct{}, workers)
	var wg sync.WaitGroup
	var errMu sync.Mutex
	logf := func(format string, args ...any) {
		errMu.Lock()
		defer errMu.Unlock()
		fmt.Fprintf(env.Stderr, "herdarchy mail sweep --remotes: "+format+"\n", args...)
	}
	for _, m := range machines {
		wg.Add(1)
		sem <- struct{}{}
		go func(m remoteMachine) {
			defer wg.Done()
			defer func() { <-sem }()
			sweepOneRemote(ctx, env, feedsDir, every, m, logf)
		}(m)
	}
	wg.Wait()
}

func sweepOneRemote(ctx context.Context, env Env, feedsDir string, every time.Duration, m remoteMachine, logf func(string, ...any)) {
	source := "herdarchy-mail-" + m.Label
	display := "Herdarchy (" + m.Label + ")"
	if len(display) > 80 {
		display = display[:80]
	}
	remoteCmd := remoteSweepCommand(every, source, display)
	out, err := runRemoteSSH(ctx, env, m.Target, remoteCmd, remoteSweepTimeout)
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
