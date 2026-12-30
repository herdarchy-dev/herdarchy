package cli

import (
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestGateBashResolvesConsultCallerTier(t *testing.T) {
	h := newConsultHandoffHarness(t, true)
	h.config(soloConfig + "\n[hierarchy]\nmode = \"enforce\"\n")

	h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
	if code, doc := h.result("gate", "bash", "--command", "git commit -m synthetic"); code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("consult gate result: exit=%d doc=%v", code, doc)
	}

	h.env = map[string]string{"HERDR_PANE_ID": leadPane}
	code, doc := h.result("gate", "bash", "--command", "git commit -m synthetic")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
}
