package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadWithoutFilesReturnsDefaults(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "missing"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg, Default()) {
		t.Fatalf("cfg = %+v, want defaults %+v", cfg, Default())
	}
	if cfg.Patrol.DueToken != "due" || cfg.Patrol.ConfirmPasses != 2 || cfg.Patrol.NoWaiterAfter != 10*time.Minute {
		t.Fatalf("defaults = %+v", cfg.Patrol)
	}
}

func TestLoadGateChezmoiSources(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PrivateFile, `[gate]
chezmoi_sources = { public = "~/sources/public", private = "~/sources/private" }
`)

	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := map[string]string{
		"public":  "~/sources/public",
		"private": "~/sources/private",
	}
	if !reflect.DeepEqual(cfg.Gate.ChezmoiSources, want) {
		t.Fatalf("gate.chezmoi_sources = %#v, want %#v", cfg.Gate.ChezmoiSources, want)
	}

	if got := Default().Gate.ChezmoiSources; len(got) != 0 {
		t.Fatalf("default gate.chezmoi_sources = %#v, want empty", got)
	}
}

func TestPrivateFileOverridesPublicFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PublicFile, `
[patrol]
leads = ["lead-a"]
confirm_passes = 3
no_waiter_after = "7m"

[notify]
title = "public title"
`)
	writeFile(t, dir, PrivateFile, `
[patrol]
leads = ["lead-b", "lead-c"]

[notify]
queue_command = "/usr/local/bin/example-queue"
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Config{
		Patrol: Patrol{
			Leads:         []string{"lead-b", "lead-c"},
			DueToken:      "due",
			ConfirmPasses: 3,
			NoWaiterAfter: 7 * time.Minute,
		},
		Notify:    Notify{Title: "public title", QueueCommand: "/usr/local/bin/example-queue"},
		Worker:    Worker{DiffBudget: 400},
		Hierarchy: Hierarchy{Mode: "warn"},
		Review:    Default().Review,
		Remote:    Default().Remote,
	}
	want.Hierarchy = Default().Hierarchy
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("cfg = %+v, want %+v", cfg, want)
	}
}

func TestLoadRejectsBadFiles(t *testing.T) {
	cases := map[string]struct{ text, want string }{
		"unknown key":                    {"[patrol]\nlead = [\"lead-a\"]\n", "unknown keys: patrol.lead"},
		"bad syntax":                     {"[patrol\n", PublicFile},
		"wrong type":                     {"[patrol]\nconfirm_passes = \"two\"\n", "confirm_passes"},
		"zero passes":                    {"[patrol]\nconfirm_passes = 0\n", "confirm_passes must be at least 1"},
		"zero no_waiter":                 {"[patrol]\nno_waiter_after = \"0s\"\n", "no_waiter_after must be positive"},
		"empty lead":                     {"[patrol]\nleads = [\"\"]\n", "patrol.leads"},
		"empty due token":                {"[patrol]\ndue_token = \"\"\n", "patrol.due_token"},
		"waiting_tokens":                 {"[patrol]\nwaiting_tokens = [\"example-waiting\"]\n", "unknown keys: patrol.waiting_tokens"},
		"briefs are private":             {"[briefs]\nmeta_file = \"/tmp/meta-brief\"\n", "briefs is accepted only in private.toml"},
		"empty chezmoi source directory": {"[gate]\nchezmoi_sources = { public = \"\" }\n", "gate.chezmoi_sources.public"},
		"bad mode":                       {"[hierarchy]\nmode = \"strict\"\n", `hierarchy.mode must be "warn" or "enforce", got "strict"`},
		"empty mode":                     {"[hierarchy]\nmode = \"\"\n", "hierarchy.mode"},
		"bad glob":                       {"[naming.engines]\n\"model-[\" = \"alpha\"\n", "is not a valid model pattern"},
		"bad engine":                     {"[naming.engines]\nopus = \"Opus-5\"\n", "must match [a-z][a-z0-9]*"},
		"empty title":                    {"[notify]\ntitle = \"\"\n", "notify.title"},
		"meta tab ctrl":                  {"[handoff]\nmeta_tab_label = \"bad\\u0007label\"\n", "handoff.meta_tab_label"},
		"meta tab dash":                  {"[handoff]\nmeta_tab_label = \"-bad\"\n", "handoff.meta_tab_label"},
		"zero connect":                   {"[remote]\nconnect_timeout_seconds = 0\n", "remote.connect_timeout_seconds"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, PublicFile, tc.text)
			_, err := Load(dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestLoadNamingAndHierarchy(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PublicFile, "[hierarchy]\nmode = \"enforce\"\n")
	writeFile(t, dir, PrivateFile, "[naming.engines]\n\"model-b-2.0\" = \"beta\"\n\"model-c-*\" = \"gamma\"\n")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := map[string]string{"model-b-2.0": "beta", "model-c-*": "gamma"}
	if cfg.Hierarchy.Mode != "enforce" || !reflect.DeepEqual(cfg.Naming.Engines, want) {
		t.Fatalf("hierarchy = %+v, naming = %+v", cfg.Hierarchy, cfg.Naming)
	}
}

func TestSpawnLaunchSettings(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PrivateFile, `
[spawn.agy]
pre_command = ["/path/to/launcher", "--ensure-only"]
env = { EXAMPLE_SETTINGS = "/path/to/settings.json" }
extra_args = ["--settings", "/path/to/settings.json"]

[spawn.claude]
extra_args = ["--remote-control"]
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := SpawnLaunch{
		PreCommand: []string{"/path/to/launcher", "--ensure-only"},
		Env:        map[string]string{"EXAMPLE_SETTINGS": "/path/to/settings.json"},
		ExtraArgs:  []string{"--settings", "/path/to/settings.json"},
	}
	if got := cfg.Spawn.For("agy"); !reflect.DeepEqual(got, want) {
		t.Fatalf("spawn.agy = %+v, want %+v", got, want)
	}
	if got := cfg.Spawn.For("claude").ExtraArgs; !reflect.DeepEqual(got, []string{"--remote-control"}) {
		t.Fatalf("spawn.claude.extra_args = %v", got)
	}
	if got := cfg.Spawn.For("codex"); !reflect.DeepEqual(got, SpawnLaunch{}) {
		t.Fatalf("spawn.codex = %+v, want empty", got)
	}

	// Like review, spawn is accepted only in private.toml.
	pub := t.TempDir()
	writeFile(t, pub, PublicFile, "[spawn.agy]\nextra_args = [\"--x\"]\n")
	if _, err := Load(pub); err == nil || !strings.Contains(err.Error(), "spawn is accepted only in "+PrivateFile) {
		t.Fatalf("public spawn: error = %v", err)
	}

	cases := map[string]struct{ text, want string }{
		"unknown kind":   {"[spawn.other]\nextra_args = []\n", "unknown keys: spawn.other"},
		"unknown key":    {"[spawn.agy]\ncommand = \"agy\"\n", "unknown keys: spawn.agy.command"},
		"empty program":  {"[spawn.agy]\npre_command = [\"\", \"x\"]\n", "spawn.agy.pre_command"},
		"env key equals": {"[spawn.codex]\nenv = { \"A=B\" = \"x\" }\n", "spawn.codex.env"},
		"env key dash":   {"[spawn.codex]\nenv = { \"-A\" = \"x\" }\n", "spawn.codex.env"},
		"env ctrl value": {"[spawn.codex]\nenv = { A = \"x\\u0007\" }\n", "spawn.codex.env"},
		"arg ctrl":       {"[spawn.claude]\nextra_args = [\"a\\nb\"]\n", "spawn.claude"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, PrivateFile, tc.text)
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
		})
	}
}

