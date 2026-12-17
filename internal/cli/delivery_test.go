package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

// herdrFake answers herdr calls through the harness's fake and runs every
// other program for real.
type herdrFake struct {
	h    *harness
	real command.Runner
}

func (r herdrFake) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "herdr" {
		return r.h.runner.Run(ctx, name, args...)
	}
	return r.real.Run(ctx, name, args...)
}

// Text output escapes control characters in values from herdr, so a due token
// cannot add lines or send escape sequences to the terminal.
func TestPatrolTextEscapesControlCharacters(t *testing.T) {
	h := newHarness(t)
	h.config("[patrol]\nleads = [\"lead-a\"]\n")
	h.answer(`{"result":{"type":"agent_list","agents":[
 {"name":"lead-a","pane_id":"w1:p1\u001b[2J","tab_id":"w1:t1","agent_status":"idle",
  "tokens":{"due":"soon\nclosed\tforged\u001b]0;title\u0007"}}]}}`, nil)
	if code := h.run("patrol", "--dry-run"); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	want := `invalid_due  lead-a  "w1:p1\x1b[2J"  idle  due="soon\nclosed\tforged\x1b]0;title\a"  would_notify` + "\n"
	if h.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", h.stdout.String(), want)
	}
}

// A queue command that exits 0 but leaves a child holding its output open has
// delivered the notification: the next pass must not send it again.
func TestPatrolQueueCommandLeavingAChildDeliversOnce(t *testing.T) {
	h := newHarness(t)
	dir := t.TempDir()
	log := filepath.Join(dir, "deliveries")
	queue := filepath.Join(dir, "queue")
	script := "#!/bin/sh\necho \"$*\" >> '" + log + "'\nsleep 5 &\nexit 0\n"
	if err := os.WriteFile(queue, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	h.config("[patrol]\nleads = [\"lead-a\"]\nconfirm_passes = 1\n\n[notify]\nqueue_command = \"" + queue + "\"\n")
	env := map[string]string{"XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome, "HOME": "/nonexistent"}
	for pass := 1; pass <= 2; pass++ {
		h.stdout.Reset()
		h.stderr.Reset()
		code := Run(context.Background(), []string{"patrol"}, Env{
			Stdout: &h.stdout,
			Stderr: &h.stderr,
			Getenv: func(k string) string { return env[k] },
			Runner: herdrFake{h: h, real: command.Exec{Timeout: 10 * time.Second}},
			Now:    func() time.Time { return clock },
		})
		if code != ExitOK {
			t.Fatalf("pass %d: exit = %d, stderr %q", pass, code, h.stderr.String())
		}
	}
	data, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(data), "\n"); lines != 1 {
		t.Fatalf("the queue command ran %d times, want once:\n%s", lines, data)
	}
	if !strings.Contains(h.stdout.String(), "notified_before") {
		t.Fatalf("second pass output = %q, want the episode notified before", h.stdout.String())
	}
}
