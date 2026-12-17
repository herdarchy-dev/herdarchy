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
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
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
	at time.Time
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

func (h *harness) statePath() string {
	return filepath.Join(h.stateHome, "herdarchy", patrol.StateFileName)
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
	return Run(ctx, args, Env{
		Stdin:  strings.NewReader(h.stdin),
		Stdout: stdout,
		Stderr: &h.stderr,
		Getenv: func(k string) string { return env[k] },
		Runner: h.runner,
		Now:    h.now,
	})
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

// assertOnlyLockFile checks that the state directory holds the lock file and
// nothing else: no state file was written.
func (h *harness) assertOnlyLockFile() {
	h.t.Helper()
	entries, err := os.ReadDir(filepath.Dir(h.statePath()))
	if err != nil {
		h.t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != patrol.LockFileName {
		h.t.Fatalf("state directory holds %v, want only %s", entries, patrol.LockFileName)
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

func (h *harness) storedEpisode(key string) patrol.Episode {
	h.t.Helper()
	data, err := os.ReadFile(h.statePath())
	if err != nil {
		h.t.Fatal(err)
	}
	var doc struct{ Episodes []patrol.Episode }
	if err := json.Unmarshal(data, &doc); err != nil {
		h.t.Fatal(err)
	}
	for _, ep := range doc.Episodes {
		if ep.Key == key {
			return ep
		}
	}
	h.t.Fatalf("no episode %q in %s", key, data)
	return patrol.Episode{}
}

// Run takes its arguments only from args: nil means no arguments, never the
// process's own command line.
func TestRunWithNilArgsIgnoresOSArgs(t *testing.T) {
	saved := os.Args
	os.Args = []string{"herdarchy", "store", "init", "--target", "solo"}
	t.Cleanup(func() { os.Args = saved })
	h := newHarness(t)
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), nil, Env{
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(string) string { return "" },
		Runner: h.runner,
		Now:    func() time.Time { return clock },
	})
	if code != ExitOK || !strings.Contains(stdout.String(), "Usage:\n  herdarchy [command]") || stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q; want the root help", code, stdout.String(), stderr.String())
	}
}

func TestHelpHasNoSideEffects(t *testing.T) {
	cases := []struct {
		args  []string
		usage string
	}{
		{nil, "herdarchy [command]"},
		{[]string{"--help"}, "herdarchy [command]"},
		{[]string{"-h"}, "herdarchy [command]"},
		{[]string{"help"}, "herdarchy [command]"},
		{[]string{"patrol", "--help"}, "herdarchy patrol"},
		{[]string{"patrol", "-h"}, "herdarchy patrol"},
		{[]string{"patrol", "--json", "--help"}, "herdarchy patrol"},
		{[]string{"help", "patrol"}, "herdarchy patrol"},
		{[]string{"store"}, "herdarchy store"},
	}
	for _, tc := range cases {
		args, usage := tc.args, tc.usage
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			h := newHarness(t)
			if code := h.run(args...); code != ExitOK {
				t.Fatalf("exit = %d, want 0; stderr %q", code, h.stderr.String())
			}
			if !strings.Contains(h.stdout.String(), "Usage:\n  "+usage) || h.stderr.Len() != 0 {
				t.Fatalf("stdout %q, stderr %q; want the usage of %q on stdout only", h.stdout.String(), h.stderr.String(), usage)
			}
			h.assertNoSideEffects()
		})
	}
}

func TestVersionHasNoSideEffects(t *testing.T) {
	for _, args := range [][]string{{"--version"}, {"-v"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			h := newHarness(t)
			if code := h.run(args...); code != ExitOK {
				t.Fatalf("exit = %d, want 0; stderr %q", code, h.stderr.String())
			}
			if !strings.HasPrefix(h.stdout.String(), "herdarchy version ") || h.stderr.Len() != 0 {
				t.Fatalf("stdout %q, stderr %q; want the version on stdout only", h.stdout.String(), h.stderr.String())
			}
			h.assertNoSideEffects()
		})
	}
}

