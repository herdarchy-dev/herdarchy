package cli

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/tabtitle"
)

func TestIsGenericTabLabel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		label string
		want  bool
	}{
		{"", true},
		{"   ", true},
		{"1", true},
		{"42", true},
		{"tab", true},
		{"Tab 1", true},
		{"tab-2", true},
		{"tab#3", true},
		{"zsh", true},
		{"-zsh", true},
		{"bash", true},
		{"fish", true},
		{"terminal", true},
		{"shell", true},
		{"codex", true},
		{"Claude Code", true},
		{"agy", true},
		{"default", true},
		{"untitled", true},
		{"🤖 Meta", false},
		{"release-prep", false},
		{"debug-ci", false},
		{"1-custom", false},
		{"zsh-config", false},
		{"my worker", false},
	}
	for _, tt := range tests {
		if got := tabtitle.IsGenericTabLabel(tt.label); got != tt.want {
			t.Errorf("tabtitle.IsGenericTabLabel(%q) = %v, want %v", tt.label, got, tt.want)
		}
	}
}

func TestWorkerAdoptSyncsGenericTabTitle(t *testing.T) {
	t.Parallel()

	newAdoptHarness := func(t *testing.T, label string, withAsk, failList, failRename bool) (*harness, *[][]string) {
		t.Helper()
		h := newHarness(t)
		h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
		h.config(soloConfig)
		h.init("solo")
		if withAsk {
			if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
				if _, err := tx.AdoptRole(store.RoleRecord{
					Role: "meta", Tier: store.TierMeta, Machine: "local",
					PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", AgentKind: "claude",
				}); err != nil {
					return err
				}
				if _, err := tx.AdoptRole(store.RoleRecord{
					Role: "lead-example", ParentRole: "meta", Tier: store.TierLead, Machine: "local",
					PaneID: "w1:p2", TabID: "w1:t2", WorkspaceID: "w1", AgentKind: "codex",
				}); err != nil {
					return err
				}
				due := h.now().Add(30 * time.Minute)
				_, err := tx.Send(store.Message{
					ID: "ask-1", From: "meta", To: "lead-example", Kind: store.KindAsk,
					Body: "Inspect build cache", Wakes: true, Due: &due,
				}, "test")
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		var renames [][]string
		h.runner.Handle = func(name string, args []string) ([]byte, error) {
			if name != "herdr" || len(args) < 2 {
				return nil, errors.New("unexpected command: " + name)
			}
			switch args[0] + " " + args[1] {
			case "agent list":
				return []byte(`{"result":{"agents":[{"name":"lead-example","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","cwd":"/work","agent_status":"idle"}]}}`), nil
			case "tab list":
				if failList {
					return nil, errors.New("tab list unavailable")
				}
				raw, err := json.Marshal(map[string]any{
					"result": map[string]any{
						"tabs": []map[string]any{
							{"tab_id": "w1:t2", "workspace_id": "w1", "label": label, "number": 2, "pane_count": 1},
						},
					},
				})
				return raw, err
			case "tab rename":
				renames = append(renames, append([]string(nil), args...))
				if failRename {
					return nil, errors.New("tab rename unavailable")
				}
				return []byte(`{"result":{"ok":true}}`), nil
			default:
				return nil, errors.New("unexpected herdr command: " + args[0] + " " + args[1])
			}
		}
		return h, &renames
	}

	for _, tc := range []struct {
		name       string
		label      string
		withAsk    bool
		failList   bool
		failRename bool
		wantRename []string
	}{
		{name: "empty label uses role name", label: "", wantRename: []string{"tab", "rename", "w1:t2", "🤖 💤 lead-example"}},
		{name: "numeric label uses role name", label: "1", wantRename: []string{"tab", "rename", "w1:t2", "🤖 💤 lead-example"}},
		{name: "shell label uses role name", label: "zsh", wantRename: []string{"tab", "rename", "w1:t2", "🤖 💤 lead-example"}},
		{name: "bare role label adds bot prefix", label: "lead-example", wantRename: []string{"tab", "rename", "w1:t2", "🤖 💤 lead-example"}},
		{name: "tool label with open ask uses role title", label: "codex", withAsk: true, wantRename: []string{"tab", "rename", "w1:t2", "🤖 💤 lead-example: Inspect build cach"}},
		{name: "manual label preserved", label: "release-prep"},
		{name: "meta emoji label preserved", label: "🤖 Meta"},
		{name: "tab list failure is non-fatal", label: "zsh", failList: true},
		{name: "tab rename failure is non-fatal", label: "zsh", failRename: true, wantRename: []string{"tab", "rename", "w1:t2", "🤖 💤 lead-example"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, renames := newAdoptHarness(t, tc.label, tc.withAsk, tc.failList, tc.failRename)
			code, doc := h.result("worker", "adopt", "lead-example", "--as", "lead")
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("worker adopt failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
			}
			if tc.wantRename == nil {
				if len(*renames) != 0 {
					t.Fatalf("unexpected tab renames: %v", *renames)
				}
				return
			}
			if len(*renames) != 1 || !slices.Equal((*renames)[0], tc.wantRename) {
				t.Fatalf("tab renames = %v, want [%v]", *renames, tc.wantRename)
			}
		})
	}
}
