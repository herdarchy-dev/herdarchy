package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type leadFirstTabTestTab struct {
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
	Focused     bool   `json:"focused"`
}

type leadFirstTabTestPane struct {
	PaneID      string            `json:"pane_id"`
	TabID       string            `json:"tab_id"`
	WorkspaceID string            `json:"workspace_id"`
	Tokens      map[string]string `json:"tokens,omitempty"`
}

const leadFirstTabAgents = `{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"w1:p-meta","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"}]}}`
const leadFirstTabSharedAgents = `{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"w1:p-meta","tab_id":"w1:t1","workspace_id":"live-shared","agent_status":"idle"},{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"live-shared","agent_status":"idle"}]}}`

type leadFirstTabTestRunner struct {
	mu              sync.Mutex
	agents          string
	paneListErr     error
	tabs            []leadFirstTabTestTab
	panes           []leadFirstTabTestPane
	closedTabs      []leadFirstTabTestTab
	preserveOnClose bool
	addPaneOnClose  bool
	moves           *atomic.Int32
	moveErr         error
	calls           []string
}

func (r *leadFirstTabTestRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	r.calls = append(r.calls, line)
	if name != "herdr" || len(args) < 2 {
		return nil, errors.New("unexpected command: " + line)
	}
	switch args[0] + " " + args[1] {
	case "agent list":
		return []byte(r.agents), nil
	case "tab list":
		r.mu.Lock()
		tabs := r.tabs
		if len(args) >= 4 && args[2] == "--workspace" {
			tabs = slices.DeleteFunc(slices.Clone(tabs), func(tab leadFirstTabTestTab) bool { return tab.WorkspaceID != args[3] })
		}
		out, err := json.Marshal(map[string]any{"result": map[string]any{"tabs": tabs}})
		r.mu.Unlock()
		return out, err
	case "pane list":
		if r.paneListErr != nil {
			return nil, r.paneListErr
		}
		panes := r.panes
		if len(args) >= 4 && args[2] == "--workspace" {
			panes = slices.DeleteFunc(slices.Clone(panes), func(pane leadFirstTabTestPane) bool { return pane.WorkspaceID != args[3] })
		}
		return json.Marshal(map[string]any{"result": map[string]any{"panes": panes}})
	case "tab get":
		for _, tab := range r.tabs {
			if tab.TabID == args[2] {
				return json.Marshal(map[string]any{"result": map[string]any{"tab": tab}})
			}
		}
		return nil, errors.New("unknown tab: " + line)
	case "tab rename":
		for i := range r.tabs {
			if r.tabs[i].TabID == args[2] {
				r.tabs[i].Label = args[3]
			}
		}
		return []byte(`{"result":{"ok":true}}`), nil
	case "tab close":
		tabID := args[2]
		if r.preserveOnClose {
			for _, tab := range r.tabs {
				if tab.TabID == tabID {
					r.closedTabs = append(r.closedTabs, tab)
				}
			}
		} else {
			r.removeTab(tabID)
			r.panes = slices.DeleteFunc(r.panes, func(p leadFirstTabTestPane) bool { return p.TabID == tabID })
		}
		return []byte(`{"result":{"ok":true}}`), nil
	case "pane close":
		if r.preserveOnClose {
			return []byte(`{"result":{"ok":true}}`), nil
		}
		paneIndex := -1
		for i := range r.panes {
			if r.panes[i].PaneID == args[2] {
				paneIndex = i
				break
			}
		}
		if paneIndex < 0 {
			return nil, errors.New("unknown pane: " + line)
		}
		tabID := r.panes[paneIndex].TabID
		if r.addPaneOnClose {
			r.panes = append(r.panes, leadFirstTabTestPane{PaneID: "w2:p-race", TabID: tabID, WorkspaceID: "w2"})
			r.addPaneOnClose = false
		}
		r.panes = slices.DeleteFunc(r.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == args[2] })
		if !slices.ContainsFunc(r.panes, func(p leadFirstTabTestPane) bool { return p.TabID == tabID }) {
			r.removeTab(tabID)
		}
		return []byte(`{"result":{"ok":true}}`), nil
	case "agent rename":
		return []byte(`{"result":{"ok":true}}`), nil
	default:
		return nil, errors.New("unexpected command: " + line)
	}
}

