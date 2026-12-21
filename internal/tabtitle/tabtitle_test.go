package tabtitle

import (
	"strings"
	"testing"
)

func TestIsGenericTabLabel(t *testing.T) {
	t.Parallel()
	cases := map[string]bool{
		"":             true,
		"   ":          true,
		"1":            true,
		"42":           true,
		"Tab 1":        true,
		"tab-2":        true,
		"-zsh":         true,
		"bash":         true,
		"fish":         true,
		"terminal":     true,
		"Claude Code":  true,
		"codex":        true,
		"agy":          true,
		"作業":           true,
		"release-prep": false,
		"🤖 Meta":       false,
		"1-custom":     false,
		"zsh-config":   false,
	}
	for in, want := range cases {
		if got := IsGenericTabLabel(in); got != want {
			t.Errorf("IsGenericTabLabel(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestCleanTextAndUsefulTerminalTitle(t *testing.T) {
	t.Parallel()
	if got := CleanText("\x1b[32m🤖 🚧  Fix\tbuild\n\x1b[0m"); got != "Fix build" {
		t.Fatalf("CleanText = %q, want %q", got, "Fix build")
	}
	if got := CleanText(strings.Repeat("あ", 40)); len([]rune(got)) != MaxTitleRunes {
		t.Fatalf("CleanText rune len = %d, want %d", len([]rune(got)), MaxTitleRunes)
	}
	for _, skip := range []string{
		"",
		"zsh",
		"codex",
		"/usr/local/bin/tool",
		"/tmp/work/",
		"~/work/project",
		"./scripts/run.sh",
		"../parent",
		"alice@box:~/repo",
		"runner --model demo",
	} {
		if got := UsefulTerminalTitle(skip); got != "" {
			t.Errorf("UsefulTerminalTitle(%q) = %q, want empty", skip, got)
		}
	}
	if got := UsefulTerminalTitle("Inspect cache miss"); got != "Inspect cache miss" {
		t.Fatalf("UsefulTerminalTitle valid = %q", got)
	}
	if got := UsefulTerminalTitle("/review PR #10"); got != "/review PR #10" {
		t.Fatalf("UsefulTerminalTitle slash command = %q, want %q", got, "/review PR #10")
	}
}

func TestFirstNonEmptyLineAndResolveTitle(t *testing.T) {
	t.Parallel()
	for _, nudge := range []string{
		"Herdarchy: new mail is waiting",
		"📥 Herdarchy: new mail is waiting",
		"Herdarchy mail: 1 message(s)",
	} {
		if got := FirstNonEmptyLine("\n  " + nudge + "\nnext line"); got != "" {
			t.Errorf("FirstNonEmptyLine(%q) = %q, want empty", nudge, got)
		}
	}
	if got := FirstNonEmptyLine("\n  Fix flaky test  \nmore"); got != "Fix flaky test" {
		t.Fatalf("FirstNonEmptyLine = %q", got)
	}
	if got := ResolveTitle("lead-app: Ship v1", "Other", "Cached", "UserPromptSubmit", "Prompt", "/tmp/proj"); got != "lead-app: Ship v1" {
		t.Fatalf("roleTitle priority failed: %q", got)
	}
	if got := ResolveTitle("", "/usr/bin/app", "Cached task", "UserPromptSubmit", "Prompt", "/tmp/proj"); got != "Cached task" {
		t.Fatalf("cached title fallback failed: %q", got)
	}
	if got := ResolveTitle("", "", "", "UserPromptSubmit", "Add tests", "/tmp/proj"); got != "Add tests" {
		t.Fatalf("prompt fallback failed: %q", got)
	}
	if got := ResolveTitle("", "", "", "Stop", "Ignored", "/tmp/proj"); got != "proj" {
		t.Fatalf("cwd fallback failed: %q", got)
	}
	if got := ResolveTitle("", "", "", "Stop", "", "/"); got != FallbackTitle {
		t.Fatalf("default fallback failed: %q", got)
	}
}

func TestFormatLabelCanReplaceAndLifecycle(t *testing.T) {
	t.Parallel()
	if got := FormatLabel("UserPromptSubmit", "working", "Plan release", "meta"); got != "🤖 🚧 Plan release" {
		t.Fatalf("meta working = %q", got)
	}
	if got := FormatLabel("Stop", "idle", "Plan release", "lead"); got != "🤖 ✅ Plan release" {
		t.Fatalf("lead stop = %q", got)
	}
	if got := FormatLabel("PostToolUse", "blocked", "Plan release", "worker"); got != "⛔ "+BlockedTitle {
		t.Fatalf("worker blocked = %q", got)
	}
	if got := FormatLabel("PostToolUse", "working", "Plan release", ""); got != "🚧 Plan release" {
		t.Fatalf("untracked working = %q", got)
	}

	if CanReplace("manual-name", "🚧 Old", "worker-a", "worker") {
		t.Fatal("manual rename after previous label must be protected")
	}
	if !CanReplace("🚧 Old", "🚧 Old", "worker-a", "worker") {
		t.Fatal("matching previous label must be replaceable")
	}
	if !CanReplace("🤖 Meta", "", "meta", "meta") {
		t.Fatal("meta role should be allowed to replace default 🤖 Meta")
	}
	if CanReplace("🤖 Custom", "", "lead-a", "lead") {
		t.Fatal("manual 🤖 Custom label must be protected")
	}
	if CanReplace("release-prep", "", "worker-a", "worker") {
		t.Fatal("manual human label must be protected")
	}
	if !CanReplace("zsh", "", "worker-a", "worker") {
		t.Fatal("generic label should be replaceable")
	}

	if got := LifecycleLabel("blocked", "🤖 🚧 Review PR", "Review PR"); got != "🤖 ⛔ "+BlockedTitle {
		t.Fatalf("lifecycle blocked = %q", got)
	}
	if got := LifecycleLabel("working", "🤖 ⛔ "+BlockedTitle, "Review PR"); got != "🤖 🚧 Review PR" {
		t.Fatalf("lifecycle resume = %q", got)
	}
	if got := LifecycleLabel("done", "🚧 Review PR", "Review PR"); got != "" {
		t.Fatalf("lifecycle done should return empty, got %q", got)
	}
}
