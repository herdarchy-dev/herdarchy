package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// hookResult is what one hook run returned.
type hookResult struct {
	code           int
	stdout, stderr string
}

// fixture returns the hook input in testdata/hooks/claude-NAME.json with
// fields replaced by set.
func fixture(t *testing.T, name string, set map[string]any) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "hooks", "claude-"+name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var in map[string]any
	if err := json.Unmarshal(data, &in); err != nil {
		t.Fatal(err)
	}
	maps.Copy(in, set)
	out, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// fixtureOf is the fixture of each hook step.
var fixtureOf = map[string]string{
	"start": "session-start", "prompt": "user-prompt-submit", "stop": "stop",
	"stopfailure": "stop-failure", "interrupt": "interrupt", "wait": "stop",
}

// hook runs `mail hook STEP --host claude` and extra args in pane with
// input on standard input. It does not touch the harness buffers, so hooks
// can run at the same time.
func (h *harness) hook(pane, step, input string, extra ...string) hookResult {
	var stdout, stderr bytes.Buffer
	env := map[string]string{"XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome, "HOME": "/nonexistent"}
	if pane != "" {
		env["HERDR_PANE_ID"] = pane
	}
	args := append([]string{"mail", "hook", step, "--host", "claude"}, extra...)
	code := Run(context.Background(), args, Env{
		Stdin:  strings.NewReader(input),
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(k string) string { return env[k] },
		Runner: h.runner,
		Now:    func() time.Time { return clock },
	})
	return hookResult{code, stdout.String(), stderr.String()}
}

// stop runs the Stop hook in pane with last as the last message. Claude
// Code also sets stop_hook_active on turns that an asyncRewake hook starts,
// so the hooks must not depend on it.
func (h *harness) stop(pane string, last any) hookResult {
	h.t.Helper()
	return h.hook(pane, "stop", fixture(h.t, "stop", map[string]any{"last_assistant_message": last, "stop_hook_active": true}))
}

func fastWait(t *testing.T) {
	saved := waitPoll
	waitPoll = 5 * time.Millisecond
	t.Cleanup(func() { waitPoll = saved })
}

func TestHooksWithoutARoleDoNothing(t *testing.T) {
	cases := map[string]struct {
		setup func(h *harness)
		pane  string
	}{
		"no pane":       {func(h *harness) { h.config(soloConfig); h.init("solo") }, ""},
		"no config":     {func(*harness) {}, metaPane},
		"no store":      {func(h *harness) { h.config(soloConfig) }, metaPane},
		"unknown pane":  {func(h *harness) { h.config(soloConfig); h.init("solo") }, "w9:p9"},
		"unnamed agent": {func(h *harness) { h.config(soloConfig); h.init("solo") }, unnamedPane},
		"reserved name": {func(h *harness) { h.config(soloConfig); h.init("solo") }, userPane},
	}
	for name, tc := range cases {
		for step := range fixtureOf {
			t.Run(name+" "+step, func(t *testing.T) {
				h := newHarness(t)
				tc.setup(h)
				h.answer(mailAgents, nil)
				var extra []string
				if step == "wait" {
					extra = []string{"--for", "1ms"}
				}
				r := h.hook(tc.pane, step, fixture(t, fixtureOf[step], nil), extra...)
				if r != (hookResult{}) {
					t.Fatalf("got %+v, want a silent exit 0", r)
				}
			})
		}
	}
}

func TestHookFaultsExitOne(t *testing.T) {
	cases := map[string]struct {
		setup func(h *harness)
		input string
	}{
		"herdr fails": {func(h *harness) { h.answer(mailAgents, errors.New("herdr: exit status 1")) }, "{}"},
		"bad input":   {func(*harness) {}, "not json"},
		"unprotected config": {func(h *harness) {
			if err := os.Chmod(filepath.Join(h.configHome, "herdarchy", "private.toml"), 0o644); err != nil {
				h.t.Fatal(err)
			}
		}, "{}"},
		"other enrollment": {func(h *harness) {
			h.config("[deployment]\nlocal_target = \"solo\"\n[targets.solo]\nmachine_id = \"elsewhere\"\n")
		}, "{}"},
	}
	for name, tc := range cases {
		for _, step := range []string{"start", "prompt", "stop", "stopfailure", "interrupt"} {
			t.Run(name+" "+step, func(t *testing.T) {
				h := newMailHarness(t)
				tc.setup(h)
				r := h.hook(workerPane, step, tc.input)
				if r.code != ExitError || r.stdout != "" || !strings.HasPrefix(r.stderr, "herdarchy mail hook "+step+": ") {
					t.Fatalf("got %+v, want exit 1 and one line on stderr", r)
				}
			})
		}
	}
}

func TestHooksRetryABusyStoreThenFail(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	unlock := storetest.LockExclusive(t, h.storeRoot())
	start := time.Now()
	r := h.hook(workerPane, "start", fixture(t, "session-start", nil))
	unlock()
	if r.code != ExitError || !strings.Contains(r.stderr, "store_busy") && !strings.Contains(r.stderr, "locked") {
		t.Fatalf("got %+v, want exit 1 for a busy store", r)
	}
	if d := time.Since(start); d < 2*time.Second {
		t.Fatalf("gave up after %v, want %d attempts", d, hookAttempts)
	}
	if r := h.hook(workerPane, "start", fixture(t, "session-start", nil)); r.code != ExitOK || !strings.Contains(r.stdout, "the task") {
		t.Fatalf("after the lock: %+v, want the mail delivered", r)
	}
}

func TestStartAndPromptDeliverUnreadMail(t *testing.T) {
	for _, step := range []string{"start", "prompt"} {
		t.Run(step, func(t *testing.T) {
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the thing.")
			n := h.send(leadPane, "--to", "w1", "--note", "Use the new API.")
			h.send(metaPane, "--to", "lead", "--note", "Not for w1.")
			r := h.hook(workerPane, step, fixture(t, fixtureOf[step], nil))
			if r.code != ExitOK || r.stderr != "" {
				t.Fatalf("got %+v", r)
			}
			want := "Herdarchy mail: 2 message(s), oldest first.\n" +
				"The last message of your turn is filed on the oldest ask you hold. " +
				"Start its first or last line with DONE (finished), BLOCKED (cannot go on) or QUESTION (needs an answer).\n" +
				"\n--- ask " + a["id"].(string) + " from meta, due 2030-01-01T10:00:00Z, sent 2030-01-01T09:00:00Z\nBuild the thing.\n" +
				"\n--- note " + n["id"].(string) + " from lead, sent 2030-01-01T09:00:00Z\nUse the new API.\n"
			if r.stdout != want {
				t.Fatalf("stdout:\n%s\nwant:\n%s", r.stdout, want)
			}
			events := h.rows(`SELECT message_id, actor FROM message_events WHERE state = 'delivered' ORDER BY event_id`)
			if w := []string{a["id"].(string) + "|hook:" + step, n["id"].(string) + "|hook:" + step}; !reflect.DeepEqual(events, w) {
				t.Fatalf("events %v, want %v", events, w)
			}
			if again := h.hook(workerPane, step, fixture(t, fixtureOf[step], nil)); again != (hookResult{}) {
				t.Fatalf("second run %+v, want nothing", again)
			}
		})
	}
}

func TestStopFilesTheLastMessage(t *testing.T) {
	cases := map[string]struct {
		// before are the last messages of earlier turns on the ask.
		before []any
		last   any
		// filed are the messages to meta as "kind|wakes|body", oldest first.
		filed []string
		// block is a substring of the block reason, or "" for no block.
		block    string
		answered bool
	}{
		"DONE last line":     {nil, "Report.\nDONE w1: finished.", []string{"reply|1|Report.\nDONE w1: finished."}, "", true},
		"DONE first line":    {nil, "**DONE** w1: finished.\nDetails.", []string{"reply|1|**DONE** w1: finished.\nDetails."}, "", true},
		"BLOCKED":            {nil, "BLOCKED w1: need access.", []string{"note|1|BLOCKED w1: need access."}, "", false},
		"QUESTION":           {nil, "Which branch?\nQUESTION: main or dev?", []string{"note|1|Which branch?\nQUESTION: main or dev?"}, "", false},
		"no verdict":         {nil, "I looked into it.", []string{"note|0|I looked into it."}, "line that starts with DONE (finished; this answers the ask)", false},
		"no verdict twice":   {[]any{"I looked into it."}, "Still looking.", []string{"note|0|I looked into it.", "note|0|Still looking."}, "", false},
		"then DONE":          {[]any{"I looked into it."}, "DONE", []string{"note|0|I looked into it.", "reply|1|DONE"}, "", true},
		"null message":       {nil, nil, []string{"note|0|" + noText}, "line that starts with DONE", false},
		"null message twice": {[]any{nil}, nil, []string{"note|0|" + noText, "note|0|" + noText}, "", false},
		"DONEX":              {nil, "DONEX", []string{"note|0|DONEX"}, "line that starts with DONE", false},
		"BLOCKED then other": {[]any{"BLOCKED: need access."}, "Waiting.", []string{"note|1|BLOCKED: need access.", "note|0|Waiting."}, "line that starts with DONE", false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
			h.hook(workerPane, "start", fixture(t, "session-start", nil))
			for _, last := range tc.before {
				h.stop(workerPane, last)
			}
			r := h.stop(workerPane, tc.last)
			if r.code != ExitOK || r.stderr != "" {
				t.Fatalf("got %+v", r)
			}
			assertBlock(t, r.stdout, tc.block)
			filed := h.rows(`SELECT kind, wakes, body, re FROM messages WHERE recipient = 'meta' ORDER BY seq`)
			want := []string{}
			for _, f := range tc.filed {
				want = append(want, f+"|"+a["id"].(string))
			}
			if !reflect.DeepEqual(filed, want) {
				t.Fatalf("filed %q, want %q", filed, want)
			}
			state := h.rows(`SELECT state FROM messages WHERE message_id = ?`, a["id"])[0]
			if (state == "answered") != tc.answered {
				t.Fatalf("the ask is %s", state)
			}
		})
	}
}

