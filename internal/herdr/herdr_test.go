package herdr

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
)

func runnerReturning(out []byte, err error) *commandtest.Fake {
	return &commandtest.Fake{Handle: func(string, []string) ([]byte, error) { return out, err }}
}

func TestAgentListDecodesAgents(t *testing.T) {
	data, err := os.ReadFile("testdata/agent-list.json")
	if err != nil {
		t.Fatal(err)
	}
	fake := runnerReturning(data, nil)
	agents, err := Client{Runner: fake}.AgentList(context.Background())
	if err != nil {
		t.Fatalf("AgentList: %v", err)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Name != "herdr" || !slices.Equal(calls[0].Args, []string{"agent", "list"}) {
		t.Fatalf("calls = %+v, want one `herdr agent list`", calls)
	}
	if len(agents) != 2 {
		t.Fatalf("got %d agents, want 2", len(agents))
	}
	a := agents[0]
	if a.Name != "lead-a" || a.PaneID != "w1:p1" || a.TabID != "w1:t1" || a.Status != "idle" || a.Revision != 12 || a.StateChangeSeq != 40 {
		t.Fatalf("agent 0 = %+v", a)
	}
	if a.Tokens["due"] != "2030-01-01T09:00:00Z" || a.Tokens["example-waiting"] != "1" {
		t.Fatalf("agent 0 tokens = %v", a.Tokens)
	}
	if b := agents[1]; b.Name != "" || b.Status != "working" || b.Tokens != nil {
		t.Fatalf("agent 1 = %+v, want no name and no tokens", b)
	}
}

func TestAgentListUnavailable(t *testing.T) {
	cases := map[string]*commandtest.Fake{
		"command fails":    runnerReturning(nil, errors.New("exit status 1")),
		"not json":         runnerReturning([]byte("herdr: not running"), nil),
		"no result":        runnerReturning([]byte(`{"error":{"code":"server_unavailable"}}`), nil),
		"no agents":        runnerReturning([]byte(`{"result":{"type":"agent_list"}}`), nil),
		"agents not array": runnerReturning([]byte(`{"result":{"agents":{}}}`), nil),
		"token not string": runnerReturning([]byte(`{"result":{"agents":[{"name":"a","tokens":{"due":1}}]}}`), nil),
	}
	for name, fake := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Client{Runner: fake}.AgentList(context.Background())
			if !errors.Is(err, ErrUnavailable) {
				t.Fatalf("error = %v, want ErrUnavailable", err)
			}
		})
	}
}

func TestNotificationShowArguments(t *testing.T) {
	for _, tc := range []struct {
		name  string
		title string
		body  string
		sound string
		want  []string
	}{
		{name: "without optional flags", title: "Closed tab", want: []string{"notification", "show", "Closed tab"}},
		{name: "with optional flags", title: "Closed tab", body: "Reason: finished", sound: "none", want: []string{"notification", "show", "--sound", "none", "--body", "Reason: finished", "Closed tab"}},
		{name: "body only", title: "Closed tab", body: "Reason: finished", want: []string{"notification", "show", "--body", "Reason: finished", "Closed tab"}},
		{name: "sound only", title: "Closed tab", sound: "done", want: []string{"notification", "show", "--sound", "done", "Closed tab"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := runnerReturning(nil, nil)
			if err := (Client{Runner: fake}).NotificationShow(context.Background(), tc.title, tc.body, tc.sound); err != nil {
				t.Fatalf("NotificationShow: %v", err)
			}
			calls := fake.Calls()
			if len(calls) != 1 || calls[0].Name != "herdr" || !slices.Equal(calls[0].Args, tc.want) {
				t.Fatalf("calls = %+v, want one herdr %v", calls, tc.want)
			}
		})
	}
}

func TestWorkspaceList(t *testing.T) {
	for _, tc := range []struct {
		out    string
		runErr error
		valid  bool
	}{
		{`{"result":{"workspaces":[{"workspace_id":"ws-example","label":"Example"}]}}`, nil, true},
		{"not json", nil, false}, {`{"result":{}}`, nil, false}, {"", errors.New("runner failed"), false},
	} {
		got, err := (Client{Runner: runnerReturning([]byte(tc.out), tc.runErr)}).WorkspaceList(context.Background())
		if (tc.valid && (err != nil || len(got) != 1 || got[0] != (Workspace{WorkspaceID: "ws-example", Label: "Example"}))) || (!tc.valid && !errors.Is(err, ErrUnavailable)) {
			t.Fatalf("WorkspaceList = %+v, %v", got, err)
		}
	}
}

