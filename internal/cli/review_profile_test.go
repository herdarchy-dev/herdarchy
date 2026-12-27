package cli

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/config"
)

func TestSelectReviewProfileReplacesBackendConfig(t *testing.T) {
	cfg := config.Review{
		DefaultBackend: "agy", TimeoutSeconds: 17, MaxPacketBytes: 4096,
		Agy:    config.ReviewAgyConfig{Command: "legacy-agy", Model: "legacy-model"},
		Codex:  config.ReviewCodexConfig{Command: "legacy-codex", Profile: "legacy-internal-profile"},
		Claude: config.ReviewClaudeConfig{Command: "legacy-claude"},
		Profiles: map[string]config.ReviewProfile{
			"example-alt": {
				Backend: "codex", Command: "profile-codex", Model: "profile-model",
				Effort: "high", Env: map[string]string{"PROFILE_MODE": "fixture"},
				UnsetEnv: []string{"PROFILE_SECRET"}, ExtraArgs: []string{"--fixture"},
			},
		},
	}
	selected, backend, unset, failure := selectReviewProfile(cfg, "example-alt", true, "")
	if failure != nil {
		t.Fatalf("selectReviewProfile: %v", failure)
	}
	if backend != "codex" || selected.Codex.Command != "profile-codex" || selected.Codex.Model != "profile-model" || selected.Codex.Effort != "high" {
		t.Fatalf("selected backend/config = %q %+v", backend, selected)
	}
	if selected.Codex.Profile != "" || selected.Agy.Command != "" || selected.Agy.Model != "" || selected.Agy.SettingsFile != "" || len(selected.Agy.Env) != 0 || len(selected.Agy.ExtraArgs) != 0 || len(selected.Agy.PreCommand) != 0 || selected.Claude.Command != "" || selected.Claude.Model != "" || len(selected.Claude.Env) != 0 || len(selected.Claude.ExtraArgs) != 0 {
		t.Fatalf("legacy backend config leaked into profile: %+v", selected)
	}
	if selected.TimeoutSeconds != 17 || selected.MaxPacketBytes != 4096 || selected.DefaultBackend != "agy" {
		t.Fatalf("review-wide config was not retained: %+v", selected)
	}
	if selected.Profiles != nil || len(unset) != 1 || unset[0] != "PROFILE_SECRET" {
		t.Fatalf("profile metadata/env removal = %+v, %v", selected.Profiles, unset)
	}
}

func TestSelectReviewProfilePassesAgyHostAuth(t *testing.T) {
	selected, backend, _, failure := selectReviewProfile(config.Review{
		Profiles: map[string]config.ReviewProfile{
			"oauth": {Backend: "agy", UseHostAuth: true},
		},
	}, "oauth", true, "")
	if failure != nil || backend != "agy" || !selected.Agy.UseHostAuth {
		t.Fatalf("selected=%+v backend=%q failure=%v", selected.Agy, backend, failure)
	}
}

func TestReviewProfileRefusalsHaveNoSideEffects(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "unknown", args: []string{"--profile", "missing"}, want: "review_profile_not_found"},
		{name: "empty", args: []string{"--profile", ""}, want: "review_profile_not_found"},
		{name: "mismatch", args: []string{"--profile", "example-alt", "--backend", "agy"}, want: "review_profile_backend_mismatch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.config(soloConfig + `
[review]
default_backend = "agy"

[review.profiles.example-alt]
backend = "codex"
command = "unused-stub"
`)
			code, doc := h.result(append([]string{"review"}, tc.args...)...)
			if code != ExitRefused || !strings.Contains(h.stdout.String(), tc.want) {
				t.Fatalf("exit=%d output=%s stderr=%s, want %s", code, h.stdout.String(), h.stderr.String(), tc.want)
			}
			if calls := h.commands(); len(calls) != 0 {
				t.Fatalf("refusal ran commands: %v", calls)
			}
			if _, err := os.Stat(h.stateHome); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refusal wrote state (stat error %v): %+v", err, doc)
			}
		})
	}
}