// assertBlock checks that stdout is a Stop block whose reason contains
// want, or empty when want is "".
func assertBlock(t *testing.T, stdout, want string) {
	t.Helper()
	if want == "" {
		if stdout != "" {
			t.Fatalf("stdout %q, want no block", stdout)
		}
		return
	}
	var d map[string]any
	if err := json.Unmarshal([]byte(stdout), &d); err != nil || len(d) != 2 || d["decision"] != "block" {
		t.Fatalf("stdout %q is not a Stop block", stdout)
	}
	if reason, _ := d["reason"].(string); !strings.Contains(reason, want) {
		t.Fatalf("reason %q, want %q in it", reason, want)
	}
}

func TestStopFilesNothingWithoutAHeldAsk(t *testing.T) {
	h := newMailHarness(t)
	if r := h.stop(workerPane, "DONE"); r != (hookResult{}) {
		t.Fatalf("no mail: %+v", r)
	}
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	h.hook(workerPane, "start", fixture(t, "session-start", nil))
	h.stop(workerPane, "DONE first")
	if r := h.stop(workerPane, "DONE second"); r != (hookResult{}) {
		t.Fatalf("second DONE: %+v", r)
	}
	if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply'`); !reflect.DeepEqual(got, []string{"DONE first"}) {
		t.Fatalf("replies %v, want only the first DONE", got)
	}
}

