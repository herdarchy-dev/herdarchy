package cli

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
)

// staleConfigGrace absorbs ps lstart's 1-second timestamp truncation.
const staleConfigGrace = 2 * time.Second

func localConfigDriftIssues(ctx context.Context, env Env, client herdr.Client, machineLabel string, agents []herdr.Agent) []patrolIssue {
	binPath, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(binPath); err == nil {
		binPath = resolved
	}
	home := env.Getenv("HOME")
	dataBase := cmp.Or(env.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share"))
	stateBase := cmp.Or(env.Getenv("XDG_STATE_HOME"), filepath.Join(home, ".local", "state"))
	cloneDirs := []string{filepath.Join(home, ".local", "share", "claude", "plugins", "herdarchy")}
	if alt := filepath.Join(dataBase, "claude", "plugins", "herdarchy"); alt != cloneDirs[0] {
		cloneDirs = append(cloneDirs, alt)
	}
	revFiles := []string{filepath.Join(stateBase, "dotfiles", "herdarchy-rev"), filepath.Join(stateBase, "herdarchy", "herdarchy-rev")}
	return append(
		staleProcessConfigIssues(ctx, env, client, machineLabel, agents, binPath),
		binaryDriftIssues(ctx, env, machineLabel, buildVCSRevision(), cloneDirs, revFiles)...,
	)
}

func staleProcessConfigIssues(ctx context.Context, env Env, client herdr.Client, machineLabel string, agents []herdr.Agent, binPath string) []patrolIssue {
	home := env.Getenv("HOME")
	if env.Runner == nil || (home == "" && binPath == "") {
		return nil
	}
	type procRef struct {
		agent herdr.Agent
		pid   int
	}
	var refs []procRef
	var pids []int
	seenPID := map[int]bool{}
	for _, a := range agents {
		if a.PaneID == "" || !strings.Contains("|claude|codex|agy|", "|"+a.Agent+"|") {
			continue
		}
		procs, err := client.PaneProcessInfo(ctx, a.PaneID)
		if err != nil {
			continue
		}
		for _, p := range procs {
			if p.PID > 0 && (argvEngine(p.Argv) != "" || strings.Contains("|claude|codex|agy|", "|"+p.Name+"|")) {
				refs = append(refs, procRef{a, p.PID})
				if !seenPID[p.PID] {
					seenPID[p.PID] = true
					pids = append(pids, p.PID)
				}
				break
			}
		}
	}
	if len(refs) == 0 {
		return nil
	}
	slices.Sort(pids)
	csv := make([]string, len(pids))
	for i, pid := range pids {
		csv[i] = strconv.Itoa(pid)
	}
	out, err := env.Runner.Run(ctx, "env", "LC_ALL=C", "ps", "-o", "pid=,lstart=", "-p", strings.Join(csv, ","))
	if err != nil {
		return nil
	}
	starts := parsePSLStart(string(out))
	codexHome := cmp.Or(env.Getenv("CODEX_HOME"), filepath.Join(home, ".codex"))
	dataBase := cmp.Or(env.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share"))
	cache := map[string][]string{}
	var issues []patrolIssue
	for _, ref := range refs {
		procStart, ok := starts[ref.pid]
		if !ok {
			continue
		}
		paths, cached := cache[ref.agent.Agent]
		if !cached {
			paths = watchedConfigPaths(ref.agent.Agent, home, codexHome, dataBase, binPath)
			cache[ref.agent.Agent] = paths
		}
		var stale []string
		for _, p := range paths {
			if info, serr := os.Stat(p); serr == nil && !info.IsDir() && info.ModTime().After(procStart.Add(staleConfigGrace)) {
				stale = append(stale, fmt.Sprintf("%s (%s)", displayHomePath(p, home), info.ModTime().UTC().Format(time.RFC3339)))
			}
		}
		if len(stale) == 0 {
			continue
		}
		slices.Sort(stale)
		subject := patrol.Printable(cmp.Or(ref.agent.Name, "pane:"+ref.agent.PaneID))
		issues = append(issues, patrolIssue{
			Machine: machineLabel,
			Kind:    "stale_process_config",
			Subject: subject,
			PaneID:  patrol.Printable(ref.agent.PaneID),
			Title:   fmt.Sprintf("[%s] stale_process_config: %s", machineLabel, subject),
			Detail:  fmt.Sprintf("agent=%s pid=%d started=%s older than %s. Restart or hand off the session to pick up updated config/binary (patrol does not auto-restart).", patrol.Printable(ref.agent.Agent), ref.pid, procStart.UTC().Format(time.RFC3339), strings.Join(stale, ", ")),
		})
	}
	return issues
}

func parsePSLStart(out string) map[int]time.Time {
	starts := map[int]time.Time{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 6 {
			continue
		}
		if pid, err := strconv.Atoi(f[0]); err == nil && pid > 0 {
			if ts, perr := time.ParseInLocation("Mon Jan _2 15:04:05 2006", strings.Join(f[1:6], " "), time.Local); perr == nil {
				starts[pid] = ts
			}
		}
	}
	return starts
}

func watchedConfigPaths(kind, home, codexHome, dataBase, binPath string) []string {
	var paths []string
	if binPath != "" {
		paths = append(paths, binPath)
	}
	if home == "" {
		return paths
	}
	paths = append(paths, filepath.Join(home, ".agents", "skills", "herdarchy", "SKILL.md"))
	switch kind {
	case "claude":
		return append(paths,
			filepath.Join(home, ".claude", "settings.json"),
			filepath.Join(home, ".claude", "plugins", "installed_plugins.json"),
			filepath.Join(dataBase, "claude", "plugins", "herdarchy", "hooks", "hooks.json"),
			filepath.Join(dataBase, "claude", "plugins", "herdarchy", "plugins", "claude", "hooks.json"),
			filepath.Join(home, ".claude", "skills", "herdarchy", "SKILL.md"),
		)
	case "codex":
		paths = append(paths, filepath.Join(codexHome, "hooks.json"), filepath.Join(codexHome, "config.toml"), filepath.Join(codexHome, "skills", "herdarchy", "SKILL.md"))
		if root := activeCodexPluginDir(codexHome); root != "" {
			paths = append(paths, filepath.Join(root, "hooks.json"), filepath.Join(root, "hooks", "hooks.json"))
		}
	case "agy":
		return append(paths, filepath.Join(home, ".gemini", "config", "hooks.json"), filepath.Join(home, ".gemini", "settings.json"), filepath.Join(home, ".gemini", "antigravity-cli", "skills", "herdarchy", "SKILL.md"))
	}
	return paths
}

func activeCodexPluginDir(codexHome string) string {
	base := filepath.Join(codexHome, "plugins", "cache", "herdarchy", "herdarchy")
	entries, err := os.ReadDir(base)
	if err != nil {
		return ""
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) == 0 {
		return ""
	}
	if slices.Contains(dirs, "local") {
		return filepath.Join(base, "local")
	}
	slices.Sort(dirs)
	return filepath.Join(base, dirs[len(dirs)-1])
}

func displayHomePath(p, home string) string {
	if home != "" {
		if rel, err := filepath.Rel(home, p); err == nil && !strings.HasPrefix(rel, "..") {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return p
}

func buildVCSRevision() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}
	for _, s := range info.Settings {
		if s.Key == "vcs.revision" {
			return strings.ToLower(strings.TrimSpace(s.Value))
		}
	}
	return ""
}

func binaryDriftIssues(ctx context.Context, env Env, machineLabel, binRev string, cloneDirs, revFiles []string) []patrolIssue {
	if binRev = strings.ToLower(strings.TrimSpace(binRev)); binRev == "" {
		return nil
	}
	type obs struct{ label, rev string }
	var observed []obs
	home := env.Getenv("HOME")
	for _, dir := range cloneDirs {
		if env.Runner == nil {
			break
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err != nil {
			continue
		}
		if out, err := env.Runner.Run(ctx, "git", "-C", dir, "rev-parse", "HEAD"); err == nil {
			if rev := firstRevToken(string(out)); rev != "" {
				observed = append(observed, obs{"clone=" + displayHomePath(dir, home), rev})
			}
		}
	}
	for _, rf := range revFiles {
		if data, err := os.ReadFile(rf); err == nil {
			if rev := firstRevToken(string(data)); rev != "" {
				observed = append(observed, obs{"rev_file=" + displayHomePath(rf, home), rev})
			}
		}
	}
	mismatch, parts := false, []string{"binary=" + shortRev(binRev)}
	for i, o := range observed {
		parts = append(parts, o.label+"="+shortRev(o.rev))
		mismatch = mismatch || !revsMatch(binRev, o.rev) || (i > 0 && !revsMatch(observed[0].rev, o.rev))
	}
	if !mismatch {
		return nil
	}
	return []patrolIssue{{
		Machine: machineLabel,
		Kind:    "binary_drift",
		Subject: "herdarchy",
		Title:   fmt.Sprintf("[%s] binary_drift: herdarchy %s out of sync", machineLabel, shortRev(binRev)),
		Detail:  strings.Join(parts, " ") + "; rebuild and sync the herdarchy binary, plugin clone, and herdarchy-rev stamp.",
	}}
}

func firstRevToken(s string) string {
	if f := strings.Fields(s); len(f) > 0 {
		return strings.ToLower(f[0])
	}
	return ""
}

func shortRev(rev string) string { return rev[:min(12, len(rev))] }

func revsMatch(a, b string) bool {
	if len(a) < 7 || len(b) < 7 {
		return a == b
	}
	return strings.HasPrefix(a, b) || strings.HasPrefix(b, a)
}
