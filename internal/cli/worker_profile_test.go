package cli

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type profileWorkerRunner struct{ *workerFlowRunner }

func (r *profileWorkerRunner) Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name == "profile-setup" {
		r.calls = append(r.calls, append([]string{name}, args...))
		return nil, nil
	}
	return r.workerFlowRunner.Run(ctx, name, args...)
}

func TestWorkerSpawnProfileReplacesLaunchAndChecksCallerPolicy(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	configText := soloConfig + "\n[worker]\n" +
		"default_model = \"model-policy\"\n" +
		"default_effort = \"high\"\n" +
		"default_permission_mode = \"workspace-write\"\n\n" +
		"[spawn.codex]\npre_command = [\"kind-setup\"]\n" +
		"env = { KIND_ONLY = \"leaked\" }\nextra_args = [\"--model\", \"model-kind\"]\n\n" +
		"[spawn.profiles.example-alt]\nkind = \"codex\"\n" +
		"pre_command = [\"profile-setup\", \"prepare\"]\n" +
		"env = { PROFILE_ONLY = \"selected\" }\nextra_args = [\"--model\", \"model-profile\"]\n\n" +
		"[naming.engines]\n\"*\" = \"codex\"\n"
	rep := newReplay(t, clock, clock)
	base := &workerFlowRunner{
		wtDir:  t.TempDir(),
		agents: "{\"result\":{\"agents\":[{\"name\":\"meta\",\"agent\":\"claude\",\"pane_id\":\"w1:p1\",\"tab_id\":\"w1:t1\",\"workspace_id\":\"w1\",\"cwd\":\"/work\",\"agent_status\":\"working\"}]}}",
	}
	runner := &profileWorkerRunner{base}
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText,
		"worker", "spawn", "worker-codex-profile-check", "--profile", "example-alt",
		"--task", "profile-check", "--engine", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/profile", "--", "--model", "model-policy")
	if code != ExitOK {
		t.Fatalf("profile spawn exit=%d, stderr=%s", code, errOut)
	}
	start, tab, setup := false, false, false
	for _, call := range base.calls {
		switch {
		case len(call) > 1 && call[0] == "herdr" && call[1] == "agent" && slices.Contains(call, "start"):
			joined := strings.Join(call, " ")
			start = strings.Contains(joined, "--model model-profile") &&
				strings.Contains(joined, "--model model-policy") &&
				!strings.Contains(joined, "model-kind") &&
				!strings.Contains(joined, "model_reasoning_effort=high") &&
				!strings.Contains(joined, "workspace-write")
		case len(call) > 1 && call[0] == "herdr" && call[1] == "tab" && slices.Contains(call, "create"):
			tab = slices.Contains(call, "PROFILE_ONLY=selected") && !slices.Contains(call, "KIND_ONLY=leaked")
		case call[0] == "profile-setup":
			setup = slices.Equal(call, []string{"profile-setup", "prepare"})
		}
	}
	if !start || !tab || !setup {
		t.Fatalf("profile launch missing or per-kind launch leaked: start=%v tab=%v setup=%v calls=%v", start, tab, setup, base.calls)
	}
	if !slices.ContainsFunc(base.calls, func(call []string) bool { return len(call) > 1 && call[0] == "herdr" && call[1] == "worktree" }) {
		t.Fatalf("profile spawn did not use implementation worktree: %v", base.calls)
	}

	rep = newReplay(t, clock, clock)
	base = &workerFlowRunner{
		wtDir:  t.TempDir(),
		agents: "{\"result\":{\"agents\":[{\"name\":\"meta\",\"agent\":\"claude\",\"pane_id\":\"w1:p1\",\"tab_id\":\"w1:t1\",\"workspace_id\":\"w1\",\"cwd\":\"/work\",\"agent_status\":\"working\"}]}}",
	}
	runner = &profileWorkerRunner{base}
	args := []string{"worker", "spawn", "worker-codex-policy-check", "--profile", "example-alt", "--task", "policy-check", "--", "--model", "model-caller"}
	code, _, errOut = runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText, args...)
	if code != ExitRefused || !strings.Contains(errOut, "worker.default_model") {
		t.Fatalf("caller policy mismatch exit=%d, stderr=%s", code, errOut)
	}
	for _, call := range base.calls {
		if call[0] == "profile-setup" || slices.Contains(call, "create") || slices.Contains(call, "worktree") {
			t.Fatalf("policy refusal reached launch side effects: %v", base.calls)
		}
	}
	args = []string{"worker", "spawn", "worker-codex-policy-check", "--profile", "example-alt", "--task", "policy-check", "--engine", "codex", "--allow-policy-override", "--", "--model", "model-caller"}
	code, _, errOut = runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText, args...)
	if code != ExitOK {
		t.Fatalf("caller override spawn exit=%d, stderr=%s", code, errOut)
	}
}

