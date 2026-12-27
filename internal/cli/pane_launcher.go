package cli

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

func validateLauncherExecutable(key, path string) *failure {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
		return &failure{code: "launcher_unavailable", scope: "config", exit: ExitRefused,
			message: fmt.Sprintf("%s.launcher %q is missing or is not an executable file", key, path),
			next:    "Set launcher to an absolute path of an executable file."}
	}
	return nil
}

func launcherCommand(path string, args []string) string {
	parts := make([]string, 0, len(args)+1)
	parts = append(parts, shellQuote(path))
	for _, arg := range args {
		parts = append(parts, shellQuote(arg))
	}
	return strings.Join(parts, " ")
}

func runPaneLauncher(waitCtx, runCtx context.Context, client herdr.Client, paneID, path string, args []string) (shellReady bool, err error) {
	if err := client.WaitShellAvailable(waitCtx, paneID, shellPollInterval); err != nil {
		return false, err
	}
	if err := client.PaneRun(runCtx, paneID, launcherCommand(path, args)); err != nil {
		return true, err
	}
	return true, nil
}

func startAgentWithLauncher(ctx context.Context, client herdr.Client, name, kind, paneID, launcher string, timeout time.Duration, args []string) (shellReady bool, err error) {
	shellCtx, cancelShell := context.WithTimeout(ctx, timeout)
	defer cancelShell()
	launchCtx, cancelLaunch := context.WithTimeout(ctx, timeout+10*time.Second)
	defer cancelLaunch()
	shellReady, err = runPaneLauncher(shellCtx, launchCtx, client, paneID, launcher, codexLaunchArgs(kind, args))
	if err != nil {
		return shellReady, err
	}

	readyCtx, cancelReady := context.WithTimeout(ctx, timeout)
	defer cancelReady()
	if _, err := waitForPaneAgent(readyCtx, client, paneID, kind); err != nil {
		return true, err
	}
	if err := client.AgentRename(readyCtx, paneID, name); err != nil {
		return true, err
	}
	return true, nil
}

func waitForPaneAgent(ctx context.Context, client herdr.Client, paneID, kind string) (herdr.Agent, error) {
	for {
		agents, err := client.AgentList(ctx)
		if err != nil {
			return herdr.Agent{}, err
		}
		for _, agent := range agents {
			if agent.PaneID != paneID {
				continue
			}
			if agent.Agent != "" && agent.Agent != "unknown" && agent.Agent != kind {
				return herdr.Agent{}, fmt.Errorf("pane %s runs agent kind %q; expected %q", paneID, agent.Agent, kind)
			}
			if agent.Agent == kind && agent.Status == string(herdr.Idle) {
				return agent, nil
			}
		}
		select {
		case <-ctx.Done():
			return herdr.Agent{}, fmt.Errorf("agent %s did not become ready in pane %s before timeout: %w", kind, paneID, ctx.Err())
		case <-time.After(shellPollInterval):
		}
	}
}
