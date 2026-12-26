package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestLeadRepoGuidanceIndexesInstructionsAndDeduplicatesSkills(t *testing.T) {
	h := newMailHarness(t)
	repoRoot := t.TempDir()
	writeRepoGuidanceFile(t, filepath.Join(repoRoot, "AGENTS.md"), "instruction body sentinel")
	writeRepoGuidanceFile(t, filepath.Join(repoRoot, "CLAUDE.md"), "claude body sentinel")
	writeRepoGuidanceFile(t, filepath.Join(repoRoot, "GEMINI.md"), "gemini body sentinel")

	agentSkill := filepath.Join(repoRoot, ".agents", "skills", "synthetic-tool", "SKILL.md")
	writeRepoGuidanceFile(t, agentSkill, "---\nname: \" Build   Tool \"\ndescription: \"A synthetic tool #7 for\n  tasks\"\n---\nskill body sentinel")
	writeRepoGuidanceFile(t, filepath.Join(repoRoot, ".claude", "skills", "duplicate-name", "SKILL.md"), "---\nname: build tool\ndescription: shadow description\n---\nshadow body sentinel")
	fallbackSkill := filepath.Join(repoRoot, ".claude", "skills", "fallback-name", "SKILL.md")
	writeRepoGuidanceFile(t, fallbackSkill, "---\ndescription: A second synthetic\n  skill.\n---\nskill body sentinel")
	linkedSkill := filepath.Join(repoRoot, ".claude", "skills", "same-file", "SKILL.md")
	if err := os.MkdirAll(filepath.Dir(linkedSkill), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(agentSkill, linkedSkill); err != nil {
		t.Fatal(err)
	}
	registerRepoGuidanceRole(t, h, "lead", store.TierLead, repoRoot)

	got := repoGuidanceForRole(t, h, "lead")
	for _, want := range []string{
		"- AGENTS.md", "- CLAUDE.md", "- GEMINI.md",
		"- Build Tool: A synthetic tool #7 for tasks (.agents/skills/synthetic-tool/SKILL.md)",
		"- fallback-name: A second synthetic skill. (.claude/skills/fallback-name/SKILL.md)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("guidance %q does not contain %q", got, want)
		}
	}
	if strings.Contains(got, "shadow description") || strings.Contains(got, "same-file") {
		t.Errorf("duplicate skill entries were not resolved in favor of .agents/skills: %q", got)
	}
	if strings.Contains(got, "body sentinel") {
		t.Errorf("guidance included file bodies: %q", got)
	}
}

func TestParseSkillFrontmatterMultilineDescriptions(t *testing.T) {
	for _, tc := range []struct{ field, want string }{
		{"description:\n  Use when\n  building", "Use when building"},
		{"description: Use when\n  building", "Use when building"},
		{"description: >-\n  Use when\n  building", "Use when building"},
		{`description: "Review sample #7 changes"`, "Review sample #7 changes"},
		{`description: '"Build" tool for tasks'`, `"Build" tool for tasks`},
		{"description: \"Review sample #7\n  changes\"", "Review sample #7 changes"},
	} {
		_, got := parseSkillFrontmatter([]byte("---\n" + tc.field + "\n---\nbody"))
		if got != tc.want {
			t.Errorf("description %q = %q, want %q", tc.field, got, tc.want)
		}
	}
}

func TestLeadRepoGuidanceReturnsEmptyWhenUnavailable(t *testing.T) {
	cases := []struct {
		name, role, tier, repoRoot string
		policy, fifo               bool
	}{
		{"unknown role", "missing", "", "", false, false},
		{"non-lead", "repo-worker", store.TierWorker, t.TempDir(), true, false},
		{"empty repo root", "lead", store.TierLead, "", false, false},
		{"nonexistent repo root", "lead", store.TierLead, filepath.Join(t.TempDir(), "missing"), false, false},
		{"repo without guidance", "lead", store.TierLead, t.TempDir(), false, false},
		{"FIFO instruction file", "lead", store.TierLead, t.TempDir(), false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newMailHarness(t)
			if tc.fifo && exec.Command("mkfifo", filepath.Join(tc.repoRoot, "AGENTS.md")).Run() != nil {
				t.Skip("mkfifo is unavailable")
			} else if tc.policy {
				writeRepoGuidanceFile(t, filepath.Join(tc.repoRoot, "AGENTS.md"), "synthetic body")
			}
			if tc.tier != "" {
				registerRepoGuidanceRole(t, h, tc.role, tc.tier, tc.repoRoot)
			}
			if got := repoGuidanceForRole(t, h, tc.role); got != "" {
				t.Fatalf("guidance = %q, want empty", got)
			}
		})
	}
}

