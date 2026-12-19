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
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")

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

	// Pass 1: notifies meta for w-1 blocked, gpu-down unreachable, and codex-hooks enforcer_down.
	code := h.run("patrol", "--remotes", "--every", "2m", "--json")
	if code != ExitOK {
		t.Fatalf("pass 1 exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatalf("decode report: %v", err)
	}
	if rep.MetaNotified != 3 {
		t.Fatalf("pass 1 MetaNotified=%d, want 3 (issues=%+v)", rep.MetaNotified, rep.Issues)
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
