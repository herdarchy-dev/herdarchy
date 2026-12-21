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
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestRoleTabTitleHookLifecycleAndGuards(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	envMap := map[string]string{
		"HOME": home, "XDG_CACHE_HOME": filepath.Join(home, ".cache"),
		"XDG_STATE_HOME": filepath.Join(home, ".local", "state"), "HERDR_ENV": "1",
	}
	newEnv := func(label, status, sessionID string, herdrOn bool) (Env, *[][]string) {
		var renames [][]string
		runner := &commandtest.Fake{Handle: func(_ string, args []string) ([]byte, error) {
			switch args[0] + " " + args[1] {
			case "pane current":
				return json.Marshal(map[string]any{"result": map[string]any{"pane": map[string]any{
					"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "agent_status": status,
					"agent_session": map[string]string{"value": sessionID},
				}}})
			case "tab get":
				return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]any{
					"tab_id": "w1:t2", "workspace_id": "w1", "label": label,
				}}})
			case "tab rename":
				renames = append(renames, append([]string(nil), args...))
				return []byte(`{"result":{"ok":true}}`), nil
			default:
				return nil, errors.New("unexpected herdr call")
			}
		}}
		getenv := func(k string) string {
			if k == "HERDR_ENV" && !herdrOn {
				return ""
			}
			return envMap[k]
		}
		return Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: getenv, Runner: runner, Now: time.Now}, &renames
	}
	run := func(env Env, payload map[string]any) int {
		raw, _ := json.Marshal(payload)
		env.Stdin = bytes.NewReader(raw)
		return Run(context.Background(), []string{"role", "tab-title"}, env)
	}

	// Non-HERDR_ENV, subagent (agent_id), and mismatched session are silent no-ops.
	for _, tc := range []struct {
		name    string
		herdrOn bool
		payload map[string]any
	}{
		{"outside herdr", false, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "owner-1", "prompt": "Ignore"}},
		{"subagent", true, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "owner-1", "agent_id": "sub-1", "prompt": "Sub"}},
		{"wrong session", true, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "other-1", "prompt": "Other"}},
	} {
		env, renames := newEnv("zsh", "working", "owner-1", tc.herdrOn)
		if code := run(env, tc.payload); code != ExitOK || len(*renames) != 0 {
			t.Fatalf("%s: exit=%d renames=%v", tc.name, code, *renames)
		}
	}

	// UserPromptSubmit -> manual rename protected -> Stop -> stale PostToolUse skipped.
	env, renames := newEnv("zsh", "working", "sess-1", true)
	if code := run(env, map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "sess-1", "prompt": "Inspect queue"}); code != ExitOK ||
		len(*renames) != 1 || !slices.Equal((*renames)[0], []string{"tab", "rename", "w1:t2", "🚧 Inspect queue"}) {
		t.Fatalf("submit: exit=%d renames=%v", code, *renames)
	}
	envManual, manualRenames := newEnv("custom-label", "idle", "sess-1", true)
	if code := run(envManual, map[string]any{"hook_event_name": "Stop", "session_id": "sess-1"}); code != ExitOK || len(*manualRenames) != 0 {
		t.Fatalf("manual rename not protected: exit=%d renames=%v", code, *manualRenames)
	}
	envStop, stopRenames := newEnv("🚧 Inspect queue", "idle", "sess-1", true)
	if code := run(envStop, map[string]any{"hook_event_name": "Stop", "session_id": "sess-1"}); code != ExitOK ||
		len(*stopRenames) != 1 || !slices.Equal((*stopRenames)[0], []string{"tab", "rename", "w1:t2", "✅ Inspect queue"}) {
		t.Fatalf("stop: exit=%d renames=%v", code, *stopRenames)
	}
	envPost, postRenames := newEnv("✅ Inspect queue", "working", "sess-1", true)
	if code := run(envPost, map[string]any{"hook_event_name": "PostToolUse", "session_id": "sess-1"}); code != ExitOK || len(*postRenames) != 0 {
		t.Fatalf("PostToolUse after Stop should be skipped: exit=%d renames=%v", code, *postRenames)
	}
}

