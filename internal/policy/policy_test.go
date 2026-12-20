package policy

import (
	"strings"
	"testing"
)

var engines = map[string]string{
	"gpt-6-luna":      "luna",
	"gpt-6.2-sol":     "sol",
	"gemini-4-neon-*": "neon",
	"opus":            "opus",
}

func TestNames(t *testing.T) {
	cases := []struct {
		name, want, err string
		build           func() (string, error)
	}{
		{"lead", "lead-dotfiles", "", func() (string, error) { return LeadName("dotfiles") }},
		{"lead at limit", "lead-" + strings.Repeat("a", 27), "", func() (string, error) { return LeadName(strings.Repeat("a", 27)) }},
		{"lead too long", "", "33 characters; the limit is 32", func() (string, error) { return LeadName(strings.Repeat("a", 28)) }},
		{"lead bad grammar", "", "does not match", func() (string, error) { return LeadName("Dot.files") }},
		{"lead no project", "", "project must not be empty", func() (string, error) { return LeadName("") }},
		{"worker", "worker-luna-fix-ci", "", func() (string, error) { return WorkerName("luna", "fix-ci", engines) }},
		{"worker at limit", "worker-neon-" + strings.Repeat("t", 20), "", func() (string, error) { return WorkerName("neon", strings.Repeat("t", 20), engines) }},
		{"worker underscore", "worker-opus-fix_ci", "", func() (string, error) { return WorkerName("opus", "fix_ci", engines) }},
		{"worker too long", "", "33 characters; the limit is 32", func() (string, error) { return WorkerName("neon", strings.Repeat("t", 21), engines) }},
		{"worker bad grammar", "", "does not match", func() (string, error) { return WorkerName("sol", "Fix.CI", engines) }},
		{"worker unknown engine", "", `engine "haiku" is not in [naming.engines]; known: luna, neon, opus, sol`, func() (string, error) { return WorkerName("haiku", "task", engines) }},
		{"worker no engines", "", "is not in [naming.engines]", func() (string, error) { return WorkerName("opus", "task", nil) }},
		{"worker no task", "", "task must not be empty", func() (string, error) { return WorkerName("sol", "", engines) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.build()
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("got %q, err %v; want error containing %q", got, err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestEngine(t *testing.T) {
	cases := []struct{ model, want, err string }{
		{"gpt-6-luna", "luna", ""},
		{"gpt-6.2-sol", "sol", ""},
		{"gemini-4-neon-low", "neon", ""},
		{"opus", "opus", ""},
		{"claude-opus-5-5", "", "matches no pattern in [naming.engines]: pass --engine"},
		{"", "", "matches no pattern"},
	}
	for _, tc := range cases {
		got, err := Engine(tc.model, engines)
		if tc.err != "" {
			if err == nil || !strings.Contains(err.Error(), tc.err) {
				t.Errorf("Engine(%q) = %q, %v; want error containing %q", tc.model, got, err, tc.err)
			}
		} else if err != nil || got != tc.want {
			t.Errorf("Engine(%q) = %q, %v; want %q", tc.model, got, err, tc.want)
		}
	}
	clash := map[string]string{"gpt-*": "luna", "gpt-6*": "sol"}
	if _, err := Engine("gpt-6", clash); err == nil || !strings.Contains(err.Error(), "matches patterns for engines") {
		t.Errorf("Engine with clashing patterns: err = %v", err)
	}
}

func TestProject(t *testing.T) {
	cases := []struct{ name, override, origin, dir, want, err string }{
		{"https .git", "", "https://github.com/example/dotfiles.git", "/src/checkout", "dotfiles", ""},
		{"https no suffix", "", "https://github.com/example/dotfiles-private", "/src/checkout-2", "dotfiles-private", ""},
		{"scp .git", "", "git@github.com:example/dotfiles.git", "", "dotfiles", ""},
		{"scp no suffix", "", "git@github.com:example/dotfiles-private", "", "dotfiles-private", ""},
		{"scp no owner", "", "host:dotfiles.git", "", "dotfiles", ""},
		{"ssh trailing slash", "", "ssh://git@github.com/example/Dot.Files.git/", "", "dot-files", ""},
		{"no origin", "", "", "/srv/example", "example", ""},
		{"no origin cleans dir", "", "", "/srv/My_Proj/", "my-proj", ""},
		{"cut to 27", "", "https://github.com/example/" + strings.Repeat("x", 40), "", strings.Repeat("x", 27), ""},
		{"override wins", "example-repo-2", "https://github.com/example/example-repo", "/x", "example-repo-2", ""},
		{"override at 27", strings.Repeat("a", 27), "", "", strings.Repeat("a", 27), ""},
		{"bad override", "Ex.Ample", "", "/srv/example", "", "must be 1 to 27 characters of [a-z0-9-]"},
		{"long override", strings.Repeat("a", 28), "", "", "", "must be 1 to 27"},
		{"nothing", "", "", "", "", "pass --project"},
		{"root dir", "", "", "/", "", "pass --project"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Project(tc.override, tc.origin, tc.dir)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("got %q, err %v; want error containing %q", got, err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestPlace(t *testing.T) {
	cases := []struct {
		name           string
		tier           string
		implementation bool
		want           Placement
		err            string
	}{
		{"lead", TierLead, false, Placement{WorkspacePrimary, TabFirstAlone, CWDLeadDir, "/state/herdarchy/leads/dotfiles"}, ""},
		{"implementation worker", TierWorker, true, Placement{WorkspaceLinkedWorktree, TabFirstAlone, CWDWorktree, ""}, ""},
		{"research worker", TierWorker, false, Placement{WorkspaceParent, TabNew, CWDParent, ""}, ""},
		{"meta", TierMeta, false, Placement{}, `no placement for tier "meta"`},
		{"unknown", "boss", false, Placement{}, `no placement for tier "boss"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Place(tc.tier, tc.implementation, "/state/herdarchy", "dotfiles")
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("got %+v, err %v; want error containing %q", got, err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	for _, project := range []string{"", "../..", "Dot.Files"} {
		if _, err := Place(TierLead, false, "/state/herdarchy", project); err == nil {
			t.Errorf("lead with project %q: want error", project)
		}
	}
	if _, err := Place(TierLead, false, "relative", "dotfiles"); err == nil {
		t.Error("lead with a relative state directory: want error")
	}
}
