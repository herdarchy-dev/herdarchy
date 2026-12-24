package cli

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
)

const consultShellReady = `{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["-zsh"]}]}}}`

func newTabConsultHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.env = map[string]string{"HOME": h.configHome, "HERDR_WORKSPACE_ID": "w-demo"}
	h.config(`[spawn.codex]
pre_command = ["prepare", "--ensure"]
extra_args = ["--configured", "value"]
env = { CONSULT_ENV = "ready" }

[spawn.agy]
extra_args = ["--safe-mode"]
`)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "prepare" {
			return nil, nil
		}
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-demo","label":"Team"},{"workspace_id":"w-other","label":"Other"}]}}`), nil
		case "tab create":
			return []byte(`{"result":{"tab":{"tab_id":"w-demo:t1","workspace_id":"w-demo"},"root_pane":{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo"}}}`), nil
		case "pane report-metadata", "agent start", "pane run":
			return []byte(`{"result":{"ok":true}}`), nil
		case "pane process-info":
			return []byte(consultShellReady), nil
		default:
			return nil, nil
		}
	}
	return h
}

func assertConsultCall(t *testing.T, calls []commandtest.Call, index int, want ...string) {
	t.Helper()
	if index >= len(calls) {
		t.Fatalf("missing call %d; calls = %+v", index, calls)
	}
	got := append([]string{calls[index].Name}, calls[index].Args...)
	if !slices.Equal(got, want) {
		t.Fatalf("call %d = %v, want %v", index, got, want)
	}
}

func TestTabConsultResolvesWorkspaceByIDAndLabelOrEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name      string
		requested string
		env       string
	}{
		{name: "ID", requested: "w-demo"},
		{name: "label", requested: "Team"},
		{name: "environment label", env: "Team"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTabConsultHarness(t)
			if tc.env != "" {
				h.env["HERDR_WORKSPACE_ID"] = tc.env
			}
			args := []string{"tab", "consult"}
			if tc.requested != "" {
				args = append(args, "--workspace", tc.requested)
			}
			args = append(args, "--cwd", "/workspace/repo", "--kind", "agy", "--json")
			if code := h.run(args...); code != ExitOK {
				t.Fatalf("exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
			}
			calls := h.runner.Calls()
			createAt := -1
			for i, call := range calls {
				if call.Name == "herdr" && len(call.Args) > 1 && call.Args[0] == "tab" && call.Args[1] == "create" {
					createAt = i
					break
				}
			}
			if createAt < 0 {
				t.Fatalf("tab create call missing: %+v", calls)
			}
			assertConsultCall(t, calls, createAt, "herdr", "tab", "create", "--no-focus", "--workspace", "w-demo", "--cwd", "/workspace/repo")
		})
	}
}

