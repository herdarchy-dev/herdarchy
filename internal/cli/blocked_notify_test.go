package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestBlockedNotifyEventDeduplicatesAndNotifiesAgainAfterRecovery(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.env = map[string]string{"XDG_CACHE_HOME": filepath.Join(h.stateHome, "cache")}
	seed, due := store.Seed{Target: "solo", MachineID: "local"}, h.now().Add(time.Hour)
	var parentAsk store.Message
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "w-test:p0", State: store.RoleActive},
			{Role: "lead-fixture", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w-test:p1", AgentKind: "codex", State: store.RoleActive},
			{Role: "worker-fixture", ParentRole: "lead-fixture", Tier: store.TierWorker, Machine: "local", PaneID: "w-test:p2", AgentKind: "codex", State: store.RoleActive},
		} {
			if _, err := tx.AdoptRole(r); err != nil {
				return err
			}
		}
		var err error
		parentAsk, err = tx.Send(store.Message{From: "lead-fixture", To: "worker-fixture", Kind: store.KindAsk, TaskID: "task-fixture", Body: "fixture task", Wakes: true, Due: &due}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	status, seq, prompts := "blocked", int64(10), 0
	h.runner = blockedNotifyTestRunner(t, &status, &seq, &prompts)
	run := func() {
		t.Helper()
		if code := h.run("role", "tab-title", "--herdr-event"); code != ExitOK {
			t.Fatalf("event exit=%d: %s", code, h.stderr.String())
		}
	}
	snapshot := func() ([]string, []string) {
		return h.rows("SELECT state||'|'||kind||'|'||wakes||'|'||COALESCE(re,'')||'|'||COALESCE(task_id,'')||'|'||body FROM messages WHERE sender='worker-fixture' AND recipient='lead-fixture' AND kind='ask' ORDER BY seq"),
			h.rows("SELECT role||'|'||decision||'|'||detail FROM enforcer_events WHERE enforcer='blocked_notify'")
	}
	run()
	tasks, events := snapshot()
	if len(tasks) != 1 || len(events) != 1 || events[0] != "worker-fixture|ok|notified lead-fixture" || !strings.HasPrefix(tasks[0], "sent|ask|1|"+parentAsk.ID+"|task-fixture|BLOCKED:") {
		t.Fatalf("notification: tasks=%v events=%v", tasks, events)
	}
	if prompts != 1 {
		t.Fatalf("parent prompts=%d", prompts)
	}
	for _, text := range []string{"worker-fixture", "w-test:p2", "codex", "needs approval"} {
		if !strings.Contains(tasks[0], text) || strings.Contains(tasks[0], "\x1b") {
			t.Errorf("unsanitized or incomplete ask: %q", tasks[0])
		}
	}
	cache := filepath.Join(h.env["XDG_CACHE_HOME"], "herdarchy", "blocked-notify.json")
	if info, err := os.Stat(cache); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cache mode=%v err=%v", info, err)
	}
	run()
	if tasks, events = snapshot(); len(tasks) != 1 || len(events) != 1 || prompts != 1 {
		t.Fatalf("duplicate: tasks=%d events=%d prompts=%d", len(tasks), len(events), prompts)
	}
	status, seq = "working", 11
	run()
	status, seq = "blocked", 12
	run()
	if tasks, events = snapshot(); len(tasks) != 2 || len(events) != 2 || prompts != 2 {
		t.Fatalf("new episode: tasks=%d events=%d prompts=%d", len(tasks), len(events), prompts)
	}
}

func TestBlockedNotifyMissingStoreIsNoop(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	status, seq, prompts := "blocked", int64(20), 0
	h.runner = blockedNotifyTestRunner(t, &status, &seq, &prompts)
	if code := h.run("role", "tab-title", "--herdr-event"); code != ExitOK || prompts != 0 {
		t.Fatalf("event exit=%d prompts=%d", code, prompts)
	}
}

func blockedNotifyTestRunner(t *testing.T, status *string, seq *int64, prompts *int) *commandtest.Fake {
	t.Helper()
	return &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch {
		case slices.Equal(args, []string{"pane", "list"}):
			return []byte(`{"result":{"panes":[{"pane_id":"w-test:p2","agent_status":"blocked"}]}}`), nil
		case slices.Equal(args, []string{"agent", "list"}):
			out, _ := json.Marshal(map[string]any{"result": map[string]any{"agents": []any{
				map[string]any{"name": "lead-fixture", "agent": "codex", "pane_id": "w-test:p1", "agent_status": "idle"},
				map[string]any{"name": "worker-fixture", "agent": "codex", "pane_id": "w-test:p2", "agent_status": *status, "revision": *seq + 100, "state_change_seq": *seq},
				map[string]any{"name": "meta", "agent": "claude", "pane_id": "w-test:p0", "agent_status": "blocked"},
				map[string]any{"name": "worker-stray", "agent": "codex", "pane_id": "w-test:p3", "agent_status": "blocked"},
			}}})
			return out, nil
		case args[0] == "pane" && args[1] == "read":
			if slices.Contains(args, "--lines") {
				if !slices.Equal(args, []string{"pane", "read", "w-test:p2", "--source", "visible", "--lines", "25"}) {
					t.Errorf("pane tail arguments = %v", args)
				}
				return []byte("\x1b[31mneeds approval\x1b[0m\n"), nil
			}
			return []byte("                                        \n› \n                                        \n"), nil
		case args[0] == "agent" && args[1] == "prompt":
			*prompts++
		}
		return []byte(`{"result":{"ok":true}}`), nil
	}}
}