func TestHelpWriteFailureFails(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"--version"}, {"patrol", "--help"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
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

func TestPatrolDryRunPreviewsWithoutSideEffects(t *testing.T) {
	h := newHarness(t)
	h.config(`[patrol]
leads = ["lead-a", "lead-b"]
`)
	if code := h.run("patrol", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	var got map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, h.stdout.String())
	}
	want := map[string]any{
		"checked_at": "2030-01-01T09:00:00Z",
		"dry_run":    true,
		"findings": []any{
			map[string]any{"kind": "stalled", "lead": "lead-a", "pane_id": "w1:p1", "status": "idle"},
			map[string]any{"kind": "stalled", "lead": "lead-b", "pane_id": "", "status": "missing"},
		},
		"missing_leads": []any{"lead-b"},
		"unnamed_panes": []any{"w1:p2"},
		"episodes": []any{
			map[string]any{
				"key": "local/lead-a/stalled", "kind": "stalled", "lead": "lead-a",
				"first_seen": "2030-01-01T09:00:00Z", "last_checked": "2030-01-01T09:00:00Z",
				"passes": 1, "outcome": "pending",
			},
			map[string]any{
				"key": "local/lead-b/stalled/missing", "kind": "stalled", "lead": "lead-b",
				"first_seen": "2030-01-01T09:00:00Z", "last_checked": "2030-01-01T09:00:00Z",
				"passes": 1, "outcome": "pending",
			},
		},
		"closed": []any{},
	}
	if gotJSON, wantJSON := mustJSON(t, got), mustJSON(t, want); gotJSON != wantJSON {
		t.Fatalf("output = %s\nwant %s", gotJSON, wantJSON)
	}
	if calls := h.commands(); !slices.Equal(calls, []string{"herdr agent list"}) {
		t.Fatalf("ran %v, want only herdr agent list", calls)
	}
	h.assertNoState()
}

func TestPatrolDryRunText(t *testing.T) {
	h := newHarness(t)
	h.config("[patrol]\nleads = [\"lead-a\", \"lead-b\"]\n")
	if code := h.run("patrol", "--dry-run"); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	want := "stalled  lead-a  w1:p1  idle     pending\nstalled  lead-b  -      missing  unnamed=w1:p2  pending\n"
	if h.stdout.String() != want {
		t.Fatalf("stdout = %q, want %q", h.stdout.String(), want)
	}
	h.assertNoState()
}

// A pass with no Leads checks nothing, so it fails: a scheduled job that reads
// no config, such as one with another XDG_CONFIG_HOME, must not report
// success. A preview with no Leads exits 0 for a first run.
func TestPatrolWithoutLeads(t *testing.T) {
	cases := []struct {
		name   string
		config string
		args   []string
		exit   int
	}{
		{"no config", "", []string{"patrol"}, ExitError},
		{"no config json", "", []string{"patrol", "--json"}, ExitError},
		{"empty leads", "[patrol]\nleads = []\n", []string{"patrol"}, ExitError},
		{"no config dry run", "", []string{"patrol", "--dry-run"}, ExitOK},
		{"empty leads dry run", "[patrol]\nleads = []\n", []string{"patrol", "--dry-run", "--json"}, ExitOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			if tc.config != "" {
				h.config(tc.config)
			}
			if code := h.run(tc.args...); code != tc.exit {
				t.Fatalf("exit = %d, want %d", code, tc.exit)
			}
			private := filepath.Join(h.configHome, "herdarchy", "private.toml")
			want := "herdarchy patrol: no Leads to check; list agent names in patrol.leads in " + private +
				", or run patrol with the XDG_CONFIG_HOME that holds it\n"
			if h.stdout.Len() != 0 || h.stderr.String() != want {
				t.Fatalf("stdout %q, stderr %q; want only %q on stderr", h.stdout.String(), h.stderr.String(), want)
			}
			if calls := h.commands(); len(calls) != 0 {
				t.Fatalf("ran %v, want nothing", calls)
			}
			if tc.config == "" {
				h.assertNoSideEffects()
			}
			h.assertNoState()
		})
	}
}

