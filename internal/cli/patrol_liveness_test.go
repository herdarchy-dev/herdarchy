package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestPatrolRemotesNotifiesMetaOncePerEpisodeAndNudgesCodexMeta(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig + "\n[spawn]\nmeta_allowed_kinds = [\"agy\", \"claude\", \"codex\"]\n")
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", AgentKind: "codex"})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	feedsDir := filepath.Join(home, ".local", "state", "inbox", "feeds")
	if err := os.MkdirAll(feedsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Configure Codex plugin enabled with missing hooks.state -> triggers enforcer_down.
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("[plugins.\"herdarchy@herdarchy\"]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var nudged []string
	workerBlocked := true
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "agent list":
				st := "working"
				if workerBlocked {
					st = "blocked"
				}
				return []byte(`{"result":{"agents":[` +
					`{"name":"meta","agent":"codex","pane_id":"w1:p1","agent_status":"idle"},` +
					`{"name":"w-1","agent":"codex","pane_id":"w1:p2","agent_status":"` + st + `"}` +
					`]}}`), nil
			case "pane list":
				return []byte(`{"result":{"panes":[]}}`), nil
			case "machine list":
				return []byte(`[{"label":"gpu-down","target":"gpu-down","enabled":true}]`), nil
			case "pane read":
				if args[len(args)-1] == "w1:p2" {
					return []byte("Approve command? [y/N]\n"), nil
				}
				return []byte("\n› \n\n"), nil
			case "agent prompt":
				nudged = append(nudged, strings.Join(args, " "))
				return []byte(`{"result":{"ok":true}}`), nil
			}
		}
		if name == "ssh" {
			return nil, &command.ExitError{Name: "ssh", Code: 255, Stderr: "Connection timed out"}
		}
		return nil, errors.New("unexpected command: " + name)
	}

	// Pass 1: also notifies meta that w-1 is not registered as a role.
	code := h.run("patrol", "--remotes", "--every", "2m", "--json")
	if code != ExitOK {
		t.Fatalf("pass 1 exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if rep.MetaNotified != 4 {
		t.Fatalf("pass 1 MetaNotified=%d, want 4 (issues=%+v)", rep.MetaNotified, rep.Issues)
	}
	if len(nudged) == 0 {
		t.Fatalf("expected Codex meta pane w1:p1 to be nudged on new patrol notice")
	}

	// Pass 2 (same state): 0 new notices, no extra nudge.
	prevNudges := len(nudged)
	h.at = h.now().Add(2 * time.Minute)
	code = h.run("patrol", "--remotes", "--every", "2m", "--json")
	if code != ExitOK {
		t.Fatalf("pass 2 exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep2 remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep2); err != nil {
		t.Fatalf("decode pass 2 report: %v", err)
	}
	if rep2.MetaNotified != 0 {
		t.Fatalf("pass 2 MetaNotified=%d, want 0", rep2.MetaNotified)
	}
	if len(nudged) != prevNudges {
		t.Fatalf("pass 2 must not nudge again (nudges %d -> %d)", prevNudges, len(nudged))
	}

	// Pass 3: w-1 recovers (resolves episode).
	workerBlocked = false
	h.at = h.now().Add(4 * time.Minute)
	code = h.run("patrol", "--remotes", "--every", "2m", "--json")
	if code != ExitOK {
		t.Fatalf("pass 3 exit=%d stderr=%s", code, h.stderr.String())
	}

	// Pass 4: w-1 becomes blocked again -> re-notifies meta once.
	workerBlocked = true
	h.at = h.now().Add(6 * time.Minute)
	code = h.run("patrol", "--remotes", "--every", "2m", "--json")
	if code != ExitOK {
		t.Fatalf("pass 4 exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep4 remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep4); err != nil {
		t.Fatalf("decode pass 4 report: %v", err)
	}
	if rep4.MetaNotified != 1 {
		t.Fatalf("pass 4 MetaNotified=%d, want 1 (w-1 recurred)", rep4.MetaNotified)
	}
}

func TestMailSweepNotifyMetaFilesWakingNoteOncePerEpisode(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{
		"HOME":          home,
		"HERDR_PANE_ID": "w1:p1",
	}
	h.config(soloConfig)
	h.init("solo")

	if err := os.MkdirAll(filepath.Join(home, ".local", "state", "inbox", "feeds"), 0o700); err != nil {
		t.Fatal(err)
	}

	// Meta asks w-gone (which is not listed by herdr agent list).
	h.answer(`{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","agent_status":"idle"}]}}`, nil)
	code := h.run("mail", "send", "--ask", "--to", "w-gone", "--due", "+30m", "check status")
	if code != ExitOK {
		t.Fatalf("mail ask exit=%d stderr=%s", code, h.stderr.String())
	}

	// Also seed an overdue ask addressed TO meta from w-live (must NOT self-wake meta).
	seed := store.Seed{Target: "solo", MachineID: "local"}
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
		due := h.now().Add(1 * time.Minute)
		_, err := tx.Send(store.Message{
			From:  "w-live",
			To:    store.Meta,
			Kind:  store.KindAsk,
			Body:  "meta please check",
			Due:   &due,
			Wakes: true,
		}, "w-live")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Advance clock so w-live -> meta ask is past_due while w-gone ask is gone.
	h.at = h.now().Add(5 * time.Minute)
	code = h.run("mail", "sweep", "--notify-meta", "--json")
	if code != ExitOK {
		t.Fatalf("sweep 1 exit=%d stderr=%s", code, h.stderr.String())
	}

	countPatrolNotes := func() int {
		t.Helper()
		var n int
		if err := store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
			msgs, err := s.SweepMessages()
			if err != nil {
				return err
			}
			for _, m := range msgs {
				if m.From == store.Patrol && m.To == store.Meta {
					n++
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// Exactly 1 patrol note (for w-gone), NOT 2 (the past_due ask to meta must not self-wake meta).
	if got := countPatrolNotes(); got != 1 {
		t.Fatalf("expected 1 patrol note in store (skipping meta self-notice), got %d", got)
	}

	// Second sweep --notify-meta with same gone ask must NOT file another note.
	h.at = h.now().Add(2 * time.Minute)
	code = h.run("mail", "sweep", "--notify-meta", "--json")
	if code != ExitOK {
		t.Fatalf("sweep 2 exit=%d stderr=%s", code, h.stderr.String())
	}
	if got := countPatrolNotes(); got != 1 {
		t.Fatalf("expected still 1 patrol note on duplicate episode, got %d", got)
	}
}

func TestMailHookRecordsEnforcerEventAndStatusShowsEnforcers(t *testing.T) {
	// Keep the short best-effort event write out of parallel race-test load.
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{
		"HOME":          home,
		"HERDR_PANE_ID": "w1:p1",
	}
	h.config(soloConfig)
	h.init("solo")

	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte("[plugins.\"herdarchy@herdarchy\"]\nenabled = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h.answer(`{"result":{"agents":[{"name":"lead-a","agent":"codex","pane_id":"w1:p1","agent_status":"working"}]}}`, nil)
	h.stdin = `{"session_id":"sess-1","source":"startup"}`
	code := h.run("mail", "hook", "start", "--host", "codex")
	if code != ExitOK {
		t.Fatalf("mail hook start exit=%d stderr=%s", code, h.stderr.String())
	}

	// status --enforcers --json reports both the recorded enforcer event and the untrusted Codex hook issue.
	code, doc := h.result("status", "--enforcers")
	if code != ExitOK {
		t.Fatalf("status --enforcers exit=%d stderr=%s", code, h.stderr.String())
	}
	data := doc["data"].(map[string]any)
	events := data["enforcer_events"].([]any)
	if len(events) == 0 {
		t.Fatalf("expected at least 1 enforcer_event recorded by mail hook start")
	}
	ev0 := events[0].(map[string]any)
	if ev0["enforcer"] != "mail_hook_start" || ev0["host"] != "codex" || ev0["role"] != "lead-a" {
		t.Fatalf("unexpected enforcer event: %+v", ev0)
	}
	issues := data["enforcer_issues"].([]any)
	if len(issues) != 1 {
		t.Fatalf("expected 1 enforcer_issue for untrusted codex hooks, got %+v", issues)
	}
	iss0 := issues[0].(map[string]any)
	if iss0["kind"] != "enforcer_down" || iss0["subject"] != "codex-hooks" {
		t.Fatalf("unexpected enforcer issue: %+v", iss0)
	}

	// Text output also renders cleanly.
	code = h.run("status", "--enforcers")
	if code != ExitOK {
		t.Fatalf("status --enforcers text exit=%d", code)
	}
	out := h.stdout.String()
	for _, want := range []string{"enforcer_issues", "codex-hooks", "enforcer_events", "mail_hook_start"} {
		if !strings.Contains(out, want) {
			t.Fatalf("status --enforcers text missing %q:\n%s", want, out)
		}
	}
}

func TestPatrolDetectsAuthExpiredLeftoverAndUntrackedTabsAndCleanupHandlesThem(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")

	seed := store.Seed{Target: "solo", MachineID: "local"}
	// Register w-done as an active role created 15m ago with 0 open asks and an enforcer event.
	created := h.now().Add(-15 * time.Minute)
	if err := store.Write(context.Background(), h.storeRoot(), seed, created, func(tx *store.Tx) error {
		if _, err := tx.RegisterRole(store.RoleRecord{
			Role:        "w-done",
			ParentRole:  store.Meta,
			Tier:        store.TierWorker,
			Machine:     "local",
			PaneID:      "w1:p2",
			TabID:       "w1:t2",
			WorkspaceID: "w1",
			AgentKind:   "codex",
			State:       store.RoleActive,
		}); err != nil {
			return err
		}
		if _, err := tx.Send(store.Message{From: store.Meta, To: "w-done", Kind: store.KindNote, Body: "task assigned"}, "test"); err != nil {
			return err
		}
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "mail_hook_start",
			Host:     "codex",
			Role:     "w-done",
			Decision: "ok",
		})
		if err != nil {
			return err
		}
		// Register w-recent-idle spawned 30m ago, but with a turn change only 2m ago:
		// must NOT be flagged as leftover_tab or closed by cleanup --apply!
		if _, err := tx.RegisterRole(store.RoleRecord{
			Role:        "w-recent-idle",
			ParentRole:  store.Meta,
			Tier:        store.TierWorker,
			Machine:     "local",
			PaneID:      "w1:p5",
			TabID:       "w1:t5",
			WorkspaceID: "w1",
			AgentKind:   "codex",
			State:       store.RoleActive,
		}); err != nil {
			return err
		}
		_, err = tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "mail_hook_start",
			Host:     "codex",
			Role:     "w-recent-idle",
			Decision: "ok",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now().Add(-2*time.Minute), func(tx *store.Tx) error {
		return tx.SetTurn("w-recent-idle", store.RoleTurn{Session: "s-idle", Turn: store.TurnIdle})
	}); err != nil {
		t.Fatal(err)
	}

	var closedTabs []string
	wDoneOpen := true
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "agent list":
				var list []string
				list = append(list, `{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"}`)
				if wDoneOpen {
					list = append(list, `{"name":"w-done","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"done"}`)
				}
				list = append(list,
					`{"name":"orch-expired","agent":"claude","pane_id":"w1:p3","tab_id":"w1:t3","agent_status":"idle"}`,
					`{"name":"stray-1","agent":"codex","pane_id":"w1:p4","tab_id":"w1:t4","agent_status":"done"}`,
					`{"name":"w-recent-idle","agent":"codex","pane_id":"w1:p5","tab_id":"w1:t5","agent_status":"idle"}`,
				)
				return []byte(`{"result":{"agents":[` + strings.Join(list, ",") + `]}}`), nil
			case "pane list":
				return []byte(`{"result":{"panes":[]}}`), nil
			case "pane read":
				if args[len(args)-1] == "w1:p3" {
					return []byte("Login reached its time limit · Please run /login\n"), nil
				}
				return []byte("ok\n"), nil
			case "tab close":
				tid := args[len(args)-1]
				if tid == "w1:t2" {
					wDoneOpen = false
				}
				closedTabs = append(closedTabs, tid)
				return []byte(`{"result":{"ok":true}}`), nil
			}
		}
		return nil, errors.New("unexpected command: " + name)
	}

	// 1. patrol --local-only --dry-run --json detects api_auth_expired, leftover_tab, and untracked_tabs.
	code := h.run("patrol", "--local-only", "--dry-run", "--json")
	if code != ExitOK {
		t.Fatalf("patrol --local-only exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode patrol report: %v", err)
	}
	kinds := map[string]bool{}
	for _, iss := range rep.Issues {
		if iss.Kind == "leftover_tab" && iss.Subject == "w-recent-idle" {
			t.Fatalf("recently active idle role w-recent-idle must not be flagged as leftover_tab: %+v", iss)
		}
		kinds[iss.Kind] = true
	}
	for _, want := range []string{"api_auth_expired", "leftover_tab", "untracked_tabs"} {
		if !kinds[want] {
			t.Fatalf("expected patrol issue kind %q in %+v", want, rep.Issues)
		}
	}

	// 2. cleanup --apply closes tracked finished role w-done (w1:t2), leaving untracked tabs untouched!
	code, doc := h.result("cleanup", "--apply")
	if code != ExitOK {
		t.Fatalf("cleanup --apply exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	if len(closedTabs) != 1 || closedTabs[0] != "w1:t2" {
		t.Fatalf("cleanup --apply should close only tracked finished w1:t2, closed=%v", closedTabs)
	}

	// 3. cleanup --apply --include-untracked also closes untracked done/idle tabs (w1:t3, w1:t4).
	closedTabs = nil
	code, doc = h.result("cleanup", "--apply", "--include-untracked")
	if code != ExitOK {
		t.Fatalf("cleanup --apply --include-untracked exit=%d doc=%v", code, doc)
	}
	if len(closedTabs) != 2 {
		t.Fatalf("expected 2 untracked tabs closed, got %v", closedTabs)
	}
}

func TestAgyTimerAndUnreadablePaneAreKeptByPatrolAndCleanup(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")

	seed := store.Seed{Target: "solo", MachineID: "local"}
	created := h.now().Add(-20 * time.Minute)
	roles := []store.RoleRecord{
		{Role: "worker-a", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p2", TabID: "w1:t2", AgentKind: "agy", State: store.RoleActive},
		{Role: "worker-b", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p3", TabID: "w1:t3", AgentKind: "agy", State: store.RoleActive},
		{Role: "worker-c", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p4", TabID: "w1:t4", AgentKind: "agy", State: store.RoleActive},
		{Role: "worker-d", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p5", TabID: "w1:t5", AgentKind: "codex", State: store.RoleActive},
		{Role: "worker-e", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p6", TabID: "w1:t6", AgentKind: "claude", State: store.RoleActive},
		{Role: "worker-f", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p7", TabID: "w1:t7", AgentKind: "agy", State: store.RoleActive},
	}
	if err := store.Write(context.Background(), h.storeRoot(), seed, created, func(tx *store.Tx) error {
		for _, role := range roles {
			if _, err := tx.RegisterRole(role); err != nil {
				return err
			}
		}
		for _, name := range []string{"worker-a", "worker-b", "worker-c", "worker-d", "worker-e"} {
			if _, err := tx.Send(store.Message{From: store.Meta, To: name, Kind: store.KindNote, Body: "task assigned"}, "test"); err != nil {
				return err
			}
		}
		_, err := tx.CollectRole("worker-f", false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var closed []string
	timerRunning := false
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected command: " + name)
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[` +
				`{"name":"worker-a","agent":"agy","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"done"},` +
				`{"name":"worker-b","agent":"agy","pane_id":"w1:p3","tab_id":"w1:t3","agent_status":"done"},` +
				`{"name":"worker-c","agent":"agy","pane_id":"w1:p4","tab_id":"w1:t4","agent_status":"done"},` +
				`{"name":"worker-d","agent":"codex","pane_id":"w1:p5","tab_id":"w1:t5","agent_status":"done"},` +
				`{"name":"worker-e","agent":"claude","pane_id":"w1:p6","tab_id":"w1:t6","agent_status":"done"},` +
				`{"name":"worker-f","agent":"agy","pane_id":"w1:p7","tab_id":"w1:t7","agent_status":"done"}]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[]}}`), nil
		case "pane read":
			switch args[len(args)-1] {
			case "w1:p2":
				if timerRunning {
					return []byte("timer running\n"), nil
				}
				return []byte("idle\n"), nil
			case "w1:p7":
				if timerRunning {
					return []byte("timer running\n"), nil
				}
				return []byte("idle\n"), nil
			case "w1:p4":
				return nil, errors.New("pane read failed")
			default:
				return []byte("idle\n"), nil
			}
		case "tab close":
			closed = append(closed, args[len(args)-1])
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected herdr command: " + strings.Join(args, " "))
		}
	}

	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	var report remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode patrol report: %v", err)
	}
	leftovers := map[string]bool{}
	for _, issue := range report.Issues {
		if issue.Kind == "leftover_tab" {
			leftovers[issue.Subject] = true
		}
	}
	if !leftovers["worker-a"] {
		t.Error("agy pane without a timer should still be reported as leftover_tab")
	}
	if leftovers["worker-c"] {
		t.Error("patrol must not report unreadable agy pane as leftover_tab")
	}
	timerRunning = true
	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol with timer exit=%d stderr=%s", code, h.stderr.String())
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
		t.Fatalf("decode patrol report with timer: %v", err)
	}
	leftovers = map[string]bool{}
	for _, issue := range report.Issues {
		if issue.Kind == "leftover_tab" {
			leftovers[issue.Subject] = true
		}
	}
	for _, role := range []string{"worker-a", "worker-c"} {
		if leftovers[role] {
			t.Errorf("patrol must not report %s as leftover_tab", role)
		}
	}
	for _, role := range []string{"worker-b", "worker-d", "worker-e"} {
		if !leftovers[role] {
			t.Errorf("patrol should still report %s as leftover_tab", role)
		}
	}

	code, doc := h.result("cleanup", "--apply")
	if code != ExitOK {
		t.Fatalf("cleanup exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	var cleanup cleanupJSON
	data, err := json.Marshal(doc["data"])
	if err != nil {
		t.Fatalf("encode cleanup data: %v", err)
	}
	if err := json.Unmarshal(data, &cleanup); err != nil {
		t.Fatalf("decode cleanup report: %v", err)
	}
	closedSet := map[string]bool{}
	for _, tab := range closed {
		closedSet[tab] = true
	}
	for _, tab := range []string{"w1:t2", "w1:t4", "w1:t7"} {
		if closedSet[tab] {
			t.Errorf("cleanup must keep protected agy tab %s, closed=%v", tab, closed)
		}
	}
	for _, tab := range []string{"w1:t3", "w1:t5", "w1:t6"} {
		if !closedSet[tab] {
			t.Errorf("cleanup should close ordinary completed tab %s, closed=%v", tab, closed)
		}
	}
	keptReason := map[string]string{}
	for _, item := range cleanup.Items {
		if item.Action == "keep_tab" {
			keptReason[item.Role] = item.Reason
		}
	}
	if !strings.Contains(keptReason["worker-a"], "timer running") {
		t.Errorf("cleanup should report why timer pane was kept: %+v", cleanup.Items)
	}
	if !strings.Contains(keptReason["worker-c"], "pane read failed") {
		t.Errorf("cleanup should report why unreadable pane was kept: %+v", cleanup.Items)
	}
	if !strings.Contains(keptReason["worker-f"], "timer running") {
		t.Errorf("cleanup should retain collected role state while its timer is running: %+v", cleanup.Items)
	}
}

func TestMailSweepAutoCleanupSafeOnly(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")

	seed := store.Seed{Target: "solo", MachineID: "local"}
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{
			Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", TabID: "w1:t1", AgentKind: "claude",
		}); err != nil {
			return err
		}
		for _, rec := range []store.RoleRecord{
			{Role: "w-done", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w1:p2", TabID: "w1:t2", AgentKind: "codex"},
			{Role: "w-open-ask", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w1:p3", TabID: "w1:t3", AgentKind: "codex"},
		} {
			if _, err := tx.RegisterRole(rec); err != nil {
				return err
			}
		}
		if _, err := tx.Send(store.Message{From: "meta", To: "w-done", Kind: store.KindNote, Body: "task assigned"}, "test"); err != nil {
			return err
		}
		due := h.now().Add(30 * time.Minute)
		_, err := tx.Send(store.Message{From: "meta", To: "w-open-ask", Kind: store.KindAsk, Body: "still working", Due: &due}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	var closedTabs []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "agent list":
				return []byte(`{"result":{"agents":[
					{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"},
					{"name":"w-done","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"done"},
					{"name":"w-open-ask","agent":"codex","pane_id":"w1:p3","tab_id":"w1:t3","agent_status":"done"},
					{"name":"untracked-done","agent":"codex","pane_id":"w1:p4","tab_id":"w1:t4","agent_status":"done"}
				]}}`), nil
			case "pane list":
				return []byte(`{"result":{"panes":[]}}`), nil
			case "tab close":
				closedTabs = append(closedTabs, args[len(args)-1])
				return []byte(`{"result":{"ok":true}}`), nil
			}
		}
		return nil, errors.New("unexpected command: " + name)
	}

	// --auto-cleanup is mutually exclusive with --print-feed.
	if code := h.run("mail", "sweep", "--auto-cleanup", "--print-feed"); code != ExitError {
		t.Fatalf("mail sweep --auto-cleanup --print-feed exit=%d, want 1", code)
	}

	// mail sweep --auto-cleanup closes ONLY w-done (safe tracked role), leaving
	// meta, w-open-ask (open ask), and untracked-done completely untouched.
	if code := h.run("mail", "sweep", "--auto-cleanup"); code != ExitOK {
		t.Fatalf("mail sweep --auto-cleanup exit=%d stderr=%s", code, h.stderr.String())
	}
	if len(closedTabs) != 1 || closedTabs[0] != "w1:t2" {
		t.Fatalf("auto-cleanup closed=%v, want [w1:t2] only", closedTabs)
	}
	if !strings.Contains(h.stderr.String(), "auto-cleanup applied=1 kept=0 failed=0") {
		t.Fatalf("expected auto-cleanup log on stderr, got %q", h.stderr.String())
	}
}

func TestAutoCleanupGuardKeepsOpenPRAndAllowsMergedHead(t *testing.T) {
	t.Parallel()
	open, merged := "1", "false"
	runner := &serviceTestRunner{fn: func(name string, args []string) ([]byte, error) {
		if name == "git" {
			return []byte(map[string]string{"symbolic-ref": "feature", "rev-parse": "abc123", "config": "https://github.com/example/project.git"}[args[2]]), nil
		}
		if args[0] == "repo" {
			return []byte("main"), nil
		}
		if args[7] == "open" {
			return []byte(open), nil
		}
		return []byte(merged), nil
	}}
	guard := &autoCleanupGuard{env: Env{Runner: runner}, repos: map[string]*autoCleanupRepo{}}
	role := store.RoleRecord{RepoRoot: "/repo", WorktreePath: "/repo/wt"}
	if safe, reason := guard.canRemove(context.Background(), role); safe || reason != "branch has an open pull request" {
		t.Fatalf("open PR: canRemove=%v, reason=%q", safe, reason)
	}
	open, merged = "0", "true"
	if safe, reason := guard.canRemove(context.Background(), role); !safe || reason != "branch head was merged" {
		t.Fatalf("merged PR: canRemove=%v, reason=%q", safe, reason)
	}
}

func TestAutoCleanupGuardHandlesDetachedAndReusedBranch(t *testing.T) {
	t.Parallel()
	newGuard := func(symbolicErr error, openByBranch, mergedByBranch, openByHead, mergedByHead string, ancErr error) *autoCleanupGuard {
		runner := &serviceTestRunner{fn: func(name string, args []string) ([]byte, error) {
			if name == "git" {
				switch args[2] {
				case "symbolic-ref":
					if symbolicErr != nil {
						return nil, symbolicErr
					}
					return []byte("resolve-reused"), nil
				case "rev-parse":
					return []byte("deadbeef1234"), nil
				case "config":
					return []byte("https://github.com/example/project.git"), nil
				case "fetch":
					return nil, nil
				case "merge-base":
					return nil, ancErr
				}
			}
			if args[0] == "repo" {
				return []byte("main"), nil
			}
			if args[4] == "--head" {
				if args[7] == "open" {
					return []byte(openByBranch), nil
				}
				return []byte(mergedByBranch), nil
			}
			if args[5] == "open" {
				return []byte(openByHead), nil
			}
			return []byte(mergedByHead), nil
		}}
		return &autoCleanupGuard{env: Env{Runner: runner}, repos: map[string]*autoCleanupRepo{}}
	}
	role := store.RoleRecord{RepoRoot: "/repo", WorktreePath: "/repo/wt"}

	// Reused local branch whose commit was squash-merged under another PR branch name.
	if safe, reason := newGuard(nil, "0", "false", "false", "true", errors.New("not ancestor")).canRemove(context.Background(), role); !safe || reason != "branch head was merged" {
		t.Fatalf("reused squash-merged branch: canRemove=%v reason=%q", safe, reason)
	}
	// Detached HEAD whose commit matches a merged PR.
	if safe, reason := newGuard(errors.New("detached"), "", "", "false", "true", errors.New("not ancestor")).canRemove(context.Background(), role); !safe || reason != "branch head was merged" {
		t.Fatalf("detached merged head: canRemove=%v reason=%q", safe, reason)
	}
	// Detached HEAD that has an open PR must be retained.
	if safe, reason := newGuard(errors.New("detached"), "", "", "true", "false", nil).canRemove(context.Background(), role); safe || reason != "commit has an open pull request" {
		t.Fatalf("detached open PR: canRemove=%v reason=%q", safe, reason)
	}
	// Detached HEAD that is an ancestor of origin/main is removable.
	if safe, reason := newGuard(errors.New("detached"), "", "", "false", "false", nil).canRemove(context.Background(), role); !safe || reason != "branch head is on the default branch" {
		t.Fatalf("detached ancestor: canRemove=%v reason=%q", safe, reason)
	}
}
