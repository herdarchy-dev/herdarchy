package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/store"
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
		case "pane list":
			return []byte(`{"result":{"panes":[{"pane_id":"w-demo:p8","tab_id":"w-demo:t8","workspace_id":"w-demo"}]}}`), nil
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

func TestTabConsultRequiresExactlyOneContextBeforeSideEffects(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "missing context", args: []string{"--cwd", "/workspace/repo", "--kind", "agy"}, want: "requires exactly one"},
		{name: "multiple context flags", args: []string{"--cwd", "/workspace/repo", "--kind", "agy", "--prompt", "synthetic", "--blank"}, want: "choose exactly one"},
		{name: "empty prompt", args: []string{"--cwd", "/workspace/repo", "--kind", "agy", "--prompt", " \t\n"}, want: "non-whitespace"},
		{name: "missing prompt file", args: []string{"--cwd", "/workspace/repo", "--kind", "agy", "--prompt-file", "/missing/synthetic-prompt"}, want: "read --prompt-file"},
		{name: "blank prompt file", args: []string{"--cwd", "/workspace/repo", "--kind", "agy", "--prompt-file", ""}, want: "requires a path"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newTabConsultHarness(t)
			args := append([]string{"tab", "consult"}, tc.args...)
			if code := h.run(args...); code != ExitError {
				t.Fatalf("exit=%d, want invalid-argument failure; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
			}
			if len(h.runner.Calls()) != 0 || !strings.Contains(h.stderr.String(), tc.want) {
				t.Fatalf("validation must fail before side effects; stderr=%s calls=%+v", h.stderr.String(), h.runner.Calls())
			}
		})
	}

	t.Run("whitespace prompt file", func(t *testing.T) {
		h := newTabConsultHarness(t)
		path := filepath.Join(t.TempDir(), "prompt.txt")
		if err := os.WriteFile(path, []byte(" \t\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code := h.run("tab", "consult", "--cwd", "/workspace/repo", "--kind", "agy", "--prompt-file", path); code != ExitError {
			t.Fatalf("exit=%d, want invalid-argument failure; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
		}
		if len(h.runner.Calls()) != 0 || !strings.Contains(h.stderr.String(), "non-whitespace") {
			t.Fatalf("validation must fail before side effects; stderr=%s calls=%+v", h.stderr.String(), h.runner.Calls())
		}
	})
	t.Run("unreadable prompt file", func(t *testing.T) {
		h := newTabConsultHarness(t)
		if code := h.run("tab", "consult", "--cwd", "/workspace/repo", "--kind", "agy", "--prompt-file", t.TempDir()); code != ExitError {
			t.Fatalf("exit=%d, want invalid-argument failure; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
		}
		if len(h.runner.Calls()) != 0 || !strings.Contains(h.stderr.String(), "read --prompt-file") {
			t.Fatalf("unreadable prompt file must fail before side effects: stderr=%s calls=%+v", h.stderr.String(), h.runner.Calls())
		}
	})
}

func TestTabConsultMarkRejectsContextFlags(t *testing.T) {
	for _, flag := range [][]string{{"--prompt", "synthetic"}, {"--prompt-file", "prompt.txt"}, {"--blank"}} {
		t.Run(strings.Join(flag, "="), func(t *testing.T) {
			h := newTabConsultHarness(t)
			args := append([]string{"tab", "consult", "--mark", "w-demo:p8"}, flag...)
			if code := h.run(args...); code != ExitError {
				t.Fatalf("exit=%d, want invalid-argument failure; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
			}
			if len(h.runner.Calls()) != 0 || !strings.Contains(h.stderr.String(), "cannot be combined") {
				t.Fatalf("mark context was not rejected before side effects: stderr=%s calls=%+v", h.stderr.String(), h.runner.Calls())
			}
		})
	}
}

func TestTabConsultPromptAndPromptFileDeliverExactText(t *testing.T) {
	prompt := "- first item\n\tsecond line\n  final line"
	promptFile := filepath.Join(t.TempDir(), "synthetic-prompt.txt")
	if err := os.WriteFile(promptFile, []byte(prompt), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		base   []string
		flags  []string
		paneID string
	}{
		{name: "inline", base: []string{"--workspace", "w-demo", "--cwd", "/workspace/repo", "--kind", "agy"}, flags: []string{"--prompt", prompt}, paneID: "w-demo:p1"},
		{name: "file", base: []string{"--workspace", "w-demo", "--cwd", "/workspace/repo", "--kind", "agy"}, flags: []string{"--prompt-file", promptFile}, paneID: "w-demo:p1"},
		{name: "relaunch", base: []string{"--pane", "w-demo:p8", "--kind", "agy"}, flags: []string{"--prompt", prompt}, paneID: "w-demo:p8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTabConsultHarness(t)
			var promptCall []string
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "prompt" {
					promptCall = slices.Clone(args)
				}
				return newTabConsultHarnessResult(name, args)
			}
			args := append([]string{"tab", "consult"}, tc.base...)
			args = append(args, tc.flags...)
			if code := h.run(args...); code != ExitOK {
				t.Fatalf("exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
			}
			if !slices.Equal(promptCall, []string{"agent", "prompt", "--", tc.paneID, prompt}) {
				t.Fatalf("prompt call = %q", promptCall)
			}
		})
	}
}

func TestTabConsultLauncherWaitsForReadyAgentBeforePrompt(t *testing.T) {
	h := newTabConsultHarness(t)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
			return []byte(`{"result":{"agents":[{"agent":"claude","pane_id":"w-demo:p1","agent_status":"idle"}]}}`), nil
		}
		return newTabConsultHarnessResult(name, args)
	}
	if code := h.run("tab", "consult", "--workspace", "w-demo", "--cwd", "/workspace/repo", "--kind", "claude", "--launcher", "/synthetic/launcher", "--prompt", "synthetic prompt"); code != ExitOK {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	var readyAt, promptAt = -1, -1
	for i, call := range h.runner.Calls() {
		if call.Name != "herdr" || len(call.Args) < 2 {
			continue
		}
		if slices.Equal(call.Args, []string{"agent", "list"}) {
			readyAt = i
		}
		if slices.Equal(call.Args, []string{"agent", "prompt", "w-demo:p1", "synthetic prompt"}) {
			promptAt = i
		}
	}
	if readyAt < 0 || promptAt <= readyAt {
		t.Fatalf("launcher prompt must follow idle readiness check: calls=%+v", h.runner.Calls())
	}
}

func TestTabConsultBlankDoesNotPrompt(t *testing.T) {
	h := newTabConsultHarness(t)
	if code := h.run("tab", "consult", "--workspace", "w-demo", "--cwd", "/workspace/repo", "--kind", "agy", "--blank"); code != ExitOK {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	for _, call := range h.runner.Calls() {
		if call.Name == "herdr" && len(call.Args) > 1 && call.Args[0] == "agent" && call.Args[1] == "prompt" {
			t.Fatalf("--blank must not send a prompt: %+v", call)
		}
	}
}

func TestTabConsultPromptFailureNamesPaneAndRollsBackTab(t *testing.T) {
	h := newTabConsultHarness(t)
	var closed []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "workspace list":
				return []byte(`{"result":{"workspaces":[{"workspace_id":"w-demo","label":"Team"}]}}`), nil
			case "tab create":
				return []byte(`{"result":{"tab":{"tab_id":"w-demo:t1","workspace_id":"w-demo"},"root_pane":{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo"}}}`), nil
			case "agent prompt":
				return nil, errors.New("synthetic prompt delivery failure")
			case "tab close":
				closed = append(closed, args[len(args)-1])
			}
		}
		return newTabConsultHarnessResult(name, args)
	}
	if code := h.run("tab", "consult", "--workspace", "w-demo", "--cwd", "/workspace/repo", "--kind", "agy", "--prompt", "synthetic prompt"); code != ExitTempFail {
		t.Fatalf("exit=%d, want delivery failure; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "w-demo:p1") || !strings.Contains(h.stderr.String(), "synthetic prompt delivery failure") || !slices.Equal(closed, []string{"w-demo:t1"}) {
		t.Fatalf("delivery error or rollback missing: stderr=%s closed=%v calls=%+v", h.stderr.String(), closed, h.runner.Calls())
	}
}

