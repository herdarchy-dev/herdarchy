package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The plugin's hooks/hooks.json holds the 8 hook entries, each running a
// step of 'herdarchy mail hook' that the CLI has, and runs every step.
func TestPluginHooksRunTheMailHookSteps(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "hooks", "hooks.json"))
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
			if g.Matcher != "" {
				t.Errorf("%s: matcher %q, want none", event, g.Matcher)
			}
			for _, h := range g.Hooks {
				step, ok := strings.CutPrefix(h.Command, "herdarchy mail hook ")
				if h.Type != "command" || !ok || !slices.Contains(steps, step) {
					t.Errorf("%s: %s hook %q is not a step of 'herdarchy mail hook' (%q)", event, h.Type, h.Command, steps)
					continue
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

// The Codex plugin manifest, marketplace catalog, and hooks/codex-hooks.json
// must stay valid and wire all five --host codex mail hook steps.
func TestCodexPluginManifestAndHooks(t *testing.T) {
	rootDir := filepath.Join("..", "..")

	// 1. Validate .codex-plugin/plugin.json and its referenced paths.
	manifestRaw, err := os.ReadFile(filepath.Join(rootDir, ".codex-plugin", "plugin.json"))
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
	if manifest.Skills == "" || manifest.Hooks == "" {
		t.Fatalf("manifest skills (%q) and hooks (%q) must be non-empty", manifest.Skills, manifest.Hooks)
	}
	skillsPath := filepath.Join(rootDir, filepath.FromSlash(manifest.Skills))
	if info, err := os.Stat(skillsPath); err != nil || !info.IsDir() {
		t.Fatalf("manifest skills path %q is not a directory: err=%v", skillsPath, err)
	}
	hooksPath := filepath.Join(rootDir, filepath.FromSlash(manifest.Hooks))

	// 2. Validate .agents/plugins/marketplace.json points at this plugin.
	mktRaw, err := os.ReadFile(filepath.Join(rootDir, ".agents", "plugins", "marketplace.json"))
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
	if p.Name != "herdarchy" || p.Source.Source != "local" || p.Source.Path != "./" {
		t.Errorf("unexpected marketplace plugin entry: %+v", p)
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
		"SessionStart start",
		"Stop stop",
		"UserPromptSubmit prompt",
	}
	if !slices.Equal(got, want) {
		t.Errorf("codex hook entries %q, want %q", got, want)
	}
}
