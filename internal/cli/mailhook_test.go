package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// hookResult is what one hook run returned.
type hookResult struct {
	code           int
	stdout, stderr string
}

// session is the session ID in the fixtures.
const session = "00000000-0000-4000-8000-0000000000a1"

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

// start runs the SessionStart hook in pane.
func (h *harness) start(pane string) hookResult {
	h.t.Helper()
	return h.hook(pane, "start", fixture(h.t, "session-start", nil))
}

// prompt runs the UserPromptSubmit hook in pane: a turn starts.
func (h *harness) prompt(pane string) hookResult {
	h.t.Helper()
	return h.hook(pane, "prompt", fixture(h.t, "user-prompt-submit", nil))
}

// stop runs the Stop hook in pane with last as the last message, at the
// end of a turn that no Stop hook block continued.
func (h *harness) stop(pane string, last any) hookResult {
	h.t.Helper()
	return h.hook(pane, "stop", fixture(h.t, "stop", map[string]any{"last_assistant_message": last, "stop_hook_active": false}))
}

// stopAgain runs the Stop hook in pane at the end of a turn that a Stop
// hook block continued, or that a waiter woke: Claude Code sets
// stop_hook_active for both, and the hooks do not read it.
func (h *harness) stopAgain(pane string, last any) hookResult {
	h.t.Helper()
	return h.hook(pane, "stop", fixture(h.t, "stop", map[string]any{"last_assistant_message": last, "stop_hook_active": true}))
}

// showAsks starts a turn in pane and ends it with no text, so that the
// Stop hook shows the unread mail. The role must hold no ask.
func (h *harness) showAsks(pane string) string {
	h.t.Helper()
	h.prompt(pane)
	r := h.stop(pane, "")
	if r.code != ExitOK || !strings.HasPrefix(r.stdout, `{"decision":"block"`) {
		h.t.Fatalf("the Stop showed no mail: %+v", r)
	}
	return r.stdout
}

// turn returns the recorded session and turn of role.
func (h *harness) turn(role string) string {
	h.t.Helper()
	got := h.rows(`SELECT session, turn FROM role_turns WHERE role = ?`, role)
	if len(got) == 0 {
		return ""
	}
	return got[0]
}

func (h *harness) waiterFile(session string) string {
	return filepath.Join(h.storeRoot(), "waiters", session+".pid")
}

func fastWait(t *testing.T) {
	saved := waitPoll
	waitPoll = 5 * time.Millisecond
	t.Cleanup(func() { waitPoll = saved })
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
	withSession := `{"session_id": "s1"}`
	cases := map[string]struct {
		setup func(h *harness)
		input string
	}{
		"herdr fails": {func(h *harness) { h.answer(mailAgents, errors.New("herdr: exit status 1")) }, withSession},
		"bad input":   {func(*harness) {}, "not json"},
		"no session":  {func(*harness) {}, "{}"},
		"unprotected config": {func(h *harness) {
			if err := os.Chmod(filepath.Join(h.configHome, "herdarchy", "private.toml"), 0o644); err != nil {
				h.t.Fatal(err)
			}
		}, withSession},
		"other enrollment": {func(h *harness) {
			h.config("[deployment]\nlocal_target = \"solo\"\n[targets.solo]\nmachine_id = \"elsewhere\"\n")
		}, withSession},
	}
	for name, tc := range cases {
		for _, step := range []string{"start", "prompt", "stop", "stopfailure", "interrupt", "wait"} {
			t.Run(name+" "+step, func(t *testing.T) {
				h := newMailHarness(t)
				tc.setup(h)
				var extra []string
				if step == "wait" {
					extra = []string{"--for", "1s"}
				}
				r := h.hook(workerPane, step, tc.input, extra...)
				if r.code != ExitError || r.stdout != "" || !strings.HasPrefix(r.stderr, "herdarchy mail hook "+step+": ") {
					t.Fatalf("got %+v, want exit 1 and one line on stderr", r)
				}
			})
		}
	}
}