func newTabConsultHarnessResult(name string, args []string) ([]byte, error) {
	if name == "prepare" {
		return nil, nil
	}
	if name != "herdr" || len(args) < 2 {
		return nil, nil
	}
	switch args[0] + " " + args[1] {
	case "agent list":
		return []byte(`{"result":{"agents":[]}}`), nil
	case "pane list":
		return []byte(`{"result":{"panes":[]}}`), nil
	case "workspace list":
		return []byte(`{"result":{"workspaces":[{"workspace_id":"w-demo","label":"Team"},{"workspace_id":"w-other","label":"Other"}]}}`), nil
	case "tab create":
		return []byte(`{"result":{"tab":{"tab_id":"w-demo:t1","workspace_id":"w-demo"},"root_pane":{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo"}}}`), nil
	case "pane report-metadata", "agent start", "pane run", "agent prompt", "tab close":
		return []byte(`{"result":{"ok":true}}`), nil
	case "pane process-info":
		return []byte(consultShellReady), nil
	case "tab get":
		return []byte(`{"result":{"tab":{"tab_id":"w-demo:t1","label":""}}}`), nil
	default:
		return nil, nil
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
			args = append(args, "--cwd", "/workspace/repo", "--kind", "agy", "--blank", "--json")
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
	label := ""
	var renamed []string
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
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--label" {
					label = args[i+1]
				}
			}
			return []byte(`{"result":{"tab":{"tab_id":"w-demo:t1","workspace_id":"w-demo"},"root_pane":{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo"}}}`), nil
		case "pane report-metadata", "agent start":
			return []byte(`{"result":{"ok":true}}`), nil
		case "pane process-info":
			return []byte(consultShellReady), nil
		case "pane list":
			return []byte(`{"result":{"panes":[{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo","agent_status":"idle","terminal_title_stripped":"codex exec --resume noisy-session","tokens":{"herdarchy-consult":"1","herdarchy-consult-title":"consultation"}}]}}`), nil
		case "tab get":
			return []byte(`{"result":{"tab":{"tab_id":"w-demo:t1","label":"` + label + `"}}}`), nil
		case "tab rename":
			label = args[3]
			renamed = append(renamed, label)
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, nil
		}
	}
	if code := h.run("tab", "consult", "--workspace", "Team", "--cwd", "/workspace/repo", "--kind", "codex", "--label", "consultation", "--blank", "--json", "--", "--user-flag", "hello world"); code != ExitOK {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	calls := h.runner.Calls()
	assertConsultCall(t, calls, 0, "herdr", "workspace", "list")
	assertConsultCall(t, calls, 1, "prepare", "--ensure")
	assertConsultCall(t, calls, 2, "herdr", "tab", "create", "--no-focus", "--workspace", "w-demo", "--cwd", "/workspace/repo", "--label", "💬 💤 consultation", "--env", "CONSULT_ENV=ready")
	assertConsultCall(t, calls, 3, "herdr", "pane", "report-metadata", "w-demo:p1", "--source", "herdarchy", "--token", "herdarchy-consult=1")
	assertConsultCall(t, calls, 4, "herdr", "pane", "report-metadata", "w-demo:p1", "--source", "herdarchy", "--token", "herdarchy-consult-title=consultation")
	assertConsultCall(t, calls, 5, "herdr", "pane", "process-info", "--pane", "w-demo:p1")
	assertConsultCall(t, calls, 6, "herdr", "agent", "start", consultAgentName("w-demo:p1"), "--kind", "codex", "--pane", "w-demo:p1", "--timeout", "60000", "--", "--configured", "value", "--user-flag", "hello world", "--no-daemon")
	assertConsultCall(t, calls, 7, "herdr", "pane", "list")
	assertConsultCall(t, calls, 8, "herdr", "tab", "get", "w-demo:t1")
	if len(calls) != 9 || label != "💬 💤 consultation" || len(renamed) != 0 {
		t.Fatalf("agent start = %+v", calls)
	}
}