func TestStopDeliversWakingMailAfterFilingTheTurn(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "first task")
	h.hook(workerPane, "start", fixture(t, "session-start", nil))
	h.send(leadPane, "--to", "w1", "--note", "quiet")
	second := h.send(metaPane, "--to", "w1", "--ask", "--due", "+2h", "second task")
	r := h.stop(workerPane, "DONE w1: first task done.")
	assertBlock(t, r.stdout, "--- ask "+second["id"].(string)+" from meta")
	assertBlock(t, r.stdout, "quiet")
	if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply'`); !reflect.DeepEqual(got, []string{"DONE w1: first task done."}) {
		t.Fatalf("replies %v", got)
	}
	// The next turn end answers the second ask.
	h.stop(workerPane, "DONE w1: second task done.")
	got := h.rows(`SELECT m.body, a.body FROM messages m JOIN messages a ON a.message_id = m.re WHERE m.kind = 'reply' ORDER BY m.seq`)
	want := []string{"DONE w1: first task done.|first task", "DONE w1: second task done.|second task"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replies %v, want %v", got, want)
	}
}

func TestStopBlocksOnlyForMailThatWakes(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "first task")
	h.hook(workerPane, "start", fixture(t, "session-start", nil))
	h.send(metaPane, "--to", "w1", "--note", "quiet")
	r := h.stop(workerPane, "working on it")
	assertBlock(t, r.stdout, "without a verdict")
	if strings.Contains(r.stdout, "quiet") {
		t.Fatalf("a quiet note was delivered at Stop: %s", r.stdout)
	}
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "hurry")
	r = h.stop(workerPane, "still working")
	assertBlock(t, r.stdout, "hurry")
	assertBlock(t, r.stdout, "quiet")
	if strings.Contains(r.stdout, "without a verdict") {
		t.Fatalf("asked for a verdict twice on one ask: %s", r.stdout)
	}
}