func TestRoleTabTitleTrackedRolesAndHerdrEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ role, tier, label, want string }{
		{"meta", store.TierMeta, "🤖 Meta", "🤖 🚧 meta: Plan sprint"},
		{"lead-demo", store.TierLead, "zsh", "🤖 🚧 lead-demo: Plan sprint"},
		{"worker-a", store.TierWorker, "zsh", "🚧 worker-a: Plan sprint"},
	} {
		t.Run(tc.tier, func(t *testing.T) {
			h := newHarness(t)
			h.config(soloConfig)
			h.init("solo")
			due := h.now().Add(time.Hour)
			if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
				parent, from := "meta", "meta"
				if tc.role == "meta" {
					parent, from = "", "lead-sender"
				}
				if _, err := tx.AdoptRole(store.RoleRecord{Role: tc.role, ParentRole: parent, Tier: tc.tier, Machine: "local", PaneID: "w1:p2", TabID: "w1:t2", WorkspaceID: "w1", AgentKind: "codex"}); err != nil {
					return err
				}
				if tc.role == "meta" {
					if _, err := tx.AdoptRole(store.RoleRecord{Role: "lead-sender", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w1:p3", TabID: "w1:t3", WorkspaceID: "w1", AgentKind: "codex"}); err != nil {
						return err
					}
				} else if _, err := tx.AdoptRole(store.RoleRecord{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p0", TabID: "w1:t0", WorkspaceID: "w1", AgentKind: "claude"}); err != nil {
					return err
				}
				_, err := tx.Send(store.Message{ID: "ask-1", From: from, To: tc.role, Kind: store.KindAsk, Body: "Plan sprint", Wakes: true, Due: &due}, "test")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			cacheDir := filepath.Join(filepath.Dir(h.configHome), ".cache")
			currentLabel, currentStatus, sess := tc.label, "working", "sess-"+tc.tier
			var renames []string
			h.runner.Handle = func(_ string, args []string) ([]byte, error) {
				pane := map[string]any{"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "agent_status": currentStatus, "agent_session": map[string]string{"value": sess}}
				switch args[0] + " " + args[1] {
				case "pane current":
					return json.Marshal(map[string]any{"result": map[string]any{"pane": pane}})
				case "pane list":
					return json.Marshal(map[string]any{"result": map[string]any{"panes": []map[string]any{pane}}})
				case "tab get":
					return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]any{"tab_id": "w1:t2", "workspace_id": "w1", "label": currentLabel}}})
				case "tab rename":
					currentLabel = args[3]
					renames = append(renames, args[3])
					return []byte(`{"result":{"ok":true}}`), nil
				default:
					return nil, errors.New("unexpected")
				}
			}
			envMap := map[string]string{"HOME": filepath.Dir(h.configHome), "XDG_STATE_HOME": h.stateHome, "XDG_CACHE_HOME": cacheDir, "HERDR_ENV": "1"}
			raw, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": sess, "prompt": "ignored"})
			env := Env{Stdin: bytes.NewReader(raw), Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: func(k string) string { return envMap[k] }, Runner: h.runner, Now: h.now}
			if code := Run(context.Background(), []string{"role", "tab-title"}, env); code != ExitOK || len(renames) != 1 || renames[0] != tc.want {
				t.Fatalf("hook exit=%d renames=%v, want [%q]", code, renames, tc.want)
			}
			currentStatus = "blocked"
			if code := Run(context.Background(), []string{"role", "tab-title", "--herdr-event"}, env); code != ExitOK || !strings.HasSuffix(currentLabel, "⛔ 承認または入力待ち") {
				t.Fatalf("event blocked exit=%d label=%q", code, currentLabel)
			}
			currentStatus = "working"
			if code := Run(context.Background(), []string{"role", "tab-title", "--herdr-event"}, env); code != ExitOK || currentLabel != tc.want {
				t.Fatalf("event working exit=%d label=%q want=%q", code, currentLabel, tc.want)
			}
		})
	}
}

func TestRoleTabTitleRespectsHerdrBinPath(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var bins []string
	runner := &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		bins = append(bins, name)
		switch args[0] + " " + args[1] {
		case "pane current":
			return []byte(`{"result":{"pane":{"pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working","agent_session":{"value":"sess-bin"}}}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[{"pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working","agent_session":{"value":"sess-bin"}}]}}`), nil
		case "tab get":
			return []byte(`{"result":{"tab":{"tab_id":"w1:t2","workspace_id":"w1","label":"zsh"}}}`), nil
		case "tab rename":
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected herdr call")
		}
	}}
	envMap := map[string]string{
		"HOME":           home,
		"XDG_CACHE_HOME": filepath.Join(home, ".cache"),
		"XDG_STATE_HOME": filepath.Join(home, ".local", "state"),
		"HERDR_ENV":      "1",
		"HERDR_BIN_PATH": "/opt/custom/herdr",
	}
	raw, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "sess-bin", "prompt": "Run checks"})
	env := Env{
		Stdin:  bytes.NewReader(raw),
		Stdout: &bytes.Buffer{},
		Stderr: &bytes.Buffer{},
		Getenv: func(k string) string { return envMap[k] },
		Runner: runner,
		Now:    time.Now,
	}
	if code := Run(context.Background(), []string{"role", "tab-title"}, env); code != ExitOK {
		t.Fatalf("hook exit=%d", code)
	}
	if len(bins) == 0 {
		t.Fatal("expected herdr calls")
	}
	for _, b := range bins {
		if b != "/opt/custom/herdr" {
			t.Fatalf("hook invoked %q, want /opt/custom/herdr (all=%v)", b, bins)
		}
	}
	bins = nil
	if code := Run(context.Background(), []string{"role", "tab-title", "--herdr-event"}, env); code != ExitOK {
		t.Fatalf("event exit=%d", code)
	}
	if len(bins) == 0 {
		t.Fatal("expected herdr event calls")
	}
	for _, b := range bins {
		if b != "/opt/custom/herdr" {
			t.Fatalf("event invoked %q, want /opt/custom/herdr (all=%v)", b, bins)
		}
	}
}
