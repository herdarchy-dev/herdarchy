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
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/tabtitle"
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
	envFailure, failureRenames := newEnv("✅ Inspect queue", "idle", "sess-1", true)
	if code := run(envFailure, map[string]any{"hook_event_name": "StopFailure", "session_id": "sess-1"}); code != ExitOK || len(*failureRenames) != 1 || (*failureRenames)[0][3] != "🚨 Inspect queue" {
		t.Fatalf("StopFailure: exit=%d renames=%v", code, *failureRenames)
	}
	envRetry, retryRenames := newEnv("🚨 Inspect queue", "working", "sess-1", true)
	if code := run(envRetry, map[string]any{"hook_event_name": "PreInvocation", "session_id": "sess-1", "invocationNum": 1}); code != ExitOK || len(*retryRenames) != 0 {
		t.Fatalf("non-initial PreInvocation cleared error: exit=%d renames=%v", code, *retryRenames)
	}
	if code := run(envRetry, map[string]any{"hook_event_name": "PreInvocation", "session_id": "sess-1", "invocationNum": 0}); code != ExitOK ||
		len(*retryRenames) != 1 || (*retryRenames)[0][3] != "🚧 Inspect queue" {
		t.Fatalf("next-turn PreInvocation: exit=%d renames=%v", code, *retryRenames)
	}
}

func newModelRequestTitleTest(t *testing.T) (*harness, Env, hook, *string, *[]string) {
	t.Helper()
	h := newMailHarness(t)
	label := "zsh"
	var renamed []string
	h.runner.Handle = func(_ string, args []string) ([]byte, error) {
		if len(args) < 2 {
			return nil, errors.New("unexpected herdr call")
		}
		switch args[0] + " " + args[1] {
		case "pane current":
			return json.Marshal(map[string]any{"result": map[string]any{"pane": map[string]any{
				"pane_id": workerPane, "tab_id": "w1:t2", "workspace_id": "w1", "agent_status": "working",
				"agent_session": map[string]string{"value": "codex-s1"}, "terminal_title_stripped": "codex",
			}}})
		case "tab get":
			return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]any{
				"tab_id": "w1:t2", "workspace_id": "w1", "label": label,
			}}})
		case "tab rename":
			label = args[3]
			renamed = append(renamed, label)
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected herdr call")
		}
	}
	envMap := map[string]string{
		"HOME": h.home(), "XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome,
		"XDG_CACHE_HOME": filepath.Join(filepath.Dir(h.stateHome), "cache"),
		"HERDR_ENV":      "1", "HERDR_PANE_ID": workerPane,
	}
	env := Env{Getenv: func(k string) string { return envMap[k] }, Runner: h.runner, Now: h.now}
	d, f := loadDeployment(env)
	if f != nil {
		t.Fatal(f)
	}
	return h, env, hook{d: d, role: "w1", paneID: workerPane, host: hostCodex}, &label, &renamed
}

func TestModelRequestClearsCachedAPIErrorTabTitle(t *testing.T) {
	t.Parallel()
	_, env, h, label, renamed := newModelRequestTitleTest(t)
	in := hookInput{SessionID: "codex-s1", PromptID: "turn-1", Status: "failed", Error: "temporary failure"}
	if err := modelRequestHook(context.Background(), env, h, in); err != nil || !strings.HasPrefix(*label, "🚨 ") {
		t.Fatalf("failed request: label=%q err=%v", *label, err)
	}
	failedLabel, renameCount := *label, len(*renamed)
	in.Status = "completed"
	if err := modelRequestHook(context.Background(), env, h, in); err != nil || *label != strings.Replace(failedLabel, "🚨 ", "🚧 ", 1) || len(*renamed) != renameCount+1 {
		t.Fatalf("successful retry: label=%q renames=%v err=%v", *label, *renamed, err)
	}

	in.PromptID, in.Status = "turn-2", "failed"
	if err := modelRequestHook(context.Background(), env, h, in); err != nil {
		t.Fatal(err)
	}
	*label = "manual label"
	renameCount = len(*renamed)
	in.Status = "completed"
	if err := modelRequestHook(context.Background(), env, h, in); err != nil || *label != "manual label" || len(*renamed) != renameCount {
		t.Fatalf("manual rename was replaced: label=%q renames=%v err=%v", *label, *renamed, err)
	}
}

