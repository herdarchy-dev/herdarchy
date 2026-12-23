package cli

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestTransientDisconnectClassifier(t *testing.T) {
	check := func(e, d, event string, want bool) {
		if got := isTransientStreamDisconnect(hookInput{Error: e, ErrorDetails: d, HookEventName: event}); got != want {
			t.Errorf("%s/%s = %v, want %v", e, d, got, want)
		}
	}
	for _, phrase := range []string{"API Error: Connection lost mid-response", "stream disconnected before completion", "unexpected eof", "connection reset by peer", "broken pipe", "incomplete chunked read", "premature close"} {
		check("server_error", phrase, "StopFailure", true)
	}
	last := "API Error: Stream disconnected before completion"
	if !isTransientStreamDisconnect(hookInput{Error: "server_error", LastAssistantMessage: &last}) {
		t.Fatal("last assistant message was ignored")
	}
	for _, d := range []string{"rate_limit", "authentication_failed", "billing_error", "model_not_found", "invalid_request", "max_output_tokens", "unknown", "service unavailable"} {
		check("server_error", d, "StopFailure", false)
	}
	check("", "connection lost mid-response", "StopFailure", false)
	check("server_error", "broken pipe", "Interrupt", false)
}
func TestTransientRetryScheduleCapAndResets(t *testing.T) {
	h := newMailHarness(t)
	h.config(soloConfig + "\n[mail]\ntransient_retry_max=2\ntransient_retry_cooldown_seconds=5\n")
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+30m", "Continue work")
	h.showAsks(workerPane)
	failure := map[string]any{"error": "server_error", "error_details": "API Error: Connection lost mid-response", "last_assistant_message": "Connection lost mid-response"}
	h.endTurn(workerPane, "stopfailure", failure)
	if got := h.rows(`SELECT turn||'|'||api_error||'|'||retry_count||'|'||retry_after FROM role_turns WHERE role='w1'`); got[0] != "idle|0|1|2030-01-01T09:00:05Z" || h.rows(`SELECT count(*) FROM messages WHERE sender='w1'`)[0] != "0" {
		t.Fatalf("scheduled state=%v", got)
	}
	storetest.Exec(t, h.storeRoot(), `UPDATE role_turns SET turn='busy',turn_id=prompt_id,retry_count=2 WHERE role='w1'`)
	h.endTurn(workerPane, "stopfailure", failure)
	if got := h.rows(`SELECT body||'|'||wakes FROM messages WHERE sender='w1'`); len(got) != 1 || !strings.Contains(got[0], "transient retries exhausted (2/2)") || !strings.HasSuffix(got[0], "|1") || h.rows(`SELECT api_error||'|'||coalesce(retry_after,'') FROM role_turns WHERE role='w1'`)[0] != "1|" {
		t.Fatalf("exhaustion state=%v", got)
	}
	storetest.Exec(t, h.storeRoot(), `UPDATE role_turns SET turn='busy',turn_id=prompt_id,retry_count=1,retry_after='2030-01-01T09:01:00Z' WHERE role='w1'`)
	if r := h.stop(workerPane, "partial response"); r.code != ExitOK || h.rows(`SELECT retry_count||'|'||coalesce(retry_after,'') FROM role_turns WHERE role='w1'`)[0] != "0|" {
		t.Fatalf("normal Stop reset: %v", r.code)
	}
	storetest.Exec(t, h.storeRoot(), `UPDATE role_turns SET retry_count=1,retry_after='2030-01-01T09:01:00Z' WHERE role='w1'`)
	if r := h.hook(workerPane, "start", `{"session_id":"session-next"}`); r.code != ExitOK {
		t.Fatalf("new session: %+v", r)
	}
	if got := h.rows(`SELECT session||'|'||retry_count||'|'||coalesce(retry_after,'') FROM role_turns WHERE role='w1'`); got[0] != "session-next|0|" {
		t.Fatalf("new session retry state=%v", got)
	}
}

func TestDispatchTransientRetriesGuardsAndClaims(t *testing.T) {
	h := newMailHarness(t)
	ask := h.send(metaPane, "--to", "w1", "--ask", "--due", "+30m", "Continue work")
	ctx, root := context.Background(), h.storeRoot()
	storetest.Exec(t, root, fmt.Sprintf(`INSERT INTO role_turns(role,session,turn,changed_at,retry_count,retry_after,filed,prompt_id) VALUES('w1','s-w1','idle','2030-01-01T09:00:00Z',1,'2030-01-01T09:00:00Z','%s','old-prompt'),('lead','s-lead','idle','2030-01-01T09:00:00Z',1,'2030-01-01T09:00:00Z',NULL,NULL),('running','s-running','idle','2030-01-01T09:00:00Z',1,'2030-01-01T09:00:00Z',NULL,NULL),('blocked','s-blocked','idle','2030-01-01T09:00:00Z',1,'2030-01-01T09:00:00Z',NULL,NULL),('typed','s-typed','idle','2030-01-01T09:00:00Z',1,'2030-01-01T09:00:00Z',NULL,NULL),('mismatch','s-mismatch','idle','2030-01-01T09:00:00Z',1,'2030-01-01T09:00:00Z',NULL,NULL),('duplicate','s-duplicate','idle','2030-01-01T09:00:00Z',1,'2030-01-01T09:00:00Z',NULL,NULL)`, ask["id"]))
	lines := strings.Repeat("─", 12)
	text := map[string]string{"p-open": lines + "\n❯ \n" + lines, "p-direct": lines + "\n❯ \n" + lines, "p-typed": lines + "\n❯ typed\n" + lines}
	var sent []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) > 1 && args[0] == "pane" {
			return []byte(text[args[len(args)-1]]), nil
		}
		if name == "herdr" && len(args) == 4 && args[0] == "agent" && args[1] == "prompt" {
			sent = append(sent, args[3])
		}
		return nil, nil
	}
	match := &herdr.AgentSession{Value: "s-lead"}
	agents := []herdr.Agent{{Name: "w1", Agent: "claude", PaneID: "p-open", Status: "idle"}, {Name: "lead", Agent: "claude", PaneID: "p-direct", Status: "done", AgentSession: match}, {Name: "running", Agent: "claude", PaneID: "p-running", Status: "working"}, {Name: "blocked", Agent: "claude", PaneID: "p-blocked", Status: "blocked"}, {Name: "typed", Agent: "claude", PaneID: "p-typed", Status: "idle"}, {Name: "mismatch", Agent: "claude", PaneID: "p-mismatch", Status: "idle", AgentSession: &herdr.AgentSession{Value: "other"}}, {Name: "duplicate", Agent: "claude", PaneID: "p-dup", Status: "idle"}, {Name: "duplicate", Agent: "claude", PaneID: "p-dup2", Status: "done"}}
	vars := map[string]string{"XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome}
	env := Env{Runner: h.runner, Now: h.now, Getenv: func(k string) string { return vars[k] }}
	for range 2 {
		dispatchTransientRetries(ctx, env, root, agents)
	}
	if len(sent) != 2 || !strings.HasPrefix(sent[0], "Herdarchy:") || isUserPrompt(sent[0]) || strings.Join(h.rows(`SELECT role||'|'||decision FROM enforcer_events WHERE enforcer='transient_api_retry' ORDER BY role`), ",") != "lead|allow,w1|allow" {
		t.Fatalf("retry prompts=%v", sent)
	}
}