func TestWorkspaceCreate(t *testing.T) {
	fake := &commandtest.Fake{Handle: func(_ string, args []string) ([]byte, error) {
		if len(args) >= 2 && args[0] == "workspace" && args[1] == "create" {
			return []byte(`{"result":{"workspace":{"workspace_id":"w3"},"tab":{"tab_id":"w3:t1"},"root_pane":{"pane_id":"w3:p1","tab_id":"w3:t1","workspace_id":"w3"}}}`), nil
		}
		return nil, errors.New("unexpected command")
	}}
	ref, err := (Client{Runner: fake}).WorkspaceCreate(context.Background(), "/work/repo", "sample")
	if err != nil || ref.WorkspaceID != "w3" || ref.TabID != "w3:t1" || ref.PaneID != "w3:p1" {
		t.Fatalf("WorkspaceCreate = %+v, %v", ref, err)
	}
	calls := fake.Calls()
	if len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"workspace", "create", "--no-focus", "--cwd", "/work/repo", "--label", "sample"}) {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestRolesFromAFakeHerdrList(t *testing.T) {
	fake := runnerReturning([]byte(`{"result":{"agents":[
		{"name":"w-working","agent_status":"working"},
		{"name":"w-idle","agent_status":"idle"},
		{"name":"w-done","agent_status":"done"},
		{"name":"w-blocked","agent_status":"blocked"},
		{"name":"w-unknown","agent_status":"unknown"},
		{"agent_status":"idle"}
	]}}`), nil)
	agents, err := Client{Runner: fake}.AgentList(context.Background())
	if err != nil {
		t.Fatalf("AgentList: %v", err)
	}
	roles := RolesOf(agents)
	if len(roles) != 5 {
		t.Fatalf("roles = %v, want the 5 named agents", roles)
	}
	cases := []struct {
		role    string
		state   State
		waiting bool
	}{
		{"w-working", Working, false},
		{"w-idle", Idle, true},
		{"w-done", Done, true},
		{"w-blocked", Blocked, true},
		{"w-unknown", Unknown, false},
		{"w-absent", Gone, false},
		{"", Gone, false},
	}
	for _, c := range cases {
		s := roles.State(c.role)
		if s != c.state || s.Waiting() != c.waiting {
			t.Errorf("State(%q) = %q (waiting %v), want %q (waiting %v)", c.role, s, s.Waiting(), c.state, c.waiting)
		}
	}
}

func TestRolesOfAnOddList(t *testing.T) {
	cases := map[string]struct {
		agents []Agent
		want   Roles
	}{
		"undocumented status":          {[]Agent{{Name: "w1", Status: "starting"}, {Name: "w2", Status: "idle"}}, Roles{"w1": Unknown, "w2": Idle}},
		"empty status":                 {[]Agent{{Name: "w1"}}, Roles{"w1": Unknown}},
		"undocumented status, no name": {[]Agent{{Status: "starting"}, {Name: "w1", Status: "idle"}}, Roles{"w1": Idle}},
		"name listed twice":            {[]Agent{{Name: "w1", Status: "idle"}, {Name: "w2", Status: "done"}, {Name: "w1", Status: "idle"}}, Roles{"w1": Unknown, "w2": Done}},
		"name listed three times":      {[]Agent{{Name: "w1", Status: "idle"}, {Name: "w1", Status: "working"}, {Name: "w1", Status: "idle"}}, Roles{"w1": Unknown}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := RolesOf(c.agents); !maps.Equal(got, c.want) {
				t.Fatalf("RolesOf = %v, want %v", got, c.want)
			}
		})
	}
}

func TestPaneReadAndAgentPrompt(t *testing.T) {
	fake := &commandtest.Fake{Handle: func(_ string, args []string) ([]byte, error) {
		if len(args) > 0 && args[0] == "pane" {
			return []byte("\x1b[0m>\x1b[0m\n"), nil
		}
		return []byte(`{"result":{"ok":true}}`), nil
	}}
	c := Client{Runner: fake}
	pane, err := c.PaneRead(context.Background(), "w1:p2")
	if err != nil || pane != "\x1b[0m>\x1b[0m\n" {
		t.Fatalf("PaneRead = (%q, %v)", pane, err)
	}
	normalPrompt := "Herdarchy: new mail"
	if err := c.AgentPrompt(context.Background(), "w1:p2", normalPrompt); err != nil {
		t.Fatalf("AgentPrompt (plain text): %v", err)
	}
	prompt := "- synthetic first line\n\tsecond line"
	if err := c.AgentPrompt(context.Background(), "w1:p2", prompt); err != nil {
		t.Fatalf("AgentPrompt: %v", err)
	}
	calls := fake.Calls()
	if len(calls) != 3 {
		t.Fatalf("calls = %+v, want 3", calls)
	}
	if !slices.Equal(calls[0].Args, []string{"pane", "read", "--source", "visible", "--raw", "w1:p2"}) {
		t.Fatalf("call 0 = %+v", calls[0])
	}
	if !slices.Equal(calls[1].Args, []string{"agent", "prompt", "w1:p2", normalPrompt}) {
		t.Fatalf("call 1 = %+v", calls[1])
	}
	if !slices.Equal(calls[2].Args, []string{"agent", "prompt", "w1:p2", prompt}) {
		t.Fatalf("call 2 = %+v", calls[2])
	}
}

