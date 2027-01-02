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
	if !reflect.DeepEqual(cfg.Spawn.MetaAllowedKinds, []string{"agy", "claude"}) ||
		!reflect.DeepEqual(cfg.Spawn.LeadAllowedKinds, []string{"agy", "claude"}) {
		t.Fatalf("spawn allowlist defaults = (%v, %v)", cfg.Spawn.MetaAllowedKinds, cfg.Spawn.LeadAllowedKinds)
	}
	if cfg.Patrol.DueToken != "due" || cfg.Patrol.NoWaiterAfter != 10*time.Minute {
		t.Fatalf("defaults = %+v", cfg.Patrol)
	}
	if cfg.Mail.EffectiveTransientRetryMax() != 2 || cfg.Mail.EffectiveTransientRetryCooldown() != 5*time.Second {
		t.Fatalf("mail retry defaults = (%d, %s)", cfg.Mail.EffectiveTransientRetryMax(), cfg.Mail.EffectiveTransientRetryCooldown())
	}
	if a := cfg.Gate.AutoMerge; len(a.Repos) != 0 || len(a.DenyPaths) != 0 || a.MaxChangedLines != 400 || a.RequireLiveEvidenceForCode == nil || !*a.RequireLiveEvidenceForCode {
		t.Fatalf("auto_merge defaults = %+v", a)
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

func TestLoadHandoffLeadFirstTab(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PrivateFile, "[handoff]\nlead_first_tab = true\n")

	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !cfg.Handoff.LeadFirstTab {
		t.Fatal("handoff.lead_first_tab = false, want true")
	}
}

func TestPrivateFileOverridesPublicFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PublicFile, `
[patrol]
leads = ["lead-a"]
no_waiter_after = "7m"

[mail]
transient_retry_max = 0
transient_retry_cooldown_seconds = 0
`)
	writeFile(t, dir, PrivateFile, `
[patrol]
leads = ["lead-b", "lead-c"]
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	want := Config{
		Patrol: Patrol{
			Leads:         []string{"lead-b", "lead-c"},
			DueToken:      "due",
			NoWaiterAfter: 7 * time.Minute,
		},
		Mail:      Mail{TransientRetryMax: intPointer(0), TransientRetryCooldownSeconds: intPointer(0)},
		Worker:    Worker{DiffBudget: 400},
		Gate:      Default().Gate,
		Hierarchy: Hierarchy{Mode: "warn"},
		Review:    Default().Review,
		Remote:    Default().Remote,
		Spawn:     Default().Spawn,
	}
	want.Hierarchy = Default().Hierarchy
	if !reflect.DeepEqual(cfg, want) {
		t.Fatalf("cfg = %+v, want %+v", cfg, want)
	}
}

func TestLoadRejectsBadFiles(t *testing.T) {
	cases := map[string]struct{ text, want string }{
		"unknown key":                    {"[patrol]\nlead = [\"lead-a\"]\n", "unknown keys: patrol.lead"},
		"removed ignore_workspaces key":  {"[patrol]\nignore_workspaces = [\"consult\"]\n", "unknown keys: patrol.ignore_workspaces"},
		"bad syntax":                     {"[patrol\n", PublicFile},
		"zero no_waiter":                 {"[patrol]\nno_waiter_after = \"0s\"\n", "no_waiter_after must be positive"},
		"empty lead":                     {"[patrol]\nleads = [\"\"]\n", "patrol.leads"},
		"empty due token":                {"[patrol]\ndue_token = \"\"\n", "patrol.due_token"},
		"waiting_tokens":                 {"[patrol]\nwaiting_tokens = [\"example-waiting\"]\n", "unknown keys: patrol.waiting_tokens"},
		"review profiles are private":    {"[review.profiles.example-alt]\nbackend = \"codex\"\n", "review.profiles is accepted only in " + PrivateFile},
		"briefs are private":             {"[briefs]\nmeta_file = \"/tmp/meta-brief\"\n", "briefs is accepted only in private.toml"},
		"empty chezmoi source directory": {"[gate]\nchezmoi_sources = { public = \"\" }\n", "gate.chezmoi_sources.public"},
		"bad mode":                       {"[hierarchy]\nmode = \"strict\"\n", `hierarchy.mode must be "warn" or "enforce", got "strict"`},
		"empty mode":                     {"[hierarchy]\nmode = \"\"\n", "hierarchy.mode"},
		"bad glob":                       {"[naming.engines]\n\"model-[\" = \"alpha\"\n", "is not a valid model pattern"},
		"bad engine":                     {"[naming.engines]\nopus = \"Opus-5\"\n", "must match [a-z][a-z0-9]*"},
		"meta tab ctrl":                  {"[handoff]\nmeta_tab_label = \"bad\\u0007label\"\n", "handoff.meta_tab_label"},
		"meta tab dash":                  {"[handoff]\nmeta_tab_label = \"-bad\"\n", "handoff.meta_tab_label"},
		"zero connect":                   {"[remote]\nconnect_timeout_seconds = 0\n", "remote.connect_timeout_seconds"},
		"retry max too low":              {"[mail]\ntransient_retry_max = -1\n", "must be between 0 and 5"},
		"retry max too high":             {"[mail]\ntransient_retry_max = 6\n", "must be between 0 and 5"},
		"retry cooldown too low":         {"[mail]\ntransient_retry_cooldown_seconds = -1\n", "must be between 0 and 300"},
		"retry cooldown too high":        {"[mail]\ntransient_retry_cooldown_seconds = 301\n", "must be between 0 and 300"},
		"empty auto-merge repo":          {"[gate.auto_merge]\nrepos = [\"\"]\n", "gate.auto_merge.repos"},
		"bad auto-merge repo":            {"[gate.auto_merge]\nrepos = [\"owner/repo/extra\"]\n", "gate.auto_merge.repos"},
		"empty deny path":                {"[gate.auto_merge]\ndeny_paths = [\"\"]\n", "gate.auto_merge.deny_paths"},
		"bad deny glob":                  {"[gate.auto_merge]\ndeny_paths = [\"a/[a/b]\"]\n", "invalid glob"},
		"negative auto-merge limit":      {"[gate.auto_merge]\nmax_changed_lines = -1\n", "max_changed_lines must be >= 0"},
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

func TestLoadAutoMergeAllowsExplicitFalseAndRecursiveGlob(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PublicFile, "[gate.auto_merge]\nrepos = [\"Example-Org/Example-Repo\"]\ndeny_paths = [\"secrets/**\"]\nrequire_live_evidence_for_code = false\n")
	cfg, err := Load(dir)
	if err != nil || cfg.Gate.AutoMerge.RequireLiveEvidenceForCode == nil || *cfg.Gate.AutoMerge.RequireLiveEvidenceForCode {
		t.Fatalf("Load explicit false: cfg=%+v err=%v", cfg.Gate.AutoMerge, err)
	}
	for name, want := range map[string]bool{"secrets": true, "secrets/key": true, "secrets/nested/key": true, "public/key": false} {
		got, err := cfg.Gate.AutoMerge.DeniesPath(name)
		if err != nil || got != want {
			t.Errorf("DeniesPath(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
	if _, err := cfg.Gate.AutoMerge.DeniesPath("../secret"); err == nil {
		t.Error("parent traversal path was accepted")
	}
}

func TestLoadRejectsRemovedLegacyConfigKeys(t *testing.T) {
	legacyTargetField := "expected_" + "peer_" + "routes"
	legacyPeerTable := "[peer_" + "routes.peer-a]\nmachine_id = \"remote\"\n"
	legacyPeerPath := "peer_" + "routes.peer-a.machine_id"
	legacyNotifyTable := "[" + "notify" + "]\ntitle = \"herdarchy\"\n"
	legacyNotifyPath := "notify.title"
	legacyConfirmKey := "confirm_" + "passes"
	cases := map[string]struct{ text, want string }{
		"expected peer routes": {
			"[deployment]\nlocal_target = \"t\"\n[targets.t]\nmachine_id = \"local\"\n" + legacyTargetField + " = []\n",
			"unknown keys: targets.t." + legacyTargetField,
		},
		"peer route table": {
			legacyPeerTable,
			legacyPeerPath,
		},
		"notify table": {
			legacyNotifyTable,
			legacyNotifyPath,
		},
		"patrol confirm passes": {
			"[patrol]\n" + legacyConfirmKey + " = 2\n",
			"unknown keys: patrol." + legacyConfirmKey,
		},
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
[spawn]
trusted_roots = ["~/projects", "/work"]

[spawn.agy]
pre_command = ["/path/to/launcher", "--ensure-only"]
env = { EXAMPLE_SETTINGS = "/path/to/settings.json" }
extra_args = ["--settings", "/path/to/settings.json"]

[spawn.claude]
extra_args = ["--remote-control"]

[spawn.tier_args.lead]
codex = ["--role", "{role}"]

[spawn.profiles.example-alt]
kind = "codex"
max_concurrent = 2
launcher = "/opt/example/bin/agent wrapper"
pre_command = ["/bin/prepare"]
unset_env = ["TEST_LAUNCHER", "EXAMPLE_PROXY_URL"]
env = { EXAMPLE_MODE = "alternate" }
extra_args = ["--model", "model-alt"]
skip_tier_args = true
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg.Spawn.TrustedRoots, []string{"~/projects", "/work"}) {
		t.Fatalf("spawn.trusted_roots = %v", cfg.Spawn.TrustedRoots)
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
	profile, ok := cfg.Spawn.Profile("example-alt")
	if !ok || profile.Kind != "codex" || profile.MaxConcurrent == nil || *profile.MaxConcurrent != 2 || profile.Launcher == nil || *profile.Launcher != "/opt/example/bin/agent wrapper" || !profile.SkipTierArgs || !reflect.DeepEqual(profile.Launch(), SpawnLaunch{
		PreCommand: []string{"/bin/prepare"}, UnsetEnv: []string{"TEST_LAUNCHER", "EXAMPLE_PROXY_URL"}, Env: map[string]string{"EXAMPLE_MODE": "alternate"}, ExtraArgs: []string{"--model", "model-alt"},
	}) {
		t.Fatalf("spawn profile = %+v, found=%v", profile, ok)
	}
	if got := cfg.Spawn.TierArgs["lead"]["codex"]; !reflect.DeepEqual(got, []string{"--role", "{role}"}) {
		t.Fatalf("spawn.tier_args.lead.codex = %v", got)
	}

	// Like review, spawn is accepted only in private.toml.
	pub := t.TempDir()
	writeFile(t, pub, PublicFile, "[spawn]\ntrusted_roots = [\"/work\"]\n")
	if _, err := Load(pub); err == nil || !strings.Contains(err.Error(), "spawn is accepted only in "+PrivateFile) {
		t.Fatalf("public spawn: error = %v", err)
	}

	cases := map[string]struct{ text, want string }{
		"unknown kind":              {"[spawn.other]\nextra_args = []\n", "unknown keys: spawn.other"},
		"empty trusted root":        {"[spawn]\ntrusted_roots = [\"\"]\n", "spawn.trusted_roots"},
		"trusted root control":      {"[spawn]\ntrusted_roots = [\"/work\\u0007bad\"]\n", "spawn.trusted_roots"},
		"unknown key":               {"[spawn.agy]\ncommand = \"agy\"\n", "unknown keys: spawn.agy.command"},
		"empty program":             {"[spawn.agy]\npre_command = [\"\", \"x\"]\n", "spawn.agy.pre_command"},
		"env key equals":            {"[spawn.codex]\nenv = { \"A=B\" = \"x\" }\n", "spawn.codex.env"},
		"env key dash":              {"[spawn.codex]\nenv = { \"-A\" = \"x\" }\n", "spawn.codex.env"},
		"env ctrl value":            {"[spawn.codex]\nenv = { A = \"x\\u0007\" }\n", "spawn.codex.env"},
		"arg ctrl":                  {"[spawn.claude]\nextra_args = [\"a\\nb\"]\n", "spawn.claude"},
		"empty profile name":        {"[spawn.profiles.\"\"]\nkind = \"codex\"\n", "profile name"},
		"control profile name":      {"[spawn.profiles.\"bad\\u0007name\"]\nkind = \"codex\"\n", "profile name"},
		"missing profile kind":      {"[spawn.profiles.example-alt]\nextra_args = []\n", "example-alt"},
		"invalid profile kind":      {"[spawn.profiles.example-alt]\nkind = \"other\"\n", "example-alt"},
		"profile empty program":     {"[spawn.profiles.example-alt]\nkind = \"codex\"\npre_command = [\" \"]\n", "example-alt"},
		"profile invalid env":       {"[spawn.profiles.example-alt]\nkind = \"codex\"\nenv = { \"A=B\" = \"x\" }\n", "example-alt"},
		"profile arg control":       {"[spawn.profiles.example-alt]\nkind = \"codex\"\nextra_args = [\"a\\nb\"]\n", "example-alt"},
		"tier other":                {"[spawn.tier_args.worker]\ncodex = [\"--x\"]\n", "spawn.tier_args.worker"},
		"tier unknown kind":         {"[spawn.tier_args.lead]\nother = [\"--x\"]\n", "spawn.tier_args.lead.other"},
		"tier arg control":          {"[spawn.tier_args.meta]\nagy = [\"a\\nb\"]\n", "spawn.tier_args.meta.agy"},
		"profile empty launcher":    {"[spawn.profiles.example-alt]\nkind = \"codex\"\nlauncher = \"\"\n", "launcher"},
		"profile relative launcher": {"[spawn.profiles.example-alt]\nkind = \"codex\"\nlauncher = \"bin/agent\"\n", "launcher"},
		"profile control launcher":  {"[spawn.profiles.example-alt]\nkind = \"codex\"\nlauncher = \"/opt/example/bin/agent\\u0007wrapper\"\n", "launcher"},
		"profile unset empty":       {"[spawn.profiles.example-alt]\nkind = \"codex\"\nunset_env = [\"\"]\n", "unset_env has invalid variable name"},
		"profile unset invalid":     {"[spawn.profiles.example-alt]\nkind = \"codex\"\nunset_env = [\"A;B\"]\n", "unset_env has invalid variable name"},
		"profile unset overlap":     {"[spawn.profiles.example-alt]\nkind = \"codex\"\nenv = { A = \"x\" }\nunset_env = [\"A\"]\n", "both env and unset_env"},
		"kind unset env":            {"[spawn.codex]\nunset_env = [\"A\"]\n", "unknown keys: spawn.codex.unset_env"},
		"kind launcher":             {"[spawn.codex]\nlauncher = \"/opt/example/bin/agent-wrapper\"\n", "unknown keys: spawn.codex.launcher"},
		"negative profile cap":      {"[spawn.profiles.example-alt]\nkind = \"codex\"\nmax_concurrent = -1\n", "max_concurrent must be >= 0"},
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

func TestSpawnLeadDefaultKind(t *testing.T) {
	for _, kind := range []string{"", "agy", "claude", "codex"} {
		t.Run(kind, func(t *testing.T) {
			dir := t.TempDir()
			text := "[spawn]\n"
			if kind == "codex" {
				text += "lead_allowed_kinds = [\"agy\", \"claude\", \"codex\"]\n"
			}
			text += "lead_default_kind = \"" + kind + "\"\n"
			writeFile(t, dir, PrivateFile, text)
			cfg, err := Load(dir)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if cfg.Spawn.LeadDefaultKind != kind {
				t.Fatalf("spawn.lead_default_kind = %q, want %q", cfg.Spawn.LeadDefaultKind, kind)
			}
		})
	}

	for _, kind := range []string{"invalid", "AGY", " "} {
		t.Run("invalid "+kind, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, PrivateFile, "[spawn]\nlead_default_kind = \""+kind+"\"\n")
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "spawn.lead_default_kind") {
				t.Fatalf("Load error = %v, want invalid lead_default_kind", err)
			}
		})
	}
}

func TestSpawnProfileOrderValidation(t *testing.T) {
	base := `[spawn]
lead_allowed_kinds = ["agy", "claude"]
`
	profiles := `
[spawn.profiles.profile-a]
kind = "claude"

[spawn.profiles.profile-b]
kind = "codex"
`
	cases := []struct{ name, suffix, want string }{
		{"empty entry", "worker_profile_order = [\"\"]\n", "worker_profile_order entries must not be empty"},
		{"unknown profile", "worker_profile_order = [\"missing\"]\n", "worker_profile_order contains unknown profile"},
		{"duplicate profile", "worker_profile_order = [\"profile-a\", \"profile-a\"]\n", "worker_profile_order contains repeated profile"},
		{"lead kind not allowed", "lead_profile_order = [\"profile-b\"]\n", "must be present in spawn.lead_allowed_kinds"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, PrivateFile, base+tc.suffix+profiles)
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want it to mention %q", err, tc.want)
			}
		})
	}

	dir := t.TempDir()
	writeFile(t, dir, PrivateFile, `[spawn]
lead_allowed_kinds = ["codex"]
worker_profile_order = ["profile-a", "profile-b"]
lead_profile_order = ["profile-b"]

[spawn.profiles.profile-a]
kind = "claude"
require_explicit = true

[spawn.profiles.profile-b]
kind = "codex"
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(cfg.Spawn.WorkerProfileOrder, []string{"profile-a", "profile-b"}) ||
		!reflect.DeepEqual(cfg.Spawn.LeadProfileOrder, []string{"profile-b"}) ||
		!cfg.Spawn.Profiles["profile-a"].RequireExplicit {
		t.Fatalf("spawn profile settings = %+v", cfg.Spawn)
	}
}