func (r *leadFirstTabTestRunner) removeTab(tabID string) {
	for _, tab := range r.tabs {
		if tab.TabID == tabID {
			r.closedTabs = append(r.closedTabs, tab)
		}
	}
	r.tabs = slices.DeleteFunc(r.tabs, func(tab leadFirstTabTestTab) bool { return tab.TabID == tabID })
}

func (r *leadFirstTabTestRunner) tabSnapshot() []leadFirstTabTestTab {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.tabs)
}

func startTabMoveSocket(t *testing.T, move func(string, int) error) (string, *atomic.Int32) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "ha-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "herdr.sock")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var count atomic.Int32
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			var req struct {
				Method string `json:"method"`
				Params struct {
					TabID string `json:"tab_id"`
					Index int    `json:"insert_index"`
				} `json:"params"`
			}
			err = json.NewDecoder(conn).Decode(&req)
			if err == nil && req.Method == "tab.move" {
				count.Add(1)
				if move != nil {
					err = move(req.Params.TabID, req.Params.Index)
				}
			} else if err == nil {
				err = fmt.Errorf("unexpected socket method %q", req.Method)
			}
			response := "{}\n"
			if err != nil {
				response = "{\"error\":{\"code\":\"synthetic_move_failure\"}}\n"
			}
			_, _ = conn.Write([]byte(response))
			_ = conn.Close()
		}
	}()
	return path, &count
}

func leadFirstTabHarness(t *testing.T, enabled bool) (*harness, *leadFirstTabTestRunner) {
	t.Helper()
	h := newHarness(t)
	flag := "false"
	if enabled {
		flag = "true"
	}
	h.config(soloConfig + "\n[handoff]\nlead_first_tab = " + flag + "\nmeta_tab_label = \"synthetic-meta-label\"\n")
	h.init("solo")
	r := &leadFirstTabTestRunner{
		tabs: []leadFirstTabTestTab{
			{TabID: "w1:t1", WorkspaceID: "w1", Label: "1", Number: 1},
			{TabID: "w2:t1", WorkspaceID: "w2", Label: "💬 💤 topic-a", Number: 1},
			{TabID: "w2:t2", WorkspaceID: "w2", Label: "2", Number: 2},
			{TabID: "w2:t3", WorkspaceID: "w2", Label: "3", Number: 3},
		},
		panes: []leadFirstTabTestPane{
			{PaneID: "w1:p-meta", TabID: "w1:t1", WorkspaceID: "w1"},
			{PaneID: "w2:p-consult", TabID: "w2:t1", WorkspaceID: "w2", Tokens: map[string]string{"herdarchy-consult": "1"}},
			{PaneID: "w2:p-other", TabID: "w2:t1", WorkspaceID: "w2"},
			{PaneID: "w2:p-lead", TabID: "w2:t2", WorkspaceID: "w2"},
			{PaneID: "w2:p-target", TabID: "w2:t3", WorkspaceID: "w2"},
		},
	}
	socketPath, moves := startTabMoveSocket(t, func(tabID string, index int) error {
		r.mu.Lock()
		defer r.mu.Unlock()
		if r.moveErr != nil {
			return r.moveErr
		}
		from := slices.IndexFunc(r.tabs, func(tab leadFirstTabTestTab) bool { return tab.TabID == tabID })
		workspaceID := r.tabs[from].WorkspaceID
		base := slices.IndexFunc(r.tabs, func(tab leadFirstTabTestTab) bool { return tab.WorkspaceID == workspaceID })
		tab := r.tabs[from]
		r.tabs = slices.Delete(r.tabs, from, from+1)
		r.tabs = slices.Insert(r.tabs, base+index, tab)
		return nil
	})
	r.moves = moves
	h.env = map[string]string{"HERDR_SOCKET_PATH": socketPath}
	h.hookEnv = map[string]string{"HERDR_SOCKET_PATH": socketPath}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		return r.Run(context.Background(), name, args...)
	}
	return h, r
}

