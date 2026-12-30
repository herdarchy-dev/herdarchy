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

func TestPatrolDetectsLeadPlacementDrift(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"meta","agent":"claude","pane_id":"w-meta:p1","workspace_id":"w-meta","agent_status":"working"},
				{"name":"lead-drifted","agent":"codex","pane_id":"w-meta:p2","workspace_id":"w-meta","tab_id":"t2","agent_status":"working"},
				{"name":"","agent":"codex","pane_id":"w-b:p1","workspace_id":"w-b","tab_id":"t1","agent_status":"working"}
			]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[
				{"workspace_id":"w-meta","label":"meta"},
				{"workspace_id":"w-a","label":"repo-a","worktree":{"checkout_path":"/tmp/repo-a","repo_root":"/tmp/repo-a","is_linked_worktree":false}},
				{"workspace_id":"w-b","label":"repo-b","worktree":{"checkout_path":"/tmp/repo-b","repo_root":"/tmp/repo-b","is_linked_worktree":false}},
				{"workspace_id":"w-shell","label":"empty-shell"}
			]}}`), nil
		case "pane read":
			return []byte(""), nil
		}
		return nil, nil
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: "lead-drifted", Tier: store.TierLead, Machine: "local", PaneID: "w-meta:p2", TabID: "t2", WorkspaceID: "w-meta", RepoRoot: "/tmp/repo-a", AgentKind: "codex"},
			{Role: "lead-clean", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w-b:p1", TabID: "t1", WorkspaceID: "w-b", RepoRoot: "/tmp/repo-b", AgentKind: "codex"},
		} {
			if _, err := tx.RegisterRole(r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if h.run("patrol", "--local-only", "--dry-run", "--json") != ExitOK {
		t.Fatalf("patrol: %s", h.stderr.String())
	}
	var report remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	var found []patrolIssue
	disallowed := map[string]bool{}
	for _, iss := range report.Issues {
		if iss.Kind == "misplaced" {
			found = append(found, iss)
		}
		if iss.Kind == "disallowed_engine" {
			disallowed[iss.Subject] = true
		}
		if strings.Contains(iss.Subject, "w-shell") || strings.Contains(iss.Detail, "w-shell") {
			t.Fatalf("empty shell workspace must not trigger patrol issue: %+v", iss)
		}
	}
	if len(found) != 1 || found[0].Subject != "lead-drifted" {
		t.Fatalf("expected 1 misplaced issue for lead-drifted, got %+v", report.Issues)
	}
	if !disallowed["lead-drifted"] || !disallowed["lead-clean"] {
		t.Fatalf("expected disallowed_engine findings for both live Codex Leads: %+v", report.Issues)
	}
	for _, want := range []string{"meta_coresident", "missing_parent", "repo_workspace_mismatch", "herdarchy role move 'lead-drifted' --workspace 'w-a' --parent meta"} {
		if !strings.Contains(found[0].Detail, want) {
			t.Fatalf("detail %q missing %q", found[0].Detail, want)
		}
	}
}

func TestPatrolDetectsWorkerMetaCoresidentAndUnnamedAgent(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"meta","agent":"claude","pane_id":"w-meta:p1","workspace_id":"w-meta","agent_status":"working"},
				{"name":"lead-alpha","agent":"codex","pane_id":"w-alpha:p1","workspace_id":"w-alpha","tab_id":"ta1","agent_status":"working"},
				{"name":"lead-beta","agent":"codex","pane_id":"w-meta:p2","workspace_id":"w-meta","tab_id":"tm2","agent_status":"working"},
				{"name":"worker-codex-alpha-sub","agent":"codex","pane_id":"w-meta:p3","workspace_id":"w-meta","tab_id":"tm3","agent_status":"working"},
				{"name":"worker-codex-beta-sub","agent":"codex","pane_id":"w-meta:p4","workspace_id":"w-meta","tab_id":"tm4","agent_status":"working"},
				{"name":"worker-codex-meta-ok","agent":"codex","pane_id":"w-meta:p5","workspace_id":"w-meta","tab_id":"tm5","agent_status":"working"},
				{"name":"worker-codex-meta-impl","agent":"codex","pane_id":"w-meta:p6","workspace_id":"w-meta","tab_id":"tm6","cwd":"/wt/impl","agent_status":"working"},
				{"name":"","agent":"codex","pane_id":"w-x:p9","workspace_id":"w-x","agent_status":"idle"}
			]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-meta","label":"meta"},{"workspace_id":"w-alpha","label":"alpha"}]}}`), nil
		case "pane read":
			return []byte(""), nil
		}
		return nil, nil
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: "lead-alpha", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w-alpha:p1", TabID: "ta1", WorkspaceID: "w-alpha", AgentKind: "codex"},
			{Role: "lead-beta", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w-meta:p2", TabID: "tm2", WorkspaceID: "w-meta", AgentKind: "codex"},
			{Role: "worker-codex-alpha-sub", ParentRole: "lead-alpha", Tier: store.TierWorker, Machine: "local", PaneID: "w-meta:p3", TabID: "tm3", WorkspaceID: "w-meta", AgentKind: "codex"},
			{Role: "worker-codex-beta-sub", ParentRole: "lead-beta", Tier: store.TierWorker, Machine: "local", PaneID: "w-meta:p4", TabID: "tm4", WorkspaceID: "w-meta", AgentKind: "codex"},
			{Role: "worker-codex-meta-ok", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w-meta:p5", TabID: "tm5", WorkspaceID: "w-meta", AgentKind: "codex"},
			{Role: "worker-codex-meta-impl", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w-meta:p6", TabID: "tm6", WorkspaceID: "w-meta", WorktreePath: "/wt/impl", AgentKind: "codex"},
		} {
			if _, err := tx.RegisterRole(r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if h.run("patrol", "--local-only", "--dry-run", "--json") != ExitOK {
		t.Fatalf("patrol: %s", h.stderr.String())
	}
	var report remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]patrolIssue{}
	for _, iss := range report.Issues {
		byKey[iss.Kind+":"+iss.Subject] = iss
	}
	if iss, ok := byKey["misplaced:worker-codex-alpha-sub"]; !ok || !strings.Contains(iss.Detail, "meta_coresident") || !strings.Contains(iss.Detail, "herdarchy role move 'worker-codex-alpha-sub' --workspace 'w-alpha'") {
		t.Fatalf("alpha-sub misplaced = %+v", byKey)
	}
	if iss, ok := byKey["misplaced:worker-codex-beta-sub"]; !ok || !strings.Contains(iss.Detail, "meta_coresident") || !strings.Contains(iss.Detail, "herdarchy role move 'worker-codex-beta-sub' --workspace <ws-id>") {
		t.Fatalf("beta-sub misplaced = %+v", byKey)
	}
	if iss, ok := byKey["misplaced:worker-codex-meta-impl"]; !ok || !strings.Contains(iss.Detail, "meta_coresident") || !strings.Contains(iss.Detail, "herdarchy role move 'worker-codex-meta-impl' --workspace <ws-id>") {
		t.Fatalf("meta-impl misplaced = %+v", byKey)
	}
	if _, bad := byKey["misplaced:worker-codex-meta-ok"]; bad {
		t.Fatalf("meta-owned non-impl worker must not be flagged meta_coresident: %+v", byKey["misplaced:worker-codex-meta-ok"])
	}
	if iss, ok := byKey["unregistered:pane:w-x:p9"]; !ok || iss.PaneID != "w-x:p9" {
		t.Fatalf("unnamed pane unregistered missing: %+v", byKey)
	}
}

func TestPatrolDetectsLeadTabMissingBotPrefix(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},
				{"name":"lead-num","agent":"codex","pane_id":"w2:p1","tab_id":"w2:t1","workspace_id":"w2","agent_status":"working"},
				{"name":"lead-bare","agent":"agy","pane_id":"w3:p1","tab_id":"w3:t1","workspace_id":"w3","agent_status":"idle"},
				{"name":"lead-ok","agent":"claude","pane_id":"w4:p1","tab_id":"w4:t1","workspace_id":"w4","agent_status":"idle"},
				{"name":"lead-custom","agent":"claude","pane_id":"w5:p1","tab_id":"w5:t1","workspace_id":"w5","agent_status":"idle"}
			]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w1","label":"meta"},{"workspace_id":"w2","label":"num"},{"workspace_id":"w3","label":"bare"},{"workspace_id":"w4","label":"ok"},{"workspace_id":"w5","label":"custom"}]}}`), nil
		case "tab list":
			return []byte(`{"result":{"tabs":[
				{"tab_id":"w1:t1","workspace_id":"w1","label":"🤖 ✅ meta"},
				{"tab_id":"w2:t1","workspace_id":"w2","label":"1"},
				{"tab_id":"w3:t1","workspace_id":"w3","label":"lead-bare"},
				{"tab_id":"w4:t1","workspace_id":"w4","label":"🤖 ✅ lead-ok"},
				{"tab_id":"w5:t1","workspace_id":"w5","label":"release-prep"}
			]}}`), nil
		case "pane read":
			return []byte(""), nil
		}
		return nil, nil
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude"},
			{Role: "lead-num", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w2:p1", TabID: "w2:t1", WorkspaceID: "w2", AgentKind: "codex"},
			{Role: "lead-bare", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w3:p1", TabID: "w3:t1", WorkspaceID: "w3", AgentKind: "agy"},
			{Role: "lead-ok", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w4:p1", TabID: "w4:t1", WorkspaceID: "w4", AgentKind: "claude"},
			{Role: "lead-custom", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w5:p1", TabID: "w5:t1", WorkspaceID: "w5", AgentKind: "claude"},
		} {
			if _, err := tx.AdoptRole(r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if h.run("patrol", "--local-only", "--dry-run", "--json") != ExitOK {
		t.Fatalf("patrol: %s", h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, iss := range rep.Issues {
		if iss.Kind == "tab_title_missing_prefix" {
			got[iss.Subject] = true
		}
	}
	if len(got) != 3 || !got["lead-num"] || !got["lead-bare"] || !got["lead-custom"] {
		t.Fatalf("unexpected tab_title_missing_prefix findings: %+v (all: %+v)", got, rep.Issues)
	}
}

func TestPatrolDistinguishesDroppedNamesFromUnregisteredPanes(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"  ","agent":"claude","pane_id":"w-meta:p1","agent_status":"idle"},
				{"name":"","agent":"codex","pane_id":"w-lead:p1","agent_status":"idle"},
				{"name":"","agent":"codex","pane_id":"w-worker:p1","agent_status":"idle"},
				{"name":"","agent":"codex","pane_id":"w-unknown:p1","agent_status":"idle"},
				{"name":"","agent":"codex","pane_id":"w-collected:p1","agent_status":"idle"},
				{"name":"","agent":"codex","pane_id":"w-closed:p1","agent_status":"idle"},
				{"name":"","agent":"codex","pane_id":"w-remote:p1","agent_status":"idle"}]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[]}}`), nil
		case "pane read":
			return []byte(""), nil
		}
		return nil, nil
	}
	roles := []store.RoleRecord{
		{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "w-meta:p1"},
		{Role: "lead-amber", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w-lead:p1"},
		{Role: "worker-codex-amber-task", ParentRole: "lead-amber", Tier: store.TierWorker, Machine: "local", PaneID: "w-worker:p1"},
		{Role: "worker-codex-old-collected", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w-collected:p1"},
		{Role: "worker-codex-old-closed", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w-closed:p1"},
		{Role: "worker-codex-remote-task", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "remote", PaneID: "w-remote:p1"},
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		oldPaneRole := store.RoleRecord{
			Role: "worker-codex-z-old-closed-pane", ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: "w-worker:p1",
		}
		if _, err := tx.AdoptRole(oldPaneRole); err != nil {
			return err
		}
		if _, err := tx.CollectRole(oldPaneRole.Role, true, false); err != nil {
			return err
		}
		for _, role := range roles {
			if _, err := tx.AdoptRole(role); err != nil {
				return err
			}
		}
		if _, err := tx.CollectRole("worker-codex-old-collected", false, false); err != nil {
			return err
		}
		_, err := tx.CollectRole("worker-codex-old-closed", true, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if h.run("patrol", "--local-only", "--dry-run", "--json") != ExitOK {
		t.Fatalf("patrol: %s", h.stderr.String())
	}
	var report remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	dropped := map[string]patrolIssue{}
	unregistered := map[string]bool{}
	inactiveLive := map[string]bool{}
	for _, issue := range report.Issues {
		switch issue.Kind {
		case "name_dropped":
			dropped[issue.Subject] = issue
		case "unregistered":
			unregistered[issue.PaneID] = true
		case "collected_live_pane":
			inactiveLive[issue.PaneID] = true
		case "closed_live_pane":
			inactiveLive[issue.PaneID] = true
		}
	}
	wantDropped := map[string]string{
		store.Meta: "w-meta:p1", "lead-amber": "w-lead:p1", "worker-codex-amber-task": "w-worker:p1",
	}
	if len(dropped) != len(wantDropped) {
		t.Fatalf("name_dropped = %+v (all issues: %+v)", dropped, report.Issues)
	}
	for role, pane := range wantDropped {
		issue, ok := dropped[role]
		command := "herdarchy worker adopt " + shellQuote(role) + " --pane " + shellQuote(pane)
		if !ok || issue.PaneID != pane || !strings.Contains(issue.Title, "[name_dropped]") ||
			!strings.Contains(issue.Detail, role) || !strings.Contains(issue.Detail, pane) || !strings.Contains(issue.Detail, command) {
			t.Errorf("name_dropped for %s = %+v", role, issue)
		}
		if unregistered[pane] {
			t.Errorf("active role pane %s was also reported as unregistered", pane)
		}
	}
	for _, pane := range []string{"w-unknown:p1", "w-remote:p1"} {
		if !unregistered[pane] {
			t.Errorf("unnamed unknown or inactive role pane %s was not unregistered: %+v", pane, report.Issues)
		}
	}
	for _, pane := range []string{"w-collected:p1", "w-closed:p1"} {
		if !inactiveLive[pane] || unregistered[pane] {
			t.Errorf("inactive role pane %s should be reconciled without an unregistered duplicate: %+v", pane, report.Issues)
		}
	}
	if inactiveLive["w-worker:p1"] || unregistered["w-worker:p1"] {
		t.Errorf("active role pane reused by a closed role was misclassified: %+v", report.Issues)
	}
	if h.run("patrol", "--local-only", "--every", "2m", "--json") != ExitOK {
		t.Fatalf("patrol notice pass: %s", h.stderr.String())
	}
	feedPath := filepath.Join(filepath.Dir(h.configHome), ".local", "state", "inbox", "feeds", "herdarchy-patrol.json")
	feed, err := os.ReadFile(feedPath)
	if err != nil || !strings.Contains(string(feed), "name_dropped") {
		t.Fatalf("name_dropped missing from patrol feed: err=%v feed=%s", err, feed)
	}
	if got := h.rows("SELECT count(*) FROM patrol_notices WHERE kind='name_dropped'"); len(got) != 1 || got[0] != "2" {
		t.Fatalf("name_dropped patrol notices = %v, want 2", got)
	}
}
