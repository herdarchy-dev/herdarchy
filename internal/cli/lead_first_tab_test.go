package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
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

type leadFirstTabTestRunner struct {
	agents string
	tabs   []leadFirstTabTestTab
	panes  []leadFirstTabTestPane
	calls  []string
	newTab int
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
		return json.Marshal(map[string]any{"result": map[string]any{"panes": r.panes}})
	case "pane move":
		if len(args) < 3 {
			return nil, errors.New("missing pane ID: " + line)
		}
		for i := range r.panes {
			if r.panes[i].PaneID != args[2] {
				continue
			}
			if slices.Contains(args, "--new-tab") {
				r.newTab++
				r.panes[i].TabID = fmt.Sprintf("w2:t%d", r.newTab+10)
			} else {
				for j := 3; j+1 < len(args); j++ {
					if args[j] == "--tab" {
						r.panes[i].TabID = args[j+1]
						break
					}
				}
			}
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, errors.New("unknown pane: " + line)
	case "agent rename", "tab rename":
		return []byte(`{"result":{"ok":true}}`), nil
	default:
		return nil, errors.New("unexpected command: " + line)
	}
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
			{TabID: "w9:t1", WorkspaceID: "w9", Label: "other-workspace", Number: 1},
			{TabID: "w2:t1", WorkspaceID: "w2", Label: "lead-managed", Number: 1},
			{TabID: "w2:t2", WorkspaceID: "w2", Label: "2", Number: 2},
			{TabID: "w2:t3", WorkspaceID: "w2", Label: "3", Number: 3},
		},
		panes: []leadFirstTabTestPane{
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

func assertLeadTabMovedAndConsultKept(t *testing.T, r *leadFirstTabTestRunner) {
	t.Helper()
	joined := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"herdr pane move w2:p-lead --tab w2:t1 --split right --no-focus",
		"herdr pane move w2:p-consult --new-tab --no-focus",
		"herdr pane move w2:p-other --new-tab --no-focus",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing call %q in:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "pane close") || strings.Contains(joined, "report-metadata") || strings.Contains(joined, "tab rename") {
		t.Fatalf("lead placement closed panes, changed metadata, or changed the managed label: %s", joined)
	}
	for _, pane := range r.panes {
		if pane.PaneID == "w2:p-consult" {
			if pane.TabID == "w2:t1" || pane.Tokens["herdarchy-consult"] != "1" {
				t.Fatalf("consult pane after move = %+v, want new tab and its marker preserved", pane)
			}
			return
		}
	}
	t.Fatal("consult pane disappeared")
}

func TestWorkerAdoptLeadFirstTabMovesConsultPaneAndUpdatesStore(t *testing.T) {
	h, r := leadFirstTabHarness(t, true)
	seedLeadFirstTabMeta(t, h)
	r.agents = `{"result":{"agents":[
{"name":"meta","agent":"codex","pane_id":"w1:p-meta","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},
{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"}]}}`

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
	assertLeadTabMovedAndConsultKept(t, r)
}

func TestHandoffCommitLeadFirstTabArrangesLead(t *testing.T) {
	h, r := leadFirstTabHarness(t, true)
	seedLeadFirstTabLead(t, h, "w2:p-lead", "w2:t2")
	r.agents = `{"result":{"agents":[
{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"},
{"name":"","agent":"agy","pane_id":"w2:p-target","tab_id":"w2:t3","workspace_id":"w2","agent_status":"idle"}]}}`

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
	if got := h.rows("SELECT pane_id,tab_id FROM roles WHERE role='lead-layout'"); len(got) != 1 || got[0] != "w2:p-target|w2:t1" {
		t.Fatalf("committed lead binding = %v, want [w2:p-target|w2:t1]", got)
	}
	joined := strings.Join(r.calls, "\n")
	if !strings.Contains(joined, "herdr pane move w2:p-target --tab w2:t1 --split right --no-focus") ||
		!strings.Contains(joined, "herdr pane move w2:p-consult --new-tab --no-focus") ||
		!strings.Contains(joined, "herdr tab rename w2:t1 🤖 💤 lead-layout") {
		t.Fatalf("lead handoff layout calls = %s", joined)
	}
}

func TestSessionStartLeadFirstTabEnabledAndDisabled(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		t.Run(map[bool]string{true: "enabled", false: "disabled"}[enabled], func(t *testing.T) {
			h, r := leadFirstTabHarness(t, enabled)
			seedLeadFirstTabLead(t, h, "w2:p-lead", "w2:t2")
			r.agents = `{"result":{"agents":[
{"name":"lead-layout","agent":"codex","pane_id":"w2:p-lead","tab_id":"w2:t2","workspace_id":"w2","agent_status":"idle"}]}}`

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
				if strings.Contains(strings.Join(r.calls, "\n"), "tab rename") {
					t.Fatalf("SessionStart applied the Meta label to Lead: %v", r.calls)
				}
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
		})
	}
}
