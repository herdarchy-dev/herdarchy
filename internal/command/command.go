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
// A non-zero exit, a start failure or an expired deadline is an error.
type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

// Exec runs programs with os/exec. Each call is limited to Timeout.
type Exec struct {
	Timeout time.Duration
}

// maxStderr bounds the standard error kept in an error message.
const maxStderr = 512

// Run starts name with args, waits for it, and returns its standard output.
// The process is killed when the timeout or ctx expires.
func (e Exec) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if e.Timeout > 0 {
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
	if err == nil {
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
		if msg != "" {
			return nil, fmt.Errorf("%s: exit status %d: %s", name, exitErr.ExitCode(), msg)
		}
		return nil, fmt.Errorf("%s: exit status %d", name, exitErr.ExitCode())
	}
	return nil, fmt.Errorf("%s: %w", name, err)
}