func TestPaneSendKeys(t *testing.T) {
	fake := runnerReturning([]byte(`{"result":{"ok":true}}`), nil)
	if err := (Client{Runner: fake}).PaneSendKeys(context.Background(), "w1:p2", "ctrl+c", "enter"); err != nil {
		t.Fatal(err)
	}
	if got := fake.Calls(); len(got) != 1 || !slices.Equal(got[0].Args, []string{"pane", "send-keys", "w1:p2", "ctrl+c", "enter"}) {
		t.Fatalf("calls=%+v", got)
	}
	for _, tc := range []struct {
		pane string
		keys []string
	}{{"w1:p2", nil}, {"-flag", []string{"esc"}}, {"w1:p2", []string{"-flag"}}, {"w1:p2", []string{"ctrl\n+c"}}} {
		bad := runnerReturning(nil, nil)
		if err := (Client{Runner: bad}).PaneSendKeys(context.Background(), tc.pane, tc.keys...); err == nil || len(bad.Calls()) != 0 {
			t.Fatalf("unsafe call pane=%q keys=%q: err=%v calls=%v", tc.pane, tc.keys, err, bad.Calls())
		}
	}
	for code, want := range map[string]error{"pane_not_found": ErrNotFound, "agent_pane_busy": ErrPaneBusy} {
		backend := &command.ExitError{Name: "herdr", Code: 1, Stderr: fmt.Sprintf(`{"error":{"code":%q}}`, code)}
		err := (Client{Runner: runnerReturning(nil, backend)}).PaneSendKeys(context.Background(), "w1:p2", "esc")
		if !errors.Is(err, ErrUnavailable) || !errors.Is(err, want) {
			t.Fatalf("error=%v, want ErrUnavailable and %v", err, want)
		}
	}
}

