package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type titlePane struct {
	id, tab, status, cwd, session string
	tokens                        map[string]string
}

type titleTestState struct {
	panes  []titlePane
	labels map[string]string
}

func newTitleTest(t *testing.T, panes []titlePane, labels map[string]string) (*harness, *titleTestState, Env, string) {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	root, _ := filepath.EvalSymlinks(filepath.Dir(h.configHome))
	state := &titleTestState{panes: panes, labels: labels}
	getPane := func(p titlePane) map[string]any {
		m := map[string]any{"pane_id": p.id, "tab_id": p.tab, "workspace_id": "w1", "agent_status": p.status, "cwd": p.cwd, "tokens": p.tokens}
		if p.session != "" {
			m["agent_session"] = map[string]string{"value": p.session}
		}
		return m
	}
	runner := &commandtest.Fake{Handle: func(_ string, args []string) ([]byte, error) {
		switch args[0] + " " + args[1] {
		case "pane current":
			return json.Marshal(map[string]any{"result": map[string]any{"pane": getPane(state.panes[0])}})
		case "pane list":
			all := make([]map[string]any, 0, len(state.panes))
			for _, p := range state.panes {
				all = append(all, getPane(p))
			}
			return json.Marshal(map[string]any{"result": map[string]any{"panes": all}})
		case "tab get":
			return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]any{"tab_id": args[2], "label": state.labels[args[2]]}}})
		case "tab rename":
			state.labels[args[2]] = args[3]
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected herdr call")
		}
	}}
	cache := filepath.Join(root, "cache")
	getenv := func(key string) string {
		return map[string]string{"HOME": root, "XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome,
			"XDG_CACHE_HOME": cache}[key]
	}
	env := Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: getenv, Runner: runner, Now: time.Now}
	return h, state, env, filepath.Join(cache, "herdarchy", "tab-title")
}

func TestManagedTabTitleProjectionRepairsAndSkipsUnmanaged(t *testing.T) {
	t.Parallel()
	h, live, env, cache := newTitleTest(t, []titlePane{
		{id: "p-meta", tab: "t-meta", status: "working", session: "meta-session"},
		{id: "p-consult", tab: "t-consult", status: "idle", cwd: "/workspace/repo", tokens: map[string]string{consultToken: "1", consultTitleToken: "Planning room"}},
		{id: "p-shell", tab: "t-shell", status: "idle"},
	}, map[string]string{"t-meta": "corrupted", "t-consult": "stale", "t-shell": "zsh"})
	due := h.now().Add(time.Hour)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, role := range []store.RoleRecord{
			{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "p-meta", TabID: "t-meta", WorkspaceID: "w1", AgentKind: "codex"},
			{Role: "worker-a", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "p-child", TabID: "t-child", WorkspaceID: "w1", AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(role); err != nil {
				return err
			}
		}
		if err := tx.SetTurn(store.Meta, store.RoleTurn{Session: "meta-session", Turn: store.TurnBusy, UserAnswerBlocked: true}); err != nil {
			return err
		}
		_, err := tx.Send(store.Message{ID: "ask-child", From: "worker-a", To: store.Meta, Kind: store.KindAsk,
			Body: "Review an unrelated change", Wakes: true, Due: &due}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	syncAllManagedTabTitles(context.Background(), env)
	if live.labels["t-meta"] != "🤖 🚧 meta" || live.labels["t-consult"] != "💬 💤 Planning room" {
		t.Fatalf("managed projection labels = %v", live.labels)
	}
	if live.labels["t-shell"] != "zsh" {
		t.Fatalf("unmanaged labels changed: %v", live.labels)
	}
	if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tab-title cache path exists: %v", err)
	}
}

func TestRoleTabTitleHookGuardsAndSessionAttribution(t *testing.T) {
	for _, tc := range []struct {
		name, herdr, payload string
		rename               bool
	}{
		{"outside Herdr", "", `{"hook_event_name":"UserPromptSubmit","session_id":"session-one"}`, false},
		{"subagent", "1", `{"hook_event_name":"UserPromptSubmit","session_id":"session-one","agent_id":"agent-two"}`, false},
		{"wrong session", "1", `{"hook_event_name":"UserPromptSubmit","session_id":"session-two"}`, false},
		{"non-initial invocation", "1", `{"hook_event_name":"PreInvocation","session_id":"session-one","invocationNum":1}`, false},
		{"matching session", "1", `{"hook_event_name":"UserPromptSubmit","session_id":"session-one"}`, true},
	} {
		_, live, env, _ := newTitleTest(t, []titlePane{{id: "pane-one", tab: "tab-one", status: "idle", session: "session-one", tokens: map[string]string{consultToken: "1"}}}, map[string]string{"tab-one": "manual"})
		getenv := env.Getenv
		env.Stdin = bytes.NewBufferString(tc.payload)
		env.Getenv = func(key string) string {
			if key == "HERDR_ENV" {
				return tc.herdr
			}
			return getenv(key)
		}
		runTabTitleHook(context.Background(), env)
		want := map[bool]string{false: "manual", true: "💬 💤 consult"}[tc.rename]
		if got := live.labels["tab-one"]; got != want {
			t.Errorf("%s: label = %q, want %q", tc.name, got, want)
		}
	}
}
