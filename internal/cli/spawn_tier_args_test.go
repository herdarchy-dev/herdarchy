package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestHandoffSpawnUsesProfileLaunchAndTierArgs(t *testing.T) {
	r := &workerFlowRunner{}
	h, id := spawnFixture(t, r, "w1", "w1", "w1:p1")
	h.config(soloConfig + "\n[worker]\ndefault_model = \"example-model\"\ndefault_effort = \"high\"\ndefault_permission_mode = \"workspace-write\"\n[spawn]\nmeta_allowed_kinds = [\"agy\", \"claude\", \"codex\"]\ncodex = { pre_command = [\"example-kind-setup\"], env = { KIND_ONLY = \"leaked\" }, extra_args = [\"--kind-only\"] }\ntier_args = { meta = { codex = [\"--tier-role\", \"{role}\"] } }\nprofiles = { \"example-alt\" = { kind = \"codex\", pre_command = [\"example-profile-setup\"], env = { PROFILE_MODE = \"selected\" }, extra_args = [\"--profile-only\"] } }\n")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "example-profile-setup" || name == "example-kind-setup" {
			r.calls = append(r.calls, append([]string{name}, args...))
			return nil, nil
		}
		return r.Run(context.Background(), name, args...)
	}
	if code := h.run("handoff", "spawn", "--id", id, "--profile", "example-alt", "--json", "--", "--caller"); code != ExitOK {
		t.Fatalf("spawn=%d %s", code, h.stderr.String())
	}
	if !strings.Contains(strings.Join(r.tabArgs, " "), "--env PROFILE_MODE=selected") || strings.Contains(strings.Join(r.tabArgs, " "), "KIND_ONLY") {
		t.Fatalf("tab env did not use only selected profile: %v", r.tabArgs)
	}
	calls := fmt.Sprint(r.calls)
	setupIndex, tabIndex, startIndex := strings.Index(calls, "example-profile-setup"), strings.Index(calls, "tab create"), strings.Index(calls, "agent start")
	if setupIndex < 0 || tabIndex < 0 || startIndex < 0 || setupIndex >= tabIndex || tabIndex >= startIndex {
		t.Fatalf("setup/tab/start order: calls=%v", r.calls)
	}
	start := lastAgentStartCall(r.calls)
	if !(strings.Index(start, "--profile-only") < strings.Index(start, "--tier-role meta") &&
		strings.Index(start, "--tier-role meta") < strings.Index(start, "--caller")) || strings.Contains(start, "--model example-model") ||
		strings.Contains(start, "model_reasoning_effort=high") || strings.Contains(start, "-s workspace-write") {
		t.Fatalf("launch arguments are out of order: %s", start)
	}
	if spawnState(t, h, id) != store.HandoffStaged {
		t.Fatalf("handoff state = %s", spawnState(t, h, id))
	}
}

func TestHandoffSpawnRefusesProfileAndArgJoinsBeforeTab(t *testing.T) {
	for _, tc := range []struct {
		profile, config string
	}{
		{profile: "missing"},
		{profile: "example-alt", config: "[spawn.profiles.example-alt]\nkind = \"agy\"\n"},
	} {
		r := &workerFlowRunner{}
		h, id := spawnFixture(t, r, "w1", "w1", "w1:p1")
		h.config(soloConfig + "\n[spawn]\nmeta_allowed_kinds = [\"agy\", \"claude\", \"codex\"]\n" + tc.config)
		mark := len(r.calls)
		if code := h.run("handoff", "spawn", "--id", id, "--profile", tc.profile, "--json"); code != ExitRefused {
			t.Fatalf("spawn=%d %s", code, h.stdout.String())
		}
		if len(r.calls) != mark || spawnState(t, h, id) != store.HandoffPreparing {
			t.Fatalf("refusal had side effects: calls=%v state=%s", r.calls[mark:], spawnState(t, h, id))
		}
	}
}

func TestSpawnArgJoinGuardsBothBoundaries(t *testing.T) {
	s := resolvedSpawnLaunch{path: "spawn.codex", launch: config.SpawnLaunch{ExtraArgs: []string{"--kind-option"}}}
	if _, f := composeSpawnArgs(s, []string{"value"}, nil, "spawn.tier_args.meta.codex"); f == nil {
		t.Fatal("kind argument accepted a positional tier argument")
	}
	s.launch.ExtraArgs = nil
	if _, f := composeSpawnArgs(s, []string{"--tier-option"}, []string{"value"}, "spawn.tier_args.meta.codex"); f == nil {
		t.Fatal("tier argument accepted a positional caller argument")
	}
}

