package cli

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

const spawnLaunchConfig = soloConfig + `
[naming.engines]
"example-model" = "example"

[worker]
default_model = "example-model"

[spawn.agy]
pre_command = ["/path/to/launcher", "--ensure-only"]
env = { EXAMPLE_B = "2", EXAMPLE_A = "1" }
extra_args = ["--settings", "/path/to/settings.json"]

[spawn.claude]
extra_args = ["--remote-control"]
`

// spawnLaunchHarness answers herdr as a live meta in w1, with the
// pre_command failing when failPre is set.
func spawnLaunchHarness(t *testing.T, config string, failPre *bool) *harness {
	h := newHarness(t)
	h.env = map[string]string{"HERDR_PANE_ID": "w1:p1"}
	h.config(config)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "/path/to/launcher" {
			if *failPre {
				return nil, errors.New("relay not ready")
			}
			return nil, nil
		}
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected command: " + name)
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`), nil
		case "tab create":
			if slices.Contains(args, "w99") {
				return []byte(`{"result":{"tab":{"tab_id":"w99:t2"},"root_pane":{"pane_id":"w99:p2","tab_id":"w99:t2","workspace_id":"w99"}}}`), nil
			}
			return []byte(`{"result":{"tab":{"tab_id":"w1:t2"},"root_pane":{"pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1"}}}`), nil
		case "worktree create":
			return []byte(`{"result":{"workspace":{"workspace_id":"w99","worktree":{"checkout_path":"/wt/x","repo_root":"/repo"}},"tab":{"tab_id":"w99:t1"},"root_pane":{"pane_id":"w99:p1","tab_id":"w99:t1","workspace_id":"w99"}}}`), nil
		case "pane process-info":
			return []byte(`{"result":{"process_info":{"pane_id":"x","shell_pid":100,"foreground_process_group_id":100,"foreground_processes":[{"pid":100,"name":"zsh"}]},"type":"pane_process_info"}}`), nil
		case "pane read":
			return []byte("› Ask Codex to do anything\n"), nil
		case "agent start", "pane run", "tab close", "worktree remove":
			return []byte(`{"result":{"type":"ok"}}`), nil
		}
		return nil, errors.New("unexpected herdr command: " + strings.Join(args, " "))
	}
	return h
}

func TestWorkerSpawnAppliesKindLaunchSettings(t *testing.T) {
	failPre := false
	h := spawnLaunchHarness(t, spawnLaunchConfig, &failPre)

	// agy: pre_command first, then the tab with env, then the agent with
	// extra_args before AGENT_ARGS and the policy default after them.
	code, doc := spawnResult(h, "worker-example-agy", "--kind", "agy", "--task", "agy", "--", "--verbose")
	if code != ExitOK {
		t.Fatalf("agy spawn: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	var order []string
	for _, c := range h.commands() {
		switch {
		case strings.HasPrefix(c, "/path/to/launcher"), strings.HasPrefix(c, "herdr tab create"), strings.HasPrefix(c, "herdr agent start"):
			order = append(order, c)
		}
	}
	want := []string{
		"/path/to/launcher --ensure-only",
		"herdr tab create --no-focus --workspace w1 --cwd /work --label worker-example-agy --env EXAMPLE_A=1 --env EXAMPLE_B=2",
		"herdr agent start worker-example-agy --kind agy --pane w1:p2 --timeout 60000 -- --settings /path/to/settings.json --verbose --model example-model",
	}
	if !slices.Equal(order, want) {
		t.Fatalf("calls =\n%s\nwant\n%s", strings.Join(order, "\n"), strings.Join(want, "\n"))
	}

	// A failing pre_command creates no pane and exits 75.
	failPre = true
	mark := len(h.commands())
	code, doc = spawnResult(h, "worker-example-agy2", "--kind", "agy", "--task", "agy2")
	assertError(t, code, doc, ExitTempFail, "spawn_pre_command_failed")
	for _, c := range h.commands()[mark:] {
		if strings.HasPrefix(c, "herdr tab") || strings.HasPrefix(c, "herdr worktree") || strings.HasPrefix(c, "herdr agent start") {
			t.Fatalf("ran %q after the pre_command failed", c)
		}
	}
	failPre = false

	// claude: --remote-control is followed by a flag, never a value it
	// could take; a leading AGENT_ARGS value is refused.
	code, doc = spawnResult(h, "worker-example-claude", "--kind", "claude", "--task", "claude", "--", "--name", "x")
	if code != ExitOK {
		t.Fatalf("claude spawn: exit=%d doc=%v", code, doc)
	}
	if got := lastAgentStart(h); !strings.HasSuffix(got, "-- --remote-control --name x --model example-model") {
		t.Fatalf("claude agent start = %q", got)
	}
	code, doc = spawnResult(h, "worker-example-claude2", "--kind", "claude", "--task", "claude2", "--", "hello")
	assertError(t, code, doc, ExitError, "invalid_invocation")

	// No [spawn.codex]: no pre_command, no env, args unchanged.
	mark = len(h.commands())
	if code, doc = spawnResult(h, "worker-example-codex", "--kind", "codex", "--task", "codex"); code != ExitOK {
		t.Fatalf("codex spawn: exit=%d doc=%v", code, doc)
	}
	for _, c := range h.commands()[mark:] {
		if strings.Contains(c, "--env") || strings.HasPrefix(c, "/path/to/launcher") {
			t.Fatalf("codex spawn ran %q", c)
		}
	}
	if got := lastAgentStart(h); !strings.HasSuffix(got, "--timeout 60000 -- --model example-model --no-daemon") {
		t.Fatalf("codex agent start = %q", got)
	}
	for _, args := range [][]string{
		{"worker-example-bad", "--kind", "agy", "--workflow", "unknown"},
		{"worker-example-bad", "--kind", "agy", "--max-rework", "1"},
		{"worker-example-bad", "--kind", "agy", "--workflow", "impl-review", "--max-rework", "-1"},
	} {
		code, doc := spawnResult(h, args...)
		assertError(t, code, doc, ExitError, "invalid_invocation")
	}
	persist := func(name, workflow, limit, want string) {
		args := []string{name, "--kind", "agy", "--task", strings.TrimPrefix(name, "worker-example-"), "--workflow", workflow}
		if limit != "" {
			args = append(args, "--max-rework", limit)
		}
		if code, doc := spawnResult(h, args...); code != ExitOK || doc["outcome"] != "ok" {
			t.Fatalf("spawn %s: exit=%d doc=%v", name, code, doc)
		}
		got := storetest.Rows(t, h.storeRoot(), "SELECT workflow||'|'||max_rework FROM roles WHERE role='"+name+"'")
		if len(got) != 1 || got[0] != want {
			t.Fatalf("%s stored workflow = %v, want %s", name, got, want)
		}
	}
	persist("worker-example-workflow", "impl-review", "", "impl-review|3")
	persist("worker-example-prflow", "impl-review-pr", "7", "impl-review-pr|7")
}

func TestCodexWorkerSpawnDaemonArgumentOverrides(t *testing.T) {
	for _, tc := range []struct {
		name         string
		args         []string
		wantNoDaemon int
	}{
		{name: "default", wantNoDaemon: 1},
		{name: "no-daemon", args: []string{"--no-daemon"}, wantNoDaemon: 1},
		{name: "remote", args: []string{"--remote"}},
		{name: "remote-value", args: []string{"--remote=server"}},
		{name: "enable", args: []string{"--enable", "daemon_auto_start"}},
		{name: "enable-equals", args: []string{"--enable=daemon_auto_start"}},
		{name: "config", args: []string{"-c", "features.daemon_auto_start=true"}},
		{name: "long-config", args: []string{"--config", "features.daemon_auto_start=true"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failPre := false
			h := spawnLaunchHarness(t, spawnLaunchConfig, &failPre)
			args := []string{"--kind", "codex", "--task", "codex", "--allow-policy-override"}
			if len(tc.args) > 0 {
				args = append(args, append([]string{"--"}, tc.args...)...)
			}
			code, doc := spawnResult(h, args...)
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("spawn: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
			}
			got := strings.Count(lastAgentStart(h), "--no-daemon")
			if got != tc.wantNoDaemon {
				t.Fatalf("--no-daemon count=%d, want %d: %q", got, tc.wantNoDaemon, lastAgentStart(h))
			}
		})
	}
}

// The worktree workspace takes no env, so the agent runs in a new tab of
// that workspace that has it, and the first tab is closed.
func TestWorkerSpawnImplementationGetsKindEnv(t *testing.T) {
	failPre := false
	h := spawnLaunchHarness(t, spawnLaunchConfig, &failPre)
	code, doc := spawnResult(h, "worker-example-impl", "--kind", "agy", "--task", "impl", "--implementation", "--repo", "/repo", "--branch", "feat/x")
	if code != ExitOK {
		t.Fatalf("spawn: exit=%d doc=%v", code, doc)
	}
	cmds := h.commands()
	for _, want := range []string{
		"herdr tab create --no-focus --workspace w99 --cwd /wt/x --label worker-example-impl --env EXAMPLE_A=1 --env EXAMPLE_B=2",
		"herdr tab close w99:t1",
	} {
		if !slices.Contains(cmds, want) {
			t.Fatalf("missing %q in %v", want, cmds)
		}
	}
	if got := lastAgentStart(h); !strings.Contains(got, "--pane w99:p2 ") {
		t.Fatalf("agent start = %q, want pane w99:p2", got)
	}
}

// extra_args pass the same [worker] policy checks as AGENT_ARGS.
func TestWorkerSpawnPolicyChecksKindExtraArgs(t *testing.T) {
	failPre := false
	h := spawnLaunchHarness(t, soloConfig+`
[worker]
default_model = "example-model"

[spawn.agy]
pre_command = ["/path/to/launcher"]
extra_args = ["--model", "other-model"]
`, &failPre)
	code, doc := spawnResult(h, "w-agy", "--kind", "agy")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	if cmds := h.commands(); slices.ContainsFunc(cmds, func(c string) bool {
		return strings.HasPrefix(c, "/path/to/launcher") || strings.HasPrefix(c, "herdr tab")
	}) {
		t.Fatalf("ran %v after the policy refusal", cmds)
	}
}

// spawnResult runs worker spawn with --json ahead of any AGENT_ARGS.
func spawnResult(h *harness, args ...string) (int, map[string]any) {
	h.t.Helper()
	code := h.run(append([]string{"worker", "spawn", "--json"}, args...)...)
	var doc map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		h.t.Fatalf("%v: stdout is not JSON: %v\n%s", args, err, h.stdout.String())
	}
	return code, doc
}

func lastAgentStart(h *harness) string {
	cmds := h.commands()
	for i := len(cmds) - 1; i >= 0; i-- {
		if strings.HasPrefix(cmds[i], "herdr agent start") {
			return cmds[i]
		}
	}
	return ""
}

func TestWorkerSpawnProfileUnsetsEnvBeforeAgentStart(t *testing.T) {
	impl := []string{"--implementation", "--repo", "/repo", "--branch", "feat/x"}
	for _, tc := range []struct {
		name, settings, pane string
		args                 []string
		wantUnset            bool
	}{
		{"tab", `unset_env = ["TEST_LAUNCHER", "EXAMPLE_PROXY_URL"]`, "w1:p2", nil, true},
		{"implementation", `unset_env = ["TEST_LAUNCHER", "EXAMPLE_PROXY_URL"]`, "w99:p1", impl, true},
		{"implementation with env", "env = { EXAMPLE_A = \"1\" }\nunset_env = [\"TEST_LAUNCHER\", \"EXAMPLE_PROXY_URL\"]", "w99:p2", impl, true},
		{"tab without unset", `unset_env = []`, "w1:p2", nil, false},
		{"implementation without unset", ``, "w99:p1", impl, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			failPre := false
			h := spawnLaunchHarness(t, soloConfig+"\n[naming.engines]\n\"*\" = \"agy\"\n[spawn.profiles.example-alt]\nkind = \"agy\"\n"+tc.settings+"\n", &failPre)
			args := append([]string{"worker-agy-unset", "--profile", "example-alt", "--task", "unset", "--engine", "agy"}, tc.args...)
			if code, doc := spawnResult(h, args...); code != ExitOK {
				t.Fatalf("spawn: exit=%d doc=%v", code, doc)
			}
			var got []string
			for _, c := range h.commands() {
				if strings.HasPrefix(c, "herdr pane run") || strings.HasPrefix(c, "herdr agent start") {
					got = append(got, c)
				}
			}
			want := []string{"herdr agent start worker-agy-unset --kind agy --pane " + tc.pane + " --timeout 60000"}
			if tc.wantUnset {
				want = append([]string{"herdr pane run " + tc.pane + " unset TEST_LAUNCHER EXAMPLE_PROXY_URL || exit 1"}, want...)
			}
			if !slices.Equal(got, want) {
				t.Fatalf("calls = %q, want %q", got, want)
			}
		})
	}
}

func TestUnsetEnvCommandRemovesInheritedVariables(t *testing.T) {
	cmd := exec.Command("sh", "-c", unsetEnvCommand([]string{"TEST_LAUNCHER", "TEST_ABSENT"})+"; env")
	cmd.Env = append(os.Environ(), "TEST_LAUNCHER=inherited", "TEST_KEPT=kept")
	out, err := cmd.Output()
	if err != nil || strings.Contains(string(out), "TEST_LAUNCHER=") || !strings.Contains(string(out), "TEST_KEPT=kept") {
		t.Fatalf("unset failed: err=%v", err)
	}
}
