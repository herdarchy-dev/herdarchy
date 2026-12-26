package tabtitle

import "testing"

func TestProjectStatusPriority(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		input Input
		want  string
	}{
		{name: "collected outranks blocked and question", input: Input{Role: "worker-a", Tier: "worker", RoleState: "collected", AgentStatus: "blocked", QuestionWaiting: true, APIError: true}, want: "🏁 worker-a"},
		{name: "closed outranks errors unless working", input: Input{Role: "lead-a", Tier: "lead", RoleState: "closed", AgentStatus: "idle", APIError: true}, want: "🤖 🏁 lead-a"},
		{name: "working keeps collected role active", input: Input{Role: "worker-a", Tier: "worker", RoleState: "collected", AgentStatus: "working"}, want: "🚧 worker-a"},
		{name: "blocked outranks question", input: Input{Role: "worker-a", Tier: "worker", AgentStatus: "blocked", QuestionWaiting: true}, want: "✋ worker-a"},
		{name: "question outranks API error", input: Input{Role: "meta", Tier: "meta", AgentStatus: "failed", QuestionWaiting: true}, want: "🤖 ❓ meta"},
		{name: "terminal prompt outranks API error", input: Input{Role: "worker-a", Tier: "worker", AgentStatus: "error", TerminalTitle: "Permission required"}, want: "❓ worker-a"},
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
	t.Parallel()
	for _, tc := range []struct {
		name string
		in   Input
		want string
		ok   bool
	}{
		{"meta role only", Input{Tier: "meta", Role: "meta", AgentStatus: "idle", TerminalTitle: "unrelated text"}, "🤖 💤 meta", true},
		{"lead role only", Input{Tier: "lead", Role: "lead-demo", AgentStatus: "idle", TerminalTitle: "unrelated text"}, "🤖 💤 lead-demo", true},
		{"worker role only", Input{Tier: "worker", Role: "worker-a", AgentStatus: "idle", TerminalTitle: "unrelated text"}, "💤 worker-a", true},
		{"consult title", Input{Consult: true, ConsultTitle: "Planning room", CWD: "/work/repo", AgentStatus: "idle"}, "💬 💤 Planning room", true},
		{"consult cwd", Input{Consult: true, CWD: "/work/repo", AgentStatus: "idle"}, "💬 💤 repo", true},
		{"consult fallback", Input{Consult: true, AgentStatus: "idle"}, "💬 💤 consult", true},
		{"unmanaged", Input{Tier: "worker", AgentStatus: "working", TerminalTitle: "manual title", CWD: "/work/repo"}, "", false},
	} {
		got, managed := Project(tc.in)
		if managed != tc.ok || got != tc.want {
			t.Errorf("%s: Project(%+v) = (%q, %v), want (%q, %v)", tc.name, tc.in, got, managed, tc.want, tc.ok)
		}
	}
}