func TestHooksRetryABusyStoreThenFail(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--note", "the note")
	unlock := storetest.LockExclusive(t, h.storeRoot())
	start := time.Now()
	r := h.start(workerPane)
	unlock()
	if r.code != ExitError || !strings.Contains(r.stderr, "store_busy") && !strings.Contains(r.stderr, "locked") {
		t.Fatalf("got %+v, want exit 1 for a busy store", r)
	}
	if d := time.Since(start); d < 2*time.Second {
		t.Fatalf("gave up after %v, want %d attempts", d, hookAttempts)
	}
	if r := h.start(workerPane); r.code != ExitOK || !strings.Contains(r.stdout, "the note") {
		t.Fatalf("after the lock: %+v, want the mail delivered", r)
	}
}

func TestStartAndPromptShowRepliesAndNotes(t *testing.T) {
	for step, turn := range map[string]string{"start": "idle", "prompt": "busy"} {
		t.Run(step, func(t *testing.T) {
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the thing.")
			n := h.send(leadPane, "--to", "w1", "--note", "Use the new API.")
			h.send(metaPane, "--to", "lead", "--note", "Not for w1.")
			r := h.hook(workerPane, step, fixture(t, fixtureOf[step], nil))
			if r.code != ExitOK || r.stderr != "" {
				t.Fatalf("got %+v", r)
			}
			want := "Herdarchy mail: 1 message(s), oldest first.\n" +
				"\n--- note " + n["id"].(string) + " from lead, sent 2030-01-01T09:00:00Z\nUse the new API.\n"
			if r.stdout != want {
				t.Fatalf("stdout:\n%s\nwant:\n%s", r.stdout, want)
			}
			events := h.rows(`SELECT message_id, actor FROM message_events WHERE state = 'delivered' ORDER BY event_id`)
			if w := []string{n["id"].(string) + "|hook:" + step}; !reflect.DeepEqual(events, w) {
				t.Fatalf("events %v, want %v", events, w)
			}
			if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, a["id"]); got[0] != "sent" {
				t.Fatalf("the ask is %s, want it left for the end of a turn", got[0])
			}
			if got := h.turn("w1"); got != session+"|"+turn {
				t.Fatalf("turn %q, want %s", got, turn)
			}
			if again := h.hook(workerPane, step, fixture(t, fixtureOf[step], nil)); again != (hookResult{}) {
				t.Fatalf("second run %+v, want nothing", again)
			}
		})
	}
}

func TestStartRecordsTheSession(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.prompt(workerPane)
	h.hook(workerPane, "start", fixture(t, "session-start", map[string]any{"source": "compact"}))
	if got := h.turn("w1"); got != session+"|busy" {
		t.Fatalf("after compaction: %q, want the turn left running", got)
	}
	h.hook(workerPane, "start", fixture(t, "session-start", map[string]any{"source": "resume"}))
	if got := h.turn("w1"); got != session+"|idle" {
		t.Fatalf("after a resume: %q, want idle", got)
	}
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r.code != ExitRefused {
		t.Fatalf("wait: %+v", r)
	}
	h.start(workerPane)
	if got := h.turn("w1"); got != session+"|woken" {
		t.Fatalf("a start after the waiter woke the session: %q, want it left woken", got)
	}
	h.hook(workerPane, "start", fixture(t, "session-start", map[string]any{"session_id": "s2"}))
	if got := h.turn("w1"); got != "s2|idle" {
		t.Fatalf("a new session: %q", got)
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
			h.showAsks(workerPane)
			for _, last := range tc.before {
				h.stopAgain(workerPane, last)
			}
			r := h.stopAgain(workerPane, tc.last)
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

func TestStopFilesNothingWithoutAHeldAsk(t *testing.T) {
	h := newMailHarness(t)
	if r := h.stop(workerPane, "DONE"); r != (hookResult{}) {
		t.Fatalf("no mail: %+v", r)
	}
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	h.showAsks(workerPane)
	h.stopAgain(workerPane, "DONE first")
	if r := h.stop(workerPane, "DONE second"); r != (hookResult{}) {
		t.Fatalf("second DONE: %+v", r)
	}
	if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply'`); !reflect.DeepEqual(got, []string{"DONE first"}) {
		t.Fatalf("replies %v, want only the first DONE", got)
	}
	if got := h.turn("w1"); got != session+"|idle" {
		t.Fatalf("turn %q, want idle", got)
	}
}

func TestStopShowsMailAfterFilingTheTurn(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "first task")
	h.showAsks(workerPane)
	h.send(leadPane, "--to", "w1", "--note", "quiet")
	second := h.send(metaPane, "--to", "w1", "--ask", "--due", "+2h", "second task")
	r := h.stopAgain(workerPane, "DONE w1: first task done.")
	assertBlock(t, r.stdout, "--- ask "+second["id"].(string)+" from meta")
	assertBlock(t, r.stdout, "quiet")
	if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply'`); !reflect.DeepEqual(got, []string{"DONE w1: first task done."}) {
		t.Fatalf("replies %v", got)
	}
	if got := h.turn("w1"); got != session+"|busy" {
		t.Fatalf("turn %q, want busy after a block", got)
	}
	// The next turn end answers the second ask.
	h.stopAgain(workerPane, "DONE w1: second task done.")
	got := h.rows(`SELECT m.body, a.body FROM messages m JOIN messages a ON a.message_id = m.re WHERE m.kind = 'reply' ORDER BY m.seq`)
	want := []string{"DONE w1: first task done.|first task", "DONE w1: second task done.|second task"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("replies %v, want %v", got, want)
	}
}