func TestEmptyInput(t *testing.T) {
	rule := "\x1b[0m\x1b[38;5;8m────────────────────────────────────────\x1b[0m"
	codexPad := "\x1b[0m\x1b[48;2;30;30;30m                                        \x1b[0m"
	codexIdle := codexPad + "\n" +
		"\x1b[0m\x1b[1m\x1b[48;2;30;30;30m›\x1b[0m\x1b[48;2;30;30;30m \x1b[0m\x1b[2m\x1b[48;2;30;30;30mAsk Codex to do anything\x1b[0m\n" +
		codexPad + "\n" +
		"  GPT-6-Luna medium · Context 89% left\n"
	codexTyped := codexPad + "\n" +
		"\x1b[0m\x1b[1m\x1b[48;2;30;30;30m›\x1b[0m\x1b[48;2;30;30;30m fix the flaky test\x1b[0m\n" +
		codexPad + "\n"
	codexMultiline := codexPad + "\n" +
		"\x1b[0m\x1b[1m\x1b[48;2;30;30;30m›\x1b[0m\n" +
		"\x1b[0m\x1b[48;2;30;30;30m  second draft line\x1b[0m\n" +
		codexPad + "\n"
	codexPicker := codexPad + "\n" +
		"\x1b[0m\x1b[1m\x1b[38;2;0;0;46m\x1b[48;2;99;168;248m› 1. Use session directory (/tmp)\x1b[0m\n" +
		"  2. Use current directory (/work)\n"
	agyIdle := "  Finished phase 1.\n\n" +
		rule + "\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m\n" +
		rule + "\n" +
		"  ? for shortcuts\n"
	agyIdlePlaceholder := rule + "\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m \x1b[2mAsk anything...\x1b[0m\n" +
		rule + "\n"
	agyTyped := rule + "\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m hello world\n" +
		rule + "\n"
	agyMultiline := rule + "\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m\n" +
		"  second line\n" +
		rule + "\n"
	agyMultilineBelowStale := agyIdle + "\n" + agyMultiline
	agyPickerBelowEmpty := agyIdle + "\n" +
		"  Select an option:\n" +
		"  > 1. Approve\n" +
		"    2. Deny\n"
	codexRowZero := "\x1b[0m\x1b[1m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n" + codexPad + "\n"
	codexTrueColorTwo := codexPad + "\n" +
		"\x1b[0m› \x1b[38;2;2;2;2mtyped text\x1b[0m\n" +
		codexPad + "\n"
	codexColor256Two := codexPad + "\n" +
		"\x1b[0m› \x1b[38;5;2mgreen text\x1b[0m\n" +
		codexPad + "\n"
	codexDimThenNormal := codexPad + "\n" +
		"\x1b[0m› \x1b[2mdim\x1b[22mnormal\x1b[0m\n" +
		codexPad + "\n"
	agyPrivateCSI := rule + "\n" +
		"\x1b[0m>\x1b[>4;2m typed\x1b[0m\n" +
		rule + "\n"
	agyOSCAndCursorSpace := rule + "\n" +
		"\x1b]0;title\x07\x1b[38;5;12m>\x1b[0m \x1b[7m \x1b[0m\n" +
		rule + "\n"
	agyCursorOnChar := rule + "\n" +
		"\x1b[38;5;12m>\x1b[0m \x1b[7ma\x1b[0m\n" +
		rule + "\n"
	agyIdleGray256 := rule + "\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m \x1b[0m\x1b[38;5;8mAccept-edits mode: file edits auto-approved (shift+tab to cycle)\x1b[0m\n" +
		rule + "\n"
	agyIdleGray90 := rule + "\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m \x1b[90mAsk anything...\x1b[0m\n" +
		rule + "\n"
	agyGrayThenTyped := rule + "\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m \x1b[38;5;8mhint\x1b[39mtyped\x1b[0m\n" +
		rule + "\n"
	codexGray256Typed := codexPad + "\n" +
		"\x1b[0m› \x1b[38;5;8mnot dim\x1b[0m\n" +
		codexPad + "\n"

	cases := map[string]struct {
		cli  string
		pane string
		want bool
	}{
		"codex idle with dim placeholder":        {"codex", codexIdle, true},
		"codex typed text":                       {"codex", codexTyped, false},
		"codex multiline draft":                  {"codex", codexMultiline, false},
		"codex resume directory picker":          {"codex", codexPicker, false},
		"codex row 0 without top padding":        {"codex", codexRowZero, false},
		"codex truecolor 38;2;2;2;2 typed text":  {"codex", codexTrueColorTwo, false},
		"codex 256-color 38;5;2 typed text":      {"codex", codexColor256Two, false},
		"codex SGR 2 then 22 typed text":         {"codex", codexDimThenNormal, false},
		"codex empty pane":                       {"codex", "", false},
		"agy idle bare prompt":                   {"agy", agyIdle, true},
		"agy idle with dim placeholder":          {"agy", agyIdlePlaceholder, true},
		"agy typed text":                         {"agy", agyTyped, false},
		"agy multiline draft":                    {"agy", agyMultiline, false},
		"agy multiline below stale empty prompt": {"agy", agyMultilineBelowStale, false},
		"agy picker below empty prompt":          {"agy", agyPickerBelowEmpty, false},
		"agy private CSI >4;2m typed text":       {"agy", agyPrivateCSI, false},
		"agy OSC and reverse cursor on space":    {"agy", agyOSCAndCursorSpace, true},
		"agy reverse cursor on typed char":       {"agy", agyCursorOnChar, false},
		"agy idle with 256-color gray 38;5;8":    {"agy", agyIdleGray256, true},
		"agy idle with SGR 90 gray":              {"agy", agyIdleGray90, true},
		"agy gray then default fg typed text":    {"agy", agyGrayThenTyped, false},
		"codex 256-color gray is not dim":        {"codex", codexGray256Typed, false},
		"claude is never nudged":                 {"claude", codexIdle, false},
		"claude agy-shaped is never true":        {"claude", agyIdle, false},
		"unknown cli is never true":              {"other", agyIdle, false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := EmptyInput(tc.cli, tc.pane); got != tc.want {
				t.Fatalf("EmptyInput(%q) = %v, want %v", tc.cli, got, tc.want)
			}
		})
	}
}

func TestSafeArgAndCloseDoubleDash(t *testing.T) {
	fake := &commandtest.Fake{Handle: func(_ string, _ []string) ([]byte, error) {
		return []byte(`{"result":{"ok":true}}`), nil
	}}
	c := Client{Runner: fake}

	if _, err := c.WorktreeCreate(context.Background(), "/repo", "--bad", "", "w1"); err == nil {
		t.Fatal("expected WorktreeCreate to reject leading '-' branch")
	}
	if _, err := c.TabCreate(context.Background(), "-w1", "/work", "w1", nil); err == nil {
		t.Fatal("expected TabCreate to reject leading '-' workspace")
	}
	if err := c.AgentStart(context.Background(), "w1\n", "claude", "w1:p1", 1000, nil); err == nil {
		t.Fatal("expected AgentStart to reject control char in name")
	}
	if err := c.TabClose(context.Background(), "--all"); err == nil {
		t.Fatal("expected TabClose to reject leading '-' tabID")
	}
	if err := c.WorkspaceClose(context.Background(), "--all"); err == nil {
		t.Fatal("expected WorkspaceClose to reject leading '-' workspaceID")
	}
	if len(fake.Calls()) != 0 {
		t.Fatalf("unsafe calls reached runner: %+v", fake.Calls())
	}

	if err := c.TabClose(context.Background(), "w1:t2"); err != nil {
		t.Fatalf("TabClose: %v", err)
	}
	if err := c.WorkspaceClose(context.Background(), "w2"); err != nil {
		t.Fatalf("WorkspaceClose: %v", err)
	}
	calls := fake.Calls()
	if !slices.Equal(calls[0].Args, []string{"tab", "close", "w1:t2"}) {
		t.Fatalf("TabClose args = %v", calls[0].Args)
	}
	if !slices.Equal(calls[1].Args, []string{"workspace", "close", "w2"}) {
		t.Fatalf("WorkspaceClose args = %v", calls[1].Args)
	}
}

