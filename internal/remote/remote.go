// Package remote provides shared access to configured remote Herdarchy hosts.
package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

const (
	// PathSetup prepares the remote shell PATH and starts Herdarchy.
	PathSetup = `PATH="${HOME}/.local/share/mise/shims:${HOME}/.local/bin${PATH:+:${PATH}}"; export PATH; exec herdarchy`
	// SweepConcurrency caps concurrent remote operations.
	SweepConcurrency = 2
)

// ErrConfig marks a local configuration error that stopped an SSH call.
var ErrConfig = errors.New("herdarchy config is invalid")

// Machine is an enabled saved SSH machine.
type Machine struct {
	Label   string `json:"label"`
	Target  string `json:"target"`
	Enabled bool   `json:"enabled"`
}

// RunSSH runs remoteCmd on target. The deadline includes the configured SSH
// connect timeout plus commandTimeout, preserving SSH's own connect error.
func RunSSH(ctx context.Context, runner command.Runner, getenv func(string) string, target, remoteCmd string, commandTimeout time.Duration) ([]byte, error) {
	if !validSSHTarget(target) {
		return nil, fmt.Errorf("unsafe ssh target %q", target)
	}
	connect, err := connectTimeout(getenv)
	if err != nil {
		return nil, err
	}
	rctx, cancel := context.WithTimeout(ctx, connect+commandTimeout)
	defer cancel()
	return runner.Run(rctx, "ssh",
		"-o", "BatchMode=yes",
		"-o", fmt.Sprintf("ConnectTimeout=%d", int(connect/time.Second)),
		"-o", "ControlMaster=no",
		"-o", "ControlPath=none",
		"-o", "ControlPersist=no",
		"-o", "ClearAllForwardings=yes",
		"--", target, remoteCmd,
	)
}

func connectTimeout(getenv func(string) string) (time.Duration, error) {
	secs := config.Default().Remote.ConnectTimeoutSeconds
	if dir, err := xdg.ConfigDir(getenv); err == nil {
		cfg, err := config.Load(dir)
		if err != nil {
			return 0, fmt.Errorf("%w: %w", ErrConfig, err)
		}
		secs = cfg.Remote.ConnectTimeoutSeconds
	}
	return time.Duration(secs) * time.Second, nil
}

// ListMachinesStrict returns enabled, safe machine entries in source order.
func ListMachinesStrict(ctx context.Context, runner command.Runner, stderr io.Writer) ([]Machine, error) {
	out, err := runner.Run(ctx, "herdr", "machine", "list", "--json")
	if err != nil {
		return nil, fmt.Errorf("herdr machine list failed: %w", err)
	}
	var rows []Machine
	if err := json.Unmarshal(out, &rows); err != nil {
		return nil, fmt.Errorf("invalid machine list JSON: %w", err)
	}
	seen := map[string]bool{}
	var machines []Machine
	for _, m := range rows {
		if !m.Enabled {
			continue
		}
		label := strings.TrimSpace(m.Label)
		target := strings.TrimSpace(m.Target)
		if target == "" {
			target = label
		}
		if !ValidLabel(label) {
			fmt.Fprintf(stderr, "herdarchy: skipping unsafe machine label %q\n", label)
			continue
		}
		if !validSSHTarget(target) {
			fmt.Fprintf(stderr, "herdarchy: skipping %q with unsafe ssh target %q\n", label, target)
			continue
		}
		if seen[label] {
			continue
		}
		seen[label] = true
		machines = append(machines, Machine{Label: label, Target: target, Enabled: true})
	}
	return machines, nil
}

// ForEachBounded runs fn concurrently for each item, retaining each item's
// original index for deterministic result placement.
func ForEachBounded[T any](items []T, limit int, fn func(index int, item T)) {
	if len(items) == 0 {
		return
	}
	if limit < 1 {
		limit = 1
	}
	if limit > len(items) {
		limit = len(items)
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, item := range items {
		wg.Add(1)
		sem <- struct{}{}
		go func(index int, value T) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(index, value)
		}(i, item)
	}
	wg.Wait()
}

// ValidLabel reports whether s is a safe configured machine label.
func ValidLabel(s string) bool {
	if s == "" || !isAlphaNumeric(s[0]) {
		return false
	}
	if len(s) > 64 {
		return false
	}
	for i := 1; i < len(s); i++ {
		if !isAlphaNumeric(s[i]) && s[i] != '.' && s[i] != '_' && s[i] != '-' {
			return false
		}
	}
	return true
}

func isAlphaNumeric(b byte) bool {
	return b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9'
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