func TestTabConsultExplicitLauncherSkipsSpawnDefaultsAndQuotesArgs(t *testing.T) {
	h := newTabConsultHarness(t)
	if code := h.run("tab", "consult", "--workspace", "w-demo", "--cwd", "/workspace/repo", "--kind", "claude", "--launcher", "/opt/consult launcher", "--blank", "--", "--feature", "two words", "a'b"); code != ExitOK {
		t.Fatalf("exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	calls := h.runner.Calls()
	assertConsultCall(t, calls, 0, "herdr", "workspace", "list")
	assertConsultCall(t, calls, 1, "herdr", "tab", "create", "--no-focus", "--workspace", "w-demo", "--cwd", "/workspace/repo")
	assertConsultCall(t, calls, 2, "herdr", "pane", "report-metadata", "w-demo:p1", "--source", "herdarchy", "--token", "herdarchy-consult=1")
	assertConsultCall(t, calls, 3, "herdr", "pane", "process-info", "--pane", "w-demo:p1")
	assertConsultCall(t, calls, 4, "herdr", "pane", "run", "w-demo:p1", `'/opt/consult launcher' '--feature' 'two words' 'a'\''b'`)
	if len(calls) != 6 || calls[5].Name != "herdr" || !slices.Equal(calls[5].Args, []string{"pane", "list"}) {
		t.Fatalf("got calls=%+v, explicit launcher should skip pre_command and agent start", calls)
	}
}

func TestTabConsultPaneRelaunchPreservesMarkAndMarkClearCommands(t *testing.T) {
	h := newTabConsultHarness(t)
	if code := h.run("tab", "consult", "--pane", "w-demo:p8", "--kind", "codex", "--blank"); code != ExitOK {
		t.Fatalf("relaunch exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	calls := h.runner.Calls()
	assertConsultCall(t, calls, 0, "prepare", "--ensure")
	assertConsultCall(t, calls, 1, "herdr", "pane", "list")
	assertConsultCall(t, calls, 2, "herdr", "pane", "report-metadata", "w-demo:p8", "--source", "herdarchy", "--token", "herdarchy-consult=1")
	assertConsultCall(t, calls, 3, "herdr", "pane", "process-info", "--pane", "w-demo:p8")
	assertConsultCall(t, calls, 4, "herdr", "agent", "start", consultAgentName("w-demo:p8"), "--kind", "codex", "--pane", "w-demo:p8", "--timeout", "60000", "--env", "CONSULT_ENV=ready", "--", "--configured", "value", "--no-daemon")

	for _, tc := range []struct {
		args []string
		want [][]string
	}{
		{args: []string{"--mark", "w-demo:p2"}, want: [][]string{{"herdr", "pane", "report-metadata", "w-demo:p2", "--source", "herdarchy", "--token", "herdarchy-consult=1"}}},
		{args: []string{"--mark", "w-demo:p2", "--clear"}, want: [][]string{
			{"herdr", "pane", "report-metadata", "w-demo:p2", "--source", "herdarchy", "--clear-token", "herdarchy-consult"},
			{"herdr", "pane", "report-metadata", "w-demo:p2", "--source", "herdarchy", "--clear-token", "herdarchy-consult-title"},
		}},
	} {
		h.runner = &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
			return []byte(`{"result":{"ok":true}}`), nil
		}}
		if code := h.run(append([]string{"tab", "consult"}, tc.args...)...); code != ExitOK {
			t.Fatalf("args=%v exit=%d stdout=%s stderr=%s", tc.args, code, h.stdout.String(), h.stderr.String())
		}
		for i, want := range tc.want {
			assertConsultCall(t, h.runner.Calls(), i, want...)
		}
	}
}

func TestTabConsultMarkSetsTitleAndSyncsManagedLabel(t *testing.T) {
	t.Parallel()
	h := newTabConsultHarness(t)
	h.env["XDG_CACHE_HOME"] = filepath.Join(h.configHome, "cache")
	label := "release-prep"
	tokens := map[string]string{}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[]}}`), nil
		case "pane report-metadata":
			for i := 0; i+1 < len(args); i++ {
				if args[i] == "--token" {
					key, value, ok := strings.Cut(args[i+1], "=")
					if ok {
						tokens[key] = value
					}
				}
			}
			return []byte(`{"result":{"ok":true}}`), nil
		case "pane list":
			return json.Marshal(map[string]any{"result": map[string]any{"panes": []any{map[string]any{
				"pane_id": "w-demo:p8", "tab_id": "w-demo:t8", "workspace_id": "w-demo", "agent_status": "idle",
				"terminal_title_stripped": "zsh", "cwd": "/workspace", "tokens": tokens,
				"agent_session": map[string]string{"value": "consult-session"},
			}}}})
		case "tab get":
			return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]string{"tab_id": "w-demo:t8", "label": label}}})
		case "tab rename":
			label = args[3]
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected herdr call")
		}
	}
	if code := h.run("tab", "consult", "--mark", "w-demo:p8", "--label", "Planning room", "--json"); code != ExitOK {
		t.Fatalf("mark exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	calls := h.runner.Calls()
	assertConsultCall(t, calls, 0, "herdr", "pane", "report-metadata", "w-demo:p8", "--source", "herdarchy", "--token", "herdarchy-consult=1")
	assertConsultCall(t, calls, 1, "herdr", "pane", "report-metadata", "w-demo:p8", "--source", "herdarchy", "--token", "herdarchy-consult-title=Planning room")
	assertConsultCall(t, calls, 2, "herdr", "pane", "list")
	assertConsultCall(t, calls, 3, "herdr", "tab", "get", "w-demo:t8")
	assertConsultCall(t, calls, 4, "herdr", "tab", "rename", "w-demo:t8", "💬 💤 Planning room")
	if label != "💬 💤 Planning room" || tokens[consultToken] != "1" || tokens[consultTitleToken] != "Planning room" {
		t.Fatalf("label=%q tokens=%v", label, tokens)
	}
	if _, _, err := validateTabConsultOptions(tabConsultOptions{mark: "w-demo:p8", label: "Planning room", clear: true}, "mark"); err == nil {
		t.Fatal("--mark --label --clear should be rejected")
	}
}

func TestTabConsultRelaunchFailureRollsBackNewMark(t *testing.T) {
	for _, initiallyMarked := range []bool{false, true} {
		name := "clear a newly added mark"
		if initiallyMarked {
			name = "preserve an existing mark"
		}
		t.Run(name, func(t *testing.T) {
			h := newTabConsultHarness(t)
			var metadataCalls [][]string
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if name == "prepare" {
					return nil, nil
				}
				if name != "herdr" || len(args) < 2 {
					return nil, nil
				}
				switch args[0] + " " + args[1] {
				case "pane list":
					tokens := ""
					if initiallyMarked {
						tokens = `,"tokens":{"herdarchy-consult":"1"}`
					}
					return []byte(`{"result":{"panes":[{"pane_id":"w-demo:p8","tab_id":"w-demo:t8","workspace_id":"w-demo"` + tokens + `}]}}`), nil
				case "pane report-metadata":
					metadataCalls = append(metadataCalls, slices.Clone(args))
					return []byte(`{"result":{"ok":true}}`), nil
				case "pane process-info":
					return []byte(consultShellReady), nil
				case "agent start":
					return nil, errors.New("synthetic agent start failure")
				default:
					return nil, nil
				}
			}
			if code := h.run("tab", "consult", "--pane", "w-demo:p8", "--kind", "codex", "--blank"); code != ExitTempFail {
				t.Fatalf("exit=%d, want agent start failure; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
			}
			if len(metadataCalls) == 0 || !slices.Equal(metadataCalls[0], []string{"pane", "report-metadata", "w-demo:p8", "--source", "herdarchy", "--token", "herdarchy-consult=1"}) {
				t.Fatalf("consultation mark was not set before relaunch: %v", metadataCalls)
			}
			if initiallyMarked {
				if len(metadataCalls) != 1 {
					t.Fatalf("failed relaunch cleared a pre-existing mark: %v", metadataCalls)
				}
			} else if len(metadataCalls) != 2 || !slices.Equal(metadataCalls[1], []string{"pane", "report-metadata", "w-demo:p8", "--source", "herdarchy", "--clear-token", "herdarchy-consult"}) {
				t.Fatalf("failed relaunch did not clear its new mark: %v", metadataCalls)
			}
		})
	}
}

func TestTabConsultRejectsAgentArgsWithoutDoubleDash(t *testing.T) {
	h := newTabConsultHarness(t)
	if code := h.run("tab", "consult", "--pane", "w-demo:p8", "--kind", "codex", "--blank", "resume"); code != ExitError {
		t.Fatalf("exit=%d, want invalid-argument refusal; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "agent arguments must follow --") || len(h.runner.Calls()) != 0 {
		t.Fatalf("unexpected positional argument was not refused before Herdr calls: stdout=%s stderr=%s calls=%+v", h.stdout.String(), h.stderr.String(), h.runner.Calls())
	}
}

func TestTabConsultRejectsAmbiguousConfiguredArgumentBoundary(t *testing.T) {
	h := newTabConsultHarness(t)
	h.config(`[spawn.codex]
extra_args = ["--remote-control"]
`)
	if code := h.run("tab", "consult", "--pane", "w-demo:p8", "--kind", "codex", "--blank", "--", "resume"); code != ExitError {
		t.Fatalf("exit=%d, want ambiguous argument refusal; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	if !strings.Contains(h.stderr.String(), "could take agent argument") || len(h.runner.Calls()) != 0 {
		t.Fatalf("configured flag could consume the caller argument: stdout=%s stderr=%s calls=%+v", h.stdout.String(), h.stderr.String(), h.runner.Calls())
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
	if code := h.run("tab", "consult", "--workspace", "Team", "--cwd", "/workspace/repo", "--kind", "codex", "--blank"); code != ExitTempFail {
		t.Fatalf("exit=%d, want startup failure; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	if !slices.Equal(closed, []string{"w-demo:t1"}) {
		t.Fatalf("failed launch left consultation tab open: closed=%v calls=%+v", closed, h.runner.Calls())
	}
}

func TestTabConsultPermissionBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		role    string
		paneID  bool
		tracked bool
		closed  bool
		want    int
	}{
		{name: "operator shell", want: ExitOK},
		{name: "operator shell in untracked pane", paneID: true, want: ExitOK},
		{name: "meta", role: "meta", paneID: true, want: ExitOK},
		{name: "lead refused", role: "lead-sample", paneID: true, want: ExitRefused},
		{name: "worker refused", role: "worker-codex-sample", paneID: true, want: ExitRefused},
		{name: "tracked worker without live agent refused", paneID: true, tracked: true, want: ExitRefused},
		{name: "closed role does not block operator shell", paneID: true, tracked: true, closed: true, want: ExitOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTabConsultHarness(t)
			if tc.paneID {
				h.env["HERDR_PANE_ID"] = "w-demo:p9"
				h.config(soloConfig)
				h.init("solo")
			}
			if tc.tracked {
				if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
					role := store.RoleRecord{
						Role: "worker-codex-tracked", ParentRole: store.Meta, Tier: store.TierWorker,
						Machine: "local", PaneID: "w-demo:p9",
					}
					if _, err := tx.AdoptRole(role); err != nil {
						return err
					}
					if tc.closed {
						_, err := tx.CollectRole(role.Role, true, false)
						return err
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
					if tc.role == "" {
						return []byte(`{"result":{"agents":[]}}`), nil
					}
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