func TestStopAsksForAVerdictAndDeliversMail(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "first task")
	h.hook(workerPane, "start", fixture(t, "session-start", nil))
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "hurry")
	r := h.stop(workerPane, "working on it")
	assertBlock(t, r.stdout, "hurry")
	assertBlock(t, r.stdout, "without a verdict")
}

func TestMetaFilesNothingAtStop(t *testing.T) {
	h := newMailHarness(t)
	h.send(leadPane, "--to", "meta", "--ask", "--due", "+1h", "a question for meta")
	h.hook(metaPane, "start", fixture(t, "session-start", nil))
	if r := h.stop(metaPane, "No verdict here."); r != (hookResult{}) {
		t.Fatalf("meta Stop: %+v, want nothing", r)
	}
	if got := h.rows(`SELECT count(*) FROM messages WHERE sender = 'meta'`); got[0] != "0" {
		t.Fatalf("meta filed %v messages", got)
	}
	// Mail that wakes meta still blocks its Stop.
	h.send(workerPane, "--to", "lead", "--ask", "--due", "+1h", "x")
	h.send(leadPane, "--to", "meta", "--ask", "--due", "+1h", "another question")
	assertBlock(t, h.stop(metaPane, "No verdict here.").stdout, "another question")
}

func TestStopFailureWakesTheParent(t *testing.T) {
	h := newMailHarness(t)
	a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	h.hook(workerPane, "start", fixture(t, "session-start", nil))
	r := h.hook(workerPane, "stopfailure", fixture(t, "stop-failure", nil))
	if r != (hookResult{}) {
		t.Fatalf("got %+v", r)
	}
	got := h.rows(`SELECT sender, recipient, kind, wakes, re, body FROM messages WHERE kind = 'note'`)
	want := []string{"w1|lead|note|1|" + a["id"].(string) + "|w1: the turn ended on an API error: rate_limit\n" +
		"Details: 429 Too Many Requests\nLast message: API Error: Rate limit reached"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notes %q, want %q", got, want)
	}
	if r := h.hook(metaPane, "stopfailure", fixture(t, "stop-failure", nil)); r != (hookResult{}) {
		t.Fatalf("meta: %+v", r)
	}
	if got := h.rows(`SELECT count(*) FROM messages WHERE sender = 'meta'`); got[0] != "0" {
		t.Fatal("meta filed a note")
	}
}

func TestStopFailureWithoutAnAskWakesMeta(t *testing.T) {
	h := newMailHarness(t)
	details := map[string]any{"status": 529}
	r := h.hook(workerPane, "stopfailure", fixture(t, "stop-failure", map[string]any{"error": "server_error", "error_details": details, "last_assistant_message": nil}))
	if r != (hookResult{}) {
		t.Fatalf("got %+v", r)
	}
	got := h.rows(`SELECT recipient, wakes, re, body FROM messages`)
	want := []string{`meta|1|NULL|w1: the turn ended on an API error: server_error` + "\n" + `Details: {"status":529}`}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notes %q, want %q", got, want)
	}
}

func TestInterruptIsAQuietNote(t *testing.T) {
	h := newMailHarness(t)
	a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	if r := h.hook(workerPane, "interrupt", fixture(t, "interrupt", nil)); r != (hookResult{}) {
		t.Fatalf("got %+v", r)
	}
	got := h.rows(`SELECT recipient, wakes, re, body FROM messages WHERE kind = 'note'`)
	want := []string{"lead|0|NULL|w1: the turn was interrupted (source user, reason stop, via terminal)."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notes %q, want %q (the ask %s is not delivered yet)", got, want, a["id"])
	}
}

