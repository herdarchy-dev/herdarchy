package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

type tabTestRunner struct {
	calls [][]string
	out   []byte
	err   error
}

func (r *tabTestRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := append([]string{name}, args...)
	r.calls = append(r.calls, call)
	return r.out, r.err
}

func runTabCLI(t *testing.T, getenv func(string) string, runner *tabTestRunner, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := Run(context.Background(), args, Env{
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: getenv,
		Runner: runner,
	})
	return code, stdout.String(), stderr.String()
}

func TestTabCreateDefaultsWorkspaceAndResolvesCWD(t *testing.T) {
	t.Parallel()
	runner := &tabTestRunner{
		out: []byte(`{"result":{"tab":{"tab_id":"w1:t9"},"root_pane":{"pane_id":"w1:p9"}}}`),
	}
	getenv := func(k string) string {
		if k == "HERDR_WORKSPACE_ID" {
			return "w1"
		}
		return ""
	}
	wantCWD, err := filepath.Abs("relative/dir")
	if err != nil {
		t.Fatal(err)
	}

	code, out, errOut := runTabCLI(t, getenv, runner, "tab", "create", "--cwd", "relative/dir", "--label", "shell-helper", "--json")
	if code != ExitOK {
		t.Fatalf("exit=%d out=%q err=%q", code, out, errOut)
	}
	wantCall := []string{"herdr", "tab", "create", "--no-focus", "--workspace", "w1", "--cwd", wantCWD, "--label", "shell-helper"}
	if len(runner.calls) != 1 || !slices.Equal(runner.calls[0], wantCall) {
		t.Fatalf("calls=%v, want [%v]", runner.calls, wantCall)
	}
	var doc struct {
		Outcome Outcome       `json:"outcome"`
		Data    tabCreateJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("decode json: %v (%q)", err, out)
	}
	if doc.Outcome != OutcomeOK || doc.Data.WorkspaceID != "w1" || doc.Data.TabID != "w1:t9" || doc.Data.PaneID != "w1:p9" {
		t.Fatalf("doc=%+v", doc)
	}
}

func TestTabCreateWorkspaceOverrideAndOmitted(t *testing.T) {
	t.Parallel()
	runner := &tabTestRunner{
		out: []byte(`{"result":{"workspace_id":"w2","tab":{"tab_id":"w2:t3"},"root_pane":{"pane_id":"w2:p3"}}}`),
	}
	getenv := func(k string) string {
		if k == "HERDR_WORKSPACE_ID" {
			return "w1"
		}
		return ""
	}
	code, out, errOut := runTabCLI(t, getenv, runner, "tab", "create", "--workspace", "w2")
	if code != ExitOK {
		t.Fatalf("exit=%d out=%q err=%q", code, out, errOut)
	}
	wantCall := []string{"herdr", "tab", "create", "--no-focus", "--workspace", "w2"}
	if len(runner.calls) != 1 || !slices.Equal(runner.calls[0], wantCall) {
		t.Fatalf("calls=%v, want [%v]", runner.calls, wantCall)
	}
	if !strings.Contains(out, "w2:t3") || !strings.Contains(out, "w2:p3") {
		t.Fatalf("human out=%q", out)
	}

	runner.calls = nil
	code, _, errOut = runTabCLI(t, func(string) string { return "" }, runner, "tab", "create")
	if code != ExitOK {
		t.Fatalf("omitted workspace exit=%d err=%q", code, errOut)
	}
	wantOmitted := []string{"herdr", "tab", "create", "--no-focus"}
	if len(runner.calls) != 1 || !slices.Equal(runner.calls[0], wantOmitted) {
		t.Fatalf("calls=%v, want [%v]", runner.calls, wantOmitted)
	}
}

func TestTabCreateRejectsUnsafeArgsWithoutCallingHerdr(t *testing.T) {
	t.Parallel()
	cases := [][]string{
		{"tab", "create", "--label", "-bad"},
		{"tab", "create", "--workspace", "-w1"},
		{"tab", "create", "--cwd", "-bad"},
		{"tab", "create", "--label", "bad\nlabel"},
		{"tab", "create", "--cwd", "bad\ndir"},
	}
	for _, args := range cases {
		runner := &tabTestRunner{}
		code, out, _ := runTabCLI(t, func(string) string { return "" }, runner, append(args, "--json")...)
		if code != ExitError {
			t.Fatalf("args=%v exit=%d want %d out=%q", args, code, ExitError, out)
		}
		if len(runner.calls) != 0 {
			t.Fatalf("args=%v should not invoke herdr, got %v", args, runner.calls)
		}
	}
}

func TestTabCreateReturnsTempFailWhenHerdrUnavailable(t *testing.T) {
	t.Parallel()
	runner := &tabTestRunner{err: errors.New("socket refused")}
	code, out, _ := runTabCLI(t, func(string) string { return "" }, runner, "tab", "create", "--json")
	if code != ExitTempFail {
		t.Fatalf("exit=%d want %d out=%q", code, ExitTempFail, out)
	}
	if !strings.Contains(out, `"code":"herdr_unavailable"`) {
		t.Fatalf("out=%q, want herdr_unavailable", out)
	}
}
