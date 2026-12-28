package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/review"
)

var clock = time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

const idleLeadList = `{"result":{"type":"agent_list","agents":[
 {"name":"lead-a","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"},
 {"name":null,"pane_id":"w1:p2","tab_id":"w1:t1","agent_status":"idle"}]}}`

// harness runs the CLI with fake commands and temporary XDG directories.
type harness struct {
	t              *testing.T
	configHome     string
	stateHome      string
	runner         *commandtest.Fake
	stdout, stderr bytes.Buffer
	// out replaces stdout as the CLI's standard output when set.
	out io.Writer
	// env adds variables to the CLI's environment.
	env map[string]string
	// ctx is the CLI's context when set.
	ctx context.Context
	// stdin is the CLI's standard input.
	stdin string
	// prompts holds the prompt ID of the turn that runs in each pane, for
	// the mail hooks, and turns counts the turns started.
	prompts map[string]string
	turns   int
	// hookEnv adds variables to the environment of the mail hooks.
	hookEnv map[string]string
	// at is the CLI's clock when set; clock otherwise.
	at        time.Time
	reviewRun func(context.Context, review.RunOptions) (review.DriverResult, error)
}

// harnessRunner gives unconfigured Herdr pane listings an empty fixture. Tests
// that exercise pane metadata can override it with explicit pane data.
type harnessRunner struct {
	delegate interface {
		Run(context.Context, string, ...string) ([]byte, error)
	}
}

func (r harnessRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := r.delegate.Run(ctx, name, args...)
	if err == nil && out == nil && name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "list" {
		return []byte(`{"result":{"panes":[]}}`), nil
	}
	return out, err
}

// now returns the CLI's clock.
func (h *harness) now() time.Time {
	if h.at.IsZero() {
		return clock
	}
	return h.at
}

func newHarness(t *testing.T) *harness {
	// The store commands refuse paths through a symbolic link, and the
	// system temporary directory can sit behind one.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{
		t:          t,
		configHome: filepath.Join(root, "config"),
		stateHome:  filepath.Join(root, "state"),
		runner:     &commandtest.Fake{},
	}
	h.answer(idleLeadList, nil)
	return h
}

// answer makes `herdr agent list` print list, or fail with err.
// Every other command succeeds with no output.
func (h *harness) answer(list string, err error) {
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
			return []byte(list), err
		}
		return nil, nil
	}
}

func (h *harness) config(text string) {
	h.t.Helper()
	dir := filepath.Join(h.configHome, "herdarchy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "private.toml"), []byte(text), 0o600); err != nil {
		h.t.Fatal(err)
	}
}

