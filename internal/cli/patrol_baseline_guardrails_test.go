package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newPatrolHarness(t *testing.T, publicTOML string) *harness {
	t.Helper()
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	if publicTOML != "" {
		if err := os.WriteFile(filepath.Join(h.configHome, "herdarchy", config.PublicFile), []byte(publicTOML), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func TestPatrolAndCleanupExcludeConsultPanesAndKeepUnmarkedUnregistered(t *testing.T) {
	h := newPatrolHarness(t, "")
	var closed []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"guest-consult","agent":"codex","pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo","agent_status":"done"},
				{"name":"","agent":"","pane_id":"w-demo:p2","tab_id":"w-demo:t2","workspace_id":"w-demo","agent_status":"idle"}]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[
				{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo","tokens":{"herdarchy-consult":"1"}},
				{"pane_id":"w-demo:p2","tab_id":"w-demo:t2","workspace_id":"w-demo"}]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-demo","label":"Team"}]}}`), nil
		case "tab list":
			return []byte(`{"result":{"tabs":[]}}`), nil
		case "tab close":
			closed = append(closed, args[len(args)-1])
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return []byte(`{"result":{"ok":true}}`), nil
		}
	}

	if code := h.run("patrol", "--local-snapshot"); code != ExitOK {
		t.Fatalf("patrol local snapshot exit=%d stderr=%s", code, h.stderr.String())
	}
	var snap localPatrolSnapshot
	if err := json.Unmarshal(h.stdout.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	if len(snap.Issues) != 1 || snap.Issues[0].Kind != "unregistered" || snap.Issues[0].PaneID != "w-demo:p2" {
		t.Fatalf("patrol should report only the unmarked unknown pane: issues=%+v agent_count=%d error=%s calls=%v", snap.Issues, snap.AgentCount, snap.Error, h.commands())
	}

	code, doc := h.result("cleanup", "--apply", "--include-untracked", "--json")
	raw, _ := json.Marshal(doc["data"])
	var cleaned cleanupJSON
	if code != ExitOK || json.Unmarshal(raw, &cleaned) != nil || len(cleaned.Items) != 1 || cleaned.Items[0].Role != "pane:w-demo:p2" || !cleaned.Items[0].Applied {
		t.Fatalf("cleanup should retain the marked tab and close only the unmarked tab: code=%d items=%+v stderr=%s", code, cleaned.Items, h.stderr.String())
	}
	if !slices.Equal(closed, []string{"w-demo:t2"}) {
		t.Fatalf("closed tabs = %v, want only the unmarked tab", closed)
	}
}

func TestPatrolConsultTokenSuppressesRoleFindings(t *testing.T) {
	h := newPatrolHarness(t, "")
	h.config(soloConfig + "\n[spawn.codex]\nextra_args = [\"--model\", \"required-model\"]\n[worker]\ndefault_model = \"required-model\"\n[patrol]\nleads = [\"lead-marked\"]\n")
	procStart := h.now().Add(-10 * time.Minute)
	hooksPath := filepath.Join(filepath.Dir(h.configHome), ".codex", "hooks.json")
	if err := os.MkdirAll(filepath.Dir(hooksPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hooksPath, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	hookMod := procStart.Add(5 * time.Minute)
	if err := os.Chtimes(hooksPath, hookMod, hookMod); err != nil {
		t.Fatal(err)
	}
	marked := true
	roles := []store.RoleRecord{
		{Role: "lead-marked", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w-demo:p1", TabID: "w-demo:t1", WorkspaceID: "w-demo", AgentKind: "codex"},
		{Role: "worker-codex-dropped", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w-demo:p2", TabID: "w-demo:t2", WorkspaceID: "w-demo", AgentKind: "codex"},
		{Role: "worker-codex-leftover", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w-demo:p3", TabID: "w-demo:t3", WorkspaceID: "w-demo", AgentKind: "codex"},
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now().Add(-30*time.Minute), func(tx *store.Tx) error {
		for _, role := range roles {
			if _, err := tx.AdoptRole(role); err != nil {
				return err
			}
		}
		_, err := tx.Send(store.Message{From: store.Meta, To: "worker-codex-leftover", Kind: store.KindNote, Body: "synthetic task"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var processInfoPanes []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "env" {
			return []byte("22 " + procStart.Format("Mon Jan _2 15:04:05 2006") + "\n"), nil
		}
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"lead-marked","agent":"codex","pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo","agent_status":"idle"},
				{"name":"","agent":"codex","pane_id":"w-demo:p2","tab_id":"w-demo:t2","workspace_id":"w-demo","agent_status":"idle"},
				{"name":"worker-codex-leftover","agent":"codex","pane_id":"w-demo:p3","tab_id":"w-demo:t3","workspace_id":"w-demo","agent_status":"done"},
				{"name":"","agent":"","pane_id":"w-demo:p4","tab_id":"w-demo:t4","workspace_id":"w-demo","agent_status":"idle"}]}}`), nil
		case "pane list":
			tokens := func() string {
				if marked {
					return `,"tokens":{"herdarchy-consult":"1"}`
				}
				return ""
			}
			return []byte(`{"result":{"panes":[
				{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo"` + tokens() + `},
				{"pane_id":"w-demo:p2","tab_id":"w-demo:t2","workspace_id":"w-demo"` + tokens() + `},
				{"pane_id":"w-demo:p3","tab_id":"w-demo:t3","workspace_id":"w-demo"` + tokens() + `},
				{"pane_id":"w-demo:p4","tab_id":"w-demo:t4","workspace_id":"w-demo"}]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-demo","label":"Team"}]}}`), nil
		case "tab list":
			return []byte(`{"result":{"tabs":[{"tab_id":"w-demo:t1","workspace_id":"w-demo","label":"lead-marked"}]}}`), nil
		case "pane process-info":
			processInfoPanes = append(processInfoPanes, args[len(args)-1])
			return []byte(`{"result":{"process_info":{"foreground_processes":[{"pid":22,"name":"codex","argv":["codex","--model","other-model"]}]}}}`), nil
		default:
			return []byte(`{"result":{"ok":true}}`), nil
		}
	}

	if code := h.run("patrol", "--local-snapshot"); code != ExitOK {
		t.Fatalf("patrol local snapshot exit=%d stderr=%s", code, h.stderr.String())
	}
	var snap localPatrolSnapshot
	if err := json.Unmarshal(h.stdout.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, issue := range snap.Issues {
		kinds[issue.Kind] = true
		if issue.Subject == "lead-marked" {
			t.Errorf("marked configured Lead must not produce a patrol finding: %+v", issue)
		}
	}
	for _, excluded := range []string{"name_dropped", "launch_drift", "tab_title_missing_prefix", "leftover_tab", "stale_process_config"} {
		if kinds[excluded] {
			t.Errorf("marked panes must not produce %s: %+v", excluded, snap.Issues)
		}
	}
	if !kinds["unregistered"] {
		t.Fatalf("the unmarked unnamed pane must keep [unregistered]: issues=%+v agent_count=%d calls=%v", snap.Issues, snap.AgentCount, h.commands())
	}
	if len(processInfoPanes) != 0 {
		t.Fatalf("process-info inspected marked pane(s): %v", processInfoPanes)
	}

	marked = false
	processInfoPanes = nil
	if code := h.run("patrol", "--local-snapshot", "--dry-run"); code != ExitOK {
		t.Fatalf("unmarked control patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	kinds = map[string]bool{}
	for _, issue := range snap.Issues {
		kinds[issue.Kind] = true
	}
	for _, expected := range []string{"name_dropped", "launch_drift", "tab_title_missing_prefix", "leftover_tab", "stale_process_config", "unregistered"} {
		if !kinds[expected] {
			t.Errorf("same unmarked fixture should produce %s: issues=%+v agent_count=%d", expected, snap.Issues, snap.AgentCount)
		}
	}
	if len(processInfoPanes) == 0 {
		t.Fatal("unmarked control did not parse the foreground process-info fixture")
	}
}

func TestCleanupConsultMarkIsPaneScopedForTrackedRoles(t *testing.T) {
	h := newPatrolHarness(t, "")
	marked := store.RoleRecord{
		Role: "worker-codex-consult", ParentRole: store.Meta, Tier: store.TierWorker,
		Machine: "local", PaneID: "w-demo:p-stale", TabID: "w-demo:t-stale", WorkspaceID: "w-demo", AgentKind: "codex",
	}
	collected := store.RoleRecord{
		Role: "worker-codex-collected", ParentRole: store.Meta, Tier: store.TierWorker,
		Machine: "local", PaneID: "w-demo:p2", TabID: "w-demo:t2", WorkspaceID: "w-demo", AgentKind: "codex",
	}
	recordedTab := store.RoleRecord{
		Role: "worker-codex-recorded-tab", ParentRole: store.Meta, Tier: store.TierWorker,
		Machine: "local", PaneID: "w-demo:p3", TabID: "w-demo:t3", WorkspaceID: "w-demo", AgentKind: "codex",
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(marked); err != nil {
			return err
		}
		if _, err := tx.AdoptRole(collected); err != nil {
			return err
		}
		if _, err := tx.CollectRole(collected.Role, false, false); err != nil {
			return err
		}
		if _, err := tx.AdoptRole(recordedTab); err != nil {
			return err
		}
		_, err := tx.CollectRole(recordedTab.Role, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var closed []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"worker-codex-consult","agent":"codex","pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo","agent_status":"idle"},
				{"name":"worker-codex-collected","agent":"codex","pane_id":"w-demo:p2","tab_id":"w-demo:t2","workspace_id":"w-demo","agent_status":"done"},
				{"name":"worker-codex-recorded-tab","agent":"codex","pane_id":"w-demo:p4","tab_id":"w-demo:t4","workspace_id":"w-demo","agent_status":"done"}]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[
				{"pane_id":"w-demo:p1","tab_id":"w-demo:t1","workspace_id":"w-demo","tokens":{"herdarchy-consult":"1"}},
				{"pane_id":"w-demo:p2","tab_id":"w-demo:t2","workspace_id":"w-demo"},
				{"pane_id":"w-demo:p4","tab_id":"w-demo:t4","workspace_id":"w-demo"},
				{"pane_id":"w-demo:p5","tab_id":"w-demo:t3","workspace_id":"w-demo","tokens":{"herdarchy-consult":"1"}}]}}`), nil
		case "tab close":
			closed = append(closed, args[len(args)-1])
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return []byte(`{"result":{"ok":true}}`), nil
		}
	}

	code, doc := h.result("cleanup", "--apply", "--json")
	if code != ExitOK {
		t.Fatalf("cleanup exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	if !slices.Equal(closed, []string{"w-demo:t2"}) {
		t.Fatalf("cleanup closed tabs %v; want only the unmarked pane's tab", closed)
	}
	for _, tc := range []struct {
		role string
		want string
	}{{marked.Role, store.RoleActive}, {recordedTab.Role, store.RoleCollected}} {
		if err := store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
			role, _, err := s.Role(tc.role)
			if err != nil {
				return err
			}
			if role.State != tc.want {
				t.Errorf("pane-marked role %s state=%q, want %q", tc.role, role.State, tc.want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCleanupKeepsConsultWorkspaceFromWorktreeRemoval(t *testing.T) {
	h := newPatrolHarness(t, "")
	worktree := t.TempDir()
	role := store.RoleRecord{
		Role: "worker-codex-finished", ParentRole: store.Meta, Tier: store.TierWorker,
		Machine: "local", PaneID: "w-linked:p2", TabID: "w-linked:t2", WorkspaceID: "w-linked",
		WorktreePath: worktree, RepoRoot: "/workspace/repo", AgentKind: "codex",
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(role); err != nil {
			return err
		}
		_, err := tx.CollectRole(role.Role, false, false)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var worktreeRemoveCalls int
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" {
			return nil, nil
		}
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w-meta:p1","tab_id":"w-meta:t1","workspace_id":"w-meta","agent_status":"idle"}]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[{"pane_id":"w-linked:p2","tab_id":"w-linked:t2","workspace_id":"w-linked"},{"pane_id":"w-linked:p3","tab_id":"w-linked:t3","workspace_id":"w-linked","tokens":{"herdarchy-consult":"1"}}]}}`), nil
		case "worktree remove":
			worktreeRemoveCalls++
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return []byte(`{"result":{"ok":true}}`), nil
		}
	}

	code, doc := h.result("cleanup", "--apply", "--json")
	if code != ExitOK {
		t.Fatalf("cleanup exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	items := doc["data"].(map[string]any)["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("cleanup items=%v, want one retained worktree", items)
	}
	item := items[0].(map[string]any)
	if item["action"] != "keep_worktree" || item["applied"] != false || !strings.Contains(item["reason"].(string), "consultation pane") {
		t.Fatalf("cleanup item=%v, want retained worktree due to the marked pane in another tab", item)
	}
	if worktreeRemoveCalls != 0 {
		t.Fatalf("cleanup removed consultation workspace %d time(s)", worktreeRemoveCalls)
	}

	if code := h.run("mail", "sweep", "--auto-cleanup"); code != ExitOK {
		t.Fatalf("mail sweep --auto-cleanup exit=%d stderr=%s", code, h.stderr.String())
	}
	if worktreeRemoveCalls != 0 {
		t.Fatalf("auto-cleanup removed consultation workspace %d time(s)", worktreeRemoveCalls)
	}
}

func TestCleanupFailsClosedWhenPaneListIsUnavailable(t *testing.T) {
	h := newPatrolHarness(t, "")
	var closed []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"guest","agent":"codex","pane_id":"w-demo:p1","tab_id":"w-demo:t1","agent_status":"done"}]}}`), nil
		case "pane list":
			return nil, errors.New("synthetic pane list failure")
		case "tab close":
			closed = append(closed, args[len(args)-1])
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return []byte(`{"result":{"ok":true}}`), nil
		}
	}
	if code := h.run("cleanup", "--apply", "--include-untracked", "--json"); code != ExitTempFail {
		t.Fatalf("cleanup exit=%d, want Herdr unavailable; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	if len(closed) != 0 {
		t.Fatalf("cleanup acted before reading pane metadata: closed=%v", closed)
	}
}

func TestPatrolFailsClosedWhenPaneListIsUnavailable(t *testing.T) {
	h := newPatrolHarness(t, "")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"guest","agent":"codex","pane_id":"w-demo:p1","tab_id":"w-demo:t1","agent_status":"done"}]}}`), nil
		case "pane list":
			return nil, errors.New("synthetic pane list failure")
		default:
			return []byte(`{"result":{"ok":true}}`), nil
		}
	}
	if code := h.run("patrol", "--local-snapshot"); code != ExitTempFail {
		t.Fatalf("patrol exit=%d, want Herdr unavailable; stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	var snapshot localPatrolSnapshot
	if err := json.Unmarshal(h.stdout.Bytes(), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Error == "" || len(snapshot.Issues) != 1 || snapshot.Issues[0].Kind != "herdr_unavailable" {
		t.Fatalf("patrol should skip findings until pane metadata is available: %+v", snapshot)
	}
}

func TestPatrolLeadNonGitWorkspaceLabelDrift(t *testing.T) {
	t.Parallel()
	h := newPatrolHarness(t, "")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"meta","agent":"claude","pane_id":"w-m:p1","workspace_id":"w-m","agent_status":"idle"},
				{"name":"lead-alpha","agent":"codex","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},
				{"name":"lead-tilde","agent":"codex","pane_id":"w2:p1","tab_id":"w2:t1","workspace_id":"w2","agent_status":"idle"},
				{"name":"lead-notes","agent":"codex","pane_id":"w3:p1","tab_id":"w3:t1","workspace_id":"w3","agent_status":"idle"},
				{"name":"lead-beta","agent":"codex","pane_id":"w4:p1","tab_id":"w4:t1","workspace_id":"w4","agent_status":"idle"},
				{"name":"lead-gamma","agent":"codex","pane_id":"w5:p1","tab_id":"w5:t1","workspace_id":"w5","agent_status":"idle"}]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[
				{"workspace_id":"w-m","label":"meta"},{"workspace_id":"w1","label":"lead-alpha"},
				{"workspace_id":"w2","label":"~"},{"workspace_id":"w3","label":"notes"},
				{"workspace_id":"w4","label":"lead-beta","worktree":{"checkout_path":"/tmp/beta","repo_root":"/tmp/beta","is_linked_worktree":false}},
				{"workspace_id":"w5","label":"lead-gamma","worktree":{"checkout_path":"/tmp/gamma-wt","repo_root":"/tmp/gamma","is_linked_worktree":true}}]}}`), nil
		case "pane read":
			return []byte(""), nil
		}
		return nil, nil
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w-m:p1", WorkspaceID: "w-m", AgentKind: "claude"},
			{Role: "lead-alpha", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "codex"},
			{Role: "lead-tilde", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w2:p1", TabID: "w2:t1", WorkspaceID: "w2", AgentKind: "codex"},
			{Role: "lead-notes", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w3:p1", TabID: "w3:t1", WorkspaceID: "w3", AgentKind: "codex"},
			{Role: "lead-beta", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w4:p1", TabID: "w4:t1", WorkspaceID: "w4", AgentKind: "codex"},
			{Role: "lead-gamma", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w5:p1", TabID: "w5:t1", WorkspaceID: "w5", AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var rep remotePatrolReport
	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	} else if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	flagged := map[string]bool{}
	for _, iss := range rep.Issues {
		if iss.Kind == "misplaced" && strings.Contains(iss.Detail, "lead_workspace_label_drift") {
			flagged[iss.Subject] = true
		}
	}
	if len(flagged) != 2 || !flagged["lead-alpha"] || !flagged["lead-tilde"] {
		t.Fatalf("lead_workspace_label_drift flagged=%+v (all=%+v)", flagged, rep.Issues)
	}
}

func TestPatrolCheckClean(t *testing.T) {
	t.Parallel()
	h := newPatrolHarness(t, "")
	feed := filepath.Join(filepath.Dir(h.configHome), ".local", "state", "inbox", "feeds", "herdarchy-patrol.json")
	agentsJSON := `{"result":{"agents":[]}}`
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
			return []byte(agentsJSON), nil
		}
		return nil, nil
	}
	if code := h.run("patrol", "--local-only", "--check-clean"); code != ExitOK || !strings.Contains(h.stdout.String(), "total: 1 host(s), 0 finding(s)") {
		t.Fatalf("clean exit=%d out=%s err=%s", code, h.stdout.String(), h.stderr.String())
	}
	if code := h.run("patrol", "--local-only", "--check-clean", "--json"); code != ExitOK {
		t.Fatalf("clean json exit=%d", code)
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, role := range []store.RoleRecord{
			{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", AgentKind: "codex"},
			{Role: "worker-codex-check", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w1:p2", AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(role); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	agentsJSON = `{"result":{"agents":[
		{"name":"meta","agent":"codex","pane_id":"w1:p1","agent_status":"idle"},
		{"name":"","agent":"codex","pane_id":"w1:p2","agent_status":"idle"},
		{"name":"guest","agent":"codex","pane_id":"w1:p3","workspace_id":"w1","agent_status":"idle"}]}}`
	if code := h.run("patrol", "--local-only", "--check-clean"); code != ExitError || !strings.Contains(h.stdout.String(), "name_dropped") || !strings.Contains(h.stdout.String(), "unregistered") {
		t.Fatalf("dirty exit=%d out=%s", code, h.stdout.String())
	}
	if code := h.run("patrol", "--local-only", "--check-clean", "--json"); code != ExitError {
		t.Fatalf("dirty json exit=%d", code)
	}
	if _, err := os.Stat(feed); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("--check-clean must not write feed %s (err=%v)", feed, err)
	}
}
