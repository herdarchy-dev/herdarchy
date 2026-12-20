package cli

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"text/template"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

const (
	defaultServiceLabel = "dev.herdarchy.mail-sweep"
	defaultServiceEvery = 2 * time.Minute
	minServiceEvery     = 10 * time.Second
)

var (
	serviceOS         = func() string { return runtime.GOOS }
	serviceUID        = func() int { return os.Getuid() }
	serviceExecutable = os.Executable
	serviceSleep      = time.Sleep
	safeLabelRe       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func newServiceCmd(env Env) *cobra.Command {
	return newParent(
		"service",
		"Manage the background mail sweep LaunchAgent (macOS)",
		newServiceInstallCmd(env),
		newServiceUninstallCmd(env),
		newServiceStatusCmd(env),
	)
}

func newServiceInstallCmd(env Env) *cobra.Command {
	var every time.Duration
	var remotes, patrol, autoCleanup, noLoad bool
	var label, bin string
	cmd := &cobra.Command{
		Use:   "install",
		Short: "Install and load the macOS LaunchAgent for periodic mail sweeps and patrol",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runServiceInstall(cmd.Context(), env, serviceInstallOpts{
				every:       every,
				remotes:     remotes,
				patrol:      patrol,
				autoCleanup: autoCleanup,
				noLoad:      noLoad,
				label:       label,
				bin:         bin,
			}))
		},
	}
	cmd.Flags().DurationVar(&every, "every", defaultServiceEvery, "interval between sweep passes (minimum 10s)")
	cmd.Flags().BoolVar(&remotes, "remotes", true, "include --remotes to mirror enabled remote herdr hosts")
	cmd.Flags().BoolVar(&patrol, "patrol", true, "include --with-patrol to refresh the cross-host herdarchy-patrol feed")
	cmd.Flags().BoolVar(&autoCleanup, "auto-cleanup", true, "include --auto-cleanup to safely close finished/collected tracked tabs and clean worktrees")
	cmd.Flags().BoolVar(&noLoad, "no-load", false, "write the plist without calling launchctl")
	cmd.Flags().StringVar(&label, "label", defaultServiceLabel, "LaunchAgent label")
	cmd.Flags().StringVar(&bin, "bin", "", "path to the herdarchy executable (default: mise shim or current binary)")
	return cmd
}

func newServiceUninstallCmd(env Env) *cobra.Command {
	var label string
	cmd := &cobra.Command{
		Use:   "uninstall",
		Short: "Unload and remove the macOS LaunchAgent",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runServiceUninstall(cmd.Context(), env, label))
		},
	}
	cmd.Flags().StringVar(&label, "label", defaultServiceLabel, "LaunchAgent label")
	return cmd
}

func newServiceStatusCmd(env Env) *cobra.Command {
	var label string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show whether the macOS LaunchAgent is installed and loaded",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runServiceStatus(cmd.Context(), env, label))
		},
	}
	cmd.Flags().StringVar(&label, "label", defaultServiceLabel, "LaunchAgent label")
	return cmd
}

type serviceInstallOpts struct {
	every       time.Duration
	remotes     bool
	patrol      bool
	autoCleanup bool
	noLoad      bool
	label       string
	bin         string
}

func servicePlistPath(env Env, label string) (string, string, error) {
	if !safeLabelRe.MatchString(label) || strings.Contains(label, "..") {
		return "", "", fmt.Errorf("invalid service label %q", label)
	}
	home := env.Getenv("HOME")
	if !filepath.IsAbs(home) {
		return "", "", errors.New("set HOME to an absolute path")
	}
	agentsDir := filepath.Join(home, "Library", "LaunchAgents")
	return agentsDir, filepath.Join(agentsDir, label+".plist"), nil
}

func resolveServiceBin(env Env, explicit string) (string, error) {
	if explicit != "" {
		if !filepath.IsAbs(explicit) {
			return "", fmt.Errorf("--bin %q must be an absolute path", explicit)
		}
		return filepath.Clean(explicit), nil
	}
	home := env.Getenv("HOME")
	if filepath.IsAbs(home) {
		shim := filepath.Join(home, ".local", "share", "mise", "shims", "herdarchy")
		if info, err := os.Stat(shim); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return shim, nil
		}
	}
	exe, err := serviceExecutable()
	if err != nil {
		return "", fmt.Errorf("resolve herdarchy executable: %w", err)
	}
	return filepath.Clean(exe), nil
}

//go:embed templates/launchagent.plist.tmpl
var launchAgentPlistTemplateSource string

var launchAgentPlistTemplate = template.Must(
	template.New("launchagent.plist.tmpl").
		Funcs(template.FuncMap{"xml": xmlEscape}).
		Parse(launchAgentPlistTemplateSource),
)

type launchAgentPlistData struct {
	Label            string
	ProgramArguments []string
	PathEnv          string
	StartInterval    int
	LogPath          string
}

