package cli

import (
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestRoleLaunchDriftAcceptsMatchingProfilesOfTheSameKind(t *testing.T) {
	cfg := config.Config{}
	cfg.Spawn.Codex.ExtraArgs = []string{"--model", "model-base", "--effort", "high"}
	cfg.Spawn.Profiles = map[string]config.SpawnProfile{
		"example-alt":       {Kind: "codex", ExtraArgs: []string{"--model", "model-alt", "--effort", "low"}},
		"example-no-model":  {Kind: "codex", ExtraArgs: []string{"--effort", "high"}},
		"example-no-effort": {Kind: "codex", ExtraArgs: []string{"--model", "model-only"}},
		"example-empty":     {Kind: "codex"},
		"example-other":     {Kind: "claude", ExtraArgs: []string{"--model", "model-alt", "--effort", "low"}},
	}
	role := store.RoleRecord{Tier: store.TierLead, AgentKind: "codex"}
	noModel := readLaunchValues([]herdr.Process{{Argv: []string{"codex"}}})
	cases := []struct {
		name   string
		actual launchValues
		drift  bool
	}{
		{name: "current policy", actual: launchValues{"codex", "model-base", "high"}},
		{name: "alternate profile", actual: launchValues{"codex", "model-alt", "low"}},
		{name: "profile without model absent", actual: launchValues{"codex", "", "high"}},
		{name: "profile without model cannot match arbitrary model", actual: launchValues{"codex", "model-other", "high"}, drift: true},
		{name: "profile without effort absent", actual: launchValues{"codex", "model-only", ""}},
		{name: "profile without effort cannot match arbitrary effort", actual: launchValues{"codex", "model-only", "low"}, drift: true},
		{name: "profile without either value", actual: noModel},
		{name: "unmatched launch", actual: launchValues{"codex", "model-other", "low"}, drift: true},
		{name: "different process kind", actual: launchValues{"claude", "model-alt", "low"}, drift: true},
	}
	if noModel.model != "" || noModel.effort != "" {
		t.Fatalf("process with no model or effort = %+v", noModel)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := roleLaunchDrift(cfg, role, tc.actual); got != tc.drift {
				t.Fatalf("roleLaunchDrift(%+v) = %v, want %v", tc.actual, got, tc.drift)
			}
		})
	}
	withoutPolicy := config.Config{}
	if got := roleLaunchDrift(withoutPolicy, role, launchValues{"codex", "model-other", "low"}); got {
		t.Fatal("empty per-kind launch policy must not report drift")
	}
}

func TestOptionValueReturnsLastMatchingOption(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		argv       []string
	}{
		{name: "space-separated aliases", argv: []string{"--model", "first", "-m", "last"}, want: "last"},
		{name: "equals aliases", argv: []string{"--model=first", "-m=last"}, want: "last"},
		{name: "mixed forms", argv: []string{"-m=first", "--model", "last"}, want: "last"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := optionValue(tc.argv, "--model", "-m"); got != tc.want {
				t.Fatalf("optionValue(%v) = %q, want %q", tc.argv, got, tc.want)
			}
		})
	}
}

func TestRoleLaunchPolicyAndDriftIncludeTierArgs(t *testing.T) {
	cfg := config.Config{}
	cfg.Spawn.Codex.ExtraArgs = []string{"--model", "model-base"}
	cfg.Spawn.TierArgs = map[string]map[string][]string{
		store.TierLead: {"codex": {"--model", "model-lead"}},
		store.TierMeta: {"codex": {"--model", "model-meta"}},
	}
	for _, tc := range []struct {
		tier, model string
	}{
		{store.TierLead, "model-lead"},
		{store.TierMeta, "model-meta"},
	} {
		role := store.RoleRecord{Role: tc.tier + "-example", Tier: tc.tier, AgentKind: "codex"}
		if model, _ := roleLaunchPolicy(cfg, role); model != tc.model {
			t.Fatalf("roleLaunchPolicy(%s) model = %q, want %q", tc.tier, model, tc.model)
		}
		actual := readLaunchValues([]herdr.Process{{Argv: []string{"codex", "--model", "model-base", "--model", tc.model}}})
		if roleLaunchDrift(cfg, role, actual) {
			t.Fatalf("tier model reported as drift for %s: %+v", tc.tier, actual)
		}
		base := readLaunchValues([]herdr.Process{{Argv: []string{"codex", "--model", "model-base"}}})
		if !roleLaunchDrift(cfg, role, base) {
			t.Fatalf("base model was not reported as drift for %s", tc.tier)
		}
	}
}

func TestRoleLaunchDriftAppliesTierArgsToProfilesUnlessSkipped(t *testing.T) {
	for _, tc := range []struct {
		name, actualModel string
		skipTierArgs      bool
		drift             bool
	}{
		{name: "profile includes tier args", actualModel: "model-tier"},
		{name: "profile skips tier args", actualModel: "model-profile", skipTierArgs: true},
		{name: "skipped tier model is drift", actualModel: "model-tier", skipTierArgs: true, drift: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.Config{}
			cfg.Spawn.Codex.ExtraArgs = []string{"--model", "model-default", "--effort", "high"}
			cfg.Spawn.TierArgs = map[string]map[string][]string{store.TierLead: {"codex": {"--model", "model-tier"}}}
			cfg.Spawn.Profiles = map[string]config.SpawnProfile{
				"example": {Kind: "codex", ExtraArgs: []string{"--model", "model-profile", "--effort", "low"}, SkipTierArgs: tc.skipTierArgs},
			}
			role := store.RoleRecord{Role: "lead-example", Tier: store.TierLead, AgentKind: "codex"}
			actual := launchValues{"codex", tc.actualModel, "low"}
			if got := roleLaunchDrift(cfg, role, actual); got != tc.drift {
				t.Fatalf("roleLaunchDrift(%+v) = %v, want %v", actual, got, tc.drift)
			}
		})
	}
}

func TestWorkerLaunchPolicyDoesNotUseTierArgs(t *testing.T) {
	cfg := config.Config{}
	cfg.Worker.DefaultModel = "model-worker"
	cfg.Worker.DefaultEffort = "medium"
	cfg.Spawn.TierArgs = map[string]map[string][]string{store.TierLead: {"codex": {"--model", "model-tier"}}}
	role := store.RoleRecord{Role: "worker-example", Tier: store.TierWorker, AgentKind: "codex"}
	model, effort := roleLaunchPolicy(cfg, role)
	if model != "model-worker" || effort != "medium" {
		t.Fatalf("worker launch policy = (%q, %q), want (model-worker, medium)", model, effort)
	}
	if roleLaunchDrift(cfg, role, launchValues{"codex", "model-worker", "medium"}) {
		t.Fatal("worker defaults were reported as drift")
	}
	if !roleLaunchDrift(cfg, role, launchValues{"codex", "model-tier", "medium"}) {
		t.Fatal("worker tier_args model was accepted")
	}
}
