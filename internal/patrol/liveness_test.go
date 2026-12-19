package patrol

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

func TestCheckCodexPluginHookTrust(t *testing.T) {
	t.Run("missing config returns nil", func(t *testing.T) {
		home := t.TempDir()
		if got := CheckCodexPluginHookTrust(home, ""); len(got) != 0 {
			t.Fatalf("want 0 issues, got %+v", got)
		}
	})

	t.Run("plugin disabled returns nil", func(t *testing.T) {
		codexHome := t.TempDir()
		cfg := `[plugins."herdarchy@herdarchy"]
enabled = false
`
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := CheckCodexPluginHookTrust("", codexHome); len(got) != 0 {
			t.Fatalf("want 0 issues when disabled, got %+v", got)
		}
	})

	t.Run("plugin enabled with missing trust entries flags enforcer_down", func(t *testing.T) {
		codexHome := t.TempDir()
		cfg := `[plugins."herdarchy@herdarchy"]
enabled = true

[hooks.state."herdarchy@herdarchy:hooks/codex-hooks.json:session_start:0:0"]
trusted_hash = "sha256:abc"

[hooks.state."herdarchy@herdarchy:hooks/codex-hooks.json:stop:0:0"]
trusted_hash = ""
`
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		got := CheckCodexPluginHookTrust("", codexHome)
		if len(got) != 1 {
			t.Fatalf("want 1 issue, got %+v", got)
		}
		if got[0].Kind != KindEnforcerDown || got[0].Subject != "codex-hooks" {
			t.Fatalf("unexpected issue: %+v", got[0])
		}
		if !strings.Contains(got[0].Title, "4/5") {
			t.Fatalf("expected 4/5 missing in title, got %q", got[0].Title)
		}
		for _, ev := range []string{"interrupt", "post_model_request", "stop", "user_prompt_submit"} {
			if !strings.Contains(got[0].Detail, ev) {
				t.Fatalf("detail %q missing event %q", got[0].Detail, ev)
			}
		}
	})

	t.Run("plugin enabled with explicitly disabled hook flags enforcer_down", func(t *testing.T) {
		codexHome := t.TempDir()
		var b strings.Builder
		b.WriteString("[plugins.\"herdarchy@herdarchy\"]\nenabled = true\n\n")
		for i, k := range expectedCodexPluginHookKeys {
			b.WriteString("[hooks.state.\"" + k + "\"]\ntrusted_hash = \"sha256:ok\"\n")
			if i == 0 {
				b.WriteString("enabled = false\n")
			}
			b.WriteString("\n")
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		got := CheckCodexPluginHookTrust("", codexHome)
		if len(got) != 1 || !strings.Contains(got[0].Title, "1/5") {
			t.Fatalf("expected 1/5 issue for disabled hook, got %+v", got)
		}
	})

	t.Run("plugin enabled with all 5 hooks trusted returns nil", func(t *testing.T) {
		home := t.TempDir()
		codexDir := filepath.Join(home, ".codex")
		if err := os.MkdirAll(codexDir, 0o700); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		b.WriteString("[plugins.\"herdarchy@herdarchy\"]\nenabled = true\n\n")
		for _, k := range expectedCodexPluginHookKeys {
			b.WriteString("[hooks.state.\"" + k + "\"]\ntrusted_hash = \"sha256:ok\"\n\n")
		}
		if err := os.WriteFile(filepath.Join(codexDir, "config.toml"), []byte(b.String()), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := CheckCodexPluginHookTrust(home, ""); len(got) != 0 {
			t.Fatalf("want 0 issues when all trusted, got %+v", got)
		}
	})
}

func TestCheckLiveRoleEnforcers(t *testing.T) {
	now := time.Date(2026, 12, 19, 6, 30, 0, 0, time.UTC)
	agents := []herdr.Agent{
		{Name: "w-young", PaneID: "p1", Status: "working"},
		{Name: "w-healthy", PaneID: "p2", Status: "working"},
		{Name: "w-silent-hooks", PaneID: "p3", Status: "idle"},
		{Name: "w-zero-created", PaneID: "p5", Status: "working"},
		{Name: "w-respawned", PaneID: "p6", Status: "working"},
	}
	tracked := []TrackedRoleLiveness{
		{Role: "w-young", PaneID: "p1", CreatedAt: now.Add(-2 * time.Minute)},
		{Role: "w-healthy", PaneID: "p2", CreatedAt: now.Add(-15 * time.Minute)},
		{Role: "w-silent-hooks", PaneID: "p3", CreatedAt: now.Add(-15 * time.Minute)},
		{Role: "w-not-live", PaneID: "p4", CreatedAt: now.Add(-20 * time.Minute)},
		{Role: "w-zero-created", PaneID: "p5"},
		{Role: "w-respawned", PaneID: "p6", CreatedAt: now.Add(-10 * time.Minute)},
	}
	seen := map[string]time.Time{
		"w-healthy":   now.Add(-5 * time.Minute),
		"w-respawned": now.Add(-30 * time.Minute), // stale event from prior incarnation
	}

	got := CheckLiveRoleEnforcers(agents, tracked, seen, now)
	if len(got) != 2 {
		t.Fatalf("want 2 issues (w-silent-hooks + w-respawned), got %+v", got)
	}
	if got[0].Kind != KindEnforcerDown || got[0].Subject != "w-silent-hooks" || got[0].PaneID != "p3" {
		t.Fatalf("unexpected issue[0]: %+v", got[0])
	}
	if got[1].Kind != KindEnforcerDown || got[1].Subject != "w-respawned" || got[1].PaneID != "p6" {
		t.Fatalf("unexpected issue[1]: %+v", got[1])
	}
}
