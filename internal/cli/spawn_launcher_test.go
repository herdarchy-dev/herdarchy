package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func executableLauncherFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent wrapper's bin")
	if err := os.WriteFile(path, []byte("fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func launcherProfileConfig(path string) string {
	return soloConfig + fmt.Sprintf(`
[naming.engines]
"*" = "codex"

[worker]
default_model = "example-model"

[spawn.profiles.example-alt]
kind = "codex"
launcher = %q
pre_command = ["profile-setup", "prepare"]
env = { PROFILE_MODE = "selected" }
extra_args = ["--profile-opt", "two words"]
`, path)
}

func TestWorkerSpawnProfileLauncherArgumentsAndName(t *testing.T) {
	launcher := executableLauncherFixture(t)
	rep := newReplay(t, clock, clock)
	runner := &workerFlowRunner{
		agents:             `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
		agentsAfterPaneRun: `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","agent_status":"working"},{"name":"","agent":"codex","pane_id":"w1:p9","agent_status":"idle"}]}}`,
	}
	configText := launcherProfileConfig(launcher)
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText,
		"worker", "spawn", "worker-codex-launch", "--profile", "example-alt", "--task", "launch", "--engine", "codex", "--timeout", "5s", "--",
		"--model", "example-model", "--user", "hello world")
	if code != ExitOK {
		t.Fatalf("launcher spawn exit=%d, stderr=%s", code, errOut)
	}
	wantCommand := "'" + strings.ReplaceAll(launcher, "'", `'\''`) + "' '--profile-opt' 'two words' '--model' 'example-model' '--user' 'hello world' '--no-daemon'"
	var foundPaneRun, foundRename, foundEnv, foundPreCommand, foundAgentStart bool
	for _, call := range runner.calls {
		switch {
		case slices.Equal(call, []string{"herdr", "pane", "run", "w1:p9", wantCommand}):
			foundPaneRun = true
		case slices.Equal(call, []string{"herdr", "agent", "rename", "w1:p9", "worker-codex-launch"}):
			foundRename = true
		case slices.Contains(call, "PROFILE_MODE=selected"):
			foundEnv = true
		case slices.Equal(call, []string{"profile-setup", "prepare"}):
			foundPreCommand = true
		case slices.Contains(call, "start"):
			if len(call) > 1 && call[0] == "herdr" && call[1] == "agent" {
				foundAgentStart = true
			}
		}
	}
	if !foundPaneRun || !foundRename || !foundEnv || !foundPreCommand || foundAgentStart {
		t.Fatalf("launcher calls pane/rename/env/pre/start=%v/%v/%v/%v/%v; calls=%v", foundPaneRun, foundRename, foundEnv, foundPreCommand, foundAgentStart, runner.calls)
	}
	var active bool
	if err := store.Read(context.Background(), rep.storeRoot(), func(s *store.Snapshot) error {
		role, ok, err := s.Role("worker-codex-launch")
		active = ok && role.State == store.RoleActive
		return err
	}); err != nil || !active {
		t.Fatalf("launcher role active=%v, err=%v", active, err)
	}
}

func TestWorkerSpawnProfileLauncherRejectsMissingBeforeSideEffects(t *testing.T) {
	for _, tc := range []struct {
		name   string
		create func(string) error
	}{
		{name: "missing", create: func(string) error { return nil }},
		{name: "directory", create: func(path string) error { return os.Mkdir(path, 0o700) }},
		{name: "not executable", create: func(path string) error { return os.WriteFile(path, []byte("fixture"), 0o600) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			launcher := filepath.Join(t.TempDir(), "invalid-wrapper")
			if err := tc.create(launcher); err != nil {
				t.Fatal(err)
			}
			rep := newReplay(t, clock, clock)
			runner := &workerFlowRunner{}
			code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", launcherProfileConfig(launcher),
				"worker", "spawn", "worker-codex-launch", "--profile", "example-alt", "--task", "launch", "--engine", "codex")
			if code != ExitRefused || !strings.Contains(errOut, "spawn.profiles.example-alt.launcher") {
				t.Fatalf("invalid launcher exit=%d, stderr=%s", code, errOut)
			}
			if len(runner.calls) != 0 {
				t.Fatalf("invalid launcher caused commands: %v", runner.calls)
			}
		})
	}
}

