// Package command runs external programs with a deadline.
package command

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Runner runs a program and returns its standard output.
// A non-zero exit, a start failure or an expired deadline is an error. A
// program that exits with status 0 succeeds, even if a child it started still
// holds its output open.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Exec runs programs with os/exec. Each call is limited to Timeout.
type Exec struct {
	Timeout time.Duration
}

// maxStderr bounds the standard error kept in an error message.
const maxStderr = 512

// ExitError reports a non-zero exit status from a subprocess.
type ExitError struct {
	Name   string
	Code   int
	Stderr string
}

func (e *ExitError) Error() string {
	if e.Stderr != "" {
		// Quoted: the program's text may hold control characters.
		return fmt.Sprintf("%s: exit status %d: %q", e.Name, e.Code, e.Stderr)
	}
	return fmt.Sprintf("%s: exit status %d", e.Name, e.Code)
}

// Run starts name with args, waits for it, and returns its standard output.
// The process is killed when the timeout or ctx expires. When the program
// exits with a non-zero status, Run returns stdout alongside an *ExitError.
func (e Exec) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if _, hasDeadline := ctx.Deadline(); !hasDeadline && e.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, e.Timeout)
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	// Stop waiting for output pipes held open by orphaned children.
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	// ErrWaitDelay means the program exited with status 0 and only a child it
	// left behind still held its output open. The program has done its work:
	// treating this as a failure would make patrol send a delivered
	// notification again.
	if err == nil || errors.Is(err, exec.ErrWaitDelay) {
		return stdout.Bytes(), nil
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, fmt.Errorf("%s: %w", name, ctxErr)
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > maxStderr {
			msg = msg[len(msg)-maxStderr:]
		}
		return stdout.Bytes(), &ExitError{Name: name, Code: exitErr.ExitCode(), Stderr: msg}
	}
	return nil, fmt.Errorf("%s: %w", name, err)
}