// processInfo is a `herdr pane process-info` answer for a shell with pid 100.
func processInfo(foreground string, pids ...int) []byte {
	procs := make([]string, len(pids))
	for i, pid := range pids {
		procs[i] = fmt.Sprintf(`{"pid":%d,"name":"p"}`, pid)
	}
	return []byte(fmt.Sprintf(`{"result":{"process_info":{"pane_id":"w1:p1","shell_pid":100,"foreground_process_group_id":%s,"foreground_processes":[%s]},"type":"pane_process_info"}}`,
		foreground, strings.Join(procs, ",")))
}

func TestShellAvailableMirrorsHerdrsCheck(t *testing.T) {
	cases := map[string]struct {
		out  []byte
		want bool
	}{
		"shell alone in the foreground":        {processInfo("100", 100), true},
		"startup command in the foreground":    {processInfo("200", 200), false},
		"another process in the shell's group": {processInfo("100", 100, 101), false},
		"no foreground group":                  {processInfo("null"), false},
		"no foreground process":                {processInfo("100"), false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := Client{Runner: runnerReturning(tc.out, nil)}.shellAvailable(context.Background(), "w1:p1")
			if err != nil || got != tc.want {
				t.Fatalf("shellAvailable = (%v, %v), want %v", got, err, tc.want)
			}
		})
	}
	if _, err := (Client{Runner: runnerReturning([]byte(`{"result":{}}`), nil)}).shellAvailable(context.Background(), "w1:p1"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("no process_info error = %v, want ErrUnavailable", err)
	}
}

func TestWaitShellAvailablePollsUntilTheShellOwnsTheForeground(t *testing.T) {
	answers := [][]byte{processInfo("200", 200), nil, processInfo("100", 100)}
	fake := &commandtest.Fake{Handle: func(string, []string) ([]byte, error) {
		out := answers[0]
		answers = answers[1:]
		if out == nil {
			return nil, errors.New("herdr: exit status 1")
		}
		return out, nil
	}}
	if err := (Client{Runner: fake}).WaitShellAvailable(context.Background(), "w1:p1", time.Millisecond); err != nil {
		t.Fatalf("WaitShellAvailable: %v", err)
	}
	calls := fake.Calls()
	if len(calls) != 3 || !slices.Equal(calls[2].Args, []string{"pane", "process-info", "--pane", "w1:p1"}) {
		t.Fatalf("calls = %+v, want three `herdr pane process-info --pane w1:p1`", calls)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	busy := runnerReturning(processInfo("200", 200), nil)
	if err := (Client{Runner: busy}).WaitShellAvailable(ctx, "w1:p1", time.Millisecond); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("busy shell error = %v, want the deadline", err)
	}
	if err := (Client{Runner: busy}).WaitShellAvailable(context.Background(), "-w1", time.Millisecond); err == nil {
		t.Fatal("expected WaitShellAvailable to reject leading '-' pane")
	}
}

func TestAgentStartReportsABusyPane(t *testing.T) {
	busy := &command.ExitError{Name: "herdr", Code: 1,
		Stderr: `{"error":{"code":"agent_pane_busy","message":"agent target pane w1:p1 is not an available shell"},"id":"cli:agent:start"}`}
	err := Client{Runner: runnerReturning(nil, busy)}.AgentStart(context.Background(), "w1", "codex", "w1:p1", 30000, nil)
	if !errors.Is(err, ErrPaneBusy) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("busy pane error = %v, want ErrPaneBusy and ErrUnavailable", err)
	}
	other := &command.ExitError{Name: "herdr", Code: 1, Stderr: `{"error":{"code":"agent_not_ready"}}`}
	err = Client{Runner: runnerReturning(nil, other)}.AgentStart(context.Background(), "w1", "codex", "w1:p1", 30000, nil)
	if errors.Is(err, ErrPaneBusy) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("not-ready error = %v, want ErrUnavailable only", err)
	}
}

func TestAgentStartWithEnvArguments(t *testing.T) {
	fake := runnerReturning([]byte(`{"result":{"ok":true}}`), nil)
	err := (Client{Runner: fake}).AgentStartWithEnv(context.Background(), "consult-one", "codex", "w1:p1", 30000, []string{"CONSULT_MODE=human"}, []string{"--resume"})
	if err != nil {
		t.Fatalf("AgentStartWithEnv: %v", err)
	}
	calls := fake.Calls()
	want := []string{"agent", "start", "consult-one", "--kind", "codex", "--pane", "w1:p1", "--timeout", "30000", "--env", "CONSULT_MODE=human", "--", "--resume"}
	if len(calls) != 1 || !slices.Equal(calls[0].Args, want) {
		t.Fatalf("calls = %+v, want herdr %v", calls, want)
	}
	if err := (Client{Runner: fake}).AgentStartWithEnv(context.Background(), "consult-one", "codex", "w1:p1", 30000, []string{"=invalid"}, nil); err == nil {
		t.Fatal("expected malformed environment assignment to be rejected")
	}
}

