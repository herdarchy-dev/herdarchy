package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/spawntrust"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type resolvedSpawnLaunch struct {
	kind          string
	path          string
	profileName   string
	maxConcurrent *int
	launch        config.SpawnLaunch
	launcher      string
	profile       bool
	skipTierArgs  bool
}

func resolveSpawnLaunch(spawn config.SpawnConfig, kind string, kindSet bool, profile string, profileSet bool, tier string) (resolvedSpawnLaunch, *failure) {
	if profileSet {
		p, ok := spawn.Profile(profile)
		if !ok {
			return resolvedSpawnLaunch{}, &failure{code: store.CodePolicyRefused, scope: "policy", exit: ExitRefused,
				message: fmt.Sprintf("unknown spawn profile %q", profile), next: "Choose a profile configured in private [spawn.profiles]."}
		}
		if kindSet && kind != p.Kind {
			return resolvedSpawnLaunch{}, &failure{code: store.CodePolicyRefused, scope: "policy", exit: ExitRefused,
				message: fmt.Sprintf("requested kind %q conflicts with profile %q kind %q", kind, profile, p.Kind), next: "Choose a profile with the requested kind."}
		}
		launcher := ""
		if p.Launcher != nil {
			launcher = *p.Launcher
		}
		return resolvedSpawnLaunch{kind: p.Kind, path: "spawn.profiles." + profile, profileName: profile, maxConcurrent: p.MaxConcurrent, launch: p.Launch(), launcher: launcher, profile: true, skipTierArgs: p.SkipTierArgs}, nil
	}
	if kind == "" && tier == store.TierLead {
		kind = spawn.LeadDefaultKind
	}
	return resolvedSpawnLaunch{kind: kind, path: "spawn." + kind, launch: spawn.For(kind)}, nil
}

func (s resolvedSpawnLaunch) tierArgs(spawn config.SpawnConfig, tier string) ([]string, string) {
	if s.skipTierArgs || tier != store.TierLead && tier != store.TierMeta {
		return nil, ""
	}
	return slices.Clone(spawn.TierArgs[tier][s.kind]), fmt.Sprintf("spawn.tier_args.%s.%s", tier, s.kind)
}

func (s resolvedSpawnLaunch) expandTierArgs(args []string, count int, role string) {
	for i := len(s.launch.ExtraArgs); i < len(s.launch.ExtraArgs)+count; i++ {
		args[i] = strings.ReplaceAll(args[i], "{role}", role)
	}
}

func composeSpawnArgs(s resolvedSpawnLaunch, tierArgs, callerArgs []string, tierKey string) ([]string, *failure) {
	launchKey := s.path + ".extra_args"
	if err := spawnArgBoundary(s.launch.ExtraArgs, tierArgs, launchKey); err != nil {
		return nil, err
	}
	prefix := append(slices.Clone(s.launch.ExtraArgs), tierArgs...)
	previousKey := launchKey
	if len(tierArgs) > 0 {
		previousKey = tierKey
	}
	if err := spawnArgBoundary(prefix, callerArgs, previousKey); err != nil {
		return nil, err
	}
	return append(prefix, callerArgs...), nil
}

func resolveSpawnArgs(ctx context.Context, env Env, event string, s resolvedSpawnLaunch, tierArgs, callerArgs []string, tierKey, kind string, worker config.Worker, allowOverride bool) ([]string, *failure) {
	args, f := composeSpawnArgs(s, tierArgs, callerArgs, tierKey)
	if f != nil {
		return nil, f
	}
	policyArgs := args
	if s.profile {
		policyArgs = callerArgs
	}
	effective, err := workerPolicyArgs(kind, policyArgs, worker, allowOverride, !s.profile)
	if err != nil {
		recordGateEventBestEffort(ctx, env, event, false, err.Error())
		return nil, storeFailure(err)
	}
	if s.profile {
		return args, nil
	}
	return effective, nil
}

func spawnArgBoundary(left, right []string, key string) *failure {
	if len(left) == 0 || len(right) == 0 {
		return nil
	}
	last, next := left[len(left)-1], right[0]
	if strings.HasPrefix(last, "-") && !strings.Contains(last, "=") && !strings.HasPrefix(next, "-") {
		return &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("%s ends with %s, which could take the next argument %q as its own", key, last, next),
			next:    "Start the next argument list with a flag, or give the flag's value in the previous list as --flag=value."}
	}
	return nil
}

func runSpawnPreCommand(ctx context.Context, runner command.Runner, launch config.SpawnLaunch, timeout time.Duration) error {
	if len(launch.PreCommand) == 0 {
		return nil
	}
	pctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	_, err := runner.Run(pctx, launch.PreCommand[0], launch.PreCommand[1:]...)
	return err
}

func spawnPaneEnv(launch config.SpawnLaunch) []string {
	env := make([]string, 0, len(launch.Env))
	for key, value := range launch.Env {
		env = append(env, key+"="+value)
	}
	slices.Sort(env)
	return env
}

func prepareSpawnTrust(kind, cwd string, roots, args []string, getenv func(string) string) ([]string, *failure) {
	home := ""
	if getenv != nil {
		home = getenv("HOME")
	}
	prepared, err := spawntrust.Prepare(kind, cwd, roots, args, home)
	if err == nil {
		return prepared, nil
	}
	return nil, &failure{code: "config_invalid", scope: "config", exit: ExitError,
		message: fmt.Sprintf("prepare workspace pre-trust: %v", err),
		next:    "Check [spawn].trusted_roots and the selected agent's trust settings."}
}

// start removes the launch's unset_env variables from the shell of paneID,
// then starts the agent there. shellReady is false when the shell never
// became available.
func (s resolvedSpawnLaunch) start(ctx context.Context, client herdr.Client, name, kind, paneID string, timeout time.Duration, args []string) (shellReady bool, err error) {
	if len(s.launch.UnsetEnv) > 0 {
		shellCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		if err := client.WaitShellAvailable(shellCtx, paneID, shellPollInterval); err != nil {
			return false, err
		}
		if err := client.PaneRun(shellCtx, paneID, unsetEnvCommand(s.launch.UnsetEnv)); err != nil {
			return true, err
		}
	}
	if s.launcher != "" {
		return startAgentWithLauncher(ctx, client, name, kind, paneID, s.launcher, timeout, args)
	}
	return startAgent(ctx, client, name, kind, paneID, timeout, args)
}

// unsetEnvCommand runs after the shell's startup files, so it also removes
// what they export. herdr can only set variables on a new tab, not remove
// them. A shell that cannot unset a name exits, so no agent starts with it.
// Config validation limits names to letters, digits and underscores.
func unsetEnvCommand(names []string) string {
	return "unset " + strings.Join(names, " ") + " || exit 1"
}