func TestWorkerSpawnProfileLauncherFailuresCleanUp(t *testing.T) {
	launcher := executableLauncherFixture(t)
	for _, tc := range []struct {
		name       string
		list       string
		failRename bool
	}{
		{name: "wrong kind", list: `{"result":{"agents":[{"name":"","agent":"claude","pane_id":"w1:p9","agent_status":"idle"}]}}`},
		{name: "timeout", list: `{"result":{"agents":[]}}`},
		{name: "rename failure", list: `{"result":{"agents":[{"name":"","agent":"codex","pane_id":"w1:p9","agent_status":"idle"}]}}`, failRename: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldPoll := shellPollInterval
			shellPollInterval = time.Millisecond
			defer func() { shellPollInterval = oldPoll }()
			rep := newReplay(t, clock, clock)
			runner := &workerFlowRunner{
				agents:             `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
				agentsAfterPaneRun: tc.list,
				failAgentRename:    tc.failRename,
			}
			code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", launcherProfileConfig(launcher),
				"worker", "spawn", "worker-codex-launch", "--profile", "example-alt", "--task", "launch", "--engine", "codex", "--timeout", "5s")
			if code != ExitTempFail {
				t.Fatalf("launcher failure exit=%d, stderr=%s", code, errOut)
			}
			closed := slices.ContainsFunc(runner.calls, func(call []string) bool {
				return len(call) == 4 && call[0] == "herdr" && call[1] == "tab" && call[2] == "close"
			})
			if !closed {
				t.Fatalf("launcher failure did not close its tab: %v", runner.calls)
			}
			var found bool
			if err := store.Read(context.Background(), rep.storeRoot(), func(s *store.Snapshot) error {
				_, ok, err := s.Role("worker-codex-launch")
				found = ok
				return err
			}); err != nil || found {
				t.Fatalf("failed launch left a role, found=%v err=%v", found, err)
			}
		})
	}
}

func TestHandoffSpawnProfileLauncherStagesAndCleansUp(t *testing.T) {
	launcher := executableLauncherFixture(t)
	configText := soloConfig + fmt.Sprintf(`
[worker]
default_model = "example-model"

[spawn]
meta_allowed_kinds = ["agy", "claude", "codex"]

[spawn.tier_args.meta]
codex = ["--tier-opt", "tier value"]

[spawn.profiles.example-alt]
kind = "codex"
launcher = %q
pre_command = ["profile-setup", "prepare"]
unset_env = ["TEST_LAUNCHER"]
env = { PROFILE_MODE = "selected" }
extra_args = ["--profile-opt", "profile value"]
`, launcher)
	runner := &workerFlowRunner{}
	h, id := spawnFixture(t, runner, "w1", "w1", "w1:p1")
	h.config(configText)
	runner.agentsAfterPaneRun = `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","workspace_id":"w1","agent_status":"working"},{"name":"","agent":"codex","pane_id":"w1:p9","agent_status":"idle"}]}}`
	if code := h.run("handoff", "spawn", "--id", id, "--profile", "example-alt", "--timeout", "5s", "--", "--model", "example-model", "--caller-opt", "caller value"); code != ExitOK {
		t.Fatalf("handoff launcher spawn exit=%d, stderr=%s", code, h.stderr.String())
	}
	wantCommand := "'" + strings.ReplaceAll(launcher, "'", `'\''`) + "' '--profile-opt' 'profile value' '--tier-opt' 'tier value' '--model' 'example-model' '--caller-opt' 'caller value' '--no-daemon'"
	var foundPaneRun, foundRename, foundClear, foundEnv, foundPreCommand bool
	for _, call := range runner.calls {
		switch {
		case slices.Equal(call, []string{"herdr", "pane", "run", "w1:p9", wantCommand}):
			foundPaneRun = true
		case slices.Equal(call, []string{"herdr", "agent", "rename", "w1:p9", uniqueHandoffAgentName(id, nil)}):
			foundRename = true
		case slices.Equal(call, []string{"herdr", "agent", "rename", "w1:p9", "--clear"}):
			foundClear = true
		case slices.Contains(call, "PROFILE_MODE=selected"):
			foundEnv = true
		case slices.Equal(call, []string{"profile-setup", "prepare"}):
			foundPreCommand = true
		}
	}
	paneRuns := slices.DeleteFunc(slices.Clone(runner.calls), func(call []string) bool { return len(call) < 3 || call[1] != "pane" || call[2] != "run" })
	if len(paneRuns) != 2 || paneRuns[0][4] != "unset TEST_LAUNCHER || exit 1" {
		t.Fatalf("unset_env did not run before the launcher: %v", paneRuns)
	}
	if !foundPaneRun || !foundRename || !foundClear || !foundEnv || !foundPreCommand || spawnState(t, h, id) != store.HandoffStaged {
		t.Fatalf("launcher handoff pane/rename/clear/env/pre/state=%v/%v/%v/%v/%v/%s; calls=%v", foundPaneRun, foundRename, foundClear, foundEnv, foundPreCommand, spawnState(t, h, id), runner.calls)
	}

	t.Run("rename failure", func(t *testing.T) {
		failedRunner := &workerFlowRunner{
			agentsAfterPaneRun: `{"result":{"agents":[{"name":"","agent":"codex","pane_id":"w1:p9","agent_status":"idle"}]}}`,
			failAgentRename:    true,
		}
		failedHarness, failedID := spawnFixture(t, failedRunner, "w1", "w1", "w1:p1")
		failedHarness.config(configText)
		if code := failedHarness.run("handoff", "spawn", "--id", failedID, "--profile", "example-alt", "--timeout", "5s"); code != ExitTempFail {
			t.Fatalf("failed launcher handoff exit=%d, stderr=%s", code, failedHarness.stderr.String())
		}
		closed := slices.ContainsFunc(failedRunner.calls, func(call []string) bool {
			return len(call) == 4 && call[0] == "herdr" && call[1] == "tab" && call[2] == "close"
		})
		if !closed || spawnState(t, failedHarness, failedID) != store.HandoffPreparing {
			t.Fatalf("failed handoff cleanup=%v state=%s calls=%v", closed, spawnState(t, failedHarness, failedID), failedRunner.calls)
		}
	})
}
