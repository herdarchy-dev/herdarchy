package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestPatrolEmptyShellWorkspaceAndTabAudit(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": h.configHome}
	h.config(soloConfig)
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{
			Role: "lead-alpha", ParentRole: store.Meta, Tier: store.TierLead,
			Machine: "local", PaneID: "w-lead:p1", TabID: "w-lead:t1", WorkspaceID: "w-lead", AgentKind: "codex",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	bareShell := `{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["-zsh"]}]}}}`
	busyProc := `{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":20,"foreground_processes":[{"pid":20,"name":"caffeinate","argv":["caffeinate","-dimsu"]}]}}}`
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected: " + name)
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"lead-alpha","agent":"codex","pane_id":"w-lead:p1","tab_id":"w-lead:t1","workspace_id":"w-lead","agent_status":"working"}
			]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[
				{"workspace_id":"w-empty","label":"spare-shell"},
				{"workspace_id":"w-busy","label":"keep-awake"},
				{"workspace_id":"w-parent","label":"repo-main","worktree":{"checkout_path":"/repo/demo","repo_root":"/repo/demo","repo_key":"/repo/demo/.git","is_linked_worktree":false}},
				{"workspace_id":"w-wt","label":"wt-demo","worktree":{"checkout_path":"/wt/demo","repo_root":"/repo/demo","repo_key":"/repo/demo/.git","is_linked_worktree":true}},
				{"workspace_id":"w-lead","label":"lead-ws"},
				{"workspace_id":"w-err","label":"probe-fail"}
			]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[
				{"pane_id":"w-empty:p1","tab_id":"w-empty:t1","workspace_id":"w-empty"},
				{"pane_id":"w-busy:p1","tab_id":"w-busy:t1","workspace_id":"w-busy"},
				{"pane_id":"w-parent:p1","tab_id":"w-parent:t1","workspace_id":"w-parent"},
				{"pane_id":"w-wt:p1","tab_id":"w-wt:t1","workspace_id":"w-wt"},
				{"pane_id":"w-lead:p1","tab_id":"w-lead:t1","workspace_id":"w-lead","agent":"codex"},
				{"pane_id":"w-lead:p2","tab_id":"w-lead:t2","workspace_id":"w-lead"},
				{"pane_id":"w-lead:p3","tab_id":"w-lead:t3","workspace_id":"w-lead"},
				{"pane_id":"w-err:p1","tab_id":"w-err:t1","workspace_id":"w-err"}
			]}}`), nil
		case "pane process-info":
			switch args[len(args)-1] {
			case "w-empty:p1", "w-parent:p1", "w-wt:p1", "w-lead:p2":
				return []byte(bareShell), nil
			case "w-busy:p1", "w-lead:p3":
				return []byte(busyProc), nil
			case "w-err:p1":
				return nil, errors.New("pane_not_found")
			}
		case "pane read":
			return []byte(""), nil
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
	got := map[string]bool{}
	for _, iss := range rep.Issues {
		if iss.Kind == "empty_shell_workspace" || iss.Kind == "empty_shell_tab" {
			got[iss.Kind+":"+iss.Subject] = true
		}
	}
	if len(got) != 2 || !got["empty_shell_workspace:w-empty"] || !got["empty_shell_tab:w-lead:t2"] {
		t.Fatalf("unexpected empty shell findings: %+v (all: %+v)", got, rep.Issues)
	}
	if code := h.run("patrol", "--local-snapshot"); code != ExitOK {
		t.Fatalf("local-snapshot exit=%d stderr=%s", code, h.stderr.String())
	}
	var snap localPatrolSnapshot
	if err := json.Unmarshal(h.stdout.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	snapGot := map[string]bool{}
	for _, iss := range snap.Issues {
		if iss.Kind == "empty_shell_workspace" || iss.Kind == "empty_shell_tab" {
			snapGot[iss.Kind+":"+iss.Subject] = true
		}
	}
	if !snapGot["empty_shell_workspace:w-empty"] || !snapGot["empty_shell_tab:w-lead:t2"] {
		t.Fatalf("local-snapshot missing empty shell findings: %+v", snap.Issues)
	}
}

func TestPatrolLeadWorkspaceRepoAnchorHasNoFalseFindings(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": h.configHome}
	h.config(soloConfig)
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{
			Role: "lead-demo", ParentRole: store.Meta, Tier: store.TierLead,
			Machine: "local", PaneID: "w-lead:p1", TabID: "w-lead:t1", WorkspaceID: "w-lead", RepoRoot: "/repo/demo", AgentKind: "codex",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected: " + name)
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"lead-demo","agent":"codex","pane_id":"w-lead:p1","tab_id":"w-lead:t1","workspace_id":"w-lead","cwd":"/state/leads/demo","agent_status":"working"}]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-lead","label":"repo-main","worktree":{"checkout_path":"/repo/demo","repo_root":"/repo/demo","repo_key":"/repo/demo/.git","is_linked_worktree":false}}]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[
				{"pane_id":"w-lead:p1","tab_id":"w-lead:t1","workspace_id":"w-lead","cwd":"/state/leads/demo","agent":"codex"},
				{"pane_id":"w-lead:p2","tab_id":"w-lead:t2","workspace_id":"w-lead","cwd":"/repo/demo"}
			]}}`), nil
		case "pane process-info":
			return []byte(`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["-zsh"]}]}}}`), nil
		case "pane read":
			return []byte(""), nil
		default:
			return nil, nil
		}
	}
	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	var report remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	for _, issue := range report.Issues {
		switch issue.Kind {
		case "empty_shell_workspace", "empty_shell_tab", "misplaced":
			t.Fatalf("unexpected Lead workspace finding: %+v", issue)
		}
	}
}