// Claude Code runs UserPromptSubmit on the turn that a waiter wakes. The
// turn stays woken unless the prompt hook shows it mail.
func TestPromptOfAWokenTurn(t *testing.T) {
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "first task")
	h.showAsks(workerPane)
	h.stopAgain(workerPane, "QUESTION: main or dev?")
	h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "a second task")
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r.code != ExitRefused {
		t.Fatalf("wait: %+v", r)
	}
	if r := h.prompt(workerPane); r != (hookResult{}) {
		t.Fatalf("prompt: %+v, want nothing shown", r)
	}
	if got := h.turn("w1"); got != session+"|woken" {
		t.Fatalf("turn %q, want it left woken", got)
	}
	r := h.stopAgain(workerPane, "OK.")
	assertBlock(t, r.stdout, "a second task")
	if got := h.rows(`SELECT count(*) FROM messages WHERE recipient = 'meta' AND re = ?`, a["id"]); got[0] != "1" {
		t.Fatalf("%s messages on the first task, want only the QUESTION", got[0])
	}
	// A woken turn that the prompt hook shows mail to is an ordinary turn.
	h.stopAgain(workerPane, "DONE: second.")
	h.stopAgain(workerPane, "DONE: first.")
	reply := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "a third task")
	h.showAsks(workerPane)
	h.stopAgain(workerPane, "QUESTION: which file?")
	h.send(leadPane, "--to", "w1", "--note", "an answer")
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "a fourth task")
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r.code != ExitRefused {
		t.Fatalf("wait: %+v", r)
	}
	if r := h.prompt(workerPane); !strings.Contains(r.stdout, "an answer") {
		t.Fatalf("prompt: %+v, want the note shown", r)
	}
	if got := h.turn("w1"); got != session+"|busy" {
		t.Fatalf("turn %q, want busy", got)
	}
	assertBlock(t, h.stopAgain(workerPane, "Looked at it.").stdout, "without a verdict")
	if got := h.rows(`SELECT body FROM messages WHERE re = ? AND wakes = 0`, reply["id"]); !reflect.DeepEqual(got, []string{"Looked at it."}) {
		t.Fatalf("quiet notes %v", got)
	}
}

func TestStopBlocksOnlyForMailThatWakes(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "first task")
	h.showAsks(workerPane)
	h.send(metaPane, "--to", "w1", "--note", "quiet")
	r := h.stopAgain(workerPane, "working on it")
	assertBlock(t, r.stdout, "without a verdict")
	if strings.Contains(r.stdout, "quiet") {
		t.Fatalf("a quiet note was delivered at Stop: %s", r.stdout)
	}
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "hurry")
	r = h.stopAgain(workerPane, "still working")
	assertBlock(t, r.stdout, "hurry")
	assertBlock(t, r.stdout, "quiet")
	if strings.Contains(r.stdout, "without a verdict") {
		t.Fatalf("asked for a verdict twice on one ask: %s", r.stdout)
	}
}

