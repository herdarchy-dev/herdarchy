package cli

import (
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

// Each host has a symmetric hook-only plugin directory under plugins/, while
// the shared orchestration skill lives at skills/herdarchy/SKILL.md.
var (
	repoRoot        = filepath.Join("..", "..")
	claudePluginDir = filepath.Join(repoRoot, "plugins", "claude")
	codexPluginDir  = filepath.Join(repoRoot, "plugins", "codex")
	agyPluginDir    = filepath.Join(repoRoot, "plugins", "antigravity")
	rootSkillFile   = filepath.Join(repoRoot, "skills", "herdarchy", "SKILL.md")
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

// The Claude Code plugin manifest declares ./hooks.json, and hooks.json holds
// the 9 hook entries running each Claude Code mail hook step and gate bash.
func TestPluginHooksRunTheMailHookSteps(t *testing.T) {
	manifestRaw, err := os.ReadFile(filepath.Join(claudePluginDir, ".claude-plugin", "plugin.json"))
	if err != nil {
		t.Fatal(err)
	}
	var manifest struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Hooks       string `json:"hooks"`
	}
	mdec := json.NewDecoder(strings.NewReader(string(manifestRaw)))
	mdec.DisallowUnknownFields()
	if err := mdec.Decode(&manifest); err != nil {
		t.Fatalf(".claude-plugin/plugin.json: %v", err)
	}
	if manifest.Name != "herdarchy" || manifest.Hooks != "./hooks.json" {
		t.Fatalf("claude manifest = %+v, want name=herdarchy hooks=./hooks.json", manifest)
	}
	data, err := os.ReadFile(filepath.Join(claudePluginDir, filepath.FromSlash(manifest.Hooks)))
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
		t.Fatalf("plugins/claude/hooks.json: %v", err)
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
			if len(g.Hooks) == 1 && g.Hooks[0].Command == tabTitleCommand {
				continue // TestQuestionToolHooksAreSymmetric checks these.
			}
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

// The Codex plugin manifest, marketplace catalog, and hooks.json
// must stay valid, omit bundled skills, and wire all Codex hook steps.
func TestCodexPluginManifestAndHooks(t *testing.T) {
	// 1. Validate .codex-plugin/plugin.json and its referenced hooks path.
	manifestRaw, err := os.ReadFile(filepath.Join(codexPluginDir, ".codex-plugin", "plugin.json"))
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
	if manifest.Hooks != "./hooks.json" {
		t.Fatalf("manifest hooks = %q, want %q", manifest.Hooks, "./hooks.json")
	}
	hooksPath := filepath.Join(codexPluginDir, filepath.FromSlash(manifest.Hooks))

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
	if marketplace.Name != "herdarchy" || len(marketplace.Plugins) != 1 {
		t.Fatalf("unexpected marketplace header: name=%q plugins=%d", marketplace.Name, len(marketplace.Plugins))
	}
	p := marketplace.Plugins[0]
	if p.Name != "herdarchy" || p.Source.Source != "local" || p.Source.Path != "./plugins/codex" {
		t.Errorf("unexpected marketplace plugin entry: %+v", p)
	}

	// 3. Validate plugins/codex/hooks.json wires all Codex hook steps.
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
			if len(g.Hooks) == 1 && g.Hooks[0].Command == tabTitleCommand {
				continue // TestQuestionToolHooksAreSymmetric checks these.
			}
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

// The Antigravity native plugin manifest (.antigravity-plugin/plugin.json) and
// the plugin's top-level hooks.json must stay valid and wire all three --host agy mail hook steps.
func TestAntigravityPluginManifestAndHooks(t *testing.T) {
	manifestRaw, err := os.ReadFile(filepath.Join(agyPluginDir, ".antigravity-plugin", "plugin.json"))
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

	hooksRaw, err := os.ReadFile(filepath.Join(agyPluginDir, "hooks.json"))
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
		PostToolUse  json.RawMessage `json:"PostToolUse"`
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
	if !ok || !gateOK || len(hooksFile) != 3 {
		t.Fatalf("hooks.json keys = %v, want herdarchy-mail, herdarchy-gate, and herdarchy-tab-title", hooksFile)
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

const tabTitleCommand = "herdarchy role tab-title"

// Every host runs role tab-title before and after its own question tool.
func TestQuestionToolHooksAreSymmetric(t *testing.T) {
	type group struct {
		Matcher string `json:"matcher"`
		Hooks   []struct {
			Type    string `json:"type"`
			Command string `json:"command"`
			Timeout int    `json:"timeout"`
		} `json:"hooks"`
	}
	for _, tc := range []struct{ dir, key, tool string }{
		{claudePluginDir, "hooks", "AskUserQuestion"},
		{codexPluginDir, "hooks", "request_user_input"},
		{agyPluginDir, "herdarchy-tab-title", "ask_question"},
	} {
		raw, err := os.ReadFile(filepath.Join(tc.dir, "hooks.json"))
		if err != nil {
			t.Fatal(err)
		}
		var file map[string]map[string]json.RawMessage
		if err := json.Unmarshal(raw, &file); err != nil {
			t.Fatal(err)
		}
		if !isQuestionTool(tc.tool) {
			t.Errorf("%s: %q is not a question tool", tc.dir, tc.tool)
		}
		for _, event := range []string{"PreToolUse", "PostToolUse"} {
			var groups []group
			if err := json.Unmarshal(file[tc.key][event], &groups); err != nil {
				t.Fatalf("%s %s: %v", tc.dir, event, err)
			}
			found := 0
			for _, g := range groups {
				for _, h := range g.Hooks {
					if h.Command == tabTitleCommand && h.Type == "command" && h.Timeout > 0 && g.Matcher == tc.tool {
						found++
					}
				}
			}
			if found != 1 {
				t.Errorf("%s %s: %d question hooks for %q, want 1", tc.dir, event, found, tc.tool)
			}
		}
	}
}

// Each host plugin directory holds only its manifest and root hooks.json as
// regular files; the shared skill lives outside plugins/ so skill edits do
// not invalidate Codex plugin hook approval fingerprints.
func TestPluginDirHoldsOnlyThePlugin(t *testing.T) {
	dirs := map[string][]string{
		claudePluginDir: {".claude-plugin/plugin.json", "hooks.json"},
		codexPluginDir:  {".codex-plugin/plugin.json", "hooks.json"},
		agyPluginDir:    {".antigravity-plugin/plugin.json", "hooks.json"},
	}
	for dir, files := range dirs {
		want := make(map[string]bool, len(files))
		for _, f := range files {
			want[f] = false
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if !d.Type().IsRegular() {
				t.Errorf("%s/%s is not a regular file", dir, rel)
			}
			if _, ok := want[rel]; ok {
				want[rel] = true
			} else {
				t.Errorf("%s/%s does not belong in the hook-only plugin", dir, rel)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		for rel, found := range want {
			if !found {
				t.Errorf("%s has no %s", dir, rel)
			}
		}
	}
	info, err := os.Lstat(rootSkillFile)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("%s must exist as a regular file: info=%v err=%v", rootSkillFile, info, err)
	}
}

// The Claude Code marketplace lists ./plugins/claude, and neither the repo
// root nor the legacy plugins/herdarchy directory holds plugin manifests.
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
		marketplace.Plugins[0].Name != "herdarchy" || marketplace.Plugins[0].Source != "./plugins/claude" {
		t.Errorf("unexpected marketplace: %+v", marketplace)
	}
	for _, rel := range []string{".claude-plugin/plugin.json", ".codex-plugin", ".antigravity-plugin", "hooks", "hooks.json", "plugins/herdarchy"} {
		if _, err := os.Lstat(filepath.Join(repoRoot, filepath.FromSlash(rel))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s must not exist: %v", rel, err)
		}
	}
}
