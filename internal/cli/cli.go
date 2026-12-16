// Package cli parses the herdarchy command line and maps results to exit codes.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

// Exit codes.
const (
	ExitOK = 0
	// ExitError: bad arguments, bad config or state, or a failed write of the output.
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

// exitCode is returned by a command that has written its own output and
// diagnostics, to set the exit status.
type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("exit status %d", int(c)) }

// done converts a command's exit status to the error its RunE returns.
func done(code int) error {
	if code == ExitOK {
		return nil
	}
	return exitCode(code)
}

// Run runs one command and returns its exit code. Help, version and invalid
// invocations write no files and run nothing.
func Run(ctx context.Context, args []string, env Env) int {
	stdout := &trackingWriter{w: env.Stdout}
	env.Stdout = stdout
	root := newRoot(env)
	root.SetArgs(args)
	root.SetOut(stdout)
	root.SetErr(env.Stderr)
	cmd, err := root.ExecuteContextC(ctx)
	code := ExitOK
	var ec exitCode
	switch {
	case err == nil:
	case errors.As(err, &ec):
		code = int(ec)
	default:
		// Cobra could not parse the invocation.
		fmt.Fprintf(env.Stderr, "herdarchy: %v\nRun '%s --help' for usage.\n", err, cmd.CommandPath())
		code = ExitError
	}
	if stdout.err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy: write output: %v\n", stdout.err)
		return ExitError
	}
	return code
}

func newRoot(env Env) *cobra.Command {
	root := &cobra.Command{
		Use:           "herdarchy",
		Short:         "Hierarchical multi-agent orchestration powered by herdr",
		Version:       version(),
		SilenceErrors: true,
		SilenceUsage:  true,
	}
	root.CompletionOptions.DisableDefaultCmd = true
	root.AddCommand(newPatrolCmd(env))
	return root
}

// version returns the module version recorded at build time.
func version() string {
	info, ok := debug.ReadBuildInfo()
	if !ok || info.Main.Version == "" {
		return "(devel)"
	}
	return info.Main.Version
}

// trackingWriter keeps the first write error, so that a lost result is
// reported whichever branch wrote it.
type trackingWriter struct {
	w   io.Writer
	err error
}

func (t *trackingWriter) Write(p []byte) (int, error) {
	if t.err != nil {
		return 0, t.err
	}
	n, err := t.w.Write(p)
	if err != nil {
		t.err = err
	}
	return n, err
}