func TestStopAsksForAVerdictAndShowsMail(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "first task")
	h.showAsks(workerPane)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "hurry")
	r := h.stopAgain(workerPane, "working on it")
	assertBlock(t, r.stdout, "hurry")
	assertBlock(t, r.stdout, "without a verdict")
}

func TestMetaFilesNothingAtStop(t *testing.T) {
	h := newMailHarness(t)
	h.send(leadPane, "--to", "meta", "--ask", "--due", "+1h", "a question for meta")
	h.showAsks(metaPane)
	if r := h.stopAgain(metaPane, "No verdict here."); r != (hookResult{}) {
		t.Fatalf("meta Stop: %+v, want nothing", r)
	}
	if got := h.rows(`SELECT count(*) FROM messages WHERE sender = 'meta'`); got[0] != "0" {
		t.Fatalf("meta filed %v messages", got)
	}
	// Mail that wakes meta still blocks its Stop.
	h.send(leadPane, "--to", "meta", "--ask", "--due", "+1h", "another question")
	assertBlock(t, h.stop(metaPane, "No verdict here.").stdout, "another question")
}

func TestStopFailureWakesTheParent(t *testing.T) {
	h := newMailHarness(t)
	a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	h.showAsks(workerPane)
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
	if got := h.turn("w1"); got != session+"|idle" {
		t.Fatalf("turn %q, want idle", got)
	}
	h.prompt(metaPane)
	if r := h.hook(metaPane, "stopfailure", fixture(t, "stop-failure", nil)); r != (hookResult{}) {
		t.Fatalf("meta: %+v", r)
	}
	if got := h.rows(`SELECT count(*) FROM messages WHERE sender = 'meta'`); got[0] != "0" {
		t.Fatal("meta filed a note")
	}
	if got := h.turn("meta"); got != session+"|idle" {
		t.Fatalf("meta turn %q, want idle", got)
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

func TestInterruptIsAQuietNoteOnTheHeldAsk(t *testing.T) {
	h := newMailHarness(t)
	a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	h.showAsks(workerPane)
	if r := h.hook(workerPane, "interrupt", fixture(t, "interrupt", nil)); r != (hookResult{}) {
		t.Fatalf("got %+v", r)
	}
	got := h.rows(`SELECT recipient, wakes, re, body FROM messages WHERE kind = 'note'`)
	want := []string{"lead|0|" + a["id"].(string) + "|w1: the turn was interrupted (source user, reason stop, via terminal)."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notes %q, want %q", got, want)
	}
	if got := h.turn("w1"); got != session+"|idle" {
		t.Fatalf("turn %q, want idle", got)
	}
}

// An interrupt sends a quiet note on the held ask; it must not count as
// the request for a verdict.
func TestAnInterruptDoesNotCancelTheVerdictRequest(t *testing.T) {
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	assertBlock(t, h.stop(workerPane, "").stdout, "the task")
	h.hook(workerPane, "interrupt", fixture(t, "interrupt", nil))
	r := h.stop(workerPane, "I looked into it.")
	assertBlock(t, r.stdout, "without a verdict")
	got := h.rows(`SELECT wakes, re, body FROM messages WHERE recipient = 'meta' ORDER BY seq`)
	want := []string{
		"0|" + a["id"].(string) + "|w1: the turn was interrupted (source user, reason stop, via terminal).",
		"0|" + a["id"].(string) + "|I looked into it.",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notes %q, want %q", got, want)
	}
}

// An ask that arrives while a typed prompt's turn runs must not take that
// turn's last message: it is shown when the turn ends.
func TestAnAskArrivingDuringATurnIsNotAnsweredByIt(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.hook(workerPane, "prompt", fixture(t, "user-prompt-submit", nil))
	b := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "task B")
	w := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "100ms")
	r := h.stop(workerPane, "DONE: fixed the typo the user asked about.")
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, b["id"]); got[0] == "answered" {
		t.Fatal("the turn's unrelated DONE answered ask B")
	}
	if got := h.rows(`SELECT count(*) FROM messages WHERE kind = 'reply'`); got[0] != "0" {
		t.Fatalf("%s replies, want none", got[0])
	}
	if w.code != ExitOK || w.stderr != "" {
		t.Fatalf("the waiter woke the session during the turn: %+v", w)
	}
	assertBlock(t, r.stdout, "task B")
	h.stopAgain(workerPane, "DONE: task B finished.")
	got := h.rows(`SELECT m.body, a.body FROM messages m JOIN messages a ON a.message_id = m.re WHERE m.kind = 'reply'`)
	if want := []string{"DONE: task B finished.|task B"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("replies %v, want %v", got, want)
	}
}

