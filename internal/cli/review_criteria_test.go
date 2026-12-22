package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestReviewRequiresCriteriaMessageForCaller(t *testing.T) {
	tests := []struct {
		name        string
		role        string
		tier        string
		pane        string
		wantMessage string
		wantNext    string
	}{
		{
			name:        "tracked worker without parent ask",
			role:        "worker-fixture",
			tier:        store.TierWorker,
			pane:        "w1:p1",
			wantMessage: `tracked worker "worker-fixture" has no active parent ask`,
			wantNext:    "As a worker without an active parent ask, pass --criteria FILE or --criteria-text TEXT.",
		},
		{
			name:        "tracked lead",
			role:        "lead-fixture",
			tier:        store.TierLead,
			pane:        "w1:p1",
			wantMessage: `parent-ask criteria apply only to tracked workers; tracked non-worker role "lead-fixture" must provide acceptance criteria`,
			wantNext:    "Pass --criteria FILE or --criteria-text TEXT for this tracked non-worker role.",
		},
		{
			name:        "standalone caller",
			wantMessage: "caller is not a tracked role and has no parent-ask acceptance criteria",
			wantNext:    "Pass --criteria FILE or --criteria-text TEXT to provide acceptance criteria.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.config(soloConfig)
			h.init("solo")

			if tt.role != "" {
				if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
					_, err := tx.RegisterRole(store.RoleRecord{
						Role:       tt.role,
						ParentRole: store.Meta,
						Tier:       tt.tier,
						Machine:    "local",
						PaneID:     tt.pane,
						State:      store.RoleActive,
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				h.env = map[string]string{"HERDR_PANE_ID": tt.pane}
				h.answer(fmt.Sprintf(`{"result":{"agents":[{"name":%q,"pane_id":%q,"agent":"codex","agent_status":"working"}]}}`, tt.role, tt.pane), nil)
			}

			code, doc := h.result("review")
			assertError(t, code, doc, ExitError, "invalid_invocation")
			errInfo := doc["error"].(map[string]any)
			if got := errInfo["message"]; got != tt.wantMessage {
				t.Errorf("message = %q, want %q", got, tt.wantMessage)
			}
			if got := errInfo["next_action"]; got != tt.wantNext {
				t.Errorf("next_action = %q, want %q", got, tt.wantNext)
			}
		})
	}
}

func TestReviewCriteriaGuardsUndeliveredAndSupersededParentAsks(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	seed, due := store.Seed{Target: "solo", MachineID: "local"}, h.now().Add(time.Hour)
	var ask store.Message
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "w-test:p0", State: store.RoleActive},
			{Role: "worker-fixture", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w-test:p1", State: store.RoleActive},
		} {
			if _, err := tx.AdoptRole(r); err != nil {
				return err
			}
		}
		var err error
		ask, err = tx.Send(store.Message{From: store.Meta, To: "worker-fixture", Kind: store.KindAsk, Body: "locked criteria", Wakes: true, Due: &due}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.env = map[string]string{"HERDR_PANE_ID": "w-test:p1"}
	h.answer(`{"result":{"agents":[{"name":"worker-fixture","pane_id":"w-test:p1","agent":"codex","agent_status":"working"}]}}`, nil)
	check := func(contains string) {
		t.Helper()
		code, doc := h.result("review")
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
		info := doc["error"].(map[string]any)
		message, next := info["message"].(string), info["next_action"].(string)
		if !strings.Contains(message, contains) || !strings.Contains(next, "Stop hook") || !strings.Contains(next, "interactive user-input tools") {
			t.Errorf("message=%q next=%q", message, next)
		}
	}
	check("undelivered parent ask")
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
		if err := tx.SetTurn("worker-fixture", store.RoleTurn{Session: "session-fixture", Turn: store.TurnBusy, Ask: ask.ID, Prompt: "prompt-fixture"}); err != nil {
			return err
		}
		_, err := tx.Close(store.Meta, ask.ID, "superseded", "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check("closed or superseded mid-turn")
}