func TestTabAndPaneLayoutHelpers(t *testing.T) {
	var calls []string
	runner := &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch args[0] + " " + args[1] {
		case "tab list":
			return []byte(`{"result":{"tabs":[{"tab_id":"w1:t1","workspace_id":"w1","label":"old","number":1,"pane_count":1,"focused":true}]}}`), nil
		case "pane list":
			return []byte(`{"result":{"panes":[{"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/repo/demo","foreground_cwd":"/repo/demo/cmd","agent":"claude","tokens":{"herdarchy-consult":"1"}}]}}`), nil
		case "tab rename", "pane move":
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected")
		}
	}}
	c := Client{Runner: runner}
	tabs, err := c.TabList(context.Background(), "w1")
	if err != nil || len(tabs) != 1 || tabs[0].TabID != "w1:t1" {
		t.Fatalf("TabList = (%+v, %v)", tabs, err)
	}
	panes, err := c.PaneList(context.Background(), "w1")
	if err != nil || len(panes) != 1 || panes[0].PaneID != "w1:p1" || panes[0].CWD != "/repo/demo" || panes[0].ForegroundCWD != "/repo/demo/cmd" || panes[0].Tokens["herdarchy-consult"] != "1" {
		t.Fatalf("PaneList = (%+v, %v)", panes, err)
	}
	if err := c.TabRename(context.Background(), "w1:t1", "🤖 Meta"); err != nil {
		t.Fatalf("TabRename: %v", err)
	}
	if err := c.PaneMoveToTab(context.Background(), "w1:p2", "w1:t1", "right"); err != nil {
		t.Fatalf("PaneMoveToTab: %v", err)
	}
	if err := c.PaneMoveToNewTab(context.Background(), "w1:p9", "💬 💤 topic-a"); err != nil {
		t.Fatal(err)
	}
	if err := c.PaneMoveToWorkspace(context.Background(), "w1:p2", "w2"); err != nil {
		t.Fatalf("PaneMoveToWorkspace: %v", err)
	}
	if err := c.TabRename(context.Background(), "w1:t1", "-bad"); err == nil {
		t.Fatal("expected TabRename to reject leading '-' label")
	}
	if err := c.PaneMoveToTab(context.Background(), "w1:p2", "w1:t1", "diagonal"); err == nil {
		t.Fatal("expected PaneMoveToTab to reject invalid split")
	}
	if err := c.PaneMoveToWorkspace(context.Background(), "-bad", "w2"); err == nil {
		t.Fatal("expected PaneMoveToWorkspace to reject leading '-' pane ID")
	}
	if err := c.PaneMoveToWorkspace(context.Background(), "w1:p2", "-bad"); err == nil {
		t.Fatal("expected PaneMoveToWorkspace to reject leading '-' workspace ID")
	}
	if len(calls) != 6 {
		t.Fatalf("calls = %v, want 6", calls)
	}
	// Argument order accepted by herdr 0.9.5: pane ID first, --split required with --tab.
	if calls[3] != "herdr pane move w1:p2 --tab w1:t1 --split right --no-focus" ||
		calls[4] != "herdr pane move w1:p9 --new-tab --label 💬 💤 topic-a --no-focus" ||
		calls[5] != "herdr pane move w1:p2 --workspace w2 --new-tab --no-focus" {
		t.Fatalf("pane move argv = %q, %q, %q", calls[3], calls[4], calls[5])
	}
	if err := c.PaneMoveToTab(context.Background(), "w1:p2", "w1:t1", ""); err == nil {
		t.Fatal("expected PaneMoveToTab to require a split")
	}
}

func TestPaneMetadataAndRunArguments(t *testing.T) {
	var calls [][]string
	fake := &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return []byte(`{"result":{"ok":true}}`), nil
	}}
	client := Client{Runner: fake}
	if err := client.PaneReportMetadata(context.Background(), "w1:p1", "herdarchy-consult", "1"); err != nil {
		t.Fatalf("set PaneReportMetadata: %v", err)
	}
	if err := client.PaneReportMetadata(context.Background(), "w1:p1", "herdarchy-consult", ""); err != nil {
		t.Fatalf("clear PaneReportMetadata: %v", err)
	}
	if err := client.PaneRun(context.Background(), "w1:p1", "'/opt/agent' '--flag'"); err != nil {
		t.Fatalf("PaneRun: %v", err)
	}
	want := [][]string{
		{"herdr", "pane", "report-metadata", "w1:p1", "--source", "herdarchy", "--token", "herdarchy-consult=1"},
		{"herdr", "pane", "report-metadata", "w1:p1", "--source", "herdarchy", "--clear-token", "herdarchy-consult"},
		{"herdr", "pane", "run", "w1:p1", "'/opt/agent' '--flag'"},
	}
	if got := fake.Calls(); len(got) != len(want) {
		t.Fatalf("calls = %+v, want %d", got, len(want))
	} else {
		for i := range want {
			if !slices.Equal(append([]string{got[i].Name}, got[i].Args...), want[i]) {
				t.Fatalf("call %d = %+v, want %v", i, got[i], want[i])
			}
		}
	}
}