// Claude Code runs the stop and wait hooks of one Stop event at the same
// time. Whichever writes first, the stop hook files the turn and shows the
// new ask, and the waiter does not wake the session.
func TestStopAndWaitOfOneStopEvent(t *testing.T) {
	fastWait(t)
	for i := range 20 {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "first task")
			h.showAsks(workerPane)
			b := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "second task")
			in := fixture(t, "stop", map[string]any{"last_assistant_message": "DONE: first task done.", "stop_hook_active": true})
			var stop, wait hookResult
			var wg sync.WaitGroup
			wg.Go(func() { stop = h.hook(workerPane, "stop", in) })
			wg.Go(func() { wait = h.hook(workerPane, "wait", in, "--for", "50ms") })
			wg.Wait()
			assertBlock(t, stop.stdout, "second task")
			if wait != (hookResult{}) {
				t.Fatalf("wait: %+v, want a silent exit 0 at its limit", wait)
			}
			got := h.rows(`SELECT message_id, state FROM messages WHERE kind = 'ask' ORDER BY seq`)
			want := []string{a["id"].(string) + "|answered", b["id"].(string) + "|delivered"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("asks %v, want %v", got, want)
			}
			if got := h.turn("w1"); got != session+"|busy" {
				t.Fatalf("turn %q", got)
			}
		})
	}
}

// A woken turn was shown only a notice, so only a verdict is filed from
// it, and it does not use up the request for a verdict.
func TestAWokenTurnFilesOnlyAVerdict(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	h.showAsks(workerPane)
	h.stopAgain(workerPane, "QUESTION: main or dev?")
	h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "a second task")
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r.code != ExitRefused {
		t.Fatalf("wait: %+v", r)
	}
	r := h.stopAgain(workerPane, "OK.")
	assertBlock(t, r.stdout, "a second task")
	if strings.Contains(r.stdout, "without a verdict") {
		t.Fatalf("asked for a verdict after a woken turn: %s", r.stdout)
	}
	r = h.stopAgain(workerPane, "Working on it.")
	assertBlock(t, r.stdout, "without a verdict")
	got := h.rows(`SELECT kind, wakes, body FROM messages WHERE recipient = 'meta' AND re = ? ORDER BY seq`, a["id"])
	if want := []string{"note|1|QUESTION: main or dev?", "note|0|Working on it."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filed %q, want %q", got, want)
	}
	// A verdict from a woken turn is filed.
	h.stop(workerPane, "DONE")
	h.send(metaPane, "--to", "w1", "--note", "x")
	h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "a third task")
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r.code != ExitRefused {
		t.Fatalf("wait: %+v", r)
	}
	h.stopAgain(workerPane, "DONE: the second task was done in the last turn.")
	if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply' AND recipient = 'lead'`); len(got) != 1 {
		t.Fatalf("replies to lead %v, want the woken turn's DONE", got)
	}
}