func TestWaitDeliversMailThatWakes(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	done := make(chan hookResult)
	go func() { done <- h.hook(workerPane, "wait", "") }()
	pid := filepath.Join(h.storeRoot(), "waiters", "pane-w1:p2.pid")
	waitFor(t, func() bool { _, err := os.Stat(pid); return err == nil })
	h.send(leadPane, "--to", "w1", "--note", "quiet")
	select {
	case r := <-done:
		t.Fatalf("woke for a quiet note: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	r := <-done
	if r.code != ExitRefused || r.stdout != "" || !strings.Contains(r.stderr, "--- ask "+a["id"].(string)+" from meta") || !strings.Contains(r.stderr, "quiet") {
		t.Fatalf("got %+v, want exit 2 and the mail on stderr", r)
	}
	if _, err := os.Stat(pid); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the pid file remains: %v", err)
	}
	if got := h.rows(`SELECT count(*) FROM message_events WHERE state = 'delivered' AND actor = 'hook:wait'`); got[0] != "2" {
		t.Fatalf("delivered by wait: %v", got)
	}
}

func TestWaitWithMailAlreadyThere(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r.code != ExitRefused || !strings.Contains(r.stderr, "the task") {
		t.Fatalf("got %+v", r)
	}
}

func TestWaitOnePerPane(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	done := make(chan hookResult)
	go func() { done <- h.hook(workerPane, "wait", "") }()
	pid := filepath.Join(h.storeRoot(), "waiters", "pane-w1:p2.pid")
	waitFor(t, func() bool { data, err := os.ReadFile(pid); return err == nil && len(data) > 0 })
	if r := h.hook(workerPane, "wait", ""); r != (hookResult{}) {
		t.Fatalf("second waiter: %+v, want a silent exit 0", r)
	}
	if _, err := os.Stat(pid); err != nil {
		t.Fatalf("the second waiter removed the first one's pid file: %v", err)
	}
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	if r := <-done; r.code != ExitRefused {
		t.Fatalf("first waiter: %+v", r)
	}
}

func TestWaitStopsAtItsLimit(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--note", "quiet")
	start := time.Now()
	if r := h.hook(workerPane, "wait", "", "--for", "30ms"); r != (hookResult{}) {
		t.Fatalf("got %+v, want a silent exit 0", r)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("waited %v", d)
	}
	if _, err := os.Stat(filepath.Join(h.storeRoot(), "waiters", "pane-w1:p2.pid")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the pid file remains: %v", err)
	}
	if got := h.rows(`SELECT state FROM messages`); got[0] != "sent" {
		t.Fatalf("the quiet note is %s, want it unread", got[0])
	}
}

func TestWaitStopsWhenItsSessionIsGone(t *testing.T) {
	fastWait(t)
	saved := parentPID
	t.Cleanup(func() { parentPID = saved })
	calls := 0
	parentPID = func() int {
		calls++
		if calls == 1 {
			return 100
		}
		return 1
	}
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	if r := h.hook(workerPane, "wait", ""); r != (hookResult{}) {
		t.Fatalf("got %+v, want a silent exit 0", r)
	}
	if got := h.rows(`SELECT state FROM messages`); got[0] != "sent" {
		t.Fatalf("the ask is %s, want it left unread for the next session", got[0])
	}
	if _, err := os.Stat(filepath.Join(h.storeRoot(), "waiters", "pane-w1:p2.pid")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the pid file remains: %v", err)
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestLongMailGoesToAFile(t *testing.T) {
	h := newMailHarness(t)
	body := strings.Repeat("0123456789", 1000) + "END"
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", body)
	r := h.hook(workerPane, "start", fixture(t, "session-start", nil))
	path := filepath.Join(h.storeRoot(), "mail", a["id"].(string)+".md")
	if r.code != ExitOK || len([]rune(r.stdout)) > mailInlineLimit || !strings.Contains(r.stdout, "The full mail is in "+path) ||
		strings.Contains(r.stdout, "END") {
		t.Fatalf("got exit %d, %d characters:\n%s", r.code, len([]rune(r.stdout)), r.stdout[len(r.stdout)-200:])
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.stdout, string(data[:mailShownLimit])) || !strings.Contains(string(data), body) {
		t.Fatal("the file does not hold the full mail")
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %04o", fi.Mode().Perm())
	}
}

func TestVerdictOf(t *testing.T) {
	cases := map[string]string{
		"":                               "",
		"DONE":                           "DONE",
		"Report.\nDONE w1: finished.":    "DONE",
		"DONE w1: finished.\nDetails.":   "DONE",
		"**DONE** w1":                    "DONE",
		"> BLOCKED: need access":         "BLOCKED",
		"- QUESTION which branch?":       "QUESTION",
		"BLOCKED first\nDONE last":       "DONE",
		"done in lower case":             "",
		"DONEX":                          "",
		"DONE_x":                         "",
		"Report.\nThe ask is DONE.\nEnd": "",
		"\n\n  DONE  \n\n":               "DONE",
	}
	for text, want := range cases {
		if got := verdictOf(text); got != want {
			t.Errorf("verdictOf(%q) = %q, want %q", text, got, want)
		}
	}
}
