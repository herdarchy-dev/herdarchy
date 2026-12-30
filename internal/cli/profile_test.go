package cli

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProfileCooldownCommandsPersistAndPrune(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	if code := h.run("profile", "pause", "profile-a", "--until", "+1h", "--reason", "fixture"); code != ExitOK {
		t.Fatalf("pause exit=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
	}
	path := filepath.Join(h.stateHome, "herdarchy", profileCooldownFile)
	if code, doc := h.result("profile", "status"); code != ExitOK || len(doc["data"].(map[string]any)["cooldowns"].([]any)) != 1 {
		t.Fatalf("status=%v exit=%d", doc, code)
	}
	if code := h.run("profile", "resume", "profile-a"); code != ExitOK {
		t.Fatalf("resume exit=%d stderr=%s", code, h.stderr.String())
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{}\n" {
		t.Fatalf("resumed ledger=%s err=%v", data, err)
	}
	if err := os.WriteFile(path, []byte(`{"profile-a":{"until":"2029-01-01T00:00:00Z"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, doc := h.result("profile", "status"); code != ExitOK || len(doc["data"].(map[string]any)["cooldowns"].([]any)) != 0 {
		t.Fatalf("expired status=%v exit=%d", doc, code)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{}\n" {
		t.Fatalf("expired ledger=%s err=%v", data, err)
	}
	if err := updateProfileCooldown(filepath.Dir(path), "profile-b", &profileCooldown{Until: clock.Add(-time.Minute)}, clock); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "{}\n" {
		t.Fatalf("write pruning=%s err=%v", data, err)
	}
}