func TestWaitWakesAnIdleRoleWithANotice(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	done := make(chan hookResult)
	go func() { done <- h.hook(workerPane, "wait", fixture(t, "stop", nil)) }()
	pid := h.waiterFile(session)
	waitFor(t, func() bool { _, err := os.Stat(pid); return err == nil })
	h.send(leadPane, "--to", "w1", "--note", "quiet")
	select {
	case r := <-done:
		t.Fatalf("woke for a quiet note: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	r := <-done
	if want := (hookResult{ExitRefused, "", "Herdarchy: new mail for w1. It is shown when this turn ends.\n"}); r != want {
		t.Fatalf("got %+v, want %+v", r, want)
	}
	if _, err := os.Stat(pid); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the pid file remains: %v", err)
	}
	if got := h.rows(`SELECT count(*) FROM messages WHERE state = 'sent'`); got[0] != "2" {
		t.Fatalf("%s unread, want the mail left for the Stop hook", got[0])
	}
	if got := h.turn("w1"); got != session+"|woken" {
		t.Fatalf("turn %q", got)
	}
}

func TestWaitDoesNotWakeARunningTurn(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.prompt(workerPane)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "50ms"); r != (hookResult{}) {
		t.Fatalf("got %+v, want a silent exit 0", r)
	}
}

func TestWaitWaitsUntilItsSessionIsRecorded(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	done := make(chan hookResult)
	go func() { done <- h.hook(workerPane, "wait", fixture(t, "session-start", nil)) }()
	select {
	case r := <-done:
		t.Fatalf("woke before the session was recorded: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	h.start(workerPane)
	if r := <-done; r.code != ExitRefused {
		t.Fatalf("got %+v", r)
	}
}

func TestWaitOnePerSession(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	done := make(chan hookResult)
	go func() { done <- h.hook(workerPane, "wait", fixture(t, "stop", nil)) }()
	pid := h.waiterFile(session)
	waitFor(t, func() bool { data, err := os.ReadFile(pid); return err == nil && len(data) > 0 })
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r != (hookResult{}) {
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

// When a new session starts in the pane, the old session's waiter leaves,
// and it never holds up the new session's waiter.
func TestWaitEndsWhenANewSessionStarts(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	old := make(chan hookResult)
	go func() { old <- h.hook(workerPane, "wait", fixture(t, "stop", nil)) }()
	waitFor(t, func() bool { _, err := os.Stat(h.waiterFile(session)); return err == nil })
	newSession := map[string]any{"session_id": "s2"}
	h.hook(workerPane, "start", fixture(t, "session-start", newSession))
	if r := <-old; r != (hookResult{}) {
		t.Fatalf("old waiter: %+v, want a silent exit 0", r)
	}
	if _, err := os.Stat(h.waiterFile(session)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the old pid file remains: %v", err)
	}
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	if r := h.hook(workerPane, "wait", fixture(t, "session-start", newSession)); r.code != ExitRefused {
		t.Fatalf("new waiter: %+v", r)
	}
}

func TestWaitStopsAtItsLimit(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	h.send(metaPane, "--to", "w1", "--note", "quiet")
	start := time.Now()
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "30ms"); r != (hookResult{}) {
		t.Fatalf("got %+v, want a silent exit 0", r)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("waited %v", d)
	}
	if _, err := os.Stat(h.waiterFile(session)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the pid file remains: %v", err)
	}
	if got := h.rows(`SELECT state FROM messages`); got[0] != "sent" {
		t.Fatalf("the quiet note is %s, want it unread", got[0])
	}
}

func TestWaitStopsWhenItsParentIsGone(t *testing.T) {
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
	h.start(workerPane)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r != (hookResult{}) {
		t.Fatalf("got %+v, want a silent exit 0", r)
	}
	if got := h.turn("w1"); got != session+"|idle" {
		t.Fatalf("turn %q, want idle", got)
	}
	if _, err := os.Stat(h.waiterFile(session)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the pid file remains: %v", err)
	}
}

func TestLongMailGoesToAFile(t *testing.T) {
	h := newMailHarness(t)
	body := strings.Repeat("0123456789", 1000) + "END"
	n := h.send(metaPane, "--to", "w1", "--note", body)
	r := h.start(workerPane)
	path := filepath.Join(h.storeRoot(), "mail", n["id"].(string)+".md")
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