func TestPatrolBadConfig(t *testing.T) {
	h := newHarness(t)
	h.config("[patrol]\nleads = \"lead-a\"\n")
	if code := h.run("patrol"); code != ExitError {
		t.Fatalf("exit = %d, want 1", code)
	}
	if calls := h.commands(); len(calls) != 0 {
		t.Fatalf("ran %v, want nothing", calls)
	}
	h.assertNoState()
}

func TestPatrolHerdrUnavailable(t *testing.T) {
	for _, args := range [][]string{{"patrol"}, {"patrol", "--dry-run"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			h := newHarness(t)
			h.config("[patrol]\nleads = [\"lead-a\"]\nconfirm_passes = 1\n")
			h.answer("", errors.New("exit status 1: server not running"))
			if code := h.run(args...); code != ExitTempFail {
				t.Fatalf("exit = %d, want 75", code)
			}
			if h.stdout.Len() != 0 || !strings.Contains(h.stderr.String(), "server not running") {
				t.Fatalf("stdout %q, stderr %q; want the reason on stderr only", h.stdout.String(), h.stderr.String())
			}
			if len(args) == 1 {
				// A real pass takes the state lock before it reads herdr, so
				// only the lock file may exist; no state is written.
				h.assertOnlyLockFile()
			} else {
				h.assertNoState()
			}
		})
	}
}

func TestPatrolNotifiesThroughHerdr(t *testing.T) {
	h := newHarness(t)
	h.config("[patrol]\nleads = [\"lead-a\"]\nconfirm_passes = 1\n\n[notify]\ntitle = \"example title\"\n")
	for range 2 {
		if code := h.run("patrol"); code != ExitOK {
			t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
		}
	}
	var shows [][]string
	for _, c := range h.runner.Calls() {
		if c.Name == "herdr" && c.Args[0] == "notification" {
			shows = append(shows, c.Args)
		}
	}
	if len(shows) != 1 {
		t.Fatalf("notification calls = %v, want exactly 1 over 2 passes", shows)
	}
	if args := shows[0]; args[2] != "example title" || args[3] != "--body" || !strings.Contains(args[4], "lead-a is stalled") {
		t.Fatalf("notification args = %v", args)
	}
	if want := "stalled  lead-a  w1:p1  idle  notified_before\n"; h.stdout.String() != want {
		t.Fatalf("second pass stdout = %q, want %q", h.stdout.String(), want)
	}
	if ep := h.storedEpisode("local/lead-a/stalled"); ep.Passes != 2 || !ep.NotifiedAt.Equal(clock) {
		t.Fatalf("stored episode = %+v", ep)
	}
}

