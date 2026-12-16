package herdr

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"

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
	if a.Name != "lead-a" || a.PaneID != "w1:p1" || a.TabID != "w1:t1" || a.Status != "idle" {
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