func TestReviewClaudeBackendConfig(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PrivateFile, `
[review]
default_backend = "claude"

[review.claude]
command = "claude"
model = "opus"
effort = "high"
extra_args = ["--fallback-model", "sonnet"]
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Review.DefaultBackend != "claude" || cfg.Review.Claude.Model != "opus" || cfg.Review.Claude.Effort != "high" {
		t.Fatalf("unexpected review.claude config: %+v", cfg.Review)
	}
}

func TestPatrolIgnoreWorkspacesConfig(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PublicFile, "[patrol]\nignore_workspaces = [\"consult\", \"scratch\"]\n")
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if want := []string{"consult", "scratch"}; !reflect.DeepEqual(cfg.Patrol.IgnoreWorkspaces, want) {
		t.Fatalf("ignore_workspaces = %v, want %v", cfg.Patrol.IgnoreWorkspaces, want)
	}
	for _, bad := range []string{`""`, `"   "`} {
		badDir := t.TempDir()
		writeFile(t, badDir, PublicFile, "[patrol]\nignore_workspaces = ["+bad+"]\n")
		if _, err := Load(badDir); err == nil || !strings.Contains(err.Error(), "patrol.ignore_workspaces") {
			t.Fatalf("expected error for %s, got %v", bad, err)
		}
	}
}