func TestLeadRepoGuidanceSanitizesAndCapsOutput(t *testing.T) {
	h := newMailHarness(t)
	repoRoot := t.TempDir()
	writeRepoGuidanceFile(t, filepath.Join(repoRoot, ".agents", "skills", "a-huge", "SKILL.md"), "---\nname: huge description\ndescription: \""+strings.Repeat("界", 200)+"\"\n---\nbody")
	writeRepoGuidanceFile(t, filepath.Join(repoRoot, ".agents", "skills", "b-control", "SKILL.md"), "---\nname: control\x02 name\ndescription: before\x01  after\n---\nbody")
	for i := 0; i < 12; i++ {
		name := "many-" + string(rune('a'+i))
		writeRepoGuidanceFile(t, filepath.Join(repoRoot, ".agents", "skills", name, "SKILL.md"), "---\nname: "+name+"\ndescription: "+strings.Repeat("x", 160)+"\n---\nbody")
	}
	registerRepoGuidanceRole(t, h, "lead", store.TierLead, repoRoot)

	got := repoGuidanceForRole(t, h, "lead")
	if len(got) > maxRepoGuidanceSize {
		t.Fatalf("guidance has %d bytes, cap is %d", len(got), maxRepoGuidanceSize)
	}
	if !strings.Contains(got, strings.Repeat("界", maxSkillDescriptionRunes-1)+"…") {
		t.Errorf("long description was not truncated cleanly: %q", got)
	}
	if !strings.Contains(got, "control name: before after") {
		t.Errorf("control characters or whitespace were not normalized: %q", got)
	}
	if strings.ContainsAny(got, "\x01\x02") {
		t.Errorf("guidance contains control characters: %q", got)
	}
	if !strings.Contains(got, "... (remaining guidance omitted)") {
		t.Errorf("oversized index lacks its truncation suffix: %q", got)
	}
}

func TestLeadRepoGuidanceAppearsAtSessionStartAndCompaction(t *testing.T) {
	h := newMailHarness(t)
	repoRoot := t.TempDir()
	writeRepoGuidanceFile(t, filepath.Join(repoRoot, "AGENTS.md"), "synthetic instruction body")
	registerRepoGuidanceRole(t, h, "lead", store.TierLead, repoRoot)

	start := h.start(leadPane)
	if start.code != ExitOK || start.stderr != "" || !strings.Contains(start.stdout, "Repository guidance for repo_root") || !strings.Contains(start.stdout, "main checkout as read-only") || !strings.Contains(start.stdout, genericRoleBrief) {
		t.Fatalf("session start: %+v, want generic brief and Lead repository guidance", start)
	}
	h.prompt(leadPane)
	compactInput := h.turnInput(leadPane, "session-start", map[string]any{"source": "compact"})
	compact := h.hook(leadPane, "start", compactInput)
	if compact.code != ExitOK || compact.stderr != "" || !strings.Contains(compact.stdout, "Repository guidance for repo_root") {
		t.Fatalf("compaction: %+v, want Lead repository guidance", compact)
	}
}

func registerRepoGuidanceRole(t *testing.T, h *harness, role, tier, repoRoot string) {
	t.Helper()
	h.closeRoles("lead", "w1")
	err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{Role: role, ParentRole: store.Meta, Tier: tier, Machine: "local", PaneID: leadPane, TabID: "w1:t3", AgentKind: "claude", RepoRoot: repoRoot})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func repoGuidanceForRole(t *testing.T, h *harness, role string) string {
	t.Helper()
	var got string
	if err := store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
		got = leadRepoGuidance(s, role)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return got
}

func writeRepoGuidanceFile(t *testing.T, path, contents string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}
