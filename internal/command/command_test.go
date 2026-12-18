package command

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestExecReturnsStdout(t *testing.T) {
	out, err := Exec{Timeout: 5 * time.Second}.Run(context.Background(), "sh", "-c", "printf hello")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if string(out) != "hello" {
		t.Fatalf("stdout = %q, want %q", out, "hello")
	}
}

func TestExecReportsExitStatusAndStderr(t *testing.T) {
	_, err := Exec{Timeout: 5 * time.Second}.Run(context.Background(), "sh", "-c", "echo broken >&2; exit 3")
	if err == nil {
		t.Fatal("Run succeeded, want an error")
	}
	if !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("error = %q, want exit status 3 and stderr text", err)
	}
}

func TestExecQuotesStderr(t *testing.T) {
	_, err := Exec{Timeout: 5 * time.Second}.Run(context.Background(), "sh", "-c", `printf 'bad\033[2J\nnext' >&2; exit 1`)
	if err == nil || strings.ContainsAny(err.Error(), "\x1b\n") || !strings.Contains(err.Error(), `"bad\x1b[2J\nnext"`) {
		t.Fatalf("error = %q, want the stderr text quoted with its control characters escaped", err)
	}
}

// os/exec returns ErrWaitDelay when the program exits with status 0 but a
// child it left behind keeps the output pipe open past WaitDelay.
func TestExecSucceedsWhenAChildKeepsOutputOpen(t *testing.T) {
	start := time.Now()
	out, err := Exec{Timeout: 10 * time.Second}.Run(context.Background(), "sh", "-c", "printf sent; sleep 5 &")
	if err != nil {
		t.Fatalf("Run: %v, want success", err)
	}
	if string(out) != "sent" {
		t.Fatalf("stdout = %q, want %q", out, "sent")
	}
	if elapsed := time.Since(start); elapsed > 4*time.Second {
		t.Fatalf("Run returned after %v, want it to stop waiting for the child", elapsed)
	}
}

func TestExecFailsWhenAProgramLeavingAChildFails(t *testing.T) {
	_, err := Exec{Timeout: 10 * time.Second}.Run(context.Background(), "sh", "-c", "sleep 5 & exit 3")
	if err == nil || !strings.Contains(err.Error(), "exit status 3") {
		t.Fatalf("error = %v, want exit status 3", err)
	}
}

func TestExecKillsOnTimeout(t *testing.T) {
	start := time.Now()
	_, err := Exec{Timeout: 100 * time.Millisecond}.Run(context.Background(), "sleep", "10")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("Run returned after %v, want the process killed at the timeout", elapsed)
	}
}

func TestExecReportsMissingProgram(t *testing.T) {
	_, err := Exec{Timeout: time.Second}.Run(context.Background(), "herdarchy-test-no-such-program")
	if err == nil {
		t.Fatal("Run succeeded, want an error")
	}
}

func TestExecPreservesStdoutOnNonZeroExit(t *testing.T) {
	out, err := Exec{Timeout: 5 * time.Second}.Run(context.Background(), "sh", "-c", "printf partial-out; echo warn >&2; exit 75")
	var ee *ExitError
	if !errors.As(err, &ee) || ee.Code != 75 || ee.Stderr != "warn" {
		t.Fatalf("err = %v, want ExitError{Code:75, Stderr:warn}", err)
	}
	if string(out) != "partial-out" {
		t.Fatalf("stdout = %q, want partial-out", string(out))
	}
}
