package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestPatrolReportsStaleAndMissingHooks(t *testing.T) {
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")
	if err := os.MkdirAll(filepath.Join(home, ".local", "state", "inbox", "feeds"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "agent list" {
			return []byte(`{"result":{"agents":[` +
				`{"name":"meta","pane_id":"w1:p1","agent_status":"idle"},` +
				`{"name":"w1","agent":"claude","pane_id":"w1:p2","agent_status":"idle","agent_session":{"value":"s-old"}},` +
				`{"name":"w2","agent":"codex","pane_id":"w1:p3","agent_status":"idle","agent_session":{"value":"s-new"}},` +
				`{"name":"w3","agent":"agy","pane_id":"w1:p4","agent_status":"idle"}]}}`), nil
		}
		return []byte("\n"), nil
	}
	// w1 runs hooks from an older hooks file; w2 from the current one; w3 none.
	h.hookEnv = map[string]string{hooksRevEnv: "0"}
	h.hook(workerPane, "prompt", fixture(t, "user-prompt-submit", map[string]any{"session_id": "s-old"}))
	h.hookEnv = nil
	h.hook(leadPane, "prompt", fixture(t, "user-prompt-submit", map[string]any{"session_id": "s-new"}))

	pass := func(after time.Duration) (map[string][]string, int) {
		t.Helper()
		h.at = h.now().Add(after)
		if code := h.run("patrol", "--local-only", "--json"); code != ExitOK {
			t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
		}
		var rep remotePatrolReport
		if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
			t.Fatal(err)
		}
		kinds := map[string][]string{}
		for _, iss := range rep.Issues {
			kinds[iss.Kind] = append(kinds[iss.Kind], iss.Subject)
		}
		return kinds, rep.MetaNotified
	}
	kinds, sent := pass(0)
	if strings.Join(kinds["stale_hooks"], ",") != "w1" || len(kinds["no_hooks"]) != 0 || sent != 1 {
		t.Fatalf("pass 1: %v, notified %d; want stale_hooks for w1 only", kinds, sent)
	}
	kinds, sent = pass(2 * time.Minute)
	if strings.Join(kinds["stale_hooks"], ",") != "w1" || sent != 0 {
		t.Fatalf("pass 2: %v, notified %d; want w1 still stale and no new notice", kinds, sent)
	}
	// A CLI record such as evidence_run is not a hook call.
	storetest.Exec(t, h.storeRoot(), `INSERT INTO enforcer_events (event_id, enforcer, role, decision, created_at)
		VALUES ('ev-w3', 'evidence_run', 'w3', 'ok', '2999-01-01T00:00:00Z')`)
	kinds, sent = pass(10 * time.Minute)
	if strings.Join(kinds["no_hooks"], ",") != "w3" || sent != 1 {
		t.Fatalf("pass 3: %v, notified %d; want one no_hooks notice for w3 past the grace", kinds, sent)
	}
	// w1 resumes the same session with the current hooks: stale_hooks clears.
	h.hook(workerPane, "prompt", fixture(t, "user-prompt-submit", map[string]any{"session_id": "s-old"}))
	if kinds, _ = pass(time.Minute); len(kinds["stale_hooks"]) != 0 {
		t.Fatalf("after a resume with current hooks: %v, want no stale_hooks", kinds)
	}
	if n := h.rows(`SELECT kind FROM patrol_notices WHERE subject = 'w2'`); len(n) != 0 {
		t.Fatalf("w2 runs current hooks, got notices %v", n)
	}
}