func TestSlotPromotionAfterPolicyClearAndWorkerCollect(t *testing.T) {
	for _, tc := range []struct{ name, cap, limit, slot, clearKey string }{
		{"clear", "2", "profile:profile-a=0", "slot:profile:profile-a", "max_concurrent:profile:profile-a"}, {"collect", "1", "codex=1", "slot:codex", ""},
	} {
		h := newHarness(t)
		h.config(soloConfig + "\n[spawn.profiles.profile-a]\nkind = \"codex\"\nmax_concurrent = " + tc.cap + "\n")
		h.init("solo")
		h.run("policy", "override", "set", "--max-concurrent", tc.limit, "--until", "+10m", "--reason", "fixture")
		h.storeWrite(func(tx *store.Tx) error {
			if _, err := tx.RegisterRole(store.RoleRecord{Role: "worker-profile", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", AgentKind: "codex", SpawnProfile: "profile-a"}); err != nil {
				return err
			}
			for _, lead := range []string{"lead-a", "lead-b"} {
				if _, err := tx.Send(store.Message{From: store.Meta, To: lead, Kind: store.KindAsk, Body: "work", DueAfterSec: 60, Prerequisites: []string{tc.slot}}, "test"); err != nil {
					return err
				}
			}
			return nil
		})
		args := []string{"worker", "collect", "worker-profile", "--keep-open"}
		if tc.clearKey != "" {
			args = []string{"policy", "override", "clear", "--key", tc.clearKey, "--reason", "resume"}
		}
		depCheckCLI(t, h.run(args...) == ExitOK && strings.Join(h.rows("SELECT recipient||'|'||state FROM messages ORDER BY seq"), ",") == "lead-a|sent,lead-b|waiting", "%s did not promote one waiter", tc.name)
	}
}

func TestWorkerSpawnProfileInfersKindAndRefusesBeforeSideEffects(t *testing.T) {
	configText := soloConfig + "\n[spawn.profiles.example-alt]\nkind = \"codex\"\npre_command = [\"profile-setup\"]\n"
	for _, tc := range []struct {
		name string
		args []string
	}{
		{name: "unknown profile", args: []string{"--profile", "missing"}},
		{name: "empty profile", args: []string{"--profile", ""}},
		{name: "kind mismatch", args: []string{"--profile", "example-alt", "--kind", "claude"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rep := newReplay(t, clock, clock)
			base := &workerFlowRunner{agents: "{\"result\":{\"agents\":[]}}"}
			runner := &profileWorkerRunner{base}
			args := []string{"worker", "spawn", "worker-codex-refused"}
			args = append(args, tc.args...)
			code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText, args...)
			if code != ExitRefused {
				t.Fatalf("spawn exit=%d, stderr=%s", code, errOut)
			}
			if len(base.calls) != 0 {
				t.Fatalf("refusal had side effects: %v", base.calls)
			}
		})
	}
}

func TestWorkerSpawnProfileKeepsTrailingFlagGuard(t *testing.T) {
	configText := soloConfig + "\n[spawn.profiles.example-alt]\n" +
		"kind = \"codex\"\npre_command = [\"profile-setup\"]\nextra_args = [\"--guard\"]\n"
	rep := newReplay(t, clock, clock)
	base := &workerFlowRunner{
		agents: "{\"result\":{\"agents\":[{\"name\":\"meta\",\"agent\":\"claude\",\"pane_id\":\"w1:p1\",\"workspace_id\":\"w1\",\"cwd\":\"/work\",\"agent_status\":\"working\"}]}}",
	}
	runner := &profileWorkerRunner{base}
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText,
		"worker", "spawn", "worker-codex-guard", "--profile", "example-alt", "--task", "guard", "--engine", "codex", "--", "hello")
	if code != ExitError {
		t.Fatalf("trailing profile flag exit=%d, stderr=%s", code, errOut)
	}
	for _, call := range base.calls {
		if call[0] == "profile-setup" || slices.Contains(call, "create") || slices.Contains(call, "worktree") {
			t.Fatalf("trailing flag refusal reached launch side effects: %v", base.calls)
		}
	}
}

