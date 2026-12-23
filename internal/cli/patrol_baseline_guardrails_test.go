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

func TestPatrolIgnoreWorkspacesAndCleanup(t *testing.T) {
	t.Parallel()
	h := newPatrolHarness(t, "[patrol]\nignore_workspaces = [\"consult\"]\n[worker]\ndefault_model = \"model-a\"\n")
	roles := []store.RoleRecord{
		{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w-m:p1", TabID: "w-m:t1", WorkspaceID: "w-m", AgentKind: "claude"},
		{Role: "lead-c", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w-c:p1", TabID: "w-c:t1", WorkspaceID: "w-c", AgentKind: "codex"},
		{Role: "worker-codex-c-old", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w-c:p2", TabID: "w-c:t2", WorkspaceID: "w-c", AgentKind: "codex"},
		{Role: "worker-codex-c-done", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w-c:p3", TabID: "w-c:t3", WorkspaceID: "w-c", AgentKind: "codex"},
		{Role: "worker-codex-c-dropped", ParentRole: "lead-c", Tier: store.TierWorker, Machine: "local", PaneID: "w-c:p5", TabID: "w-c:t5", WorkspaceID: "w-c", AgentKind: "codex"},
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now().Add(-30*time.Minute), func(tx *store.Tx) error {
		for _, r := range roles {
			if _, err := tx.AdoptRole(r); err != nil {
				return err
			}
		}
		_, err := tx.Send(store.Message{From: store.Meta, To: "worker-codex-c-done", Kind: store.KindNote, Body: "synthetic note"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}

	wsListErr := false
	var closed []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"meta","agent":"claude","pane_id":"w-m:p1","tab_id":"w-m:t1","workspace_id":"w-m","agent_status":"idle"},
				{"name":"lead-c","agent":"codex","pane_id":"w-c:p1","tab_id":"w-c:t1","workspace_id":"w-c","agent_status":"idle"},
				{"name":"worker-codex-c-old","agent":"codex","pane_id":"w-c:p2","tab_id":"w-c:t2","workspace_id":"w-c","agent_status":"idle"},
				{"name":"worker-codex-c-done","agent":"codex","pane_id":"w-c:p3","tab_id":"w-c:t3","workspace_id":"w-c","agent_status":"done"},
				{"name":"","agent":"codex","pane_id":"w-c:p5","tab_id":"w-c:t5","workspace_id":"w-c","agent_status":"idle"},
				{"name":"guest-c","agent":"codex","pane_id":"w-c:p4","tab_id":"w-c:t4","workspace_id":"w-c","agent_status":"done"},
				{"name":"guest-n","agent":"codex","pane_id":"w-n:p1","tab_id":"w-n:t1","workspace_id":"w-n","agent_status":"done"}]}}`), nil
		case "workspace list":
			if wsListErr {
				return nil, errors.New("workspace list down")
			}
			return []byte(`{"result":{"workspaces":[
				{"workspace_id":"w-m","label":"meta"},{"workspace_id":"w-c","label":"consult"},
				{"workspace_id":"w-c2","label":"consult"},{"workspace_id":"w-n","label":"work"},{"workspace_id":"w-s","label":"spare"}]}}`), nil
		case "tab list":
			return []byte(`{"result":{"tabs":[{"tab_id":"w-m:t1","workspace_id":"w-m","label":"🤖 ✅ meta"},{"tab_id":"w-c:t1","workspace_id":"w-c","label":"lead-c"}]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[
				{"pane_id":"w-c:p9","tab_id":"w-c:t9","workspace_id":"w-c","agent":""},
				{"pane_id":"w-c2:p1","tab_id":"w-c2:t1","workspace_id":"w-c2","agent":""},
				{"pane_id":"w-s:p1","tab_id":"w-s:t1","workspace_id":"w-s","agent":""}]}}`), nil
		case "pane read":
			if slices.Contains(args, "w-c:p2") {
				return []byte("plugin contents changed\nhook approval required\n"), nil
			}
			return []byte(""), nil
		case "pane process-info":
			if args[len(args)-1] == "w-c:p2" {
				return []byte(`{"result":{"process_info":{"foreground_processes":[{"pid":2,"name":"codex","argv":["codex","--model","model-b"]}]}}}`), nil
			}
			return []byte(`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["-zsh"]}]}}}`), nil
		case "tab close":
			closed = append(closed, args[len(args)-1])
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, nil
	}

	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, iss := range rep.Issues {
		if blob := iss.Subject + " " + iss.PaneID + " " + iss.Detail; strings.Contains(blob, "w-c") || strings.Contains(blob, "lead-c") || strings.Contains(blob, "guest-c") || strings.Contains(blob, "worker-codex-c-") {
			t.Fatalf("ignored workspace leaked into patrol: %+v", iss)
		}
		kinds[iss.Kind] = true
	}
	if !kinds["unregistered"] || !kinds["empty_shell_workspace"] || kinds["name_dropped"] {
		t.Fatalf("expected non-ignored findings, got %+v", rep.Issues)
	}
	code, doc := h.result("cleanup", "--dry-run", "--json")
	raw, _ := json.Marshal(doc["data"])
	var cj cleanupJSON
	if code != ExitOK || json.Unmarshal(raw, &cj) != nil || len(cj.Items) != 1 || cj.Items[0].Role != "guest-n" {
		t.Fatalf("cleanup dry-run code=%d items=%+v", code, cj.Items)
	}
	if code := h.run("cleanup", "--apply", "--force", "--include-untracked"); code != ExitOK || !slices.Equal(closed, []string{"w-n:t1"}) {
		t.Fatalf("cleanup apply exit=%d closed=%v stderr=%s", code, closed, h.stderr.String())
	}
	wsListErr, closed = true, nil
	if code := h.run("cleanup", "--apply", "--force", "--include-untracked", "--json"); code == ExitOK || len(closed) != 0 {
		t.Fatalf("expected fail-closed cleanup on workspace list error: code=%d closed=%v", code, closed)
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