func TestModelRequestSuccessSkipsHerdrWithoutCachedAPIError(t *testing.T) {
	for _, event := range []string{"", "UserPromptSubmit"} {
		name := "other event"
		if event == "" {
			name = "no cache"
		}
		t.Run(name, func(t *testing.T) {
			h, env, hk, _, _ := newModelRequestTitleTest(t)
			if event != "" {
				path, err := tabTitleCachePath(env.Getenv, workerPane, "codex-s1", true)
				if err != nil {
					t.Fatal(err)
				}
				saveTabTitleCache(path, tabTitleCache{SessionID: "codex-s1", Event: event})
			}
			before := len(h.runner.Calls())
			if err := modelRequestHook(context.Background(), env, hk, hookInput{SessionID: "codex-s1", Status: "completed"}); err != nil {
				t.Fatal(err)
			}
			if got := len(h.runner.Calls()); got != before {
				t.Fatalf("successful request made %d herdr calls", got-before)
			}
		})
	}
}

func TestRoleTabTitleTrackedRolesAndHerdrEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ role, tier, label, want string }{
		{"meta", store.TierMeta, "🤖 Meta", "🤖 🚧 meta"},
		{"lead-demo", store.TierLead, "zsh", "🤖 🚧 lead-demo"},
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
			if code := Run(context.Background(), []string{"role", "tab-title", "--herdr-event"}, env); code != ExitOK || !strings.HasSuffix(currentLabel, "✋ 承認または入力待ち") {
				t.Fatalf("event blocked exit=%d label=%q", code, currentLabel)
			}
			currentStatus = "working"
			if code := Run(context.Background(), []string{"role", "tab-title", "--herdr-event"}, env); code != ExitOK || currentLabel != tc.want {
				t.Fatalf("event working exit=%d label=%q want=%q", code, currentLabel, tc.want)
			}
		})
	}
}

func TestTabTitleCacheIsScopedToPaneAndSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, role := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1"},
			{Role: "lead-demo", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w2:p2", TabID: "w2:t2", WorkspaceID: "w2"},
		} {
			if _, err := tx.AdoptRole(role); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	sessionID := "shared-session"
	metaLabel, leadLabel := "🤖 🚧 meta", "🤖 🚧 lead-demo"
	envMap := map[string]string{
		"HOME": h.home(), "XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome,
		"XDG_CACHE_HOME": filepath.Join(filepath.Dir(h.stateHome), "cache"),
		"HERDR_ENV":      "1", "HERDR_PANE_ID": "w1:p1",
	}
	getenv := func(key string) string { return envMap[key] }
	var renames []string
	h.runner.Handle = func(_ string, args []string) ([]byte, error) {
		switch args[0] + " " + args[1] {
		case "pane current":
			return []byte(`{"result":{"pane":{"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle","agent_session":{"value":"shared-session"}}}}`), nil
		case "tab get":
			return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]any{"tab_id": "w1:t1", "label": metaLabel}}})
		case "tab rename":
			metaLabel = args[3]
			renames = append(renames, metaLabel)
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected Herdr call: " + strings.Join(args, " "))
		}
	}
	env := Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: getenv, Runner: h.runner, Now: h.now}

	metaCache, err := tabTitleCachePath(getenv, "w1:p1", sessionID, true)
	if err != nil {
		t.Fatal(err)
	}
	leadCache, err := tabTitleCachePath(getenv, "w2:p2", sessionID, true)
	if err != nil {
		t.Fatal(err)
	}
	if metaCache == leadCache {
		t.Fatal("different panes with the same session ID shared a cache path")
	}
	saveTabTitleCache(metaCache, tabTitleCache{PaneID: "w2:p2", SessionID: sessionID, LastLabel: leadLabel})
	if state := loadTabTitleCache(metaCache, "w1:p1"); state != (tabTitleCache{}) {
		t.Fatalf("mismatched-pane cache entry was accepted: %+v", state)
	}

	cacheManagedTabTitle(env, "w1:p1", &herdr.AgentSession{Value: sessionID}, metaLabel, "meta", "working")
	cacheManagedTabTitle(env, "w2:p2", &herdr.AgentSession{Value: sessionID}, leadLabel, "lead-demo", "working")
	metaState := loadTabTitleCache(metaCache, "w1:p1")
	if metaState.PaneID != "w1:p1" || metaState.LastLabel != metaLabel {
		t.Fatalf("meta cache after lead update = %+v", metaState)
	}
	if !tabtitle.CanReplace(metaLabel, metaState.LastLabel, "meta", store.TierMeta) {
		t.Fatal("lead-demo cache update prevented replacing meta's managed label")
	}
	if leadState := loadTabTitleCache(leadCache, "w2:p2"); leadState.PaneID != "w2:p2" || leadState.LastLabel != leadLabel {
		t.Fatalf("lead cache = %+v", leadState)
	}

	syncTabTitleHook(context.Background(), env, tabTitleHookPayload{HookEventName: "Stop", SessionID: sessionID})
	if metaLabel != "🤖 ✅ meta" || !slices.Equal(renames, []string{metaLabel}) {
		t.Fatalf("meta label after lead-demo cache write = %q, renames = %v", metaLabel, renames)
	}
}

