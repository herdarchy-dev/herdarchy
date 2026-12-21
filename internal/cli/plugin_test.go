package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// pluginDir holds the plugin Claude Code and Antigravity install. Codex uses
// separate roots for hooks and its hook-less skill plugin.
var (
	repoRoot            = filepath.Join("..", "..")
	pluginDir           = filepath.Join(repoRoot, "plugins", "herdarchy")
	codexHooksPluginDir = filepath.Join(repoRoot, "plugins", "herdarchy-codex-hooks")
	codexSkillPluginDir = filepath.Join(repoRoot, "plugins", "herdarchy-codex-skill")
)

const claudeWaitCommand = `sh -c 'herdarchy mail hook wait; status=$?; if [ "$status" -eq 76 ]; then exit 2; fi; exit "$status"'`

func TestClaudeWaitCommandWakesOnRestartExit(t *testing.T) {
	tmp := t.TempDir()
	herdarchy := filepath.Join(tmp, "herdarchy")
	for childExit, want := range map[int]int{0: 0, 1: 1, 2: 2, 76: 2} {
		t.Run(strconv.Itoa(childExit), func(t *testing.T) {
			if err := os.WriteFile(herdarchy, []byte("#!/bin/sh\nexit "+strconv.Itoa(childExit)+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command("sh", "-c", claudeWaitCommand)
			cmd.Env = append(os.Environ(), "PATH="+tmp+":"+os.Getenv("PATH"))
			err := cmd.Run()
			if err == nil && want == 0 {
				return
			}
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != want {
				t.Fatalf("wrapper for child exit %d returned %v, want %d", childExit, err, want)
			}
		})
	}
}

// The plugin's hooks/hooks.json holds the 8 hook entries, each running a
// step of 'herdarchy mail hook' that the CLI has, and runs every step.
func TestPluginHooksRunTheMailHookSteps(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(pluginDir, "hooks", "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type        string `json:"type"`
				Command     string `json:"command"`
				AsyncRewake bool   `json:"asyncRewake"`
				Timeout     int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&file); err != nil {
		t.Fatalf("hooks/hooks.json: %v", err)
	}
	root := newRoot(Env{})
	hook, _, err := root.Find([]string{"mail", "hook"})
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, c := range hook.Commands() {
		steps = append(steps, c.Name())
	}
	var got []string
	used := map[string]bool{}
	for event, groups := range file.Hooks {
		for _, g := range groups {
			if event == "PreToolUse" {
				if g.Matcher != "Bash" {
					t.Errorf("%s: matcher %q, want %q", event, g.Matcher, "Bash")
				}
				for _, h := range g.Hooks {
					if h.Type != "command" || h.Command != "herdarchy gate bash --host claude" || h.AsyncRewake {
						t.Errorf("%s: unexpected hook %+v", event, h)
						continue
					}
					got = append(got, "PreToolUse gate-bash")
				}
				continue
			}
			if g.Matcher != "" {
				t.Errorf("%s: matcher %q, want none", event, g.Matcher)
			}
			for _, h := range g.Hooks {
				step, ok := strings.CutPrefix(h.Command, "herdarchy mail hook ")
				if h.Command == claudeWaitCommand {
					step, ok = "wait", true
				}
				if h.Type != "command" || !ok || !slices.Contains(steps, step) {
					t.Errorf("%s: %s hook %q is not a step of 'herdarchy mail hook' (%q)", event, h.Type, h.Command, steps)
					continue
				}
				if step == "wait" && h.Command != claudeWaitCommand {
					t.Errorf("%s: wait hook command %q does not map restart exit 76 to Claude wake exit 2", event, h.Command)
				}
				used[step] = true
				// wait runs until its own limit, 23 hours by default, which
				// must stay below the hook's timeout.
				if rewake := step == "wait"; h.AsyncRewake != rewake || rewake && h.Timeout != 86400 {
					t.Errorf("%s: %q has asyncRewake %v and timeout %d", event, h.Command, h.AsyncRewake, h.Timeout)
				}
				got = append(got, event+" "+step)
			}
		}
	}
	slices.Sort(got)
	want := []string{
		"Interrupt interrupt",
		"PreToolUse gate-bash",
		"SessionStart start", "SessionStart wait",
		"Stop stop", "Stop wait",
		"StopFailure stopfailure",
		"UserPromptSubmit prompt", "UserPromptSubmit wait",
	}
	if !slices.Equal(got, want) {
		t.Errorf("hook entries %q, want %q", got, want)
	}
	for _, step := range steps {
		if step == "model-request" {
			// model-request is a Codex-only PostModelRequest step, not a Claude Code hook.
			continue
		}
		if !used[step] {
			t.Errorf("no hook runs 'herdarchy mail hook %s'", step)
		}
	}
}

// The Codex hook plugin manifest, marketplace catalog, and
// hooks/codex-hooks.json must stay valid and wire all five --host codex steps.
func TestCodexPluginManifestAndHooks(t *testing.T) {
	// 1. Validate .codex-plugin/plugin.json and its referenced paths.
	manifestRaw, err := os.ReadFile(filepath.Join(codexHooksPluginDir, ".codex-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Name        string   `json:"name"`
		Version     string   `json:"version"`
		Description string   `json:"description"`
		Author      any      `json:"author"`
		Homepage    string   `json:"homepage"`
		Repository  string   `json:"repository"`
		License     string   `json:"license"`
		Keywords    []string `json:"keywords"`
		Skills      string   `json:"skills"`
		Hooks       string   `json:"hooks"`
		Interface   any      `json:"interface"`
	}
	dec := json.NewDecoder(strings.NewReader(string(manifestRaw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&manifest); err != nil {
		t.Fatalf(".codex-plugin/plugin.json: %v", err)
	}
	if manifest.Name != "herdarchy" {
		t.Errorf("manifest name = %q, want %q", manifest.Name, "herdarchy")
	}
	if manifest.Skills != "" || manifest.Hooks == "" {
		t.Fatalf("manifest skills (%q) must be empty and hooks (%q) must be non-empty", manifest.Skills, manifest.Hooks)
	}
	hooksPath := filepath.Join(codexHooksPluginDir, filepath.FromSlash(manifest.Hooks))

	// 2. Validate .agents/plugins/marketplace.json points at this plugin.
	mktRaw, err := os.ReadFile(filepath.Join(repoRoot, ".agents", "plugins", "marketplace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var marketplace struct {
		Name      string `json:"name"`
		Interface any    `json:"interface"`
		Plugins   []struct {
			Name     string `json:"name"`
			Category string `json:"category"`
			Source   struct {
				Source string `json:"source"`
				Path   string `json:"path"`
			} `json:"source"`
			Policy struct {
				Installation   string `json:"installation"`
				Authentication string `json:"authentication"`
			} `json:"policy"`
		} `json:"plugins"`
	}
	mktDec := json.NewDecoder(strings.NewReader(string(mktRaw)))
	mktDec.DisallowUnknownFields()
	if err := mktDec.Decode(&marketplace); err != nil {
		t.Fatalf(".agents/plugins/marketplace.json: %v", err)
	}
	if marketplace.Name != "herdarchy" || len(marketplace.Plugins) != 2 {
		t.Fatalf("unexpected marketplace header: name=%q plugins=%d", marketplace.Name, len(marketplace.Plugins))
	}
	wantPaths := map[string]string{
		"herdarchy":       "./plugins/herdarchy-codex-hooks",
		"herdarchy-skill": "./plugins/herdarchy-codex-skill",
	}
	for _, p := range marketplace.Plugins {
		wantPath, ok := wantPaths[p.Name]
		if !ok || p.Source.Source != "local" || p.Source.Path != wantPath {
			t.Errorf("unexpected marketplace plugin entry: %+v", p)
			continue
		}
		delete(wantPaths, p.Name)
	}
	if len(wantPaths) != 0 {
		t.Errorf("marketplace is missing plugin entries: %v", wantPaths)
	}

	// 3. Validate hooks/codex-hooks.json wires all 5 Codex hook steps.
	hooksRaw, err := os.ReadFile(hooksPath)
	if err != nil {
		t.Fatal(err)
	}
	var hooksFile struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	hooksDec := json.NewDecoder(strings.NewReader(string(hooksRaw)))
	hooksDec.DisallowUnknownFields()
	if err := hooksDec.Decode(&hooksFile); err != nil {
		t.Fatalf("%s: %v", hooksPath, err)
	}
	root := newRoot(Env{})
	hook, _, err := root.Find([]string{"mail", "hook"})
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, c := range hook.Commands() {
		steps = append(steps, c.Name())
	}
	var got []string
	for event, groups := range hooksFile.Hooks {
		for _, g := range groups {
			if event == "PreToolUse" {
				if g.Matcher != "Bash" {
					t.Errorf("%s: matcher %q, want %q", event, g.Matcher, "Bash")
				}
				for _, h := range g.Hooks {
					if h.Type != "command" || h.Command != "herdarchy gate bash --host codex" || h.Timeout <= 0 {
						t.Errorf("%s: unexpected hook %+v", event, h)
						continue
					}
					got = append(got, "PreToolUse gate-bash")
				}
				continue
			}
			if g.Matcher != "" {
				t.Errorf("%s: matcher %q, want none", event, g.Matcher)
			}
			for _, h := range g.Hooks {
				rest, ok := strings.CutPrefix(h.Command, "herdarchy mail hook ")
				step, hasHost := strings.CutSuffix(rest, " --host codex")
				if h.Type != "command" || !ok || !hasHost || !slices.Contains(steps, step) {
					t.Errorf("%s: %s hook %q must run 'herdarchy mail hook <step> --host codex' (%q)", event, h.Type, h.Command, steps)
					continue
				}
				if h.Timeout <= 0 {
					t.Errorf("%s: %q must set a positive timeout", event, h.Command)
				}
				got = append(got, event+" "+step)
			}
		}
	}
	slices.Sort(got)
	want := []string{
		"Interrupt interrupt",
		"PostModelRequest model-request",
		"PreToolUse gate-bash",
		"SessionStart start",
		"Stop stop",
		"UserPromptSubmit prompt",
	}
	if !slices.Equal(got, want) {
		t.Errorf("codex hook entries %q, want %q", got, want)
	}
}

// The Codex skill plugin has no hook declaration, keeping its contents outside
// Codex's per-hook trust fingerprint.
func TestCodexSkillPluginManifest(t *testing.T) {
	manifestRaw, err := os.ReadFile(filepath.Join(codexSkillPluginDir, ".codex-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Name   string `json:"name"`
		Skills string `json:"skills"`
		Hooks  string `json:"hooks"`
	}
	if err := json.Unmarshal(manifestRaw, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Name != "herdarchy-skill" || manifest.Skills != "./skills/" || manifest.Hooks != "" {
		t.Fatalf("unexpected hook-less skill manifest: %+v", manifest)
	}
	if _, err := os.Stat(filepath.Join(codexSkillPluginDir, "skills", "herdarchy", "SKILL.md")); err != nil {
		t.Fatalf("Codex skill is missing: %v", err)
	}
}

func TestCodexPluginAssetsMatchSharedPlugin(t *testing.T) {
	assets := []struct{ name, codexPath, sharedPath string }{
		{"Codex hooks", filepath.Join(codexHooksPluginDir, "hooks", "codex-hooks.json"), filepath.Join(pluginDir, "hooks", "codex-hooks.json")},
		{"Herdarchy skill", filepath.Join(codexSkillPluginDir, "skills", "herdarchy", "SKILL.md"), filepath.Join(pluginDir, "skills", "herdarchy", "SKILL.md")},
	}
	for _, asset := range assets {
		codexContent, err := os.ReadFile(asset.codexPath)
		if err != nil {
			t.Fatal(err)
		}
		sharedContent, err := os.ReadFile(asset.sharedPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(codexContent, sharedContent) {
			t.Errorf("%s in the Codex plugin differs from the shared plugin", asset.name)
		}
	}
}

// Codex hashes this entire plugin root for hook trust. Keep it to its manifest
// and hook configuration so unrelated plugin files cannot invalidate trust.
func TestCodexHooksPluginContainsOnlyAllowedFiles(t *testing.T) {
	want := map[string]bool{
		".codex-plugin/plugin.json": false,
		"hooks/codex-hooks.json":    false,
	}
	err := filepath.WalkDir(codexHooksPluginDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(codexHooksPluginDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !entry.Type().IsRegular() {
			t.Errorf("%s is not a regular file", rel)
		}
		if _, ok := want[rel]; !ok {
			t.Errorf("unexpected file in Codex hooks plugin: %s", rel)
		} else {
			want[rel] = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for rel, found := range want {
		if !found {
			t.Errorf("Codex hooks plugin is missing %s", rel)
		}
	}
}

// The Antigravity native plugin manifest (.antigravity-plugin/plugin.json) and
// the plugin's top-level hooks.json must stay valid and wire all three --host agy mail hook steps.
func TestAntigravityPluginManifestAndHooks(t *testing.T) {
	manifestRaw, err := os.ReadFile(filepath.Join(pluginDir, ".antigravity-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Description string `json:"description"`
		Author      any    `json:"author"`
		Homepage    string `json:"homepage"`
		Repository  any    `json:"repository"`
	}
	dec := json.NewDecoder(strings.NewReader(string(manifestRaw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&manifest); err != nil {
		t.Fatalf(".antigravity-plugin/plugin.json: %v", err)
	}
	if manifest.Name != "herdarchy" || manifest.Version == "" {
		t.Errorf("manifest name=%q version=%q, want name=\"herdarchy\" and non-empty version", manifest.Name, manifest.Version)
	}

	hooksRaw, err := os.ReadFile(filepath.Join(pluginDir, "hooks.json"))
	if err != nil {
		t.Fatal(err)
	}
	var hooksFile map[string]struct {
		PreToolUse []struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string `json:"type"`
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"PreToolUse"`
		SessionStart []struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		} `json:"SessionStart"`
		PreInvocation []struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		} `json:"PreInvocation"`
		Stop []struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		} `json:"Stop"`
	}
	hooksDec := json.NewDecoder(strings.NewReader(string(hooksRaw)))
	hooksDec.DisallowUnknownFields()
	if err := hooksDec.Decode(&hooksFile); err != nil {
		t.Fatalf("hooks.json: %v", err)
	}
	spec, ok := hooksFile["herdarchy-mail"]
	gateSpec, gateOK := hooksFile["herdarchy-gate"]
	if !ok || !gateOK || len(hooksFile) != 2 {
		t.Fatalf("hooks.json keys = %v, want herdarchy-mail and herdarchy-gate", hooksFile)
	}
	if len(gateSpec.PreToolUse) != 1 || gateSpec.PreToolUse[0].Matcher != "run_command" ||
		len(gateSpec.PreToolUse[0].Hooks) != 1 ||
		gateSpec.PreToolUse[0].Hooks[0].Type != "command" ||
		gateSpec.PreToolUse[0].Hooks[0].Command != "herdarchy gate bash --host agy" ||
		gateSpec.PreToolUse[0].Hooks[0].Timeout <= 0 {
		t.Fatalf("unexpected herdarchy-gate PreToolUse config: %+v", gateSpec.PreToolUse)
	}

	root := newRoot(Env{})
	hook, _, err := root.Find([]string{"mail", "hook"})
	if err != nil {
		t.Fatal(err)
	}
	var steps []string
	for _, c := range hook.Commands() {
		steps = append(steps, c.Name())
	}

	type agyHandler struct {
		event, typ, cmd string
		timeout         int
	}
	var handlers []agyHandler
	for _, h := range spec.SessionStart {
		handlers = append(handlers, agyHandler{"SessionStart", h.Type, h.Command, h.Timeout})
	}
	for _, h := range spec.PreInvocation {
		handlers = append(handlers, agyHandler{"PreInvocation", h.Type, h.Command, h.Timeout})
	}
	for _, h := range spec.Stop {
		handlers = append(handlers, agyHandler{"Stop", h.Type, h.Command, h.Timeout})
	}

	var got []string
	for _, h := range handlers {
		rest, ok := strings.CutPrefix(h.cmd, "herdarchy mail hook ")
		step, hasHost := strings.CutSuffix(rest, " --host agy")
		if h.typ != "command" || !ok || !hasHost || !slices.Contains(steps, step) {
			t.Errorf("%s: %s hook %q must run 'herdarchy mail hook <step> --host agy' (%q)", h.event, h.typ, h.cmd, steps)
			continue
		}
		if h.timeout <= 0 {
			t.Errorf("%s: %q must set a positive timeout", h.event, h.cmd)
		}
		got = append(got, h.event+" "+step)
	}
	slices.Sort(got)
	want := []string{
		"PreInvocation prompt",
		"SessionStart start",
		"Stop stop",
	}
	if !slices.Equal(got, want) {
		t.Errorf("agy hook entries %q, want %q", got, want)
	}
}

// The shared Claude Code and Antigravity plugin directory keeps its existing
// files; Codex hooks are installed from a separate, smaller root.
func TestSharedPluginDirContainsExpectedFiles(t *testing.T) {
	want := map[string]bool{
		".claude-plugin/plugin.json":      false,
		".codex-plugin/plugin.json":       false,
		".antigravity-plugin/plugin.json": false,
		"hooks/hooks.json":                false, // Claude Code
		"hooks/codex-hooks.json":          false, // Codex
		"hooks.json":                      false, // Antigravity
		"skills/herdarchy/SKILL.md":       false,
	}
	err := filepath.WalkDir(pluginDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(pluginDir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if !d.Type().IsRegular() {
			t.Errorf("%s is not a regular file", rel)
		}
		if _, ok := want[rel]; ok {
			want[rel] = true
		} else if !strings.HasPrefix(rel, "skills/") {
			t.Errorf("%s does not belong in the plugin", rel)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for rel, found := range want {
		if !found {
			t.Errorf("the plugin has no %s", rel)
		}
	}
}

// The Claude Code marketplace lists the plugin directory, and the repository
// root holds no plugin files of its own, so each file has one copy.
func TestClaudeMarketplaceListsThePluginDir(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repoRoot, ".claude-plugin", "marketplace.json"))
	if err != nil {
		t.Fatal(err)
	}
	var marketplace struct {
		Name    string `json:"name"`
		Owner   any    `json:"owner"`
		Plugins []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Source      string `json:"source"`
		} `json:"plugins"`
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&marketplace); err != nil {
		t.Fatalf(".claude-plugin/marketplace.json: %v", err)
	}
	if marketplace.Name != "herdarchy" || len(marketplace.Plugins) != 1 ||
		marketplace.Plugins[0].Name != "herdarchy" || marketplace.Plugins[0].Source != "./plugins/herdarchy" {
		t.Errorf("unexpected marketplace: %+v", marketplace)
	}
	for _, rel := range []string{".claude-plugin/plugin.json", ".codex-plugin", ".antigravity-plugin", "hooks", "hooks.json", "skills"} {
		if _, err := os.Lstat(filepath.Join(repoRoot, filepath.FromSlash(rel))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s is outside plugins/herdarchy: %v", rel, err)
		}
	}
}
