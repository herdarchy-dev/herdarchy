package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/BurntSushi/toml"
)

func TestHerdrPluginManifest(t *testing.T) {
	var manifest struct {
		ID              string   `toml:"id"`
		MinHerdrVersion string   `toml:"min_herdr_version"`
		Platforms       []string `toml:"platforms"`
		Events          []struct {
			On      string   `toml:"on"`
			Command []string `toml:"command"`
		} `toml:"events"`
	}
	if _, err := toml.DecodeFile(filepath.Join("..", "..", "plugins", "herdr", "herdr-plugin.toml"), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.ID != "herdarchy.herdr" || manifest.MinHerdrVersion == "" || !slices.Contains(manifest.Platforms, "macos") || !slices.Contains(manifest.Platforms, "linux") {
		t.Fatalf("plugin metadata = %+v", manifest)
	}
	wantEvents := []string{"pane.agent_status_changed", "workspace.created", "workspace.renamed", "workspace.closed"}
	if len(manifest.Events) != len(wantEvents) {
		t.Fatalf("event count = %d, want %d", len(manifest.Events), len(wantEvents))
	}
	root := newRoot(Env{})
	for i, event := range manifest.Events {
		if event.On != wantEvents[i] {
			t.Errorf("event %d = %q, want %q", i, event.On, wantEvents[i])
		}
		if len(event.Command) < 4 || !slices.Equal(event.Command[:2], []string{"sh", "run.sh"}) {
			t.Fatalf("event %s command = %v", event.On, event.Command)
		}
		cmd, _, err := root.Find(event.Command[2:])
		want := "herdarchy " + strings.Join(event.Command[2:4], " ")
		if err != nil || cmd.CommandPath() != want {
			t.Fatalf("event %s command resolves to %v, want %q (err %v)", event.On, cmd, want, err)
		}
	}
}

func TestHerdrPluginLauncher(t *testing.T) {
	script := filepath.Join("..", "..", "plugins", "herdr", "run.sh")
	t.Run("PATH takes precedence", func(t *testing.T) {
		root, path := t.TempDir(), t.TempDir()
		home := filepath.Join(root, "home")
		pathCapture, homeCapture := filepath.Join(root, "path-capture"), filepath.Join(root, "home-capture")
		writeHerdrPluginStub(t, filepath.Join(path, "herdarchy"), pathCapture)
		writeHerdrPluginStub(t, filepath.Join(home, ".local", "bin", "herdarchy"), homeCapture)
		runHerdrPluginLauncher(t, script, path, home, pathCapture)
		assertHerdrPluginForwarding(t, pathCapture)
		if _, err := os.Stat(filepath.Join(homeCapture, "args")); !os.IsNotExist(err) {
			t.Fatalf("fallback binary ran, stat err=%v", err)
		}
	})
	t.Run("HOME fallback", func(t *testing.T) {
		root, path := t.TempDir(), t.TempDir()
		home, capture := filepath.Join(root, "home"), filepath.Join(root, "capture")
		writeHerdrPluginStub(t, filepath.Join(home, ".local", "bin", "herdarchy"), capture)
		runHerdrPluginLauncher(t, script, path, home, capture)
		assertHerdrPluginForwarding(t, capture)
	})
	t.Run("missing binary exits cleanly", func(t *testing.T) {
		root, path := t.TempDir(), t.TempDir()
		if err := runHerdrPluginLauncher(t, script, path, filepath.Join(root, "home"), filepath.Join(root, "capture")); err != nil {
			t.Fatalf("launcher error = %v", err)
		}
	})
}

func writeHerdrPluginStub(t *testing.T, path, capture string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(capture, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$CAPTURE_DIR/args\"\nprintf '%s' \"$HERDR_PLUGIN_EVENT\" > \"$CAPTURE_DIR/event\"\nwhile IFS= read -r line || [ -n \"$line\" ]; do printf '%s\\n' \"$line\"; done > \"$CAPTURE_DIR/stdin\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func runHerdrPluginLauncher(t *testing.T, script, path, home, capture string) error {
	t.Helper()
	cmd := exec.Command("sh", script, "role", "tab-title", "--herdr-event", "arg with spaces")
	cmd.Env = []string{"PATH=" + path, "HOME=" + home, "CAPTURE_DIR=" + capture, "HERDR_PLUGIN_EVENT=workspace.created"}
	cmd.Stdin = strings.NewReader("first line\nsecond line\n")
	return cmd.Run()
}

func assertHerdrPluginForwarding(t *testing.T, capture string) {
	t.Helper()
	for file, want := range map[string]string{
		"args":  "role\ntab-title\n--herdr-event\narg with spaces\n",
		"event": "workspace.created",
		"stdin": "first line\nsecond line\n",
	} {
		got, err := os.ReadFile(filepath.Join(capture, file))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v; want %q", file, got, err, want)
		}
	}
}
