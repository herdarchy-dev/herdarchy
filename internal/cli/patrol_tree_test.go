package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const auditAgents = `{"result":{"agents":[
{"name":"meta","agent":"claude","pane_id":"w1:p1","agent_status":"working"},
{"name":"w-legacy","agent":"codex","pane_id":"w1:p2","workspace_id":"ws-live","tab_id":"tab-live","cwd":"/tmp/live","agent_status":"working"},
{"name":"lead-example","agent":"agy","pane_id":"w1:p3","workspace_id":"ws-1","tab_id":"tab-3","cwd":"/tmp/project","agent_status":"working"},
{"name":"worker-zeta-guest","agent":"codex","pane_id":"w1:p4","agent_status":"working"}]}}`

func TestPatrolAuditsLocalRoleDriftAndNotifiesOnce(t *testing.T) {
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig + "\n[worker]\ndefault_model='model-required'\ndefault_effort='high'\n[spawn.agy]\nextra_args=['--model','model-spawn','--effort','high']\n")
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(auditAgents), nil
		case "pane process-info":
			if args[len(args)-1] == "w1:p2" {
				return []byte(`{"result":{"process_info":{"foreground_processes":[{"argv":["codex","--model","model-actual","-c","model_reasoning_effort=low"]}]}}}`), nil
			}
			return []byte(`{"result":{"process_info":{"foreground_processes":[{"argv":["node","/tmp/launcher"]}]}}}`), nil
		case "pane read":
			return []byte(""), nil
		}
		return nil, nil
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: "w-legacy", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p2", TabID: "tab-recorded", WorkspaceID: "ws-recorded", WorktreePath: "/tmp/expected", AgentKind: "codex"},
			{Role: "lead-example", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w1:p3", TabID: "tab-3", WorkspaceID: "ws-1", RepoRoot: "/tmp/project", AgentKind: "agy"},
		} {
			if _, err := tx.RegisterRole(r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	run := func() remotePatrolReport {
		t.Helper()
		if h.run("patrol", "--local-only", "--every", "2m", "--json") != ExitOK {
			t.Fatalf("patrol: %s", h.stderr.String())
		}
		var r remotePatrolReport
		if err := json.Unmarshal(h.stdout.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		return r
	}
	first := run()
	want, unknown := map[string]bool{"misnamed": false, "misplaced": false, "unregistered": false, "launch_drift": false}, false
	for _, i := range first.Issues {
		if _, ok := want[i.Kind]; ok {
			want[i.Kind] = true
		}
		unknown = unknown || i.Subject == "lead-example" && strings.Contains(i.Detail, "engine=unknown model=unknown effort=unknown")
	}
	for kind, found := range want {
		if !found {
			t.Errorf("missing %s in %+v", kind, first.Issues)
		}
	}
	if !unknown || first.MetaNotified != 5 {
		t.Fatalf("unknown argv or once-per-finding notices missing: unknown=%v notified=%d issues=%+v", unknown, first.MetaNotified, first.Issues)
	}
	feed, err := os.ReadFile(filepath.Join(home, ".local/state/inbox/feeds/herdarchy-patrol.json"))
	if err != nil || !strings.Contains(string(feed), `"target":"asks"`) || strings.Count(string(feed), `"key":`) != 5 || strings.Count(strings.ToLower(string(feed)), "rename, relaunch, or keep") < 5 {
		t.Fatalf("feed is not five Inbox questions: err=%v feed=%s", err, feed)
	}
	if again := run(); again.MetaNotified != 0 {
		t.Fatalf("episode notified twice: %+v", again.Issues)
	}
}

func TestEnforceHookRejectsUnregisteredNamedAgentOnce(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig + "\n[hierarchy]\nmode='enforce'\n")
	h.init("solo")
	h.answer(`{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","agent_status":"working"},{"name":"w1","agent":"claude","pane_id":"w1:p2","agent_status":"working"}]}}`, nil)
	in := fixture(t, "session-start", map[string]any{"session_id": "session-unregistered"})
	if meta := h.hook(metaPane, "start", in); meta.code != ExitOK || meta.stderr != "" {
		t.Fatalf("meta hook = %+v", meta)
	}
	if first := h.hook(workerPane, "start", in); first.code != ExitError || !strings.Contains(first.stderr, "not registered") {
		t.Fatalf("enforce hook = %+v", first)
	}
	if again := h.hook(workerPane, "start", in); again.code != ExitOK || again.stderr != "" {
		t.Fatalf("repeat fault = %+v", again)
	}
	if got := h.rows(`SELECT count(*) FROM enforcer_events WHERE role='w1' AND enforcer='mail_hook_registration'`); len(got) != 1 || got[0] != "1" {
		t.Fatalf("fault events = %v", got)
	}
}
