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