func TestHomeWorkspaceKeepsOneIdleBareShellAnchor(t *testing.T) {
	for _, tabKind := range []string{"none", "tracked role", "consult"} {
		for _, idleCount := range []int{1, 2} {
			t.Run(tabKind+"/"+strconv.Itoa(idleCount)+" idle tabs", func(t *testing.T) {
				const workspaceID = "w-home"
				workspaces := []herdr.Workspace{{WorkspaceID: workspaceID, Label: "~"}}
				var panes []herdr.Pane
				var agents []herdr.Agent
				var roles []store.RoleRecord
				switch tabKind {
				case "tracked role":
					panes = append(panes, herdr.Pane{PaneID: workspaceID + ":p0", TabID: workspaceID + ":t0", WorkspaceID: workspaceID, Agent: "codex"})
					agents = append(agents, herdr.Agent{Name: "lead-test", WorkspaceID: workspaceID, TabID: workspaceID + ":t0", Agent: "codex"})
					roles = append(roles, store.RoleRecord{Role: "lead-test", WorkspaceID: workspaceID, TabID: workspaceID + ":t0", State: store.RoleActive})
				case "consult":
					panes = append(panes, herdr.Pane{PaneID: workspaceID + ":p0", TabID: workspaceID + ":t0", WorkspaceID: workspaceID, Tokens: map[string]string{consultToken: "1"}})
				}
				for i := 1; i <= idleCount; i++ {
					id := strconv.Itoa(i)
					panes = append(panes, herdr.Pane{PaneID: workspaceID + ":p" + id, TabID: workspaceID + ":t" + id, WorkspaceID: workspaceID})
				}
				issues := runEmptyShellAudit(t, workspaces, panes, agents, roles)
				want := 0
				if idleCount == 2 {
					want = 1
				}
				if len(issues) != want {
					t.Fatalf("empty shell issues = %+v, want %d", issues, want)
				}
				if want == 1 && (issues[0].Kind != "empty_shell_tab" || issues[0].Subject != workspaceID+":t2") {
					t.Fatalf("issue = %+v, want second idle tab %s:t2", issues[0], workspaceID)
				}
			})
		}
	}
}