func TestHandoffPreCommandFailureLeavesPreparingHandoff(t *testing.T) {
	r := &workerFlowRunner{}
	h, id := spawnFixture(t, r, "w1", "w1", "w1:p1")
	h.config(soloConfig + "\n[worker]\ndefault_model = \"example-model\"\n[spawn]\nmeta_allowed_kinds = [\"agy\", \"claude\", \"codex\"]\ncodex = { pre_command = [\"example-setup\"], env = { EXAMPLE_MODE = \"ready\" }, extra_args = [\"--kind-option\"] }\ntier_args = { meta = { codex = [\"--tier-role\", \"{role}\"] } }\n")
	failSetup := true
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "example-setup" {
			if failSetup {
				return nil, errors.New("setup failed")
			}
			return nil, nil
		}
		return r.Run(context.Background(), name, args...)
	}
	if code := h.run("handoff", "spawn", "--id", id, "--json"); code != ExitTempFail {
		t.Fatalf("spawn=%d %s", code, h.stdout.String())
	}
	assertNoSpawnTab(t, r)
	if spawnState(t, h, id) != store.HandoffPreparing {
		t.Fatalf("handoff state = %s", spawnState(t, h, id))
	}
	failSetup = false
	if code := h.run("handoff", "spawn", "--id", id, "--json", "--", "--caller"); code != ExitOK {
		t.Fatalf("retry spawn=%d %s", code, h.stderr.String())
	}
	if !strings.Contains(strings.Join(r.tabArgs, " "), "--env EXAMPLE_MODE=ready") {
		t.Fatalf("tab env = %v", r.tabArgs)
	}
	start := lastAgentStartCall(r.calls)
	if !(strings.Index(start, "--kind-option") < strings.Index(start, "--tier-role meta") && strings.Index(start, "--tier-role meta") < strings.Index(start, "--caller")) {
		t.Fatalf("launch/tier args are not before caller args: %s", start)
	}
}

func TestWorkerTierArgsApplyOnlyToLeadAndRespectProfileOptOut(t *testing.T) {
	configText := soloConfig + "\n[worker]\ndefault_model = \"example-model\"\ndefault_effort = \"high\"\ndefault_permission_mode = \"workspace-write\"\n[spawn]\nlead_allowed_kinds = [\"codex\"]\ntier_args = { lead = { codex = [\"--tier-role\", \"{role}\"] } }\n[naming.engines]\n\"*\" = \"codex\"\n"
	for _, tc := range []struct {
		name, extra, profile   string
		wantTier, wantDefaults bool
	}{
		{name: "lead receives tier args and defaults", wantTier: true, wantDefaults: true},
		{name: "profile keeps tier args without defaults", extra: "[spawn.profiles.example-alt]\nkind = \"codex\"\n", profile: "example-alt", wantTier: true},
		{name: "profile opts out without defaults", extra: "[spawn.profiles.example-alt]\nkind = \"codex\"\nskip_tier_args = true\n", profile: "example-alt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &leadPlacementRunner{workspaces: `{"result":{"workspaces":[]}}`}
			args := []string{"worker", "spawn", "--as", "lead", "--repo", "/synthetic/repository", "--project", "sample", "--kind", "codex"}
			if tc.profile != "" {
				args = append(args, "--profile", tc.profile)
			}
			code, _, stderr := runWorkerCLIWithConfig(context.Background(), newReplay(t, clock, clock), r, "w1:p1", configText+tc.extra, args...)
			if code != ExitOK {
				t.Fatalf("spawn=%d %s", code, stderr)
			}
			started := lastAgentStartCall(r.calls)
			gotTier := strings.Contains(started, "--tier-role lead-sample")
			gotDefaults := strings.Contains(started, "--model example-model") || strings.Contains(started, "model_reasoning_effort=high") || strings.Contains(started, "-s workspace-write")
			if gotTier != tc.wantTier || gotDefaults != tc.wantDefaults {
				t.Fatalf("tier args present=%v (want %v), defaults present=%v (want %v): %s", gotTier, tc.wantTier, gotDefaults, tc.wantDefaults, started)
			}
		})
	}
}

func TestWorkerSpawnDoesNotReceiveTierArgs(t *testing.T) {
	configText := soloConfig + "\n[naming.engines]\n\"*\" = \"codex\"\n[spawn]\ntier_args = { lead = { codex = [\"--lead-only\"] }, meta = { codex = [\"--meta-only\"] } }\n"
	r := &workerFlowRunner{agents: `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`}
	code, _, stderr := runWorkerCLIWithConfig(context.Background(), newReplay(t, clock, clock), r, "w1:p1", configText,
		"worker", "spawn", "--kind", "codex", "--engine", "codex", "--task", "example")
	if code != ExitOK {
		t.Fatalf("spawn=%d %s", code, stderr)
	}
	if strings.Contains(lastAgentStartCall(r.calls), "--lead-only") || strings.Contains(lastAgentStartCall(r.calls), "--meta-only") {
		t.Fatalf("worker received tier args: %s", lastAgentStartCall(r.calls))
	}
}

func lastAgentStartCall(calls [][]string) string {
	for i := len(calls) - 1; i >= 0; i-- {
		line := strings.Join(calls[i], " ")
		if strings.Contains(line, " agent start ") {
			return line
		}
	}
	return ""
}