func (h *harness) run(args ...string) int {
	h.stdout.Reset()
	h.stderr.Reset()
	env := map[string]string{"XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome, "HOME": "/nonexistent"}
	maps.Copy(env, h.env)
	var stdout io.Writer = &h.stdout
	if h.out != nil {
		stdout = h.out
	}
	ctx := h.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	e := Env{
		Stdin:  strings.NewReader(h.stdin),
		Stdout: stdout,
		Stderr: &h.stderr,
		Getenv: func(k string) string { return env[k] },
		Runner: harnessRunner{delegate: h.runner},
		Now:    h.now,
	}
	e.reviewRun = h.reviewRun
	return Run(ctx, args, e)
}

// commands returns the recorded commands as "name arg1 arg2 ...".
func (h *harness) commands() []string {
	var out []string
	for _, c := range h.runner.Calls() {
		out = append(out, strings.Join(append([]string{c.Name}, c.Args...), " "))
	}
	return out
}

func (h *harness) assertNoState() {
	h.t.Helper()
	if _, err := os.Stat(h.stateHome); !errors.Is(err, os.ErrNotExist) {
		h.t.Fatalf("%s exists (err %v), want no state written", h.stateHome, err)
	}
}

// assertNoSideEffects checks that nothing ran and no directory was created.
func (h *harness) assertNoSideEffects() {
	h.t.Helper()
	if calls := h.commands(); len(calls) != 0 {
		h.t.Fatalf("ran %v, want no commands", calls)
	}
	if _, err := os.Stat(h.configHome); !errors.Is(err, os.ErrNotExist) {
		h.t.Fatalf("%s exists (err %v), want nothing created", h.configHome, err)
	}
	h.assertNoState()
}

// Run takes its arguments only from args: nil means no arguments, never the
// process's own command line.
func TestNewRootWithEmptyEnv(t *testing.T) {
	t.Parallel()
	if root := newRoot(Env{}); root == nil {
		t.Fatal("newRoot returned nil")
	}
}

func TestRunWithNilArgsIgnoresOSArgs(t *testing.T) {
	saved := os.Args
	os.Args = []string{"herdarchy", "store", "init", "--target", "solo"}
	defer func() { os.Args = saved }()

	h := newHarness(t)
	h.config(soloConfig)
	if code := Run(context.Background(), nil, Env{
		Stdout: &h.stdout, Stderr: &h.stderr,
		Getenv: func(k string) string {
			return map[string]string{"XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome}[k]
		},
		Runner: h.runner, Now: h.now,
	}); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	h.assertNoState()
}

func TestHelpHasNoSideEffects(t *testing.T) {
	t.Parallel()
	cases := [][]string{
		{},
		{"--help"},
		{"-h"},
		{"help"},
		{"patrol", "--help"},
		{"help", "patrol"},
		{"store"},
		{"store", "--help"},
		{"store", "init", "--help"},
		{"status", "--help"},
		{"mail"},
		{"mail", "--help"},
		{"mail", "send", "--help"},
		{"mail", "close", "--help"},
		{"mail", "sweep", "--help"},
		{"mail", "hook"},
		{"mail", "hook", "--help"},
		{"mail", "hook", "start", "--help"},
		{"mail", "hook", "prompt", "--help"},
		{"mail", "hook", "stop", "--help"},
		{"mail", "hook", "stopfailure", "--help"},
		{"mail", "hook", "interrupt", "--help"},
		{"mail", "hook", "wait", "--help"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			if code := h.run(args...); code != ExitOK {
				t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
			}
			if h.stdout.Len() == 0 || h.stderr.Len() != 0 {
				t.Fatalf("stdout %d bytes, stderr %q", h.stdout.Len(), h.stderr.String())
			}
			h.assertNoSideEffects()
		})
	}
}

func TestVersionHasNoSideEffects(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	if code := h.run("--version"); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	if !strings.HasPrefix(h.stdout.String(), "herdarchy version ") || h.stderr.Len() != 0 {
		t.Fatalf("stdout %q, stderr %q", h.stdout.String(), h.stderr.String())
	}
	h.assertNoSideEffects()
}

func TestHelpWriteFailureFails(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"--help"}, {"--version"}, {"patrol", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.out = failingWriter{}
			if code := h.run(args...); code != ExitError {
				t.Fatalf("exit = %d, want 1 when the output cannot be written", code)
			}
			if !strings.Contains(h.stderr.String(), "output closed") {
				t.Fatalf("stderr = %q, want the write error", h.stderr.String())
			}
			h.assertNoSideEffects()
		})
	}
}

func TestBadArgumentsHaveNoSideEffects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		args []string
		hint string
	}{
		{[]string{"bogus"}, "herdarchy --help"},
		{[]string{"patrol", "--bogus"}, "herdarchy patrol --help"},
		{[]string{"patrol", "extra"}, "herdarchy patrol --help"},
		{[]string{"patrol", "--json=maybe"}, "herdarchy patrol --help"},
		{[]string{"store", "bogus"}, "herdarchy store --help"},
		{[]string{"mail", "bogus"}, "herdarchy mail --help"},
		{[]string{"mail", "hook", "bogus"}, "herdarchy mail hook --help"},
	}
	for _, tc := range cases {
		args, hint := tc.args, tc.hint
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			if code := h.run(args...); code != ExitError {
				t.Fatalf("exit = %d, want 1", code)
			}
			if h.stdout.Len() != 0 || !strings.Contains(h.stderr.String(), "Run '"+hint+"' for usage.") {
				t.Fatalf("stdout %q, stderr %q; want the error and a pointer to %q on stderr only", h.stdout.String(), h.stderr.String(), hint)
			}
			h.assertNoSideEffects()
		})
	}
}

func TestPatrolLocalOnlyDryRunPreviewsWithoutSideEffects(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(`[patrol]
leads = ["lead-a", "lead-b"]
`)
	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, h.stdout.String())
	}
	if !rep.DryRun || len(rep.Hosts) != 1 || len(rep.Issues) != 2 {
		t.Fatalf("unexpected local-only dry-run report: %+v", rep)
	}
	h.assertNoState()
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("output closed") }

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