func seedLeadFirstTabMeta(t *testing.T, h *harness) {
	t.Helper()
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{
			Role: store.Meta, Tier: store.TierMeta, Machine: "local",
			PaneID: "w1:p-meta", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "codex",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func seedLeadFirstTabLead(t *testing.T, h *harness, paneID, tabID string) {
	t.Helper()
	seedLeadFirstTabMeta(t, h)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{
			Role: "lead-layout", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local",
			PaneID: paneID, TabID: tabID, WorkspaceID: "w2", AgentKind: "codex",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func addLeadFirstTabRole(t *testing.T, h *harness, role, tier, paneID, tabID string) {
	t.Helper()
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{Role: role, ParentRole: store.Meta, Tier: tier, Machine: "local", PaneID: paneID, TabID: tabID, WorkspaceID: "w2", AgentKind: "codex"})
		return err
	})
}

func tabLabel(tabs []leadFirstTabTestTab, id string) string {
	for _, tab := range tabs {
		if tab.TabID == id {
			return tab.Label
		}
	}
	return ""
}

func TestSessionStartLeadFirstTabEnabledAndDisabled(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "enabled", false: "disabled"}[enabled], func(t *testing.T) {
			h, r := leadFirstTabHarness(t, enabled)
			seedLeadFirstTabLead(t, h, "w2:p-lead", "w2:t2")
			r.agents = leadFirstTabAgents

			result := h.start("w2:p-lead")
			if result.code != ExitOK {
				t.Fatalf("SessionStart: %+v", result)
			}
			if enabled {
				if got := tabIDs(r.tabSnapshot(), "w2"); !slices.Equal(got, []string{"w2:t2", "w2:t1", "w2:t3"}) || r.moves.Load() != 1 {
					t.Fatalf("enabled tabs=%v moves=%d", got, r.moves.Load())
				}
			} else {
				if r.moves.Load() != 0 || slices.ContainsFunc(r.calls, func(call string) bool {
					return strings.Contains(call, "tab list") || strings.Contains(call, "pane list")
				}) {
					t.Fatalf("disabled SessionStart did layout work: %v", r.calls)
				}
			}
			if got := h.rows("SELECT tab_id FROM roles WHERE role='lead-layout'"); len(got) != 1 || got[0] != "w2:t2" {
				t.Fatalf("stored lead tab_id = %v, want [w2:t2]", got)
			}
			if code, doc := h.result("role", "arrange", "lead-layout", "--json"); code != ExitOK || doc["outcome"] != "ok" || h.rows("SELECT tab_id FROM roles WHERE role='lead-layout'")[0] != "w2:t2" {
				t.Fatalf("role arrange Lead: code=%d data=%v", code, doc)
			}
			if code, doc := h.result("role", "arrange", "--all", "--json"); code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("role arrange --all: code=%d data=%v", code, doc)
			}
		})
	}
}

func TestArrangeRoleTabFailsClosedOnStoreOrPaneListError(t *testing.T) {
	for _, storeFailure := range []bool{true, false} {
		name := "pane list"
		if storeFailure {
			name = "store"
		}
		t.Run(name, func(t *testing.T) {
			h, r := leadFirstTabHarness(t, true)
			root := h.storeRoot()
			if storeFailure {
				root += "/missing"
			} else {
				r.paneListErr = errors.New("synthetic pane list failure")
			}
			_, err := arrangeRoleTab(context.Background(), Env{Runner: r, Getenv: func(k string) string { return h.env[k] }}, root, "local", "lead-target", "w2:p-lead", true, "")
			if err == nil || r.moves.Load() != 0 {
				t.Fatalf("failed %s read result: err=%v moves=%d", name, err, r.moves.Load())
			}
		})
	}
}