func TestWorkerSpawnProfileConcurrencyCaps(t *testing.T) {
	tests := []struct {
		name, static, override, engine string
		roles                          []store.RoleRecord
		wantCode                       int
		wantFailure                    string
	}{
		{name: "static zero blocks", static: "0", wantCode: ExitRefused, wantFailure: "max_concurrent:profile:example-alt"},
		{name: "runtime overrides static zero", static: "0", override: "1", wantCode: ExitOK},
		{name: "runtime zero overrides static", static: "2", override: "0", wantCode: ExitRefused, wantFailure: "max_concurrent:profile:example-alt"},
		{name: "engine cap is also enforced", static: "2", engine: "1", roles: []store.RoleRecord{{Role: "worker-existing", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", AgentKind: "codex", SpawnProfile: "other-profile"}}, wantCode: ExitRefused, wantFailure: "max_concurrent:codex"},
		{name: "profile cap is stricter", static: "1", engine: "2", roles: []store.RoleRecord{{Role: "worker-existing", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", AgentKind: "codex", SpawnProfile: "example-alt"}}, wantCode: ExitRefused, wantFailure: "max_concurrent:profile:example-alt"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rep := newReplay(t, clock, clock)
			rep.storeWrite(func(tx *store.Tx) error {
				for _, role := range tc.roles {
					if _, err := tx.RegisterRole(role); err != nil {
						return err
					}
				}
				if tc.override != "" {
					_, err := tx.SetPolicyOverride(store.OverrideMaxConcurrentPrefix+"profile:example-alt", tc.override, clock.Add(time.Hour), "test", "worker-test")
					if err != nil {
						return err
					}
				}
				if tc.engine != "" {
					_, err := tx.SetPolicyOverride(store.OverrideMaxConcurrentPrefix+"codex", tc.engine, clock.Add(time.Hour), "test", "worker-test")
					return err
				}
				return nil
			})
			configText := soloConfig + "\n[spawn.profiles.example-alt]\nkind = \"codex\"\nmax_concurrent = " + tc.static + "\n\n[naming.engines]\n\"*\" = \"codex\"\n"
			base := &workerFlowRunner{wtDir: t.TempDir(), agents: `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`}
			code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, base, "w1:p1", configText,
				"worker", "spawn", "worker-codex-profile-cap", "--profile", "example-alt", "--task", "profile-cap", "--engine", "codex")
			if code != tc.wantCode {
				t.Fatalf("spawn exit=%d, want %d, stderr=%s", code, tc.wantCode, errOut)
			}
			if tc.wantFailure != "" {
				if !strings.Contains(errOut, tc.wantFailure) || len(base.calls) != 0 {
					t.Fatalf("refusal=%s, calls=%v; want %q before launch", errOut, base.calls, tc.wantFailure)
				}
				return
			}
			if err := store.Read(context.Background(), rep.storeRoot(), func(s *store.Snapshot) error {
				role, ok, err := s.Role("worker-codex-profile-cap")
				if err != nil {
					return err
				}
				if !ok || role.SpawnProfile != "example-alt" {
					t.Fatalf("registered profile role = %+v, found=%v", role, ok)
				}
				roles, err := s.Roles()
				if err != nil || !slices.ContainsFunc(roles, func(candidate store.RoleRecord) bool { return candidate.SpawnProfile == "example-alt" }) {
					t.Fatalf("roles list = %+v, %v", roles, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkerSpawnProfileConcurrencyRecheckedAtRegistration(t *testing.T) {
	defer func(d time.Duration) { shellPollInterval = d }(shellPollInterval)
	shellPollInterval = time.Millisecond
	rep := newReplay(t, clock, clock)
	base := &workerFlowRunner{wtDir: t.TempDir(), agents: `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`}
	base.onAgentStart = func() {
		rep.storeWrite(func(tx *store.Tx) error {
			_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-competing", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", AgentKind: "codex", SpawnProfile: "example-alt"})
			return err
		})
	}
	configText := soloConfig + "\n[spawn.profiles.example-alt]\nkind = \"codex\"\nmax_concurrent = 1\n\n[naming.engines]\n\"*\" = \"codex\"\n"
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, base, "w1:p1", configText,
		"worker", "spawn", "worker-codex-profile-race", "--profile", "example-alt", "--task", "profile-race", "--engine", "codex", "--implementation", "--repo", "/tmp/repo", "--branch", "feat/profile-race")
	if code != ExitRefused || !strings.Contains(errOut, "max_concurrent:profile:example-alt") {
		t.Fatalf("spawn exit=%d, stderr=%s", code, errOut)
	}
	if err := store.Read(context.Background(), rep.storeRoot(), func(s *store.Snapshot) error {
		if _, ok, err := s.Role("worker-codex-profile-race"); err != nil || ok {
			t.Fatalf("refused role found=%v, err=%v", ok, err)
		}
		if _, ok, err := s.Role("worker-competing"); err != nil || !ok {
			t.Fatalf("competing role found=%v, err=%v", ok, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerSpawnProfileInfersLeadKindAndChecksAllowlist(t *testing.T) {
	configText := soloConfig + "\n[spawn]\n" +
		"lead_allowed_kinds = [\"claude\", \"codex\"]\nlead_default_kind = \"claude\"\n\n" +
		"[spawn.profiles.example-alt]\nkind = \"codex\"\n"
	rep := newReplay(t, clock, clock)
	runner := &leadPlacementRunner{workspaces: "{\"result\":{\"workspaces\":[]}}"}
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText,
		"worker", "spawn", "lead-sample", "--as", "lead", "--repo", "/synthetic/repository", "--profile", "example-alt")
	if code != ExitOK {
		t.Fatalf("profile lead spawn exit=%d, stderr=%s", code, errOut)
	}
	foundCodex := false
	for _, call := range runner.calls {
		if len(call) > 2 && call[0] == "herdr" && call[1] == "agent" && slices.Contains(call, "start") && slices.Contains(call, "codex") {
			foundCodex = true
		}
	}
	if !foundCodex {
		t.Fatalf("lead profile did not override lead_default_kind: %v", runner.calls)
	}

	rep = newReplay(t, clock, clock)
	runner = &leadPlacementRunner{workspaces: "{\"result\":{\"workspaces\":[]}}"}
	disallowed := strings.Replace(configText, "lead_allowed_kinds = [\"claude\", \"codex\"]", "lead_allowed_kinds = [\"claude\"]", 1)
	code, _, errOut = runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", disallowed,
		"worker", "spawn", "lead-sample", "--as", "lead", "--repo", "/synthetic/repository", "--profile", "example-alt")
	if code != ExitRefused {
		t.Fatalf("disallowed profile lead exit=%d, stderr=%s", code, errOut)
	}
	for _, call := range runner.calls {
		if call[0] == "herdr" {
			t.Fatalf("disallowed profile reached herdr: %v", runner.calls)
		}
	}
}

func TestWorkerSpawnProfileOrderSkipsPausedAndExplicitOnlyProfiles(t *testing.T) {
	rep := newReplay(t, clock, clock)
	if err := updateProfileCooldown(rep.storeRoot(), "profile-a", &profileCooldown{Until: clock.Add(time.Hour)}, clock); err != nil {
		t.Fatal(err)
	}
	runner := &workerFlowRunner{
		wtDir:  t.TempDir(),
		agents: `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
	}
	configText := soloConfig + `
[spawn]
worker_profile_order = ["paid-profile", "profile-a", "profile-b"]

[spawn.profiles.paid-profile]
kind = "agy"
require_explicit = true

[spawn.profiles.profile-a]
kind = "codex"

[spawn.profiles.profile-b]
kind = "claude"

[naming.engines]
"*" = "sample"
`
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText,
		"worker", "spawn", "--task", "profile-order", "--engine", "sample")
	if code != ExitOK {
		t.Fatalf("spawn exit=%d, stderr=%s", code, errOut)
	}
	if !strings.Contains(errOut, `worker profile "paid-profile" skipped: require_explicit is true`) ||
		!strings.Contains(errOut, `worker profile "profile-a" skipped: paused until`) {
		t.Fatalf("skip notices = %q", errOut)
	}
	startedClaude := false
	for _, call := range runner.calls {
		if len(call) > 3 && call[0] == "herdr" && call[1] == "agent" && call[2] == "start" && slices.Contains(call, "claude") {
			startedClaude = true
		}
	}
	if !startedClaude {
		t.Fatalf("worker order did not select profile-b's claude kind: %v", runner.calls)
	}
}

func TestLeadSpawnUsesLeadProfileOrderAndInfersKind(t *testing.T) {
	rep := newReplay(t, clock, clock)
	if err := updateProfileCooldown(rep.storeRoot(), "profile-a", &profileCooldown{Until: clock.Add(time.Hour)}, clock); err != nil {
		t.Fatal(err)
	}
	runner := &leadPlacementRunner{workspaces: `{"result":{"workspaces":[]}}`}
	configText := soloConfig + `
[spawn]
lead_allowed_kinds = ["claude", "codex"]
lead_profile_order = ["profile-a", "profile-b"]

[spawn.profiles.profile-a]
kind = "codex"

[spawn.profiles.profile-b]
kind = "claude"
`
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText,
		"worker", "spawn", "lead-sample", "--as", "lead", "--repo", "/synthetic/repository")
	if code != ExitOK {
		t.Fatalf("lead spawn exit=%d, stderr=%s", code, errOut)
	}
	if !strings.Contains(errOut, `lead profile "profile-a" skipped: paused until`) {
		t.Fatalf("lead profile cooldown notice = %q", errOut)
	}
	startedClaude := false
	for _, call := range runner.calls {
		if len(call) > 3 && call[0] == "herdr" && call[1] == "agent" && call[2] == "start" && slices.Contains(call, "claude") {
			startedClaude = true
		}
	}
	if !startedClaude {
		t.Fatalf("lead order did not select profile-b's claude kind: %v", runner.calls)
	}
}

func TestWorkerSpawnExplicitProfileOverridesRequireExplicitAndCooldown(t *testing.T) {
	rep := newReplay(t, clock, clock)
	if err := updateProfileCooldown(rep.storeRoot(), "paid-profile", &profileCooldown{Until: clock.Add(time.Hour)}, clock); err != nil {
		t.Fatal(err)
	}
	runner := &workerFlowRunner{
		wtDir:  t.TempDir(),
		agents: `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"}]}}`,
	}
	configText := soloConfig + `
[spawn]
worker_profile_order = ["paid-profile", "profile-a"]

[spawn.profiles.paid-profile]
kind = "agy"
require_explicit = true

[spawn.profiles.profile-a]
kind = "claude"

[naming.engines]
"*" = "sample"
`
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText,
		"worker", "spawn", "--profile", "paid-profile", "--task", "explicit", "--engine", "sample")
	if code != ExitOK {
		t.Fatalf("explicit profile spawn exit=%d, stderr=%s", code, errOut)
	}
	if !strings.Contains(errOut, `worker profile "paid-profile" is paused until`) || !strings.Contains(errOut, "continuing because it was explicitly selected") {
		t.Fatalf("explicit pause notice = %q", errOut)
	}
	startedAgy := false
	for _, call := range runner.calls {
		if len(call) > 3 && call[0] == "herdr" && call[1] == "agent" && call[2] == "start" && slices.Contains(call, "agy") {
			startedAgy = true
		}
	}
	if !startedAgy {
		t.Fatalf("explicit paid-profile did not start its configured kind: %v", runner.calls)
	}
}

func TestWorkerSpawnProfileOrderRefusesWhenNoProfileIsEligible(t *testing.T) {
	rep := newReplay(t, clock, clock)
	runner := &workerFlowRunner{}
	configText := soloConfig + `
[spawn]
worker_profile_order = ["paid-profile"]

[spawn.profiles.paid-profile]
kind = "agy"
require_explicit = true
`
	code, _, errOut := runWorkerCLIWithConfig(context.Background(), rep, runner, "w1:p1", configText,
		"worker", "spawn", "--task", "no-profile", "--engine", "sample")
	if code != ExitRefused || !strings.Contains(errOut, "no eligible profile remains in spawn.worker_profile_order") ||
		!strings.Contains(errOut, "pass --profile <name>") {
		t.Fatalf("spawn exit=%d, stderr=%s", code, errOut)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("ineligible profile order reached command runner: %v", runner.calls)
	}
}
