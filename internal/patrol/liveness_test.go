package patrol

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// codexPluginSource returns the repository directory the marketplace ships
// as the Codex hooks plugin.
func codexPluginSource(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", ".agents", "plugins", "marketplace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Plugins []struct {
			Name   string `json:"name"`
			Source struct {
				Path string `json:"path"`
			} `json:"source"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	name, _, _ := strings.Cut(codexPluginID, "@")
	for _, p := range m.Plugins {
		if p.Name == name {
			return filepath.Join("..", "..", filepath.FromSlash(p.Source.Path))
		}
	}
	t.Fatalf("marketplace has no plugin %q", name)
	return ""
}

// setupCodex installs the repository's Codex plugin into a temporary Codex
// home and writes a config trusting keys (bound to contentHash) plus preToolUseEntry.
func setupCodex(t *testing.T, trust func(key string) bool, contentHash, preToolUseEntry string) (codexHome, root string, keys []string) {
	t.Helper()
	codexHome = t.TempDir()
	root = filepath.Join(codexHome, "plugins", "cache", "herdarchy", "herdarchy", "0.1.0")
	if err := os.CopyFS(root, os.DirFS(codexPluginSource(t))); err != nil {
		t.Fatal(err)
	}
	keys, err := codexPluginHookKeys(root)
	if err != nil {
		t.Fatal(err)
	}
	if contentHash == "current" {
		if contentHash, err = codexPluginContentHash(root); err != nil {
			t.Fatal(err)
		}
	}
	b := "[plugins.\"herdarchy@herdarchy\"]\nenabled = true\n"
	for _, k := range keys {
		if trust(k) {
			b += fmt.Sprintf("[hooks.state.%q]\ntrusted_hash = \"sha256:ok\"\ntrusted_content_hash = %q\n", k, contentHash)
		}
	}
	if preToolUseEntry != "" {
		b += fmt.Sprintf("[hooks.state.%q]\n%s", codexPluginID+":hooks/codex-hooks.json:pre_tool_use:0:0", preToolUseEntry)
	}
	if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), []byte(b), 0o600); err != nil {
		t.Fatal(err)
	}
	return codexHome, root, keys
}

func TestCheckCodexPluginHookTrust(t *testing.T) {
	all := func(string) bool { return true }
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

	t.Run("enabled but not installed flags enforcer_down", func(t *testing.T) {
		codexHome, root, _ := setupCodex(t, all, "", "")
		if err := os.RemoveAll(filepath.Dir(root)); err != nil {
			t.Fatal(err)
		}
		got := CheckCodexPluginHookTrust("", codexHome)
		if len(got) != 1 || got[0].Kind != KindEnforcerDown || !strings.Contains(got[0].Title, "unreadable") {
			t.Fatalf("want 1 unreadable issue, got %+v", got)
		}
	})

	for name, entry := range map[string]string{
		"missing":       "",
		"empty hash":    "trusted_hash = \"\"\n",
		"disabled hook": "trusted_hash = \"sha256:ok\"\nenabled = false\n",
	} {
		t.Run("untrusted pre_tool_use hook: "+name, func(t *testing.T) {
			codexHome, _, keys := setupCodex(t, func(k string) bool { return !strings.Contains(k, ":pre_tool_use:") }, "", entry)
			got := CheckCodexPluginHookTrust("", codexHome)
			if len(got) != 1 || got[0].Kind != KindEnforcerDown ||
				!strings.Contains(got[0].Title, fmt.Sprintf("1/%d", len(keys))) || !strings.Contains(got[0].Detail, "pre_tool_use") {
				t.Fatalf("want one issue naming pre_tool_use, got %+v", got)
			}
		})
	}

	t.Run("matching content hash returns nil", func(t *testing.T) {
		codexHome, _, _ := setupCodex(t, all, "current", "")
		if got := CheckCodexPluginHookTrust("", codexHome); len(got) != 0 {
			t.Fatalf("want 0 issues when all trusted, got %+v", got)
		}
	})

	t.Run("differing content hash flags stale trust", func(t *testing.T) {
		codexHome, root, _ := setupCodex(t, all, "current", "")
		if err := os.WriteFile(filepath.Join(root, "added.txt"), []byte("changed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := CheckCodexPluginHookTrust("", codexHome)
		if len(got) != 1 || got[0].Kind != KindHookTrustStale || got[0].Subject != "codex-hooks" ||
			!strings.Contains(got[0].Detail, "restart every running Codex session") {
			t.Fatalf("want one stale trust issue asking for a restart, got %+v", got)
		}
	})
}

func TestCodexPluginHookKeysFollowHooksFile(t *testing.T) {
	root := codexPluginSource(t)
	raw, err := os.ReadFile(filepath.Join(root, "hooks", "codex-hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Hooks map[string][]struct {
			Hooks []json.RawMessage `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	keys, err := codexPluginHookKeys(root)
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for event, groups := range file.Hooks {
		for g, group := range groups {
			for i := range group.Hooks {
				want = append(want, fmt.Sprintf("herdarchy@herdarchy:hooks/codex-hooks.json:%s:%d:%d", snakeCase(event), g, i))
			}
		}
	}
	slices.Sort(want)
	if !slices.Equal(keys, want) || !slices.Contains(keys, "herdarchy@herdarchy:hooks/codex-hooks.json:pre_tool_use:0:0") {
		t.Fatalf("keys %v diverge from hooks file %v", keys, want)
	}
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
