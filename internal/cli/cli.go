// Package cli parses the herdarchy command line and maps results to exit codes.
package cli

import (
	"context"
	"fmt"
	"io"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

// Exit codes.
const (
	ExitOK = 0
	// ExitError: bad arguments, bad config or an unexpected failure.
	ExitError = 1
	// ExitTempFail: a dependency is unavailable for now; run again later.
	ExitTempFail = 75
)

// Env is everything Run takes from the process.
type Env struct {
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	Runner         command.Runner
	Now            func() time.Time
}

const usage = `Usage: herdarchy <command> [flags]

Hierarchical multi-agent orchestration powered by herdr.

Commands:
  patrol    Check the configured Leads once and notify about what needs attention

Run 'herdarchy <command> --help' for the flags of a command.
`

// Run runs one command and returns its exit code.
// Help output and argument errors write no files.
func Run(ctx context.Context, args []string, env Env) int {
	if len(args) == 0 {
		fmt.Fprint(env.Stderr, usage)
		return ExitError
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(env.Stdout, usage)
		return ExitOK
	case "patrol":
		return runPatrol(ctx, args[1:], env)
	default:
		fmt.Fprintf(env.Stderr, "herdarchy: unknown command %q\n\n%s", args[0], usage)
		return ExitError
	}
}
