package cli

import (
	"context"
	"fmt"
	"testing"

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
