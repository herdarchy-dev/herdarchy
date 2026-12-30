package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type titlePane struct {
	id, tab, status, session string
	tokens                   map[string]string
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
		m := map[string]any{"pane_id": p.id, "tab_id": p.tab, "workspace_id": "w1", "agent_status": p.status, "tokens": p.tokens}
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
		case "pane report-metadata":
			for i, p := range state.panes {
				if p.id != args[2] {
					continue
				}
				tokens := maps.Clone(p.tokens)
				if tokens == nil {
					tokens = map[string]string{}
				}
				if name, value, _ := strings.Cut(args[6], "="); args[5] == "--token" {
					tokens[name] = value
				} else {
					delete(tokens, name)
				}
				state.panes[i].tokens = tokens
			}
			return []byte(`{"result":{"type":"ok"}}`), nil
		case "agent list":
			return []byte(`{"result":{"agents":[]}}`), nil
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
		return map[string]string{"HOME": root, "XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome, "HERDR_ENV": "1",
			"XDG_CACHE_HOME": cache}[key]
	}
	env := Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: getenv, Runner: runner, Now: time.Now}
	return h, state, env, filepath.Join(cache, "herdarchy", "tab-title")
}

func TestManagedTabTitleProjectionRepairsAndSkipsUnmanaged(t *testing.T) {
	t.Parallel()
	h, live, env, cache := newTitleTest(t, []titlePane{
		{id: "p-meta", tab: "t-meta", status: "working", session: "meta-session"},
		{id: "p-consult", tab: "t-consult", status: "idle", tokens: map[string]string{consultToken: "1", consultTitleToken: "Planning room"}},
		{id: "p-shell", tab: "t-shell", status: "idle"},
		{id: "p-closed", tab: "t-closed", status: "idle"},
	}, map[string]string{"t-meta": "corrupted", "t-consult": "stale", "t-shell": "zsh", "t-closed": "my-notes"})
	due := h.now().Add(time.Hour)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, role := range []store.RoleRecord{
			{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "p-meta", TabID: "t-meta", WorkspaceID: "w1", AgentKind: "codex"},
			{Role: "worker-a", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "p-child", TabID: "t-child", WorkspaceID: "w1", AgentKind: "codex"},
			{Role: "worker-closed", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "p-closed", TabID: "t-closed", WorkspaceID: "w1", AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(role); err != nil {
				return err
			}
		}
		if _, err := tx.CollectRole("worker-closed", true, true); err != nil {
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
	if live.labels["t-shell"] != "zsh" || live.labels["t-closed"] != "my-notes" {
		t.Fatalf("unmanaged labels changed: %v", live.labels)
	}
	if _, err := os.Stat(cache); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("tab-title cache path exists: %v", err)
	}
}

func TestRoleTabTitleHookGuardsAndSessionAttribution(t *testing.T) {
	_, live, env, _ := newTitleTest(t, []titlePane{{id: "pane-one", tab: "tab-one", status: "idle", session: "session-one", tokens: map[string]string{consultToken: "1"}}}, map[string]string{"tab-one": "manual"})
	env.Stdin = bytes.NewBufferString(`{"hook_event_name":"UserPromptSubmit","session_id":"session-two"}`)
	runTabTitleHook(context.Background(), env)
	wrongSessionLabel := live.labels["tab-one"]
	env.Stdin = bytes.NewBufferString(`{"hook_event_name":"UserPromptSubmit","session_id":"session-one"}`)
	runTabTitleHook(context.Background(), env)
	if wrongSessionLabel != "manual" || live.labels["tab-one"] != "💬 💤 consult" {
		t.Fatalf("wrong/matching session labels = %q / %q", wrongSessionLabel, live.labels["tab-one"])
	}
}

func withEnv(env Env, values map[string]string) Env {
	base := env.Getenv
	env.Getenv = func(key string) string {
		if v, ok := values[key]; ok {
			return v
		}
		return base(key)
	}
	return env
}

func TestQuestionToolHooksSetAndClearTheBadge(t *testing.T) {
	for _, tc := range []struct{ host, format string }{
		{"claude", `{"hook_event_name":%q,"session_id":"shared","tool_name":"AskUserQuestion"}`},
		{"codex", `{"hook_event_name":%q,"session_id":"shared","tool_name":"request_user_input"}`},
		{"agy", `{"hookEventName":%q,"conversationId":"shared","toolCall":{"name":"ask_question","args":{}}}`},
	} {
		t.Run(tc.host, func(t *testing.T) {
			// The other pane reports the hook's session; HERDR_PANE_ID decides.
			consult := func() map[string]string { return map[string]string{consultToken: "1", consultTitleToken: "Plan"} }
			_, live, env, _ := newTitleTest(t, []titlePane{
				{id: "p-other", tab: "t-other", status: "idle", session: "shared", tokens: consult()},
				{id: "p-ask", tab: "t-ask", status: "working", session: "own", tokens: consult()},
			}, map[string]string{"t-other": "💬 💤 Plan", "t-ask": "💬 🚧 Plan"})
			env = withEnv(env, map[string]string{"HERDR_PANE_ID": "p-ask"})
			step := func(env Env, name, stdin, status, wantToken, wantLabel string) {
				t.Helper()
				live.panes[1].status = status
				env.Stdin = strings.NewReader(stdin)
				args := []string{"role", "tab-title"}
				if stdin == "" {
					args = append(args, "--herdr-event")
				}
				if code := Run(context.Background(), args, env); code != ExitOK {
					t.Fatalf("%s: exit %d", name, code)
				}
				if got := live.panes[1].tokens[questionToken]; got != wantToken || live.labels["t-ask"] != wantLabel {
					t.Fatalf("%s: token %q, label %q; want %q, %q", name, got, live.labels["t-ask"], wantToken, wantLabel)
				}
				if out := env.Stdout.(*bytes.Buffer).String(); out != "" || live.labels["t-other"] != "💬 💤 Plan" {
					t.Fatalf("%s: stdout %q, other label %q", name, out, live.labels["t-other"])
				}
			}
			pre, post := fmt.Sprintf(tc.format, "PreToolUse"), fmt.Sprintf(tc.format, "PostToolUse")
			step(withEnv(env, map[string]string{"HERDARCHY_REVIEW": "1"}), "review", pre, "working", "", "💬 🚧 Plan")
			step(env, "other tool", `{"hook_event_name":"PreToolUse","session_id":"own","tool_name":"Bash"}`, "working", "", "💬 🚧 Plan")
			step(env, "pre", pre, "working", "1", "💬 ❓ Plan")
			step(env, "idle event", "", "idle", "1", "💬 ❓ Plan")
			step(env, "post", post, "working", "", "💬 🚧 Plan")
			step(env, "pre again", pre, "idle", "1", "💬 ❓ Plan")
			step(env, "post while idle", post, "idle", "", "💬 💤 Plan")
		})
	}
}

func TestMailHooksClearStaleQuestion(t *testing.T) {
	for _, step := range hookSteps {
		for _, tc := range []struct{ name, review string }{{"role", ""}, {"consult", ""}, {"store fault", ""}, {"review", "1"}} {
			t.Run(step.name+" "+tc.name, func(t *testing.T) {
				tokens := map[string]string{questionToken: "1"}
				if tc.name != "role" {
					tokens[consultToken] = "1"
				}
				h, live, env, _ := newTitleTest(t, []titlePane{{id: "p-ask", tab: "t-ask", status: "idle", session: "s1", tokens: tokens}},
					map[string]string{"t-ask": "❓ stale"})
				if tc.name == "role" {
					if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
						_, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "p-ask", TabID: "t-ask", WorkspaceID: "w1", AgentKind: "claude"})
						return err
					}); err != nil {
						t.Fatal(err)
					}
				}
				env = withEnv(env, map[string]string{"HERDR_PANE_ID": "p-ask", "HERDARCHY_REVIEW": tc.review})
				wantCode := ExitOK
				if tc.name == "store fault" || tc.name == "consult" {
					wantCode = ExitError
				}
				if tc.name == "store fault" {
					env = withEnv(env, map[string]string{"XDG_STATE_HOME": filepath.Join(h.stateHome, "missing")})
				}
				env.Stdin = strings.NewReader(`{"session_id":"s1","prompt_id":"t1","prompt":"go","last_assistant_message":"done"}`)
				if code := runHook(context.Background(), env, step, hostClaude); code != wantCode {
					t.Fatalf("exit %d, want %d: %s", code, wantCode, env.Stderr)
				}
				keeps := tc.review == "1" || step.name == "start" || step.name == "model-request"
				if got := live.panes[0].tokens[questionToken] == "1"; got != keeps || strings.Contains(live.labels["t-ask"], "❓") != keeps {
					t.Fatalf("question kept %v, label %q; want kept %v", got, live.labels["t-ask"], keeps)
				}
			})
		}
	}
}