func TestAgentRename(t *testing.T) {
	fake := runnerReturning([]byte(`{"result":{"ok":true}}`), nil)
	if err := (Client{Runner: fake}).AgentRename(context.Background(), "w1:p2", "worker-a"); err != nil {
		t.Fatalf("AgentRename: %v", err)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Name != "herdr" || !slices.Equal(calls[0].Args, []string{"agent", "rename", "w1:p2", "worker-a"}) {
		t.Fatalf("calls = %+v", calls)
	}
	if err := (Client{Runner: fake}).AgentRename(context.Background(), "-bad", "worker-a"); err == nil {
		t.Fatal("expected AgentRename to reject leading '-' target")
	}
	if err := (Client{Runner: fake}).AgentRename(context.Background(), "w1:p2", "-bad"); err == nil {
		t.Fatal("expected AgentRename to reject leading '-' name")
	}
	if err := (Client{Runner: fake}).AgentClearName(context.Background(), "w1:p2"); err != nil {
		t.Fatalf("AgentClearName: %v", err)
	}
	calls = fake.Calls()
	if last := calls[len(calls)-1]; !slices.Equal(last.Args, []string{"agent", "rename", "w1:p2", "--clear"}) {
		t.Fatalf("clear call = %+v", last)
	}
	if err := (Client{Runner: fake}).AgentClearName(context.Background(), "-bad"); err == nil {
		t.Fatal("expected AgentClearName to reject leading '-' target")
	}
}

func TestWorkspaceListWorktreeAndRename(t *testing.T) {
	var calls [][]string
	runner := &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		switch args[0] + " " + args[1] {
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w2","label":"old","worktree":{"checkout_path":"/wt/demo","is_linked_worktree":true,"repo_key":"/repo/.git","repo_name":"demo","repo_root":"/repo"}}]}}`), nil
		case "workspace rename":
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, errors.New("unexpected")
		}
	}}
	c := Client{Runner: runner}
	ws, err := c.WorkspaceList(context.Background())
	if err != nil || len(ws) != 1 || ws[0].Worktree == nil || !ws[0].Worktree.IsLinkedWorktree || ws[0].Worktree.CheckoutPath != "/wt/demo" {
		t.Fatalf("WorkspaceList = (%+v, %v)", ws, err)
	}
	if err := c.WorkspaceRename(context.Background(), "w2", "worker-a"); err != nil {
		t.Fatalf("WorkspaceRename: %v", err)
	}
	if err := c.WorkspaceRename(context.Background(), "-bad", "worker-a"); err == nil {
		t.Fatal("expected WorkspaceRename to reject leading '-' workspace ID")
	}
	if err := c.WorkspaceRename(context.Background(), "w2", "-bad"); err == nil {
		t.Fatal("expected WorkspaceRename to reject leading '-' label")
	}
	if len(calls) != 2 || !slices.Equal(calls[1], []string{"herdr", "workspace", "rename", "w2", "worker-a"}) {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestNotFoundErrorsWrapErrNotFound(t *testing.T) {
	tabNF := &command.ExitError{Name: "herdr", Code: 1, Stderr: `{"error":{"code":"tab_not_found","message":"no such tab"}}`}
	wsNF := &command.ExitError{Name: "herdr", Code: 1, Stderr: `{"error":{"code":"workspace_not_found","message":"no such workspace"}}`}
	other := &command.ExitError{Name: "herdr", Code: 1, Stderr: `{"error":{"code":"internal_error"}}`}

	if err := (Client{Runner: runnerReturning(nil, tabNF)}).TabClose(context.Background(), "w1:t1"); !errors.Is(err, ErrNotFound) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("TabClose tab_not_found = %v, want ErrNotFound + ErrUnavailable", err)
	}
	if err := (Client{Runner: runnerReturning(nil, wsNF)}).WorkspaceClose(context.Background(), "w1"); !errors.Is(err, ErrNotFound) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("WorkspaceClose workspace_not_found = %v, want ErrNotFound + ErrUnavailable", err)
	}
	if err := (Client{Runner: runnerReturning(nil, wsNF)}).WorktreeRemove(context.Background(), "w1"); !errors.Is(err, ErrNotFound) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("WorktreeRemove workspace_not_found = %v, want ErrNotFound + ErrUnavailable", err)
	}
	if err := (Client{Runner: runnerReturning(nil, other)}).WorktreeRemove(context.Background(), "w1"); errors.Is(err, ErrNotFound) || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("WorktreeRemove other = %v, want ErrUnavailable only", err)
	}
}

