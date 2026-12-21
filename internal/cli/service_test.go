package cli

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type serviceTestRunner struct {
	calls [][]string
	fn    func(name string, args []string) ([]byte, error)
}

func (r *serviceTestRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	call := append([]string{name}, args...)
	r.calls = append(r.calls, call)
	if r.fn != nil {
		return r.fn(name, args)
	}
	return nil, nil
}

func stubServiceGlobals(t *testing.T, goos string, uid int, exe string) {
	t.Helper()
	origOS, origUID, origExe, origSleep := serviceOS, serviceUID, serviceExecutable, serviceSleep
	serviceOS = func() string { return goos }
	serviceUID = func() int { return uid }
	serviceExecutable = func() (string, error) { return exe, nil }
	serviceSleep = func(time.Duration) {}
	t.Cleanup(func() {
		serviceOS, serviceUID, serviceExecutable, serviceSleep = origOS, origUID, origExe, origSleep
	})
}

func realTempDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestServiceInstallStatusUninstallMacOS(t *testing.T) {
	home := realTempDir(t)
	stubServiceGlobals(t, "darwin", 502, "/usr/local/bin/herdarchy")

	// Create a fake executable mise shim to verify shim preference.
	shim := filepath.Join(home, ".local", "share", "mise", "shims", "herdarchy")
	if err := os.MkdirAll(filepath.Dir(shim), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shim, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	runner := &serviceTestRunner{}
	getenv := func(k string) string {
		if k == "HOME" {
			return home
		}
		return ""
	}
	var stdout, stderr bytes.Buffer
	env := Env{Stdout: &stdout, Stderr: &stderr, Getenv: getenv, Runner: runner}

	code := Run(context.Background(), []string{"service", "install", "--every", "2m", "--remotes"}, env)
	if code != ExitOK {
		t.Fatalf("install exit=%d, stderr=%s", code, stderr.String())
	}
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "dev.herdarchy.mail-sweep.plist")
	raw, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	plist := string(raw)
	for _, want := range []string{
		"<string>dev.herdarchy.mail-sweep</string>",
		"<string>" + shim + "</string>",
		"<string>mail</string>",
		"<string>sweep</string>",
		"<string>--every</string>",
		"<string>2m0s</string>",
		"<string>--remotes</string>",
		"<string>--with-patrol</string>",
		"<string>--auto-cleanup</string>",
		"<integer>120</integer>",
		"<true/>",
		filepath.Join(home, ".local", "state", "herdarchy", "mail-sweep.log"),
	} {
		if !strings.Contains(plist, want) {
			t.Fatalf("plist missing %q:\n%s", want, plist)
		}
	}
	wantCalls := [][]string{
		{"launchctl", "print", "gui/502"},
		{"launchctl", "bootout", "gui/502/dev.herdarchy.mail-sweep"},
		{"launchctl", "bootstrap", "gui/502", plistPath},
	}
	if len(runner.calls) != len(wantCalls) {
		t.Fatalf("launchctl calls = %v, want %v", runner.calls, wantCalls)
	}
	for i := range wantCalls {
		if !slices.Equal(runner.calls[i], wantCalls[i]) {
			t.Fatalf("call[%d] = %v, want %v", i, runner.calls[i], wantCalls[i])
		}
	}

	// Status reports installed=yes, loaded=yes.
	stdout.Reset()
	stderr.Reset()
	if code := Run(context.Background(), []string{"service", "status"}, env); code != ExitOK {
		t.Fatalf("status exit=%d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "installed  yes") || !strings.Contains(stdout.String(), "loaded     yes") {
		t.Fatalf("unexpected status:\n%s", stdout.String())
	}

	// Uninstall calls bootout and removes the plist.
	stdout.Reset()
	stderr.Reset()
	if code := Run(context.Background(), []string{"service", "uninstall"}, env); code != ExitOK {
		t.Fatalf("uninstall exit=%d, stderr=%s", code, stderr.String())
	}
	if _, err := os.Stat(plistPath); !os.IsNotExist(err) {
		t.Fatalf("plist still exists after uninstall: err=%v", err)
	}

	// Install with --patrol=false --auto-cleanup=false omits both flags from the plist.
	stdout.Reset()
	stderr.Reset()
	if code := Run(context.Background(), []string{"service", "install", "--no-load", "--patrol=false", "--auto-cleanup=false"}, env); code != ExitOK {
		t.Fatalf("install --patrol=false --auto-cleanup=false exit=%d, stderr=%s", code, stderr.String())
	}
	rawNoPatrol, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawNoPatrol), "--with-patrol") || strings.Contains(string(rawNoPatrol), "--auto-cleanup") {
		t.Fatalf("--patrol=false --auto-cleanup=false should omit both flags:\n%s", string(rawNoPatrol))
	}
}

func TestServiceInstallSkipsLoadWithoutGUISession(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	stubServiceGlobals(t, "darwin", 502, "/opt/herdarchy")
	runner := &serviceTestRunner{
		fn: func(name string, args []string) ([]byte, error) {
			return nil, errors.New("no gui session")
		},
	}
	var stdout, stderr bytes.Buffer
	env := Env{
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		},
		Runner: runner,
	}
	if code := Run(context.Background(), []string{"service", "install"}, env); code != ExitOK {
		t.Fatalf("exit=%d, stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "skipped launchctl bootstrap") {
		t.Fatalf("unexpected stdout: %s", stdout.String())
	}
	if len(runner.calls) != 1 {
		t.Fatalf("expected only launchctl print check, got %v", runner.calls)
	}
}

func TestServiceRejectsNonDarwinAndBadFlags(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	stubServiceGlobals(t, "linux", 1000, "/usr/bin/herdarchy")
	var stdout, stderr bytes.Buffer
	env := Env{
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		},
	}
	if code := Run(context.Background(), []string{"service", "install"}, env); code != ExitError {
		t.Fatalf("linux install exit=%d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "supported on macOS only") {
		t.Fatalf("unexpected stderr: %s", stderr.String())
	}

	stubServiceGlobals(t, "darwin", 502, "/usr/bin/herdarchy")
	for _, args := range [][]string{
		{"service", "install", "--every", "5s"},
		{"service", "install", "--label", "../evil"},
		{"service", "install", "--bin", "relative/herdarchy"},
	} {
		stdout.Reset()
		stderr.Reset()
		if code := Run(context.Background(), args, env); code != ExitError {
			t.Fatalf("args %v: exit=%d, want 1", args, code)
		}
	}
}

func TestRenderLaunchAgentPlistEscapesXML(t *testing.T) {
	t.Parallel()
	raw, err := renderLaunchAgentPlist(
		"dev.herdarchy.mail-sweep",
		"/Users/a&b/<bin>/herdarchy",
		"/Users/a&b",
		"/Users/a&b/.local/state/herdarchy/mail-sweep.log",
		2*time.Minute,
		true,
		true,
		true,
	)
	if err != nil {
		t.Fatalf("renderLaunchAgentPlist: %v", err)
	}
	s := string(raw)
	for _, want := range []string{
		"<string>/Users/a&amp;b/&lt;bin&gt;/herdarchy</string>",
		"<string>/Users/a&amp;b/.local/share/mise/shims:/Users/a&amp;b/.local/bin:/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin</string>",
		"<string>/Users/a&amp;b/.local/state/herdarchy/mail-sweep.log</string>",
		"<integer>120</integer>",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("rendered plist missing %q:\n%s", want, s)
		}
	}
	// Verify the rendered plist is well-formed XML from start to EOF.
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		if _, err := dec.Token(); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("invalid XML: %v\n%s", err, s)
		}
	}
}