func TestSpawnAllowedKindsValidationAndHelper(t *testing.T) {
	cases := []struct{ text, want string }{
		{"[spawn]\nmeta_allowed_kinds = []\n", "spawn.meta_allowed_kinds"},
		{"[spawn]\nlead_allowed_kinds = []\n", "spawn.lead_allowed_kinds"},
		{"[spawn]\nmeta_allowed_kinds = [\"AGY\"]\n", "spawn.meta_allowed_kinds"},
		{"[spawn]\nlead_allowed_kinds = [\"codex\", \"other\"]\n", "spawn.lead_allowed_kinds"},
		{"[spawn]\nlead_default_kind = \"codex\"\n", "must be present in spawn.lead_allowed_kinds"},
	}
	for _, tc := range cases {
		t.Run(tc.want, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, PrivateFile, tc.text)
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want it to mention %q", err, tc.want)
			}
		})
	}

	dir := t.TempDir()
	writeFile(t, dir, PrivateFile, `[spawn]
meta_allowed_kinds = ["codex"]
lead_allowed_kinds = ["claude", "codex"]
lead_default_kind = "codex"
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Spawn.AllowsKind("meta", "codex") || !cfg.Spawn.AllowsKind("lead", "codex") || cfg.Spawn.AllowsKind("meta", "claude") {
		t.Fatalf("configured allowlist helper returned unexpected values: %+v", cfg.Spawn)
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

func TestReviewProfilesConfig(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, PrivateFile, `
[review]
default_backend = "agy"
require_different_family = true
profile_order = ["example-alt"]
timeout_seconds = 23

[review.agy]
command = "legacy-agy"
model = "legacy-model"

[review.profiles.example-alt]
backend = "codex"
require_explicit = true
command = "profile-codex"
model = "profile-model"
effort = "high"
unset_env = ["REVIEW_SECRET"]
extra_args = ["--some-option"]

[review.profiles.example-alt.env]
REVIEW_MODE = "fixture"
`)
	cfg, err := Load(dir)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	profile, ok := cfg.Review.Profiles["example-alt"]
	if !ok || profile.Backend != "codex" || !profile.RequireExplicit || profile.Command != "profile-codex" || profile.Model != "profile-model" || profile.Effort != "high" {
		t.Fatalf("unexpected profile: %+v", profile)
	}
	if profile.UseHostAuth {
		t.Fatal("use_host_auth defaults to true")
	}
	if profile.Env["REVIEW_MODE"] != "fixture" || len(profile.UnsetEnv) != 1 || profile.UnsetEnv[0] != "REVIEW_SECRET" {
		t.Fatalf("profile env config = %+v", profile)
	}
	if cfg.Review.TimeoutSeconds != 23 || cfg.Review.Agy.Command != "legacy-agy" || !cfg.Review.RequireDifferentFamily || cfg.Review.ProfileOrder[0] != "example-alt" {
		t.Fatalf("profile decode changed unrelated review config: %+v", cfg.Review)
	}

	writeFile(t, dir, PrivateFile, `[review.profiles.oauth]
backend = "agy"
use_host_auth = true
`)
	cfg, err = Load(dir)
	if err != nil || !cfg.Review.Profiles["oauth"].UseHostAuth {
		t.Fatalf("Load agy host auth profile: cfg=%+v err=%v", cfg.Review.Profiles["oauth"], err)
	}
}

func TestReviewProfileConfigErrors(t *testing.T) {
	cases := map[string]struct {
		text string
		want string
	}{
		"missing backend":        {"[review.profiles.example-alt]\ncommand = \"reviewer\"\n", "review.profiles.example-alt.backend"},
		"invalid backend":        {"[review.profiles.example-alt]\nbackend = \"other\"\n", "review.profiles.example-alt.backend"},
		"invalid env name":       {"[review.profiles.example-alt]\nbackend = \"codex\"\nenv = { \"bad-name\" = \"value\" }\n", "review.profiles.example-alt.env"},
		"invalid unset env name": {"[review.profiles.example-alt]\nbackend = \"codex\"\nunset_env = [\"bad-name\"]\n", "review.profiles.example-alt.unset_env"},
		"env overlap":            {"[review.profiles.example-alt]\nbackend = \"codex\"\nenv = { REVIEW_SECRET = \"value\" }\nunset_env = [\"REVIEW_SECRET\"]\n", "review.profiles.example-alt"},
		"agy effort":             {"[review.profiles.example-alt]\nbackend = \"agy\"\neffort = \"high\"\n", "review.profiles.example-alt.effort"},
		"codex settings file":    {"[review.profiles.example-alt]\nbackend = \"codex\"\nsettings_file = \"settings.json\"\n", "review.profiles.example-alt.settings_file"},
		"claude pre command":     {"[review.profiles.example-alt]\nbackend = \"claude\"\npre_command = [\"prepare\"]\n", "review.profiles.example-alt.pre_command"},
		"codex host auth true":   {"[review.profiles.example-alt]\nbackend = \"codex\"\nuse_host_auth = true\n", "review.profiles.example-alt.use_host_auth"},
		"codex host auth false":  {"[review.profiles.example-alt]\nbackend = \"codex\"\nuse_host_auth = false\n", "review.profiles.example-alt.use_host_auth"},
		"agy legacy host auth":   {"[review.agy]\nuse_host_auth = true\n", "unknown keys: review.agy.use_host_auth"},
		"agy isolation env":      {"[review.profiles.example-alt]\nbackend = \"agy\"\nunset_env = [\"HOME\"]\n", "review.profiles.example-alt.unset_env"},
		"review marker":          {"[review.profiles.example-alt]\nbackend = \"codex\"\nunset_env = [\"HERDARCHY_REVIEW\"]\n", "review.profiles.example-alt.unset_env"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, PrivateFile, tc.text)
			if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestReviewProfileNameValidation(t *testing.T) {
	for name, profile := range map[string]ReviewProfile{
		"":            {Backend: "codex"},
		"bad\x01name": {Backend: "codex"},
	} {
		if err := validateReviewProfiles(map[string]ReviewProfile{name: profile}, nil); err == nil || !strings.Contains(err.Error(), "review.profiles") {
			t.Errorf("profile name %q error = %v, want a named profile error", name, err)
		}
	}
	if validateReviewProfiles(map[string]ReviewProfile{"first": {Backend: "codex"}}, []string{"missing"}) == nil || validateReviewProfiles(map[string]ReviewProfile{"first": {Backend: "codex"}}, []string{"first", "first"}) == nil {
		t.Error("unknown or repeated profile_order name was accepted")
	}
}