func TestPaneCurrentAndTabGet(t *testing.T) {
	fake := &commandtest.Fake{Handle: func(_ string, args []string) ([]byte, error) {
		switch args[0] + " " + args[1] {
		case "pane current":
			return []byte(`{"result":{"pane":{"pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent":"codex","agent_status":"working","terminal_title_stripped":"Fix tests","agent_session":{"agent":"codex","kind":"id","source":"test","value":"sess-1"}}}}`), nil
		case "tab get":
			return []byte(`{"result":{"tab":{"tab_id":"w1:t2","workspace_id":"w1","label":"🚧 Fix tests","number":2,"pane_count":1,"focused":false}}}`), nil
		default:
			return nil, errors.New("unexpected")
		}
	}}
	c := Client{Runner: fake}
	pane, err := c.PaneCurrent(context.Background())
	if err != nil || pane.PaneID != "w1:p2" || pane.Status != "working" || pane.TerminalTitleStripped != "Fix tests" || pane.AgentSession == nil || pane.AgentSession.Value != "sess-1" {
		t.Fatalf("PaneCurrent = (%+v, %v)", pane, err)
	}
	tab, err := c.TabGet(context.Background(), "w1:t2")
	if err != nil || tab.TabID != "w1:t2" || tab.Label != "🚧 Fix tests" {
		t.Fatalf("TabGet = (%+v, %v)", tab, err)
	}
	if _, err := c.TabGet(context.Background(), "-bad"); err == nil {
		t.Fatal("expected TabGet to reject leading '-' tab ID")
	}
	calls := fake.Calls()
	if len(calls) != 2 || !slices.Equal(calls[0].Args, []string{"pane", "current", "--current"}) || !slices.Equal(calls[1].Args, []string{"tab", "get", "w1:t2"}) {
		t.Fatalf("calls = %+v", calls)
	}
	if _, err := (Client{Runner: runnerReturning([]byte(`{"result":{}}`), nil)}).PaneCurrent(context.Background()); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing pane error = %v, want ErrUnavailable", err)
	}
	if _, err := (Client{Runner: runnerReturning([]byte(`{"result":{}}`), nil)}).TabGet(context.Background(), "w1:t2"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing tab error = %v, want ErrUnavailable", err)
	}
}

func TestPaneMoveToNewWorkspaceAndIsIdleShell(t *testing.T) {
	var calls []string
	var procResp string
	fake := &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		switch args[0] + " " + args[1] {
		case "pane move":
			return []byte(`{"result":{"ok":true}}`), nil
		case "pane process-info":
			return []byte(procResp), nil
		default:
			return nil, errors.New("unexpected")
		}
	}}
	c := Client{Runner: fake}
	if err := c.PaneMoveToNewWorkspace(context.Background(), "w1:p2", ""); err != nil {
		t.Fatalf("PaneMoveToNewWorkspace plain: %v", err)
	}
	if err := c.PaneMoveToNewWorkspace(context.Background(), "w1:p2", "team-alpha"); err != nil {
		t.Fatalf("PaneMoveToNewWorkspace labeled: %v", err)
	}
	if err := c.PaneMoveToNewWorkspace(context.Background(), "-bad", ""); err == nil {
		t.Fatal("expected leading '-' pane rejection")
	}
	if err := c.PaneMoveToNewWorkspace(context.Background(), "w1:p2", "-bad"); err == nil {
		t.Fatal("expected leading '-' label rejection")
	}
	if len(calls) != 2 || calls[0] != "herdr pane move w1:p2 --new-workspace --no-focus" || calls[1] != "herdr pane move w1:p2 --new-workspace --no-focus --label team-alpha" {
		t.Fatalf("calls = %v", calls)
	}
	for _, tc := range []struct {
		body string
		want bool
	}{
		{`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["-zsh"]}]}}}`, true},
		{`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"bash","argv":["/bin/bash","-l"]}]}}}`, true},
		{`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["zsh","-c","sleep 5"]}]}}}`, false},
		{`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":20,"foreground_processes":[{"pid":20,"name":"caffeinate","argv":["caffeinate","-dimsu"]}]}}}`, false},
		{`{"result":{"process_info":{"shell_pid":10,"foreground_process_group_id":10,"foreground_processes":[{"pid":10,"name":"zsh","argv":["-zsh"]},{"pid":11,"name":"cat","argv":["cat"]}]}}}`, false},
	} {
		procResp = tc.body
		got, err := c.PaneIsIdleShell(context.Background(), "w2:p1")
		if err != nil || got != tc.want {
			t.Fatalf("PaneIsIdleShell(%s) = (%v, %v), want (%v, nil)", tc.body, got, err, tc.want)
		}
	}
}
