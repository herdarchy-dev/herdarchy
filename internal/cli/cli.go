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
	"github.com/herdarchy-dev/herdarchy/internal/review"
)

// Exit codes.
const (
	ExitOK = 0
	// ExitError: bad arguments, bad config or state, or a failed write of the output.
	ExitError = 1
	// ExitTempFail: a dependency is unavailable for now; run again later.
	ExitTempFail = 75
	// ExitWaitRestart: a mail waiter must restart after its executable or store schema changes.
	ExitWaitRestart = 76
)

// Env is everything Run takes from the process.
type Env struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
	Getenv         func(string) string
	Runner         command.Runner
	Now            func() time.Time
	reviewRun      func(context.Context, review.RunOptions) (review.DriverResult, error)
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
	// Cobra reads os.Args when the arguments are nil; Run takes only args.
	if args == nil {
		args = []string{}
	}
	stdout := &trackingWriter{w: env.Stdout}
	env.Stdout = stdout
	return execute(ctx, newRoot(env), args, env, stdout)
}

// NewRootCmd returns the CLI command tree for documentation and tooling.
func NewRootCmd() *cobra.Command { return newRoot(Env{}) }

// IsInternalCommand reports whether cmd or any of its ancestors is internal.
func IsInternalCommand(cmd *cobra.Command) bool {
	for current := cmd; current != nil; current = current.Parent() {
		if current.Hidden || current.Annotations[internalCommandAnnotation] == "true" {
			return true
		}
	}
	return false
}

// execute runs root with args. env.Stdout must be stdout.
func execute(ctx context.Context, root *cobra.Command, args []string, env Env, stdout *trackingWriter) int {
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
		code = invalidInvocation(env, cmd, err)
	}
	if stdout.err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy: write output: %v\n", stdout.err)
		return ExitError
	}
	return code
}

// invalidInvocation reports an invocation that Cobra could not parse: on
// stderr, and also as a JSON result when --json was parsed for a command
// that writes one.
func invalidInvocation(env Env, cmd *cobra.Command, err error) int {
	next := fmt.Sprintf("Run '%s --help' for usage.", cmd.CommandPath())
	fmt.Fprintf(env.Stderr, "herdarchy: %v\n%s\n", err, next)
	if asJSON, _ := cmd.Flags().GetBool("json"); cmd.Annotations[resultAnnotation] == "" || !asJSON {
		return ExitError
	}
	return writeResult(env, Result{
		Command: commandName(cmd),
		Outcome: OutcomeError,
		Error: &ErrorInfo{
			Code:       "invalid_invocation",
			Message:    err.Error(),
			Scope:      "invocation",
			NextAction: next,
		},
	}, ExitError)
}

// newParent returns a command that only groups subcommands. Run alone, it
// prints its help. Cobra checks Args only for a command that runs, so the
// RunE is what makes an unknown subcommand or an extra argument an error.
func newParent(use, short string, subcommands ...*cobra.Command) *cobra.Command {
	cmd := &cobra.Command{
		Use:   use,
		Short: short,
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(subcommands...)
	return cmd
}

const internalCommandAnnotation = "herdarchy.internal"

func markInternal(cmd *cobra.Command) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[internalCommandAnnotation] = "true"
	return cmd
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
	root.AddCommand(
		newPatrolCmd(env),
		newStoreCmd(env),
		newStatusCmd(env),
		newTabCmd(env),
		newTreeCmd(env),
		newMailCmd(env),
		newServiceCmd(env),
		newWorkerCmd(env),
		newWorkspaceCmd(env),
		newCleanupCmd(env),
		newHandoffCmd(env),
		newEvidenceCmd(env),
		newDecisionCmd(env),
		newDepCmd(env),
		newPolicyCmd(env),
		newReviewCmd(env),
		newGateCmd(env),
		newRoleCmd(env),
	)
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
