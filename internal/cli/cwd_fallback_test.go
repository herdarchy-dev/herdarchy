package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

func setCwdFallbackAgents(t *testing.T, h *harness, agents []herdr.Agent) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"result": map[string]any{"agents": agents}})
	if err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) == 2 && args[0] == "agent" && args[1] == "list" {
			return raw, nil
		}
		return nil, fmt.Errorf("unexpected command: %s %v", name, args)
	}
}

func resolveCwdHook(t *testing.T, h *harness, pane, sessionID, cwd, host string) (hook, error) {
	t.Helper()
	values := map[string]string{
		"HOME":            "/nonexistent",
		"XDG_CONFIG_HOME": h.configHome,
		"XDG_STATE_HOME":  h.stateHome,
		"HERDR_PANE_ID":   pane,
	}
	env := Env{
		Getenv: func(key string) string { return values[key] },
		Runner: h.runner,
		Now:    h.now,
	}
	return resolveHook(context.Background(), env, sessionID, cwd, host)
}

func TestResolveHookFallsBackToCwd(t *testing.T) {
	for _, tc := range []struct{ name, pane string }{
		{name: "stale pane", pane: "closed-pane"},
		{name: "live pane with another cwd", pane: "meta-pane"},
		{name: "empty pane", pane: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMailHarness(t)
			setCwdFallbackAgents(t, h, []herdr.Agent{
				{Name: "meta", Agent: "claude", PaneID: "meta-pane", CWD: "/synthetic/meta"},
				{Name: "w1", Agent: "codex", PaneID: "worker-pane", CWD: "/synthetic/worker"},
				{Name: "lead", Agent: "agy", PaneID: "lead-pane", CWD: "/synthetic/lead"},
			})
			got, err := resolveCwdHook(t, h, tc.pane, "unmatched-session", "/synthetic/worker/.", "codex")
			if err != nil || got.role != "w1" {
				t.Fatalf("resolveHook = (%q, %v), want role w1", got.role, err)
			}
		})
	}
}

func TestResolveHookKeepsPaneWhenForegroundCwdMatches(t *testing.T) {
	h := newMailHarness(t)
	setCwdFallbackAgents(t, h, []herdr.Agent{
		{Name: "meta", Agent: "claude", PaneID: "meta-pane", CWD: "/synthetic/meta", ForegroundCWD: "/synthetic/worker"},
		{Name: "w1", Agent: "codex", PaneID: "worker-pane", CWD: "/synthetic/worker"},
	})
	got, err := resolveCwdHook(t, h, "meta-pane", "unmatched-session", "/synthetic/worker", "codex")
	if err != nil || got.role != "meta" {
		t.Fatalf("resolveHook = (%q, %v), want pane role meta", got.role, err)
	}
}

func TestResolveHookCwdAmbiguityAndHostFilter(t *testing.T) {
	h := newMailHarness(t)
	shared := []herdr.Agent{
		{Name: "meta", Agent: "claude", PaneID: "meta-pane", CWD: "/synthetic/meta"},
		{Name: "w1", Agent: "codex", PaneID: "worker-pane", CWD: "/synthetic/shared"},
		{Name: "lead", Agent: "claude", PaneID: "lead-pane", ForegroundCWD: "/synthetic/shared"},
	}
	setCwdFallbackAgents(t, h, shared)
	if _, err := resolveCwdHook(t, h, "closed-pane", "unmatched-session", "/synthetic/shared", ""); !errors.Is(err, errNoHook) {
		t.Fatalf("ambiguous CWD error = %v, want errNoHook", err)
	}
	if got, err := resolveCwdHook(t, h, "closed-pane", "unmatched-session", "/synthetic/shared", "codex"); err != nil || got.role != "w1" {
		t.Fatalf("Codex CWD match = (%q, %v), want role w1", got.role, err)
	}
	if got, err := resolveCwdHook(t, h, "closed-pane", "unmatched-session", "/synthetic/shared", "claude"); err != nil || got.role != "lead" {
		t.Fatalf("Claude CWD match = (%q, %v), want role lead", got.role, err)
	}
	if _, err := resolveCwdHook(t, h, "closed-pane", "unmatched-session", "/synthetic/missing", "codex"); !errors.Is(err, errNoHook) {
		t.Fatalf("missing CWD error = %v, want errNoHook", err)
	}
}

func TestResolveHookWithoutPaneAndContextIsNoop(t *testing.T) {
	h := newMailHarness(t)
	if _, err := resolveCwdHook(t, h, "", "", "", ""); !errors.Is(err, errNoHook) {
		t.Fatalf("resolveHook error = %v, want errNoHook", err)
	}
}

func TestMailHookInputCwdResolvesStalePane(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--note", "cwd-routed-note")
	setCwdFallbackAgents(t, h, []herdr.Agent{
		{Name: "meta", Agent: "claude", PaneID: "meta-pane", CWD: "/synthetic/meta"},
		{Name: "w1", Agent: "codex", PaneID: "worker-pane", CWD: "/synthetic/worker"},
		{Name: "lead", Agent: "agy", PaneID: "lead-pane", CWD: "/synthetic/lead"},
	})
	r := h.hook("closed-pane", "prompt", fixture(t, "user-prompt-submit", map[string]any{
		"session_id": "unmatched-session",
		"cwd":        "/synthetic/worker",
	}), "--host", "codex")
	if r.code != ExitOK || !strings.Contains(r.stdout, "cwd-routed-note") {
		t.Fatalf("hook with cwd: code=%d stdout=%q stderr=%q", r.code, r.stdout, r.stderr)
	}
}

func TestGateBashEventFallsBackToCwd(t *testing.T) {
	for _, tc := range []struct{ name, pane string }{
		{name: "stale pane", pane: "closed-pane"},
		{name: "live pane with another cwd", pane: "meta-pane"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMailHarness(t)
			h.env = map[string]string{"HERDR_PANE_ID": tc.pane}
			h.stdin = `{"tool_input":{"command":"git status","cwd":"/synthetic/worker"}}`
			setCwdFallbackAgents(t, h, []herdr.Agent{
				{Name: "meta", Agent: "claude", PaneID: "meta-pane", CWD: "/synthetic/meta"},
				{Name: "w1", Agent: "codex", PaneID: "worker-pane", CWD: "/synthetic/worker"},
				{Name: "lead", Agent: "agy", PaneID: "lead-pane", CWD: "/synthetic/lead"},
			})
			if code := h.run("gate", "bash", "--host", "codex"); code != ExitOK {
				t.Fatalf("gate bash exit=%d stdout=%q stderr=%q", code, h.stdout.String(), h.stderr.String())
			}
			if got := h.rows(`SELECT role FROM enforcer_events WHERE enforcer='gate_bash' ORDER BY rowid DESC LIMIT 1`); len(got) != 1 || got[0] != "w1" {
				t.Fatalf("gate event role = %v, want [w1]", got)
			}
		})
	}
}
