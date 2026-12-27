package tabtitle

import (
	"strings"
	"testing"
)

func TestCleanText(t *testing.T) {
	t.Parallel()
	if got := CleanText("\x1b[32m💬 🚨 🤖 🚧  Fix\tbuild\n\x1b[0m"); got != "Fix build" {
		t.Fatalf("CleanText = %q, want %q", got, "Fix build")
	}
	if got := CleanText(strings.Repeat("あ", 40)); len([]rune(got)) != MaxTitleRunes {
		t.Fatalf("CleanText rune len = %d, want %d", len([]rune(got)), MaxTitleRunes)
	}
}

func TestCleanTextTruncatesWithoutDanglingFragments(t *testing.T) {
	t.Parallel()
	balanced := strings.Repeat("a", 23) + " `ok`" + strings.Repeat("b", 20)
	for _, tc := range []struct {
		name, input, want string
	}{
		{
			name:  "trailing colon",
			input: strings.Repeat("a", MaxTitleRunes-1) + ":rest",
			want:  strings.Repeat("a", MaxTitleRunes-1),
		},
		{
			name:  "unclosed backtick fragment",
			input: strings.Repeat("a", 26) + " `" + strings.Repeat("b", 20),
			want:  strings.Repeat("a", 26),
		},
		{
			name:  "dangling backtick",
			input: strings.Repeat("a", MaxTitleRunes-2) + " `rest",
			want:  strings.Repeat("a", MaxTitleRunes-2),
		},
		{
			name:  "balanced code fragment",
			input: balanced,
			want:  string([]rune(balanced)[:MaxTitleRunes]),
		},
		{
			name:  "untruncated colon is preserved",
			input: "release:",
			want:  "release:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CleanText(tc.input); got != tc.want {
				t.Fatalf("CleanText = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestProjectStatusPriority(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input Input
		want  string
	}{
		{name: "collected outranks blocked and API error", input: Input{Role: "worker-a", Tier: "worker", RoleState: "collected", AgentStatus: "blocked", APIError: true}, want: "🏁 worker-a"},
		{name: "closed has no collected marker", input: Input{Role: "lead-a", Tier: "lead", RoleState: "closed", AgentStatus: "idle"}, want: "🤖 💤 lead-a"},
		{name: "working keeps collected role active", input: Input{Role: "worker-a", Tier: "worker", RoleState: "collected", AgentStatus: "working"}, want: "🚧 worker-a"},
		{name: "blocked", input: Input{Role: "worker-a", Tier: "worker", AgentStatus: "blocked", APIError: true}, want: "✋ worker-a"},
		{name: "collected outranks question", input: Input{Role: "worker-a", RoleState: "collected", AgentStatus: "idle", QuestionWaiting: true}, want: "🏁 worker-a"},
		{name: "blocked outranks question", input: Input{Role: "worker-a", AgentStatus: "blocked", QuestionWaiting: true}, want: "✋ worker-a"},
		{name: "question outranks API error", input: Input{Role: "worker-a", AgentStatus: "idle", APIError: true, QuestionWaiting: true}, want: "❓ worker-a"},
		{name: "question outranks working", input: Input{Role: "worker-a", AgentStatus: "working", TurnBusy: true, QuestionWaiting: true}, want: "❓ worker-a"},
		{name: "question outranks done", input: Input{Role: "worker-a", AgentStatus: "done", QuestionWaiting: true}, want: "❓ worker-a"},
		{name: "question outranks idle", input: Input{Consult: true, ConsultTitle: "❓ Plan", AgentStatus: "idle", QuestionWaiting: true}, want: "💬 ❓ Plan"},
		{name: "error status", input: Input{Role: "worker-a", Tier: "worker", AgentStatus: "failed"}, want: "🚨 worker-a"},
		{name: "API error while idle", input: Input{Role: "worker-a", Tier: "worker", AgentStatus: "idle", APIError: true}, want: "🚨 worker-a"},
		{name: "working suppresses API error", input: Input{Role: "worker-a", Tier: "worker", AgentStatus: "working", APIError: true}, want: "🚧 worker-a"},
		{name: "busy turn and API error outrank done", input: Input{Role: "worker-a", Tier: "worker", AgentStatus: "done", APIError: true, TurnBusy: true}, want: "🚧 worker-a"},
		{name: "done", input: Input{Role: "lead-a", Tier: "lead", AgentStatus: "done"}, want: "🤖 ✅ lead-a"},
		{name: "default idle", input: Input{Role: "worker-a", Tier: "worker", AgentStatus: "idle"}, want: "💤 worker-a"},
	} {
		got, managed := Project(tc.input)
		if !managed || got != tc.want {
			t.Errorf("%s: Project(%+v) = (%q, %v), want (%q, true)", tc.name, tc.input, got, managed, tc.want)
		}
	}
}

func TestProjectUsesRoleNameAndConsultFallbacks(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   Input
		want string
		ok   bool
	}{
		{"meta role only", Input{Tier: "meta", Role: "meta", AgentStatus: "idle"}, "🤖 💤 meta", true},
		{"lead role only", Input{Tier: "lead", Role: "lead-demo", AgentStatus: "idle"}, "🤖 💤 lead-demo", true},
		{"worker role only", Input{Tier: "worker", Role: "worker-a", AgentStatus: "idle"}, "💤 worker-a", true},
		{"consult title", Input{Consult: true, ConsultTitle: "Planning room", CWD: "/work/repo", AgentStatus: "idle"}, "💬 💤 Planning room", true},
		{"consult cwd", Input{Consult: true, CWD: "/work/repo", AgentStatus: "idle"}, "💬 💤 repo", true},
		{"consult fallback", Input{Consult: true, AgentStatus: "idle"}, "💬 💤 consult", true},
		{"unmanaged", Input{Tier: "worker", AgentStatus: "working", CWD: "/work/repo"}, "", false},
	} {
		got, managed := Project(tc.in)
		if managed != tc.ok || got != tc.want {
			t.Errorf("%s: Project(%+v) = (%q, %v), want (%q, %v)", tc.name, tc.in, got, managed, tc.want, tc.ok)
		}
	}
}