func TestPatrolNotifiesThroughQueueCommand(t *testing.T) {
	h := newHarness(t)
	h.config("[patrol]\nleads = [\"lead-a\"]\nconfirm_passes = 1\n\n[notify]\nqueue_command = \"/usr/local/bin/example-queue\"\n")
	if code := h.run("patrol", "--json"); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	calls := h.commands()
	if len(calls) != 2 || !strings.HasPrefix(calls[1], "/usr/local/bin/example-queue add --kind stalled --from herdarchy -- lead-a is stalled") {
		t.Fatalf("ran %v, want agent list then the queue command", calls)
	}
	var got struct {
		Episodes []struct {
			Outcome string `json:"outcome"`
		} `json:"episodes"`
		Closed []string `json:"closed"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Episodes) != 1 || got.Episodes[0].Outcome != patrol.Notified || got.Closed == nil {
		t.Fatalf("output = %s, want one notified episode and an empty closed list", h.stdout.String())
	}
}

func TestPatrolDeliveryFailureIsTemporary(t *testing.T) {
	h := newHarness(t)
	h.config("[patrol]\nleads = [\"lead-a\"]\nconfirm_passes = 1\n")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if args[0] == "agent" {
			return []byte(idleLeadList), nil
		}
		return nil, errors.New("exit status 1")
	}
	if code := h.run("patrol"); code != ExitTempFail {
		t.Fatalf("exit = %d, want 75", code)
	}
	if !strings.Contains(h.stdout.String(), "failed") || !strings.Contains(h.stderr.String(), "notification delivery failed") {
		t.Fatalf("stdout %q, stderr %q", h.stdout.String(), h.stderr.String())
	}
	if ep := h.storedEpisode("local/lead-a/stalled"); ep.Passes != 1 || !ep.NotifiedAt.IsZero() {
		t.Fatalf("stored episode = %+v, want it kept unnotified for a retry", ep)
	}
}

func TestPatrolCorruptStateFile(t *testing.T) {
	h := newHarness(t)
	h.config("[patrol]\nleads = [\"lead-a\"]\nconfirm_passes = 1\n")
	if err := os.MkdirAll(filepath.Dir(h.statePath()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(h.statePath(), []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := h.run("patrol"); code != ExitError {
		t.Fatalf("exit = %d, want 1", code)
	}
	if !strings.Contains(h.stderr.String(), "not a valid patrol state file") {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
	// The state file is read under the lock before herdr, so nothing runs.
	if calls := h.commands(); len(calls) != 0 {
		t.Fatalf("ran %v, want nothing", calls)
	}
	if data, _ := os.ReadFile(h.statePath()); string(data) != "not json" {
		t.Fatalf("state file = %q, want it kept", data)
	}
}

// writeState stores episodes as the state file, without a lock file.
func (h *harness) writeState(episodes ...patrol.Episode) []byte {
	h.t.Helper()
	data, err := json.Marshal(map[string]any{"episodes": episodes})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(h.statePath()), 0o700); err != nil {
		h.t.Fatal(err)
	}
	if err := os.WriteFile(h.statePath(), data, 0o600); err != nil {
		h.t.Fatal(err)
	}
	return data
}

// assertStateUntouched checks that the state directory still holds only the
// state file, with the given content: no lock file, no rewrite.
func (h *harness) assertStateUntouched(want []byte) {
	h.t.Helper()
	entries, err := os.ReadDir(filepath.Dir(h.statePath()))
	if err != nil {
		h.t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != patrol.StateFileName {
		h.t.Fatalf("state directory holds %v, want only %s", entries, patrol.StateFileName)
	}
	if got, _ := os.ReadFile(h.statePath()); !bytes.Equal(got, want) {
		h.t.Fatalf("state file = %s, want it unchanged: %s", got, want)
	}
}

func TestPatrolDryRunUsesStoredEpisodes(t *testing.T) {
	earlier := clock.Add(-5 * time.Minute)
	cases := []struct {
		name    string
		stored  patrol.Episode
		outcome string
	}{
		{
			name:    "second pass of an unnotified stall",
			stored:  patrol.Episode{Key: "local/lead-a/stalled", Kind: patrol.Stalled, Lead: "lead-a", FirstSeen: earlier, LastChecked: earlier, Passes: 1},
			outcome: patrol.WouldNotify,
		},
		{
			name:    "stall notified before",
			stored:  patrol.Episode{Key: "local/lead-a/stalled", Kind: patrol.Stalled, Lead: "lead-a", FirstSeen: earlier, LastChecked: earlier, Passes: 2, NotifiedAt: earlier},
			outcome: patrol.NotifiedBefore,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.config("[patrol]\nleads = [\"lead-a\"]\n")
			gone := patrol.Episode{Key: "local/lead-z/stalled", Kind: patrol.Stalled, Lead: "lead-z", FirstSeen: earlier, LastChecked: earlier, Passes: 1}
			stored := h.writeState(tc.stored, gone)

			if code := h.run("patrol", "--dry-run", "--json"); code != ExitOK {
				t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
			}
			var got struct {
				DryRun   bool                   `json:"dry_run"`
				Episodes []patrol.EpisodeReport `json:"episodes"`
				Closed   []string               `json:"closed"`
			}
			if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
				t.Fatalf("stdout is not JSON: %v\n%s", err, h.stdout.String())
			}
			if !got.DryRun || len(got.Episodes) != 1 {
				t.Fatalf("output = %s, want a dry run with one episode", h.stdout.String())
			}
			ep := got.Episodes[0]
			if ep.Outcome != tc.outcome || ep.Passes != tc.stored.Passes+1 || !ep.FirstSeen.Equal(earlier) {
				t.Fatalf("episode = %+v, want outcome %s on top of the stored episode", ep, tc.outcome)
			}
			if !slices.Equal(got.Closed, []string{"local/lead-z/stalled"}) {
				t.Fatalf("closed = %v, want the stored episode that is no longer seen", got.Closed)
			}
			if calls := h.commands(); !slices.Equal(calls, []string{"herdr agent list"}) {
				t.Fatalf("ran %v, want only herdr agent list: no notification", calls)
			}
			h.assertStateUntouched(stored)

			if code := h.run("patrol", "--dry-run"); code != ExitOK {
				t.Fatalf("text exit = %d, stderr %q", code, h.stderr.String())
			}
			want := "stalled  lead-a  w1:p1  idle  " + tc.outcome + "\nclosed   local/lead-z/stalled\n"
			if h.stdout.String() != want {
				t.Fatalf("text stdout = %q, want %q", h.stdout.String(), want)
			}
			h.assertStateUntouched(stored)
		})
	}
}

func TestPatrolDryRunUnreadableStateFails(t *testing.T) {
	for _, args := range [][]string{{"patrol", "--dry-run"}, {"patrol", "--dry-run", "--json"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			h := newHarness(t)
			h.config("[patrol]\nleads = [\"lead-a\"]\n")
			if err := os.MkdirAll(filepath.Dir(h.statePath()), 0o700); err != nil {
				t.Fatal(err)
			}
			corrupt := []byte(`{"episodes": [`)
			if err := os.WriteFile(h.statePath(), corrupt, 0o600); err != nil {
				t.Fatal(err)
			}
			if code := h.run(args...); code != ExitError {
				t.Fatalf("exit = %d, want 1", code)
			}
			if h.stdout.Len() != 0 {
				t.Fatalf("stdout = %q, want no preview without the stored episodes", h.stdout.String())
			}
			if s := h.stderr.String(); !strings.Contains(s, "cannot preview") || !strings.Contains(s, "not a valid patrol state file") {
				t.Fatalf("stderr = %q, want it to say the stored episodes could not be read", s)
			}
			if calls := h.commands(); len(calls) != 0 {
				t.Fatalf("ran %v, want nothing", calls)
			}
			h.assertStateUntouched(corrupt)
		})
	}
}

// failingWriter fails every write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("output closed") }

func TestPatrolOutputFailureTakesPrecedence(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		delivered bool
	}{
		{name: "delivery failed, json", args: []string{"patrol", "--json"}},
		{name: "delivery failed, text", args: []string{"patrol"}},
		{name: "delivered, json", args: []string{"patrol", "--json"}, delivered: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.config("[patrol]\nleads = [\"lead-a\"]\nconfirm_passes = 1\n")
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if args[0] == "agent" {
					return []byte(idleLeadList), nil
				}
				if tc.delivered {
					return nil, nil
				}
				return nil, errors.New("exit status 1")
			}
			h.out = failingWriter{}
			if code := h.run(tc.args...); code != ExitError {
				t.Fatalf("exit = %d, want 1: a lost report outranks exit 75", code)
			}
			if s := h.stderr.String(); !strings.Contains(s, "output closed") {
				t.Fatalf("stderr = %q, want the write error", s)
			}
			if !tc.delivered && !strings.Contains(h.stderr.String(), "notification delivery failed") {
				t.Fatalf("stderr = %q, want the delivery error too", h.stderr.String())
			}
		})
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
