package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/store"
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
	selected, backend, unset, failure := selectReviewProfile(cfg, "example-alt", true, "", nil)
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
	}, "oauth", true, "", nil)
	if failure != nil || backend != "agy" || !selected.Agy.UseHostAuth {
		t.Fatalf("selected=%+v backend=%q failure=%v", selected.Agy, backend, failure)
	}
}

func TestReviewProfileRequireExplicit(t *testing.T) {
	cfg := config.Review{
		ProfileOrder: []string{"paid-profile", "profile-a"},
		Profiles: map[string]config.ReviewProfile{
			"paid-profile": {Backend: "agy", RequireExplicit: true},
			"profile-a":    {Backend: "codex"},
		},
	}
	var stderr strings.Builder
	got := activeReviewProfileOrder(cfg, nil, nil, time.Time{}, &stderr)
	if len(got) != 1 || got[0] != "profile-a" {
		t.Fatalf("automatic profile order = %v, want [profile-a]", got)
	}
	if !strings.Contains(stderr.String(), `review profile "paid-profile" skipped: require_explicit is true`) {
		t.Fatalf("skip notice = %q", stderr.String())
	}

	_, backend, _, failure := selectReviewProfile(cfg, "paid-profile", true, "", nil)
	if failure != nil || backend != "agy" {
		t.Fatalf("explicit profile selection backend=%q failure=%v, want agy", backend, failure)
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

func TestReviewFamilyRefusalAndAutomaticProfile(t *testing.T) {
	h := newHarness(t)
	repo := filepath.Dir(h.configHome)
	configText := func(def string) string {
		return fmt.Sprintf("[review]\nrequire_different_family = true\ndefault_backend = %q\n[review.agy]\ncommand = \"reviewer\"\npre_command = [\"precommand\"]\n[review.codex]\ncommand = \"reviewer\"\n[review.profiles.named]\nbackend = \"claude\"\ncommand = \"reviewer\"\n", def)
	}
	h.config(soloConfig + configText(""))
	h.init("solo")
	for _, tc := range []struct {
		family, defaultBackend string
		args                   []string
	}{
		{"codex", "", []string{"--backend", "codex"}},
		{"claude", "", []string{"--profile", "named"}},
		{"agy", "agy", nil}, {"agy", "", nil}, {"", "", nil},
	} {
		h.config(soloConfig + configText(tc.defaultBackend))
		trailer := map[string]string{"codex": "Writer <noreply@openai.com>", "claude": "Writer <noreply@anthropic.com>", "agy": "Writer <antigravity@google.com>"}[tc.family]
		started := map[string]int{}
		h.runner.Handle = func(name string, args []string) ([]byte, error) {
			if name != "git" {
				started[name]++
				return nil, nil
			}
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "--show-toplevel"):
				return []byte(repo), nil
			case strings.Contains(joined, "merge-base"):
				return []byte("base"), nil
			case strings.Contains(joined, " log ") || strings.HasSuffix(joined, " log"):
				return []byte(trailer + "\x1e"), nil
			case strings.Contains(joined, "rev-parse HEAD"):
				return []byte("head"), nil
			default:
				return nil, nil
			}
		}
		args := append([]string{"review", "--cwd", repo, "--base", "main", "--criteria-text", "fixture"}, tc.args...)
		code, doc := h.result(args...)
		want := "review_same_family"
		if tc.family == "" {
			want = "review_family_unknown"
		}
		assertError(t, code, doc, ExitRefused, want)
		if started["reviewer"]+started["precommand"] != 0 {
			t.Fatalf("refusal started commands: %v", started)
		}
	}
	var stored int
	err := store.Read(context.Background(), filepath.Join(h.stateHome, "herdarchy"), func(s *store.Snapshot) error {
		reviews, err := s.ListReviews("", "", 10)
		stored = len(reviews)
		return err
	})
	if err != nil || stored != 0 {
		t.Fatalf("review store after refusal: count=%d err=%v", stored, err)
	}
	cfg := config.Review{RequireDifferentFamily: true, ProfileOrder: []string{"first", "second"}, Profiles: map[string]config.ReviewProfile{
		"first": {Backend: "codex"}, "second": {Backend: "claude"},
	}}
	_, backend, _, failure := selectReviewProfile(cfg, "", false, "", map[string]struct{}{"codex": {}})
	if failure != nil || backend != "claude" {
		t.Fatalf("ordered choice = %q, %v; want claude", backend, failure)
	}
	cfg.Profiles["second"] = config.ReviewProfile{Backend: "agy"}
	_, _, _, failure = selectReviewProfile(cfg, "", false, "", map[string]struct{}{"codex": {}, "claude": {}, "agy": {}})
	if failure == nil || failure.code != "review_same_family" || !strings.Contains(failure.message, "no reviewer is left") {
		t.Fatalf("all families excluded error = %+v", failure)
	}
	cfg.RequireDifferentFamily = false
	_, backend, _, failure = selectReviewProfile(cfg, "", false, "", nil)
	if failure != nil || backend != "codex" {
		t.Fatalf("disabled rule order = %q, %v; want codex", backend, failure)
	}
}