func TestEmptyShellFlagsRepoTabWhenAnotherTabAnchorsRepository(t *testing.T) {
	workspaces := []herdr.Workspace{{
		WorkspaceID: "w-lead",
		Worktree:    &herdr.WorkspaceWorktree{RepoRoot: "/repo/demo", CheckoutPath: "/repo/demo"},
	}}
	panes := []herdr.Pane{
		{PaneID: "w-lead:p1", TabID: "w-lead:t1", WorkspaceID: "w-lead", CWD: "/repo/demo"},
		{PaneID: "w-lead:p2", TabID: "w-lead:t2", WorkspaceID: "w-lead", CWD: "/repo/demo/src", Agent: "codex"},
	}
	agents := []herdr.Agent{{Name: "lead-test", TabID: "w-lead:t2", WorkspaceID: "w-lead", Agent: "codex"}}
	roles := []store.RoleRecord{{Role: "lead-test", WorkspaceID: "w-lead", TabID: "w-lead:t2", State: store.RoleActive}}
	issues := runEmptyShellAudit(t, workspaces, panes, agents, roles)
	if len(issues) != 1 || issues[0].Kind != "empty_shell_tab" || issues[0].Subject != "w-lead:t1" {
		t.Fatalf("empty shell issues = %+v, want redundant repo-cwd tab w-lead:t1", issues)
	}
}

func TestEmptyShellPreservesOneOfMultipleRepoAnchorTabs(t *testing.T) {
	workspaces := []herdr.Workspace{{
		WorkspaceID: "w-lead",
		Worktree:    &herdr.WorkspaceWorktree{RepoRoot: "/repo/demo", CheckoutPath: "/repo/demo"},
	}}
	panes := []herdr.Pane{
		{PaneID: "w-lead:p1", TabID: "w-lead:t1", WorkspaceID: "w-lead", CWD: "/state/leads/demo", Agent: "codex"},
		{PaneID: "w-lead:p2", TabID: "w-lead:t2", WorkspaceID: "w-lead", CWD: "/repo/demo"},
		{PaneID: "w-lead:p3", TabID: "w-lead:t3", WorkspaceID: "w-lead", CWD: "/repo/demo"},
	}
	agents := []herdr.Agent{{Name: "lead-test", TabID: "w-lead:t1", WorkspaceID: "w-lead", Agent: "codex"}}
	roles := []store.RoleRecord{{Role: "lead-test", WorkspaceID: "w-lead", TabID: "w-lead:t1", State: store.RoleActive}}
	issues := runEmptyShellAudit(t, workspaces, panes, agents, roles)
	if len(issues) != 1 || issues[0].Kind != "empty_shell_tab" || issues[0].Subject != "w-lead:t3" {
		t.Fatalf("empty shell issues = %+v, want redundant repo-cwd tab w-lead:t3", issues)
	}
}

func TestEmptyShellParentWorkspaceDetection(t *testing.T) {
	realRepo := t.TempDir()
	aliasRoot := filepath.Join(t.TempDir(), "repo-alias")
	if err := os.Symlink(realRepo, aliasRoot); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}

	cases := []struct {
		name, cwd string
		parent    herdr.Workspace
		child     herdr.Workspace
		role      bool
		want      int
	}{
		{"repo root", "/outside", shellAuditWS("w-parent", "/repo/demo", "/repo/demo", "/repo/demo/.git", false), shellAuditWS("w-child", "/repo/demo", "/worktrees/demo", "/repo/demo/.git", true), false, 0},
		{"checkout path", "/outside", shellAuditWS("w-parent", "", "/repo/demo", "", false), shellAuditWS("w-child", "/repo/demo", "/worktrees/demo", "", true), false, 0},
		{"repo key", "/repo/parent", shellAuditWS("w-parent", "/repo/parent", "", "/git/common/demo.git", false), shellAuditWS("w-child", "/repo/demo", "/worktrees/demo", "/git/common/demo.git", true), false, 0},
		{"symlink-resolved path", "/outside", shellAuditWS("w-parent", "", realRepo, "", false), shellAuditWS("w-child", aliasRoot, "/worktrees/demo", "", true), false, 0},
		{"pane cwd under child root", "/repo/demo/src", herdr.Workspace{WorkspaceID: "w-parent"}, shellAuditWS("w-child", "/repo/demo", "/worktrees/demo", "", true), false, 0},
		{"active role", "/tmp/lead-shell", herdr.Workspace{WorkspaceID: "w-parent"}, herdr.Workspace{}, true, 0},
		{"outside child root", "/repo/demo-other", herdr.Workspace{WorkspaceID: "w-parent"}, shellAuditWS("w-child", "/repo/demo", "/worktrees/demo", "", true), false, 1},
		{"standalone", "/tmp/standalone", herdr.Workspace{WorkspaceID: "w-standalone"}, herdr.Workspace{}, false, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			workspaces := []herdr.Workspace{tc.parent}
			if tc.child.WorkspaceID != "" {
				workspaces = append(workspaces, tc.child)
			}
			roles := []store.RoleRecord(nil)
			if tc.role {
				roles = append(roles, store.RoleRecord{Role: "lead-test", WorkspaceID: tc.parent.WorkspaceID, TabID: tc.parent.WorkspaceID + ":t1", State: store.RoleActive})
			}
			issues := runEmptyShellAudit(t, workspaces, []herdr.Pane{{
				PaneID: tc.parent.WorkspaceID + ":p1", TabID: tc.parent.WorkspaceID + ":t1", WorkspaceID: tc.parent.WorkspaceID, CWD: tc.cwd,
			}}, nil, roles)
			if len(issues) != tc.want {
				t.Fatalf("empty shell issues = %+v, want %d issue(s)", issues, tc.want)
			}
			if tc.want == 1 && issues[0].Kind != "empty_shell_workspace" {
				t.Fatalf("issue = %+v, want empty_shell_workspace", issues[0])
			}
		})
	}
}

