package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type leadFirstTabTestTab struct {
	TabID       string `json:"tab_id"`
	WorkspaceID string `json:"workspace_id"`
	Label       string `json:"label"`
	Number      int    `json:"number"`
}

type leadFirstTabTestPane struct {
	PaneID      string            `json:"pane_id"`
	TabID       string            `json:"tab_id"`
	WorkspaceID string            `json:"workspace_id"`
	Tokens      map[string]string `json:"tokens,omitempty"`
}

const leadFirstTabAgents = `{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"w1:p-meta","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"}]}}`
const leadFirstTabSharedAgents = `{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"w1:p-meta","tab_id":"w1:t1","workspace_id":"live-shared","agent_status":"idle"},{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"live-shared","agent_status":"idle"}]}}`
const leadFirstTabTwoLeadAgents = `{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"w1:p-meta","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},{"name":"lead-first","agent":"codex","pane_id":"w2:p-other","tab_id":"w2:t1","workspace_id":"w2","agent_status":"idle"},{"name":"lead-second","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"}]}}`

type leadFirstTabTestRunner struct {
	agents          string
	paneListErr     error
	tabs            []leadFirstTabTestTab
	panes           []leadFirstTabTestPane
	closedTabs      []leadFirstTabTestTab
	nextTabNumber   int
	preserveOnClose bool
	addPaneOnClose  bool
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
		return json.Marshal(map[string]any{"result": map[string]any{"tabs": r.tabs}})
	case "pane list":
		if r.paneListErr != nil {
			return nil, r.paneListErr
		}
		return json.Marshal(map[string]any{"result": map[string]any{"panes": r.panes}})
	case "pane move":
		if len(args) < 3 {
			return nil, errors.New("missing pane ID: " + line)
		}
		for i := range r.panes {
			if r.panes[i].PaneID != args[2] {
				continue
			}
			sourceTabID := r.panes[i].TabID
			workspace := r.panes[i].WorkspaceID
			if r.nextTabNumber == 0 {
				r.nextTabNumber = 1
				for _, tab := range r.tabs {
					if tab.WorkspaceID == workspace && tab.Number >= r.nextTabNumber {
						r.nextTabNumber = tab.Number + 1
					}
				}
			}
			if slices.Contains(args, "--new-tab") {
				number := r.nextTabNumber
				r.nextTabNumber++
				label := strconv.Itoa(1 + countLeadFirstTabTabs(r.tabs, workspace))
				if j := slices.Index(args, "--label"); j >= 0 && j+1 < len(args) {
					label = args[j+1]
				}
				tabID := fmt.Sprintf("%s:t%d", workspace, number)
				r.tabs = append(r.tabs, leadFirstTabTestTab{TabID: tabID, WorkspaceID: workspace, Label: label, Number: number})
				r.panes[i].TabID = tabID
			} else {
				for j := 3; j+1 < len(args); j++ {
					if args[j] == "--tab" {
						r.panes[i].TabID = args[j+1]
						break
					}
				}
			}
			if r.panes[i].TabID != sourceTabID && !slices.ContainsFunc(r.panes, func(p leadFirstTabTestPane) bool { return p.TabID == sourceTabID }) {
				r.removeTab(sourceTabID)
			}
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, errors.New("unknown pane: " + line)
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

func countLeadFirstTabTabs(tabs []leadFirstTabTestTab, workspaceID string) int {
	count := 0
	for _, tab := range tabs {
		if tab.WorkspaceID == workspaceID {
			count++
		}
	}
	return count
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

func assertLeadTabMovedAndConsultKept(t *testing.T, r *leadFirstTabTestRunner, leadPane, originalLabel string, allowPaneClose bool) {
	t.Helper()
	joined := strings.Join(r.calls, "\n")
	if (!allowPaneClose && strings.Contains(joined, "herdr pane close")) || strings.Contains(joined, "report-metadata") {
		t.Fatal("Lead placement closed a pane or rewrote metadata: " + joined)
	}
	for _, want := range []string{"herdr pane move " + leadPane + " --tab w2:t1 --split right --no-focus", "herdr pane move w2:p-consult --new-tab --label " + originalLabel + " --no-focus", "herdr tab rename w2:t1 🤖 💤 lead-layout"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing call %q in:\n%s", want, joined)
		}
	}
	if got := tabLabel(r.tabs, "w2:t1"); got != "🤖 💤 lead-layout" {
		t.Fatalf("Lead tab label = %q", got)
	}
	for _, pane := range r.panes {
		if pane.PaneID == "w2:p-consult" || pane.PaneID == "w2:p-other" {
			if pane.TabID == "w2:t1" || tabLabel(r.tabs, pane.TabID) != originalLabel {
				t.Fatalf("evicted pane %q lost its tab label", pane.PaneID)
			}
		}
	}
	if !slices.ContainsFunc(r.panes, func(p leadFirstTabTestPane) bool {
		return p.PaneID == "w2:p-consult" && p.Tokens["herdarchy-consult"] == "1"
	}) {
		t.Fatal("consult pane disappeared")
	}
}

func TestWorkerAdoptLeadFirstTabMovesConsultPaneAndUpdatesStore(t *testing.T) {
	h, r := leadFirstTabHarness(t, true)
	r.tabs[1].Label = "custom-shell"
	seedLeadFirstTabMeta(t, h)
	addLeadFirstTabRole(t, h, "worker-fixture", store.TierWorker, "w2:p-other", "w2:t1")
	r.agents = `{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"w1:p-meta","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"},{"name":"worker-fixture","agent":"codex","pane_id":"w2:p-other","tab_id":"w2:t1","workspace_id":"w2","agent_status":"idle"}]}}`
	code, doc := h.result("worker", "adopt", "lead-layout", "--as", "lead")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("worker adopt: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	data := doc["data"].(map[string]any)
	if data["tab_id"] != "w2:t1" {
		t.Fatalf("adopted tab_id = %v, want w2:t1", data["tab_id"])
	}
	if got := h.rows("SELECT tab_id FROM roles WHERE role='lead-layout'"); len(got) != 1 || got[0] != "w2:t1" {
		t.Fatalf("stored lead tab_id = %v, want [w2:t1]", got)
	}
	assertLeadTabMovedAndConsultKept(t, r, "w2:p-lead", "custom-shell", false)
}

func TestWorkerAdoptLeadFirstTabDoesNotEvictAnotherActiveLead(t *testing.T) {
	h, r := leadFirstTabHarness(t, true)
	seedLeadFirstTabMeta(t, h)
	addLeadFirstTabRole(t, h, "lead-first", store.TierLead, "w2:p-other", "stale-tab")
	r.agents = leadFirstTabTwoLeadAgents
	if code := h.run("worker", "adopt", "lead-second", "--as", "lead"); code != ExitOK {
		t.Fatalf("worker adopt: exit=%d stderr=%s", code, h.stderr.String())
	}
	if got := h.rows("SELECT tab_id FROM roles WHERE role='lead-second'"); len(got) != 1 || got[0] != "w2:t2" {
		t.Fatalf("adopted Lead tab_id = %v, want live tab [w2:t2]", got)
	}
	assertNoArrangementMoves(t, r)
}

func TestHandoffCommitLeadFirstTabArrangesLead(t *testing.T) {
	runHandoffCommitLeadFirstTab(t, false, false)
}

func TestHandoffCommitEvictsOutgoingLeadWithoutManagedLabel(t *testing.T) {
	runHandoffCommitLeadFirstTab(t, true, false)
}

func TestHandoffCommitWithAnotherLeadInFirstTabKeepsReplacementInItsLiveTab(t *testing.T) {
	runHandoffCommitLeadFirstTab(t, false, true)
}

func runHandoffCommitLeadFirstTab(t *testing.T, outgoingFirst, protectedFirstTab bool) {
	h, r := leadFirstTabHarness(t, true)
	outgoingTab := "w2:t2"
	if outgoingFirst {
		outgoingTab, r.tabs[1].Label, r.panes[3].TabID = "w2:t1", "🤖 💤 lead-layout", "w2:t1"
	}
	seedLeadFirstTabLead(t, h, "w2:p-lead", outgoingTab)
	if protectedFirstTab {
		addLeadFirstTabRole(t, h, "lead-holder", store.TierLead, "w2:p-other", "stale-tab")
	}
	r.agents = strings.Replace(`{"result":{"agents":[{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"},{"name":"","agent":"agy","pane_id":"w2:p-target","tab_id":"w2:t3","workspace_id":"w2","agent_status":"idle"},{"name":"lead-holder","agent":"codex","pane_id":"w2:p-other","tab_id":"w2:t1","workspace_id":"w2","agent_status":"idle"}]}}`, `"tab_id":"w2:t2"`, `"tab_id":"`+outgoingTab+`"`, 1)

	if code := h.run("handoff", "prepare", "--role", "lead-layout", "--target-kind", "agy", "--json"); code != ExitOK {
		t.Fatalf("prepare: exit=%d stderr=%s", code, h.stderr.String())
	}
	var prep struct {
		Data struct {
			HandoffID string `json:"handoff_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &prep); err != nil || prep.Data.HandoffID == "" {
		t.Fatalf("prepare output: %s (err=%v)", h.stdout.String(), err)
	}
	if code := h.run("handoff", "stage", "--id", prep.Data.HandoffID, "--pane", "w2:p-target"); code != ExitOK {
		t.Fatalf("stage: exit=%d stderr=%s", code, h.stderr.String())
	}
	if code := h.run("handoff", "commit", "--id", prep.Data.HandoffID); code != ExitOK {
		t.Fatalf("commit: exit=%d stderr=%s", code, h.stderr.String())
	}
	if slices.ContainsFunc(r.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p-lead" }) {
		t.Fatalf("outgoing lead pane remained after commit: %+v", r.panes)
	}
	wantTab := map[bool]string{true: "w2:t3", false: "w2:t1"}[protectedFirstTab]
	if got := h.rows("SELECT pane_id,tab_id FROM roles WHERE role='lead-layout'"); len(got) != 1 || got[0] != "w2:p-target|"+wantTab {
		t.Fatalf("committed lead binding = %v, want [w2:p-target|%s]", got, wantTab)
	}
	joined := strings.Join(r.calls, "\n")
	if protectedFirstTab {
		if strings.Contains(joined, "herdr pane move") || !strings.Contains(joined, "herdr pane close w2:p-lead") {
			t.Fatalf("handoff changed a protected layout or failed to close its outgoing pane: %s panes=%+v", joined, r.panes)
		}
		return
	}
	if !strings.Contains(joined, "herdr pane move w2:p-target --tab w2:t1 --split right --no-focus") || (!outgoingFirst && !strings.Contains(joined, "herdr tab rename w2:t1 🤖 💤 lead-layout")) {
		t.Fatalf("lead handoff layout calls = %s", joined)
	}
	if outgoingFirst {
		if !strings.Contains(joined, "herdr pane move w2:p-lead --new-tab --no-focus") || strings.Contains(joined, "--label 🤖") {
			t.Fatalf("outgoing Lead label leaked into an evicted tab: %s", joined)
		}
		for _, pane := range r.panes {
			if pane.PaneID == "w2:p-lead" && strings.HasPrefix(tabLabel(r.tabs, pane.TabID), "🤖") {
				t.Fatalf("outgoing Lead tab kept managed label: %+v", pane)
			}
		}
	} else {
		if !strings.Contains(joined, "herdr pane move w2:p-consult --new-tab --label 💬 💤 topic-a --no-focus") {
			t.Fatalf("consult label was not passed during handoff: %s", joined)
		}
		assertLeadTabMovedAndConsultKept(t, r, "w2:p-target", "💬 💤 topic-a", true)
	}
}

func tabLabel(tabs []leadFirstTabTestTab, id string) string {
	for _, tab := range tabs {
		if tab.TabID == id {
			return tab.Label
		}
	}
	return ""
}

func assertNoArrangementMoves(t *testing.T, r *leadFirstTabTestRunner) {
	t.Helper()
	if calls := strings.Join(r.calls, "\n"); strings.Contains(calls, "herdr pane move") {
		t.Fatalf("arrangement moved a pane: %s", calls)
	}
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
				if got := h.rows("SELECT tab_id FROM roles WHERE role='lead-layout'"); len(got) != 1 || got[0] != "w2:t1" {
					t.Fatalf("stored lead tab_id = %v, want [w2:t1]", got)
				}
				if !strings.Contains(strings.Join(r.calls, "\n"), "herdr pane move w2:p-lead --tab w2:t1 --split right --no-focus") {
					t.Fatalf("SessionStart did not arrange Lead: %v", r.calls)
				}
				assertLeadTabMovedAndConsultKept(t, r, "w2:p-lead", "💬 💤 topic-a", false)
			} else {
				if got := h.rows("SELECT tab_id FROM roles WHERE role='lead-layout'"); len(got) != 1 || got[0] != "w2:t2" {
					t.Fatalf("disabled SessionStart changed lead tab_id: %v", got)
				}
				for _, call := range r.calls {
					if strings.Contains(call, "tab list") || strings.Contains(call, "pane move") || strings.Contains(call, "pane list") {
						t.Fatalf("disabled SessionStart did layout work: %v", r.calls)
					}
				}
			}
			if code, doc := h.result("role", "arrange", "lead-layout", "--json"); code != ExitOK || doc["outcome"] != "ok" || h.rows("SELECT tab_id FROM roles WHERE role='lead-layout'")[0] != "w2:t1" {
				t.Fatalf("role arrange Lead: code=%d data=%v", code, doc)
			}
			if code, doc := h.result("role", "arrange", "--all", "--json"); code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("role arrange --all: code=%d data=%v", code, doc)
			}
		})
	}
}

func TestSessionStartProtectsAnotherActiveLeadInFirstTab(t *testing.T) {
	for _, tc := range []struct {
		role, pane, tab string
		blocked         bool
	}{
		{"lead-first", "w2:p-other", "w2:t1", false}, {"lead-second", "w2:p-lead", "w2:t2", true},
	} {
		t.Run(tc.role, func(t *testing.T) {
			h, r := leadFirstTabHarness(t, true)
			seedLeadFirstTabMeta(t, h)
			addLeadFirstTabRole(t, h, "lead-first", store.TierLead, "w2:p-other", "stale-tab")
			addLeadFirstTabRole(t, h, "lead-second", store.TierLead, "w2:p-lead", "w2:t2")
			r.agents = leadFirstTabTwoLeadAgents
			if result := h.start(tc.pane); result.code != ExitOK {
				t.Fatalf("SessionStart: %+v", result)
			}
			if got := h.rows("SELECT tab_id FROM roles WHERE role='" + tc.role + "'"); len(got) != 1 || got[0] != tc.tab {
				t.Fatalf("stored tab for %s = %v, want [%s]", tc.role, got, tc.tab)
			}
			if tc.blocked {
				assertNoArrangementMoves(t, r)
			}
		})
	}
}

func TestRoleArrangeRefusesWhenAnotherActiveLeadHoldsFirstTab(t *testing.T) {
	h, r := leadFirstTabHarness(t, true)
	seedLeadFirstTabMeta(t, h)
	addLeadFirstTabRole(t, h, "lead-first", store.TierLead, "w2:p-other", "stale-tab")
	addLeadFirstTabRole(t, h, "lead-second", store.TierLead, "w2:p-lead", "stale-tab")
	r.agents = leadFirstTabTwoLeadAgents
	if code := h.run("role", "arrange", "lead-second"); code != ExitRefused || !strings.Contains(h.stderr.String(), `lead-first`) {
		t.Fatalf("role arrange did not refuse and name the holder: exit=%d stderr=%s", code, h.stderr.String())
	}
	if got := h.rows("SELECT tab_id FROM roles WHERE role='lead-second'"); len(got) != 1 || got[0] != "w2:t2" {
		t.Fatalf("stale target tab was not refreshed from the live pane: %v", got)
	}
	assertNoArrangementMoves(t, r)
	if strings.Contains(strings.Join(r.calls, "\n"), "herdr tab rename") {
		t.Fatalf("refused role arrange renamed a tab: %v", r.calls)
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
			_, err := arrangeRoleTab(context.Background(), r, root, "local", "lead-target", "w2:p-lead", "w2:t2", "w2", true, "")
			if err == nil || strings.Contains(strings.Join(r.calls, "\n"), "herdr pane move") {
				t.Fatalf("failed %s read should not arrange panes: err=%v calls=%v", name, err, r.calls)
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
		_, err := tx.AdoptRole(store.RoleRecord{Role: "lead-layout", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "w2:p-lead", TabID: "w2:t2", WorkspaceID: "stale-ws", AgentKind: "codex"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.env = map[string]string{"HERDR_PANE_ID": "w2:p-lead"}
	r.agents = leadFirstTabAgents
	if h.run("role", "arrange") != ExitOK {
		t.Fatal("role arrange failed")
	}
	r.calls = nil
	r.agents = leadFirstTabSharedAgents
	if code := h.run("role", "arrange", "lead-layout", "--label", "custom"); code != ExitError {
		t.Fatalf("invalid label exit=%d, want %d", code, ExitError)
	}
	if code := h.run("role", "arrange", "--all", "--label", "custom"); code != ExitError {
		t.Fatalf("--all Lead label exit=%d, want %d", code, ExitError)
	}
	if code := h.run("role", "arrange", "--all"); code != ExitRefused {
		t.Fatalf("shared workspace arrange exit=%d, want %d", code, ExitRefused)
	}
	if strings.Contains(strings.Join(r.calls, "\n"), "pane move") {
		t.Fatal("shared workspace arrange moved panes")
	}
	r.agents = `{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"w1:p-meta","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"}]}}`
	if code := h.run("role", "arrange", "--all"); code != ExitRefused || strings.Contains(strings.Join(r.calls, "\n"), "pane move") || strings.Contains(strings.Join(r.calls, "\n"), "tab rename") {
		t.Fatalf("missing target mutated layout: exit=%d calls=%v", code, r.calls)
	}
}

func TestArrangeRoleTabSanitizesLabels(t *testing.T) {
	for _, label := range []string{"🤖 💤 lead-layout", "-zsh", "\x01bad", "bad\n", "1", "zsh"} {
		h, r := leadFirstTabHarness(t, true)
		r.tabs[1].Label = label
		r.panes[3].TabID = "w2:t1"
		got, err := arrangeRoleTab(context.Background(), r, h.storeRoot(), "local", "lead-layout", "w2:p-lead", "w2:t1", "w2", true, "🤖 💤 lead-layout")
		if err != nil || got.TabID != "w2:t1" || strings.Contains(strings.Join(r.calls, "\n"), "--new-tab --label") || tabLabel(r.tabs, "w2:t1") != "🤖 💤 lead-layout" {
			t.Fatalf("unsafe label copied or Lead relabel missing for %q: result=%+v err=%v calls=%v", label, got, err, r.calls)
		}
	}
}