func xmlEscape(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func renderLaunchAgentPlist(label, bin, home, logPath string, every time.Duration, remotes, withPatrol, autoCleanup bool) ([]byte, error) {
	args := []string{bin, "mail", "sweep", "--every", every.String()}
	if remotes {
		args = append(args, "--remotes")
	}
	if withPatrol {
		args = append(args, "--with-patrol")
	}
	if autoCleanup {
		args = append(args, "--auto-cleanup")
	}
	data := launchAgentPlistData{
		Label:            label,
		ProgramArguments: args,
		PathEnv: strings.Join([]string{
			filepath.Join(home, ".local", "share", "mise", "shims"),
			filepath.Join(home, ".local", "bin"),
			"/opt/homebrew/bin",
			"/usr/local/bin",
			"/usr/bin",
			"/bin",
		}, ":"),
		StartInterval: int(every.Seconds()),
		LogPath:       logPath,
	}
	var b bytes.Buffer
	if err := launchAgentPlistTemplate.Execute(&b, data); err != nil {
		return nil, fmt.Errorf("render launch agent plist: %w", err)
	}
	return b.Bytes(), nil
}

func runServiceInstall(ctx context.Context, env Env, opts serviceInstallOpts) int {
	if serviceOS() != "darwin" {
		fmt.Fprintf(env.Stderr, "herdarchy service install: supported on macOS only (current OS: %s)\n", serviceOS())
		return ExitError
	}
	if opts.every < minServiceEvery {
		fmt.Fprintf(env.Stderr, "herdarchy service install: --every %s must be at least %s\n", opts.every, minServiceEvery)
		return ExitError
	}
	agentsDir, plistPath, err := servicePlistPath(env, opts.label)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service install: %v\n", err)
		return ExitError
	}
	bin, err := resolveServiceBin(env, opts.bin)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service install: %v\n", err)
		return ExitError
	}
	stateDir, err := xdg.StateDir(env.Getenv)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service install: %v\n", err)
		return ExitError
	}
	if err := os.MkdirAll(agentsDir, 0o755); err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service install: create %s: %v\n", agentsDir, err)
		return ExitError
	}
	if err := safefs.PrivateDir(stateDir); err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service install: %v\n", err)
		return ExitError
	}
	logPath := filepath.Join(stateDir, "mail-sweep.log")
	plist, err := renderLaunchAgentPlist(opts.label, bin, env.Getenv("HOME"), logPath, opts.every, opts.remotes, opts.patrol, opts.autoCleanup)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service install: %v\n", err)
		return ExitError
	}
	if err := safefs.WritePrivateFile(plistPath, "."+opts.label+".*.plist.tmp", plist); err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service install: write %s: %v\n", plistPath, err)
		return ExitError
	}
	if opts.noLoad {
		fmt.Fprintf(env.Stdout, "wrote %s (not loaded)\n", plistPath)
		return ExitOK
	}
	domain := "gui/" + strconv.Itoa(serviceUID())
	if _, err := env.Runner.Run(ctx, "launchctl", "print", domain); err != nil {
		fmt.Fprintf(env.Stdout, "wrote %s (no GUI session; skipped launchctl bootstrap)\n", plistPath)
		return ExitOK
	}
	_, _ = env.Runner.Run(ctx, "launchctl", "bootout", domain+"/"+opts.label)
	var bootErr error
	for attempt := 0; attempt < 5; attempt++ {
		if _, bootErr = env.Runner.Run(ctx, "launchctl", "bootstrap", domain, plistPath); bootErr == nil {
			fmt.Fprintf(env.Stdout, "installed and loaded %s (%s)\n", opts.label, plistPath)
			return ExitOK
		}
		if attempt < 4 {
			serviceSleep(500 * time.Millisecond)
		}
	}
	fmt.Fprintf(env.Stderr, "herdarchy service install: launchctl bootstrap %s failed: %v\n", plistPath, bootErr)
	return ExitError
}

func runServiceUninstall(ctx context.Context, env Env, label string) int {
	if serviceOS() != "darwin" {
		fmt.Fprintf(env.Stderr, "herdarchy service uninstall: supported on macOS only (current OS: %s)\n", serviceOS())
		return ExitError
	}
	_, plistPath, err := servicePlistPath(env, label)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service uninstall: %v\n", err)
		return ExitError
	}
	domain := "gui/" + strconv.Itoa(serviceUID())
	_, _ = env.Runner.Run(ctx, "launchctl", "bootout", domain+"/"+label)
	if err := os.Remove(plistPath); err != nil && !errors.Is(err, fs.ErrNotExist) {
		fmt.Fprintf(env.Stderr, "herdarchy service uninstall: remove %s: %v\n", plistPath, err)
		return ExitError
	}
	fmt.Fprintf(env.Stdout, "uninstalled %s\n", label)
	return ExitOK
}

func runServiceStatus(ctx context.Context, env Env, label string) int {
	if serviceOS() != "darwin" {
		fmt.Fprintf(env.Stderr, "herdarchy service status: supported on macOS only (current OS: %s)\n", serviceOS())
		return ExitError
	}
	_, plistPath, err := servicePlistPath(env, label)
	if err != nil {
		fmt.Fprintf(env.Stderr, "herdarchy service status: %v\n", err)
		return ExitError
	}
	installed := "no"
	if info, err := os.Stat(plistPath); err == nil && !info.IsDir() {
		installed = "yes"
	}
	domain := "gui/" + strconv.Itoa(serviceUID())
	loaded := "no"
	if _, err := env.Runner.Run(ctx, "launchctl", "print", domain+"/"+label); err == nil {
		loaded = "yes"
	}
	fmt.Fprintf(env.Stdout, "label      %s\nplist      %s\ninstalled  %s\nloaded     %s\n",
		label, plistPath, installed, loaded)
	return ExitOK
}
