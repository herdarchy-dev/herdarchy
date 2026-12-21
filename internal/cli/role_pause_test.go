package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestRolePauseResumeAndSweepAutoClear(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome), "HERDR_PANE_ID": "p-worker"}
	h.config(soloConfig)
	h.init("solo")
	ctx, root, seed, now := context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now()
	if err := store.Write(ctx, root, seed, now, func(tx *store.Tx) error {
		for _, rec := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "p-meta", AgentKind: "claude"},
			{Role: "worker-codex-alpha", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-worker", AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(rec); err != nil {
				return err
			}
		}
		due := now.Add(2 * time.Hour)
		_, err := tx.Send(store.Message{From: "meta", To: "worker-codex-alpha", Kind: store.KindAsk, Due: &due, Body: "Check build"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var prompts []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"p-meta","agent_status":"idle"},{"name":"worker-codex-alpha","agent":"codex","pane_id":"p-worker","agent_status":"idle"}]}}`), nil
		case "pane read":
			return []byte(testCodexIdlePane), nil
		case "agent prompt":
			prompts = append(prompts, args[2])
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, nil
	}
	// Reject invalid or past --until.
	for _, bad := range []string{"bad", now.Add(-time.Minute).UTC().Format(time.RFC3339)} {
		if code, doc := h.result("role", "pause", "--until", bad); code != ExitError || doc["outcome"] == "ok" {
			t.Fatalf("expected --until %q refusal: %d %v", bad, code, doc)
		}
	}
	// Pause using HERDR_PANE_ID default.
	until := now.Add(30 * time.Minute).UTC().Format(time.RFC3339)
	code, doc := h.result("role", "pause", "--until", until, "--reason", "quota wait")
	if code != ExitOK || doc["data"].(map[string]any)["role"] != "worker-codex-alpha" {
		t.Fatalf("role pause failed: %d %v", code, doc)
	}
	// While now < paused_until: 2 sweep passes emit 0 unread/silent alarms and 0 nudges.
	for _, dt := range []time.Duration{time.Minute, 2 * time.Minute} {
		h.at = now.Add(dt)
		if h.run("mail", "sweep", "--json") != ExitOK || strings.Contains(h.stdout.String(), `"unread"`) || strings.Contains(h.stdout.String(), `"silent"`) {
			t.Fatalf("paused sweep emitted alert: %s %s", h.stdout.String(), h.stderr.String())
		}
	}
	if len(prompts) != 0 {
		t.Fatalf("paused role must not be nudged, got %v", prompts)
	}
	assertCleared := func(label string) {
		t.Helper()
		if got := h.rows(`SELECT coalesce(paused_until, ''), pause_reason FROM roles WHERE role = 'worker-codex-alpha'`); len(got) != 1 || got[0] != "|" {
			t.Fatalf("%s: pause not cleared: %v", label, got)
		}
	}
	// At now >= paused_until: mail sweep auto-clears pause and nudges once.
	h.at = now.Add(30 * time.Minute)
	if h.run("mail", "sweep", "--json") != ExitOK {
		t.Fatalf("expired sweep failed: %s", h.stderr.String())
	}
	assertCleared("expired sweep")
	if strings.Join(prompts, ",") != "p-worker" {
		t.Fatalf("expired sweep must wake role once, got %v", prompts)
	}
	// Pause explicitly via --role, verify manual resume clears immediately and nudges.
	prompts = nil
	if code, doc := h.result("role", "pause", "--role", "worker-codex-alpha", "--until", h.at.Add(time.Hour).UTC().Format(time.RFC3339)); code != ExitOK {
		t.Fatalf("explicit role pause failed: %d %v", code, doc)
	}
	if code, doc := h.result("role", "resume", "--role", "worker-codex-alpha"); code != ExitOK {
		t.Fatalf("role resume failed: %d %v", code, doc)
	}
	assertCleared("resume")
	if strings.Join(prompts, ",") != "p-worker" {
		t.Fatalf("resume must nudge eligible role, got %v", prompts)
	}
	// Pause again, advance past deadline, verify mail send auto-clears and nudges.
	prompts = nil
	if code, doc := h.result("role", "pause", "--role", "worker-codex-alpha", "--until", h.at.Add(10*time.Minute).UTC().Format(time.RFC3339)); code != ExitOK {
		t.Fatalf("second role pause failed: %d %v", code, doc)
	}
	h.at = h.at.Add(10 * time.Minute)
	h.env["HERDR_PANE_ID"] = "p-meta"
	if code := h.run("mail", "send", "--to", "worker-codex-alpha", "--note", "Follow up"); code != ExitOK {
		t.Fatalf("mail send failed: %d %s", code, h.stderr.String())
	}
	assertCleared("mail send")
	if strings.Join(prompts, ",") != "p-worker" {
		t.Fatalf("mail send after expiry must nudge role, got %v", prompts)
	}
	// Pause -> close -> re-spawn under the same name must not inherit the old pause.
	if code, doc := h.result("role", "pause", "--role", "worker-codex-alpha", "--until", h.at.Add(time.Hour).UTC().Format(time.RFC3339), "--reason", "old"); code != ExitOK {
		t.Fatalf("pause before respawn failed: %d %v", code, doc)
	}
	if err := store.Write(ctx, root, seed, h.at, func(tx *store.Tx) error {
		if _, err := tx.CollectRole("worker-codex-alpha", true, true); err != nil {
			return err
		}
		_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-codex-alpha", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-new", AgentKind: "codex"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	assertCleared("respawn")
}
