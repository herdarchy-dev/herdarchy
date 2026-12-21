package cli

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestMailForwardReplySweepAndMetaStopCheck4(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("lead", "idle")

	// 1. Lead assigns work to w1; w1 receives it and finishes with BLOCKED.
	r.send(leadPane, "--to", "w1", "--ask", "--due", "+30m", "Refactor parser")
	r.runHook("w1", "start", `{"session_id":"s-w1"}`)
	r.runHook("w1", "prompt", `{"session_id":"s-w1","prompt_id":"p1"}`)
	r.runHook("w1", "stop", `{"session_id":"s-w1","prompt_id":"p1","last_assistant_message":"ready"}`)
	r.runHook("w1", "stop", `{"session_id":"s-w1","prompt_id":"p1","last_assistant_message":"BLOCKED: keep old flag?"}`)

	// Find q1 ID (the BLOCKED ask from w1 to lead).
	q1s := r.rows(`SELECT message_id FROM messages WHERE sender = 'w1' AND recipient = 'lead' AND kind = 'ask'`)
	if len(q1s) != 1 {
		t.Fatalf("q1s = %v, want 1", q1s)
	}
	q1 := q1s[0]

	// 2. Lead receives q1 via Stop hook, forwards q1 to meta, and ends its turn cleanly
	//    without being blocked or prematurely answering q1.
	r.runHook("lead", "start", `{"session_id":"s-lead"}`)
	r.runHook("lead", "prompt", `{"session_id":"s-lead","prompt_id":"pl1"}`)
	leadShow := r.runHook("lead", "stop", `{"session_id":"s-lead","prompt_id":"pl1","last_assistant_message":"checking"}`)
	if !strings.Contains(leadShow, q1) {
		t.Fatalf("lead stop did not show q1 %s: %q", q1, leadShow)
	}
	r.env = map[string]string{"HERDR_PANE_ID": leadPane}
	code, doc := r.result("mail", "forward", q1, "--to", "meta")
	r.env = nil
	if code != ExitOK {
		t.Fatalf("lead forward: exit %d, %v", code, doc)
	}
	f2 := doc["data"].(map[string]any)["id"].(string)
	leadEnd := r.runHook("lead", "stop", `{"session_id":"s-lead","prompt_id":"pl1","last_assistant_message":"Forwarded to meta."}`)
	if strings.TrimSpace(leadEnd) != "" {
		t.Fatalf("lead stop after forwarding blocked: %q, want empty", leadEnd)
	}
	if states := r.rows(`SELECT state FROM messages WHERE message_id = ?`, q1); !slices.Equal(states, []string{"delivered"}) {
		t.Fatalf("q1 state after lead forwarded and ended turn = %v, want [delivered]", states)
	}

	r.env = map[string]string{"HERDR_PANE_ID": metaPane}
	code, doc = r.result("mail", "forward", f2, "--to", "user", "w1 asks: keep old flag?")
	r.env = nil
	if code != ExitOK {
		t.Fatalf("meta forward to user: exit %d, %v", code, doc)
	}
	f3 := doc["data"].(map[string]any)["id"].(string)

	// 3. Sweep writes user_ask line to the Inbox feed on pass 1 (even when herdr is down!).
	r.at = clock.Add(pass)
	lines := r.sweepLines()
	if len(lines) != 1 || lines[0].Cause != "user_ask" || !strings.Contains(lines[0].Title, "w1 (via meta)") {
		t.Fatalf("sweep lines = %+v, want 1 user_ask line naming w1 (via meta)", lines)
	}
	r.herdrDown()
	r.at = clock.Add(2 * pass)
	downLines := r.sweepLines()
	if len(downLines) != 1 || downLines[0].Cause != "user_ask" {
		t.Fatalf("sweep lines while herdr down = %+v, want 1 user_ask", downLines)
	}
	r.herdrUp()

	// 4. Meta's start & prompt hooks show open user asks; prompt sets UserSpoke for user text (not task notifications).
	r.at = clock.Add(3 * pass)
	out := r.runHook("meta", "start", `{"session_id":"s-meta"}`)
	if !strings.Contains(out, f3) || !strings.Contains(out, "keep old flag?") {
		t.Fatalf("meta start stdout = %q, want open user ask %s", out, f3)
	}
	// Task notification prompt does NOT trigger Stop check 4.
	r.runHook("meta", "prompt", `{"session_id":"s-meta","prompt_id":"pm1","prompt":"<task-notification>done</task-notification>"}`)
	stopOut := r.runHook("meta", "stop", `{"session_id":"s-meta","prompt_id":"pm1","last_assistant_message":"noted"}`)
	if strings.TrimSpace(stopOut) != "" {
		t.Fatalf("meta stop on task-notification blocked: %q, want empty", stopOut)
	}

	// Real user prompt DOES trigger Stop check 4 ONCE if meta didn't file an answer.
	pOut := r.runHook("meta", "prompt", `{"session_id":"s-meta","prompt_id":"pm2","prompt":"Drop the old flag."}`)
	if !strings.Contains(pOut, f3) {
		t.Fatalf("meta prompt stdout = %q, want open user ask %s", pOut, f3)
	}
	stop1 := r.runHook("meta", "stop", `{"session_id":"s-meta","prompt_id":"pm2","last_assistant_message":"Okay, I will tell them."}`)
	var dec struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}
	if err := json.Unmarshal([]byte(stop1), &dec); err != nil || dec.Decision != "block" || !strings.Contains(dec.Reason, f3) {
		t.Fatalf("meta stop 1 = %q, want block naming %s", stop1, f3)
	}
	// Second Stop in the same turn does NOT block again (at most once per turn).
	stop2 := r.runHook("meta", "stop", `{"session_id":"s-meta","prompt_id":"pm2","last_assistant_message":"Nothing to file."}`)
	if strings.TrimSpace(stop2) != "" {
		t.Fatalf("meta stop 2 blocked again: %q, want empty", stop2)
	}

	// 5. In a new turn where user speaks and meta DOES run `mail reply f3`, Stop check 4 does NOT block,
	//    the answer relays to lead and w1, and the user_ask line leaves the sweep feed!
	r.runHook("meta", "prompt", `{"session_id":"s-meta","prompt_id":"pm3","prompt":"Drop the old flag."}`)
	r.env = map[string]string{"HERDR_PANE_ID": metaPane}
	code, doc = r.result("mail", "reply", f3, "Drop the old flag.")
	r.env = nil
	if code != ExitOK {
		t.Fatalf("meta reply: exit %d, %v", code, doc)
	}
	relayed := doc["data"].(map[string]any)["relayed"].([]any)
	if len(relayed) != 2 {
		t.Fatalf("relayed = %d, want 2 (to lead and to w1)", len(relayed))
	}
	stop3 := r.runHook("meta", "stop", `{"session_id":"s-meta","prompt_id":"pm3","last_assistant_message":"Relayed."}`)
	if strings.TrimSpace(stop3) != "" {
		t.Fatalf("meta stop after filing reply blocked: %q, want empty", stop3)
	}

	// Sweep feed is now empty!
	r.at = clock.Add(4 * pass)
	if got := r.sweepLines(); len(got) != 0 {
		t.Fatalf("sweep lines after reply = %+v, want empty", got)
	}

	// Meta can also send a direct --ask to user without --due, and --due is rejected.
	// Creating a brand-new user ask during a turn where the user spoke must NOT
	// trigger Stop check 4 on that same turn.
	r.runHook("meta", "prompt", `{"session_id":"s-meta","prompt_id":"pm4","prompt":"Can we release?"}`)
	r.env = map[string]string{"HERDR_PANE_ID": metaPane}
	code, doc = r.result("mail", "send", "--to", "user", "--ask", "--due", "+5m", "Approve?")
	assertError(t, code, doc, ExitError, "invalid_invocation")
	code, doc = r.result("mail", "send", "--to", "user", "--ask", "Approve release?")
	r.env = nil
	if code != ExitOK {
		t.Fatalf("meta direct ask to user: exit %d, %v", code, doc)
	}
	stop4 := r.runHook("meta", "stop", `{"session_id":"s-meta","prompt_id":"pm4","last_assistant_message":"Asked you above."}`)
	if strings.TrimSpace(stop4) != "" {
		t.Fatalf("meta stop blocked on brand-new user ask created in same turn: %q", stop4)
	}
	uDirect := doc["data"].(map[string]any)["id"].(string)
	r.at = clock.Add(5 * pass)
	directLines := r.sweepLines()
	if len(directLines) == 0 || directLines[0].MessageID != uDirect || directLines[0].Cause != "user_ask" {
		t.Fatalf("direct user ask sweep = %+v, want user_ask for %s first", directLines, uDirect)
	}
}

func (r *replay) runHook(role, step, payload string) string {
	r.t.Helper()
	r.env = map[string]string{"HERDR_PANE_ID": panes[role]}
	r.stdin = payload
	defer func() {
		r.env = nil
		r.stdin = ""
	}()
	code := r.run("mail", "hook", step)
	if code != ExitOK {
		r.t.Fatalf("hook %s for %s exited %d, stderr %q", step, role, code, r.stderr.String())
	}
	return r.stdout.String()
}

func TestMailReplyRequiresValidRoleAndBody(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	h.answer(mailAgents, nil)
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	code, doc := h.result("mail", "reply", "missing-id", "yes")
	assertError(t, code, doc, ExitRefused, "mail_invalid_re")
	if got := h.rows(`SELECT count(*) FROM messages`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("messages = %v", got)
	}
	_ = time.Second
}
