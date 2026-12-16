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