func TestRoleTabTitleHerdrEventRepairsMetaAndLeadWithoutCache(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude"},
			{Role: "lead-num", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w2:p1", TabID: "w2:t1", WorkspaceID: "w2", AgentKind: "codex"},
			{Role: "lead-bare", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w3:p1", TabID: "w3:t1", WorkspaceID: "w3", AgentKind: "agy"},
			{Role: "lead-custom", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w4:p1", TabID: "w4:t1", WorkspaceID: "w4", AgentKind: "claude"},
			{Role: "lead-manual", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w5:p1", TabID: "w5:t1", WorkspaceID: "w5", AgentKind: "claude"},
		} {
			if _, err := tx.AdoptRole(r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{
		"w1:t1": "1",
		"w2:t1": "1",
		"w3:t1": "lead-bare",
		"w4:t1": "🤖 Custom Lead",
		"w5:t1": "release-prep",
		"w6:t1": "zsh", "w7:t1": "codex", "w8:t1": "agy",
	}
	renames := map[string]string{}
	h.runner.Handle = func(_ string, args []string) ([]byte, error) {
		switch args[0] + " " + args[1] {
		case "pane list":
			return []byte(`{"result":{"panes":[
				{"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},
				{"pane_id":"w2:p1","tab_id":"w2:t1","workspace_id":"w2","agent_status":"working"},
				{"pane_id":"w3:p1","tab_id":"w3:t1","workspace_id":"w3","agent_status":"done"},
				{"pane_id":"w4:p1","tab_id":"w4:t1","workspace_id":"w4","agent_status":"idle"},
				{"pane_id":"w5:p1","tab_id":"w5:t1","workspace_id":"w5","agent_status":"idle"},
				{"pane_id":"w6:p1","tab_id":"w6:t1","workspace_id":"w6","agent":"claude","agent_status":"idle","terminal_title_stripped":"demo","agent_session":{"agent":"claude","kind":"claude","value":"session-claude"}}, {"pane_id":"w7:p1","tab_id":"w7:t1","workspace_id":"w7","agent":"codex","agent_status":"done","terminal_title_stripped":"demo","agent_session":{"agent":"codex","kind":"codex","value":"session-codex"}}, {"pane_id":"w8:p1","tab_id":"w8:t1","workspace_id":"w8","agent":"agy","agent_status":"working","terminal_title_stripped":"demo","agent_session":{"agent":"agy","kind":"agy","value":"session-agy"}}
			]}}`), nil
		case "tab get":
			return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]any{"tab_id": args[2], "label": labels[args[2]]}}})
		case "tab rename":
			labels[args[2]] = args[3]
			renames[args[2]] = args[3]
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected")
		}
	}
	envMap := map[string]string{"HOME": filepath.Dir(h.configHome), "XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome, "XDG_CACHE_HOME": filepath.Join(filepath.Dir(h.configHome), ".cache")}
	env := Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: func(k string) string { return envMap[k] }, Runner: h.runner, Now: h.now}
	if code := Run(context.Background(), []string{"role", "tab-title", "--herdr-event"}, env); code != ExitOK {
		t.Fatalf("exit=%d", code)
	}
	if renames["w1:t1"] != "🤖 💤 meta" || renames["w2:t1"] != "🤖 🚧 lead-num" || renames["w3:t1"] != "🤖 ✅ lead-bare" ||
		renames["w6:t1"] != "💤 demo" || renames["w7:t1"] != "✅ demo" || renames["w8:t1"] != "🚧 demo" || len(renames) != 6 {
		t.Fatalf("renames = %v", renames)
	}
}

func TestConsultTabTitleLifecycleKeepsExplicitLabel(t *testing.T) {
	for _, mode := range []string{"hook", "herdr event"} {
		t.Run(mode, func(t *testing.T) {
			h := newHarness(t)
			h.config(soloConfig)
			h.init("solo")
			status, label := "working", "💬 💤 consultation"
			var renames []string
			h.runner.Handle = func(_ string, args []string) ([]byte, error) {
				pane := map[string]any{
					"pane_id": "w1:p2", "tab_id": "w1:t2", "workspace_id": "w1", "agent_status": status,
					"terminal_title_stripped": "codex exec --resume noisy-session", "cwd": "/workspace/repo",
					"tokens":        map[string]string{consultToken: "1", consultTitleToken: "consultation"},
					"agent_session": map[string]string{"value": "consult-session"},
				}
				switch args[0] + " " + args[1] {
				case "agent list":
					return []byte(`{"result":{"agents":[]}}`), nil
				case "pane current":
					return json.Marshal(map[string]any{"result": map[string]any{"pane": pane}})
				case "pane list":
					return json.Marshal(map[string]any{"result": map[string]any{"panes": []any{pane}}})
				case "tab get":
					return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]any{"tab_id": "w1:t2", "label": label}}})
				case "tab rename":
					label = args[3]
					renames = append(renames, label)
					return []byte(`{"result":{"ok":true}}`), nil
				default:
					return nil, errors.New("unexpected Herdr call: " + strings.Join(args, " "))
				}
			}
			envMap := map[string]string{
				"HOME": h.home(), "XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome,
				"XDG_CACHE_HOME": filepath.Join(filepath.Dir(h.stateHome), "cache"),
				"HERDR_ENV":      "1", "HERDR_PANE_ID": "w1:p2",
			}
			env := Env{Stdout: &bytes.Buffer{}, Stderr: &bytes.Buffer{}, Getenv: func(k string) string { return envMap[k] }, Runner: h.runner, Now: h.now}
			type transition struct{ status, event, want string }
			var transitions []transition
			if mode == "hook" {
				transitions = []transition{
					{"working", "UserPromptSubmit", "💬 🚧 consultation"},
					{"blocked", "PostToolUse", "💬 ✋ 承認または入力待ち"},
					{"done", "Stop", "💬 ✅ consultation"},
					{"idle", "ModelRequestOK", "💬 🚧 consultation"},
					{"error", "APIError", "💬 🚨 consultation"},
				}
			} else {
				transitions = []transition{
					{"working", "", "💬 🚧 consultation"},
					{"blocked", "", "💬 ✋ 承認または入力待ち"},
					{"done", "", "💬 ✅ consultation"},
					{"idle", "", "💬 💤 consultation"},
					{"api_error", "", "💬 🚨 consultation"},
				}
			}
			for _, step := range transitions {
				status = step.status
				if mode == "hook" {
					raw, _ := json.Marshal(map[string]any{"hook_event_name": step.event, "session_id": "consult-session"})
					env.Stdin = bytes.NewReader(raw)
					if code := Run(context.Background(), []string{"role", "tab-title"}, env); code != ExitOK {
						t.Fatalf("hook event %s exit=%d", step.event, code)
					}
				} else if code := Run(context.Background(), []string{"role", "tab-title", "--herdr-event"}, env); code != ExitOK {
					t.Fatalf("herdr event for %s exit=%d", step.status, code)
				}
				if label != step.want {
					t.Fatalf("%s %s label=%q want=%q", mode, step.status, label, step.want)
				}
			}

			previousLabel := label
			label = "my custom consultation tab"
			if tabtitle.CanReplace(label, previousLabel, "", "consult") {
				t.Fatal("CanReplace allowed replacement of a manual consultation label")
			}
			renameCount := len(renames)
			status = "working"
			if mode == "hook" {
				raw, _ := json.Marshal(map[string]any{"hook_event_name": "UserPromptSubmit", "session_id": "consult-session"})
				env.Stdin = bytes.NewReader(raw)
				if code := Run(context.Background(), []string{"role", "tab-title"}, env); code != ExitOK {
					t.Fatalf("manual rename hook exit=%d", code)
				}
			} else if code := Run(context.Background(), []string{"role", "tab-title", "--herdr-event"}, env); code != ExitOK {
				t.Fatalf("manual rename event exit=%d", code)
			}
			if label != "my custom consultation tab" || len(renames) != renameCount {
				t.Fatalf("%s overwrote manual rename: label=%q renames=%v", mode, label, renames)
			}
		})
	}
}