func TestRoleArrangeSelectionAndValidation(t *testing.T) {
	h, r := leadFirstTabHarness(t, true)
	seedLeadFirstTabMeta(t, h)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{Role: "worker-sample", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w2:p-other", TabID: "w2:t1", WorkspaceID: "w2", AgentKind: "codex"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	r.agents = leadFirstTabSharedAgents
	if code := h.run("role", "arrange", "worker-sample"); code != ExitRefused {
		t.Fatalf("worker arrange exit=%d, want %d", code, ExitRefused)
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: "lead-old", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w2:p-lead", TabID: "w2:t2", WorkspaceID: "stale-ws", AgentKind: "codex"}); err != nil {
			return err
		}
		if _, err := tx.CollectRole("lead-old", false, true); err != nil {
			return err
		}
		if _, err := tx.AdoptRole(store.RoleRecord{Role: "lead-layout", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w2:p-lead", TabID: "w2:t2", WorkspaceID: "stale-ws", AgentKind: "codex"}); err != nil {
			return err
		}
		_, err := tx.AdoptRole(store.RoleRecord{Role: "lead-remote", ParentRole: store.Meta, Tier: store.TierLead, Machine: "remote", PaneID: "remote-pane", TabID: "remote-tab", WorkspaceID: "remote-ws", AgentKind: "codex"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.env["HERDR_PANE_ID"] = "w2:p-lead"
	r.agents = leadFirstTabAgents
	if h.run("role", "arrange") != ExitOK {
		t.Fatal("role arrange failed")
	}
	if got := h.rows("SELECT tab_id FROM roles WHERE role='lead-remote'"); !slices.Equal(got, []string{"remote-tab"}) {
		t.Fatalf("remote role was rebound: %v", got)
	}
	r.calls = nil
	r.moves.Store(0)
	r.agents = leadFirstTabSharedAgents
	if code := h.run("role", "arrange", "lead-layout", "--label", "custom"); code != ExitError {
		t.Fatalf("invalid label exit=%d, want %d", code, ExitError)
	}
	if code := h.run("role", "arrange", "--all", "--label", "custom"); code != ExitError {
		t.Fatalf("--all Lead label exit=%d, want %d", code, ExitError)
	}
	if code := h.run("role", "arrange", "--all"); code != ExitOK {
		t.Fatalf("shared workspace arrange exit=%d, want success", code)
	}
	if r.moves.Load() != 0 {
		t.Fatalf("ordered shared workspace sent %d moves", r.moves.Load())
	}
	r.calls = nil
	addLeadFirstTabRole(t, h, "lead-gone", store.TierLead, "gone-pane", "gone-tab")
	r.agents = leadFirstTabAgents
	if code := h.run("role", "arrange", "--all"); code != ExitRefused || r.moves.Load() != 0 || strings.Contains(strings.Join(r.calls, "\n"), "tab rename") {
		t.Fatalf("missing target mutated layout: exit=%d calls=%v", code, r.calls)
	}
}

func TestRoleArrangeOrdersRoleTabs(t *testing.T) {
	for _, tc := range []struct {
		target, before, after string
		moves                 int
	}{
		{"lead-b", "A C1 C2 B", "A B C1 C2", 1},
		{"lead-d", "A C1 B C2 D", "A B D C1 C2", 2},
		{"lead-b", "C1 A M B C2", "M A B C1 C2", 3},
	} {
		t.Run(tc.before, func(t *testing.T) {
			h, r := leadFirstTabHarness(t, true)
			r.tabs, r.panes = nil, nil
			before, after := strings.Fields(tc.before), strings.Fields(tc.after)
			ids := make(map[string]string, len(before))
			var targetPane string
			for i, name := range before {
				id, pane := fmt.Sprintf("w2:t%d", i+1), fmt.Sprintf("pane-%d", i)
				ids[name] = id
				r.tabs = append(r.tabs, leadFirstTabTestTab{TabID: id, WorkspaceID: "w2", Label: name, Focused: i == 0})
				r.panes = append(r.panes, leadFirstTabTestPane{PaneID: pane, TabID: id, WorkspaceID: "w2"})
				if name == "M" {
					h.storeWrite(func(tx *store.Tx) error {
						_, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: pane, TabID: "stale", WorkspaceID: "w2", AgentKind: "codex"})
						return err
					})
				} else if !strings.HasPrefix(name, "C") {
					role := "lead-" + strings.ToLower(name)
					addLeadFirstTabRole(t, h, role, store.TierLead, pane, "stale")
					if role == tc.target {
						targetPane = pane
					}
				}
			}
			r.agents = fmt.Sprintf(`{"result":{"agents":[{"name":%q,"agent":"codex","pane_id":%q,"tab_id":"stale","workspace_id":"w2","agent_status":"idle"}]}}`, tc.target, targetPane)
			focused := r.tabs[0].TabID
			if code := h.run("role", "arrange", tc.target); code != ExitOK {
				t.Fatalf("role arrange: exit=%d stderr=%s", code, h.stderr.String())
			}
			got := r.tabSnapshot()
			for i, name := range after {
				if got[i].TabID != ids[name] || strings.HasPrefix(name, "C") && tabLabel(got, ids[name]) != name {
					t.Fatalf("tab order/labels = %v, want %v", tabIDs(got, "w2"), after)
				}
			}
			if int(r.moves.Load()) != tc.moves || !slices.ContainsFunc(got, func(tab leadFirstTabTestTab) bool { return tab.TabID == focused && tab.Focused }) {
				t.Fatalf("moves=%d focused tabs=%v, want %d moves with original focus", r.moves.Load(), got, tc.moves)
			}
		})
	}
}

func TestWorkerAdoptLeadArrangementMovesWholeTab(t *testing.T) {
	h, r := leadFirstTabHarness(t, true)
	seedLeadFirstTabMeta(t, h)
	r.agents = `{"result":{"agents":[{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"}]}}`
	code, doc := h.result("worker", "adopt", "lead-layout", "--as", "lead")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("worker adopt: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	if got := tabIDs(r.tabSnapshot(), "w2"); got[0] != "w2:t2" || r.panes[3].TabID != "w2:t2" || h.rows("SELECT tab_id FROM roles WHERE role='lead-layout'")[0] != "w2:t2" || r.moves.Load() != 1 {
		t.Fatalf("tabs=%v panes=%+v moves=%d", got, r.panes, r.moves.Load())
	}
}
func TestArrangeRoleTabFailedMoveReportsErrorAndRefreshesStore(t *testing.T) {
	h, r := leadFirstTabHarness(t, true)
	seedLeadFirstTabMeta(t, h)
	r.tabs = []leadFirstTabTestTab{{TabID: "w2:t1", WorkspaceID: "w2"}, {TabID: "w2:t2", WorkspaceID: "w2"}}
	r.panes = []leadFirstTabTestPane{{PaneID: "pane-other", TabID: "w2:t1", WorkspaceID: "w2"}, {PaneID: "pane-lead", TabID: "w2:t2", WorkspaceID: "w2"}}
	addLeadFirstTabRole(t, h, "lead-fail", store.TierLead, "pane-lead", "stale-tab")
	r.agents = `{"result":{"agents":[{"name":"lead-fail","agent":"codex","pane_id":"pane-lead","tab_id":"stale","workspace_id":"w2","agent_status":"idle"}]}}`
	r.moveErr = errors.New("synthetic tab move failure")
	if code := h.run("role", "arrange", "lead-fail"); code != ExitTempFail {
		t.Fatalf("failed move exit=%d stderr=%s", code, h.stderr.String())
	}
	if got := h.rows("SELECT tab_id,workspace_id FROM roles WHERE role='lead-fail'"); len(got) != 1 || got[0] != "w2:t2|w2" {
		t.Fatalf("stored live binding after failure=%v", got)
	}
	if r.moves.Load() != 1 || strings.Contains(strings.Join(r.calls, "\n"), "pane move") {
		t.Fatalf("moves=%d calls=%v", r.moves.Load(), r.calls)
	}
}

func tabIDs(tabs []leadFirstTabTestTab, workspaceID string) []string {
	var out []string
	for _, tab := range tabs {
		if workspaceID == "" || tab.WorkspaceID == workspaceID {
			out = append(out, tab.TabID)
		}
	}
	return out
}
