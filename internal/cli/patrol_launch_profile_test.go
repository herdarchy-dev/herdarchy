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