func TestTabConsultUsesSpawnSettingsForNewLaunch(t *testing.T) {
	h := newTabConsultHarness(t)
	if code := h.run("tab", "consult", "--workspace", "Team", "--cwd", "/workspace/repo", "--kind", "codex", "--label", "consultation", "--json", "--", "--user-flag", "hello world"); code != ExitOK {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	calls := h.runner.Calls()
	assertConsultCall(t, calls, 0, "herdr", "workspace", "list")
	assertConsultCall(t, calls, 1, "prepare", "--ensure")
	assertConsultCall(t, calls, 2, "herdr", "tab", "create", "--no-focus", "--workspace", "w-demo", "--cwd", "/workspace/repo", "--label", "consultation", "--env", "CONSULT_ENV=ready")
	assertConsultCall(t, calls, 3, "herdr", "pane", "report-metadata", "--source", "herdarchy", "--token", "herdarchy-consult=1", "w-demo:p1")
	assertConsultCall(t, calls, 4, "herdr", "pane", "process-info", "--pane", "w-demo:p1")
	if len(calls) != 6 || calls[5].Name != "herdr" || !slices.Equal(calls[5].Args, []string{"agent", "start", consultAgentName("w-demo:p1"), "--kind", "codex", "--pane", "w-demo:p1", "--timeout", "60000", "--", "--configured", "value", "--user-flag", "hello world", "--no-daemon"}) {
		t.Fatalf("agent start = %+v", calls)
	}
}

func TestTabConsultExplicitLauncherSkipsSpawnDefaultsAndQuotesArgs(t *testing.T) {
	h := newTabConsultHarness(t)
	if code := h.run("tab", "consult", "--workspace", "w-demo", "--cwd", "/workspace/repo", "--kind", "claude", "--launcher", "/opt/consult launcher", "--", "--feature", "two words", "a'b"); code != ExitOK {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	calls := h.runner.Calls()
	assertConsultCall(t, calls, 0, "herdr", "workspace", "list")
	assertConsultCall(t, calls, 1, "herdr", "tab", "create", "--no-focus", "--workspace", "w-demo", "--cwd", "/workspace/repo")
	assertConsultCall(t, calls, 2, "herdr", "pane", "report-metadata", "--source", "herdarchy", "--token", "herdarchy-consult=1", "w-demo:p1")
	assertConsultCall(t, calls, 3, "herdr", "pane", "process-info", "--pane", "w-demo:p1")
	assertConsultCall(t, calls, 4, "herdr", "pane", "run", "w-demo:p1", `'/opt/consult launcher' '--feature' 'two words' 'a'\''b'`)
	if len(calls) != 5 {
		t.Fatalf("got calls=%+v, explicit launcher should skip pre_command and agent start", calls)
	}
}

func TestTabConsultPaneRelaunchPreservesMarkAndMarkClearCommands(t *testing.T) {
	h := newTabConsultHarness(t)
	if code := h.run("tab", "consult", "--pane", "w-demo:p8", "--kind", "codex"); code != ExitOK {
		t.Fatalf("relaunch exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	calls := h.runner.Calls()
	assertConsultCall(t, calls, 0, "prepare", "--ensure")
	assertConsultCall(t, calls, 1, "herdr", "pane", "report-metadata", "--source", "herdarchy", "--token", "herdarchy-consult=1", "w-demo:p8")
	assertConsultCall(t, calls, 2, "herdr", "pane", "process-info", "--pane", "w-demo:p8")
	assertConsultCall(t, calls, 3, "herdr", "agent", "start", consultAgentName("w-demo:p8"), "--kind", "codex", "--pane", "w-demo:p8", "--timeout", "60000", "--env", "CONSULT_ENV=ready", "--", "--configured", "value", "--no-daemon")

	for _, tc := range []struct {
		args []string
		want []string
	}{
		{args: []string{"--mark", "w-demo:p2"}, want: []string{"herdr", "pane", "report-metadata", "--source", "herdarchy", "--token", "herdarchy-consult=1", "w-demo:p2"}},
		{args: []string{"--mark", "w-demo:p2", "--clear"}, want: []string{"herdr", "pane", "report-metadata", "--source", "herdarchy", "--clear-token", "herdarchy-consult", "w-demo:p2"}},
	} {
		h.runner = &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
			return []byte(`{"result":{"ok":true}}`), nil
		}}
		if code := h.run(append([]string{"tab", "consult"}, tc.args...)...); code != ExitOK {
			t.Fatalf("args=%v exit=%d stdout=%s stderr=%s", tc.args, code, h.stdout.String(), h.stderr.String())
		}
		assertConsultCall(t, h.runner.Calls(), 0, tc.want...)
	}
}

func TestTabConsultRejectsAgentArgsWithoutDoubleDash(t *testing.T) {
	h := newTabConsultHarness(t)
	if code := h.run("tab", "consult", "--pane", "w-demo:p8", "--kind", "codex", "resume"); code != ExitError {
		t.Fatalf("exit=%d, want invalid-argument refusal; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "agent arguments must follow --") || len(h.runner.Calls()) != 0 {
		t.Fatalf("unexpected positional argument was not refused before Herdr calls: stdout=%s stderr=%s calls=%+v", h.stdout.String(), h.stderr.String(), h.runner.Calls())
	}
}

func TestTabConsultClosesNewTabWhenAgentStartFails(t *testing.T) {
	h := newTabConsultHarness(t)
	var closed []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "prepare" {
			return nil, nil
		}
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-demo","label":"Team"}]}}`), nil
		case "tab create":
			return []byte(`{"result":{"tab":{"tab_id":"w-demo:t1","workspace_id":"w-demo"},"root_pane":{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo"}}}`), nil
		case "pane report-metadata":
			return []byte(`{"result":{"ok":true}}`), nil
		case "pane process-info":
			return []byte(consultShellReady), nil
		case "agent start":
			return nil, errors.New("synthetic agent start failure")
		case "tab close":
			closed = append(closed, args[len(args)-1])
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, nil
		}
	}
	if code := h.run("tab", "consult", "--workspace", "Team", "--cwd", "/workspace/repo", "--kind", "codex"); code != ExitTempFail {
		t.Fatalf("exit=%d, want startup failure; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	if !slices.Equal(closed, []string{"w-demo:t1"}) {
		t.Fatalf("failed launch left consultation tab open: closed=%v calls=%+v", closed, h.runner.Calls())
	}
}

func TestTabConsultPermissionBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		role string
		want int
	}{
		{name: "operator shell", want: ExitOK},
		{name: "meta", role: "meta", want: ExitOK},
		{name: "lead refused", role: "lead-sample", want: ExitRefused},
		{name: "worker refused", role: "worker-codex-sample", want: ExitRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTabConsultHarness(t)
			if tc.role != "" {
				h.env["HERDR_PANE_ID"] = "w-demo:p9"
			}
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
					return []byte(`{"result":{"agents":[{"name":"` + tc.role + `","pane_id":"w-demo:p9"}]}}`), nil
				}
				return []byte(`{"result":{"ok":true}}`), nil
			}
			code := h.run("tab", "consult", "--mark", "w-demo:p4", "--json")
			if code != tc.want {
				t.Fatalf("exit=%d want %d stdout=%s stderr=%s", code, tc.want, h.stdout.String(), h.stderr.String())
			}
			calls := h.runner.Calls()
			if tc.want == ExitRefused {
				if !strings.Contains(h.stdout.String(), "hierarchy_refused") || len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"agent", "list"}) {
					t.Fatalf("refusal must stop before pane metadata: stdout=%s calls=%+v", h.stdout.String(), calls)
				}
			} else if !slices.ContainsFunc(calls, func(call commandtest.Call) bool {
				return call.Name == "herdr" && slices.Contains(call.Args, "report-metadata")
			}) {
				t.Fatalf("allowed caller did not mark pane: %+v", calls)
			}
		})
	}
}

func TestTabConsultMarkDoesNotNeedConfig(t *testing.T) {
	h := newHarness(t)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		return []byte(`{"result":{"ok":true}}`), nil
	}
	code := h.run("tab", "consult", "--mark", "w-demo:p1")
	if code != ExitOK || strings.Contains(strings.Join(h.commands(), " "), "workspace list") {
		t.Fatalf("mark code=%d calls=%v stderr=%s", code, h.commands(), h.stderr.String())
	}
}