func shellAuditWS(id, root, checkout, key string, linked bool) herdr.Workspace {
	return herdr.Workspace{WorkspaceID: id, Worktree: &herdr.WorkspaceWorktree{
		RepoRoot: root, CheckoutPath: checkout, RepoKey: key, IsLinkedWorktree: linked,
	}}
}

func runEmptyShellAudit(t *testing.T, workspaces []herdr.Workspace, panes []herdr.Pane, agents []herdr.Agent, roles []store.RoleRecord) []patrolIssue {
	t.Helper()
	workspacesJSON := mustJSON(t, map[string]any{"result": map[string]any{"workspaces": workspaces}})
	panesJSON := mustJSON(t, map[string]any{"result": map[string]any{"panes": panes}})
	h := newHarness(t)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected command")
		}
		switch args[0] + " " + args[1] {
		case "workspace list":
			return []byte(workspacesJSON), nil
		case "pane list":
			return []byte(panesJSON), nil
		case "pane process-info":
			return []byte(`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["-zsh"]}]}}}`), nil
		default:
			return nil, errors.New("unexpected command: " + strings.Join(args, " "))
		}
	}
	return emptyShellAuditIssues(context.Background(), herdr.Client{Runner: h.runner}, "local", agents, roles, panes, indexConsultPanes(agents, panes))
}
func TestPatrolEmptyShellTabSkipsMarkedConsultPane(t *testing.T) {
	h := newHarness(t)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, errors.New("unexpected command")
		}
		switch args[0] + " " + args[1] {
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-demo","label":"Team"}]}}`), nil
		case "pane process-info":
			return []byte(`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["-zsh"]}]}}}`), nil
		default:
			return nil, errors.New("unexpected Herdr operation")
		}
	}
	agents := []herdr.Agent{{Name: "lead-alpha", WorkspaceID: "w-demo", TabID: "w-demo:t1"}}
	roles := []store.RoleRecord{{Role: "lead-alpha", Tier: store.TierLead, WorkspaceID: "w-demo", TabID: "w-demo:t1"}}
	panes := []herdr.Pane{
		{PaneID: "w-demo:p1", TabID: "w-demo:t1", WorkspaceID: "w-demo", Agent: "codex"},
		{PaneID: "w-demo:p2", TabID: "w-demo:t2", WorkspaceID: "w-demo", Tokens: map[string]string{consultToken: "1"}},
		{PaneID: "w-demo:p3", TabID: "w-demo:t3", WorkspaceID: "w-demo"},
	}
	consult := indexConsultPanes(agents, panes)
	issues := emptyShellAuditIssues(context.Background(), herdr.Client{Runner: h.runner}, "local", agents, roles, panes, consult)
	if len(issues) != 1 || issues[0].Kind != "empty_shell_tab" || issues[0].Subject != "w-demo:t3" {
		t.Fatalf("issues = %+v, want only the unmarked empty shell tab", issues)
	}
}
