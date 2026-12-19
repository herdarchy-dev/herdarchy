package lint

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCheckTextAllRules(t *testing.T) {
	dir := t.TempDir()
	existingFile := filepath.Join(dir, "ok.md")
	if err := os.WriteFile(existingFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	denyFile := filepath.Join(dir, "deny.txt")
	if err := os.WriteFile(denyFile, []byte("# comment\nsecret-codename\nre:INTERNAL-[0-9]+\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Run("clean text passes", func(t *testing.T) {
		txt := "# Title\n\nSee [doc](./ok.md) for details.\n\n| A | B |\n|---|---|\n| 1 | 2 |\n\n```text\nw1:p2 inside code fence is ignored\n```\n"
		if got := CheckText(txt, Options{BaseDir: dir, DenylistFile: denyFile, CheckHardWrap: true}); len(got) != 0 {
			t.Fatalf("expected 0 findings, got %+v", got)
		}
	})

	t.Run("broken table, unresolved link, pane id, hard wrap, denylist", func(t *testing.T) {
		txt := "| A | B |\n| 1 | 2 | 3 |\n\nSee [broken](./missing.md) and pane w1:p4.\n\nThis paragraph was accidentally wrapped mid sentence right\nhere without a period.\n\nMentions Secret-Codename and INTERNAL-999.\n"
		got := CheckText(txt, Options{BaseDir: dir, DenylistFile: denyFile, CheckHardWrap: true})
		rules := map[string]int{}
		for _, f := range got {
			rules[f.Rule]++
		}
		for _, want := range []string{"broken_table", "unresolved_link", "internal_id", "hard_line_break", "denylist_match"} {
			if rules[want] == 0 {
				t.Fatalf("expected rule %q in findings %+v", want, got)
			}
		}
	})

	t.Run("unreadable denylist fails closed", func(t *testing.T) {
		got := CheckText("hello world", Options{DenylistFile: filepath.Join(dir, "does-not-exist.txt")})
		if len(got) != 1 || got[0].Rule != "denylist_error" {
			t.Fatalf("expected denylist_error fail-closed, got %+v", got)
		}
	})

	t.Run("empty re: pattern in denylist fails closed", func(t *testing.T) {
		badDeny := filepath.Join(dir, "bad-deny.txt")
		if err := os.WriteFile(badDeny, []byte("re:\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := CheckText("clean text", Options{DenylistFile: badDeny})
		if len(got) != 1 || got[0].Rule != "denylist_error" {
			t.Fatalf("expected denylist_error for empty re:, got %+v", got)
		}
	})

	t.Run("fence matching and table pipes in code/escapes", func(t *testing.T) {
		// Inline triple backticks must not open a fence; nested ``` inside ```` must not close early;
		// escaped \| and inline `a|b` pipes and 1-dash GFM separators must not trigger broken_table.
		txt := "```inline```\n\n| Kind | Desc |\n|-|--|\n| `claude|codex|agy` | a \\| b |\n\n````markdown\n```\nw1:p9 ignored inside 4-backtick fence\n```\n````\n\nLeaked pane w2:p3 after fence.\n"
		got := CheckText(txt, Options{BaseDir: dir})
		if len(got) != 1 || got[0].Rule != "internal_id" {
			t.Fatalf("expected exactly 1 internal_id finding after 4-backtick fence, got %+v", got)
		}
	})
}
