package cli

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// The tests in this file replay the hook inputs that Claude Code 2.1.347
// sent in recorded turn shapes. testdata/hooks/claude-2.1.347-shapes.json
// holds, for each shape, the inputs of the events that the mail hooks run
// at, in the order they came, with the IDs renumbered, no paths and
// placeholder text. A Stop is marked blocked when the recording's own Stop
// hook blocked it: that is why the next Stop of the turn came.

// shapeEvent is one recorded hook input.
type shapeEvent struct {
	Input   map[string]any `json:"input"`
	Blocked bool           `json:"blocked"`
}

// recordedShape returns the recorded hook inputs of shape name.
func recordedShape(t *testing.T, name string) []shapeEvent {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "hooks", "claude-2.1.347-shapes.json"))
	if err != nil {
		t.Fatal(err)
	}
	var shapes map[string][]shapeEvent
	if err := json.Unmarshal(data, &shapes); err != nil {
		t.Fatal(err)
	}
	events, ok := shapes[name]
	if !ok {
		t.Fatalf("no recorded shape %q", name)
	}
	return events
}

// stepOfEvent is the hook step that runs at each event.
var stepOfEvent = map[string]string{
	"SessionStart": "start", "UserPromptSubmit": "prompt", "Stop": "stop",
	"StopFailure": "stopfailure", "Interrupt": "interrupt",
}

// replay runs the hook step of ev in pane, with fields of its input
// replaced by set.
func (h *harness) replay(pane string, ev shapeEvent, set map[string]any) hookResult {
	h.t.Helper()
	in := maps.Clone(ev.Input)
	maps.Copy(in, set)
	data, err := json.Marshal(in)
	if err != nil {
		h.t.Fatal(err)
	}
	return h.hook(pane, stepOfEvent[in["hook_event_name"].(string)], string(data))
}

// saying sets the last message of a Stop.
func saying(last string) map[string]any {
	return map[string]any{"last_assistant_message": last}
}

// stateOf returns the state of message m.
func (h *harness) stateOf(m map[string]any) string {
	h.t.Helper()
	return h.rows(`SELECT state FROM messages WHERE message_id = ?`, m["id"])[0]
}

// assertHeld checks the turn record of w1: busy and holding ask, or idle
// with no ask when ask is nil.
func (h *harness) assertHeld(when string, ask map[string]any) {
	h.t.Helper()
	want, wantAsk := session+"|idle", ""
	if ask != nil {
		want, wantAsk = session+"|busy", ask["id"].(string)
	}
	if got, held := h.turn("w1"), h.heldAsk("w1"); got != want || held != wantAsk {
		h.t.Fatalf("%s: turn %q holding %q, want %q holding %q", when, got, held, want, wantAsk)
	}
}

// showThenFailStop shows the oldest unread ask to a turn in workerPane and
// fails the Stop hook at the end of that turn on a locked store. The store
// still records the turn as running and holding the ask.
func (h *harness) showThenFailStop() {
	h.t.Helper()
	h.showAsks(workerPane)
	saved := hookAttempts
	hookAttempts = 1
	defer func() { hookAttempts = saved }()
	unlock := storetest.LockExclusive(h.t, h.storeRoot())
	defer unlock()
	if r := h.stopAgain(workerPane, "DONE: deleted the release branch."); r.code != ExitError {
		h.t.Fatalf("the Stop on a locked store: %+v, want exit 1", r)
	}
}

// waitWakes runs a waiter of w1 and reports whether it woke the session
// before its limit. At its limit, a waiter wakes an idle session once.
func (h *harness) waitWakes() bool {
	h.t.Helper()
	r := h.hook(workerPane, "wait", fixture(h.t, "stop", nil), "--for", "1s")
	if r.code == ExitRefused {
		return strings.Contains(r.stderr, "new mail")
	}
	if r != (hookResult{}) {
		h.t.Fatalf("wait: %+v", r)
	}
	return false
}

// releasedNote is the note that tells meta its ask a is shown again
// because the turn it was shown to ended without filing an answer.
func releasedNote(a map[string]any) string {
	return "meta|0|w1: your ask " + a["id"].(string) + " is shown again, because the turn it was shown to ended without filing an answer."
}

// Shape 1, a typed turn, and shape 5b, a turn that a task notification
// starts while the session is idle, each have a prompt ID of their own.
// After the Stop hook at the end of an earlier turn failed, the store still
// records that turn as running and holding its ask: the waiter does not
// wake the role, and the new turn's UserPromptSubmit changes nothing. The
// new turn's Stop returns the ask to unread mail, tells the asker, files
// nothing on it, and shows it again. a13bb88 released the ask at
// UserPromptSubmit instead, which runs inside a turn too (shape 4).
func TestATurnOfAnotherPromptReleasesTheHeldAsk(t *testing.T) {
	cases := map[string][]shapeEvent{
		"1 typed turn":                    recordedShape(t, "1"),
		"5b task notification while idle": recordedShape(t, "4")[4:],
	}
	for name, events := range cases {
		t.Run(name, func(t *testing.T) {
			fastWait(t)
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Delete the release branch.")
			h.showThenFailStop()
			h.assertHeld("after the failed Stop", a)
			if h.waitWakes() {
				t.Fatal("the waiter woke a role recorded as running")
			}
			if r := h.replay(workerPane, events[0], nil); r != (hookResult{}) {
				t.Fatalf("UserPromptSubmit: %+v, want nothing", r)
			}
			h.assertHeld("after UserPromptSubmit", a)
			r := h.replay(workerPane, events[1], saying("DONE: counted to 150 for the user."))
			assertBlock(t, r.stdout, filedOnAsk(a, "meta"))
			if got := h.rows(`SELECT count(*) FROM messages WHERE kind = 'reply'`); got[0] != "0" {
				t.Fatal("the new turn's DONE was filed as a reply")
			}
			if got := h.rows(`SELECT recipient, wakes, body FROM messages WHERE sender = 'w1'`); !reflect.DeepEqual(got, []string{releasedNote(a)}) {
				t.Fatalf("notes %q, want %q", got, releasedNote(a))
			}
			h.assertHeld("after the new turn's Stop", a)
			h.replay(workerPane, events[1], map[string]any{"last_assistant_message": "DONE: deleted it.", "stop_hook_active": true})
			if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply' AND re = ?`, a["id"]); !reflect.DeepEqual(got, []string{"DONE: deleted it."}) {
				t.Fatalf("replies %q, want the DONE of the turn that was shown the ask", got)
			}
		})
	}
}

// Shape 2: the Stop block shows an ask, and the next Stop of the same
// prompt ID files the turn's last message on it. This is what a13bb88 did
// too; the test pins it with the recorded inputs.
func TestABlockedTurnFilesOnTheAskItWasShown(t *testing.T) {
	events := recordedShape(t, "2")
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
	h.replay(workerPane, events[0], nil)
	assertBlock(t, h.replay(workerPane, events[1], saying("OK.")).stdout, filedOnAsk(a, "meta"))
	assertBlock(t, h.replay(workerPane, events[2], saying("DONE: built.")).stdout, "")
	if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply' AND re = ?`, a["id"]); !reflect.DeepEqual(got, []string{"DONE: built."}) {
		t.Fatalf("replies %q", got)
	}
	h.assertHeld("after the turn", nil)
}

// sendAsks sends n asks from meta to w1.
func (h *harness) sendAsks(n int) []map[string]any {
	h.t.Helper()
	var asks []map[string]any
	for i := range n {
		asks = append(asks, h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", fmt.Sprintf("task %d", i+1)))
	}
	return asks
}

// assertAnswered checks that the first n of asks are answered, each by
// "DONE: task I.", and the rest are unread.
func (h *harness) assertAnswered(asks []map[string]any, n int) {
	h.t.Helper()
	for i, a := range asks {
		want := "sent"
		if i < n {
			want = "answered"
			if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply' AND re = ?`, a["id"]); !reflect.DeepEqual(got, []string{fmt.Sprintf("DONE: task %d.", i+1)}) {
				h.t.Fatalf("replies to ask %d: %q", i+1, got)
			}
		}
		if got := h.stateOf(a); got != want {
			h.t.Fatalf("ask %d is %s, want %s", i+1, got, want)
		}
	}
}

// Shape 3: Claude Code overrides the 9th block after 8 continuations in a
// row that call no tool. The recording hook blocked every Stop; here it
// stands for another Stop hook that blocks them all. This hook blocks only
// at the first 8 Stops of the turn, and at the 9th files the last message
// on the 8th ask and blocks no more: Claude Code follows every block of
// this hook. In 3a and 3c Claude Code overrides the other hook's last
// block and the turn ends with no event; the store records no turn
// running, so the waiter wakes the session for the asks left. a13bb88
// blocked at the 9th Stop.
func TestStopBlocksAtMostEightTimesATurn(t *testing.T) {
	for _, name := range []string{"3a", "3b", "3c"} {
		t.Run(name, func(t *testing.T) {
			fastWait(t)
			events := recordedShape(t, name)
			h := newMailHarness(t)
			asks := h.sendAsks(10)
			h.replay(workerPane, events[0], nil)
			for i, ev := range events[1:] {
				stop := i + 1
				r := h.replay(workerPane, ev, saying(fmt.Sprintf("DONE: task %d.", stop-1)))
				if r.code != ExitOK || (r.stdout != "") != (stop <= 8) {
					t.Fatalf("Stop %d: %+v, want a block only at Stops 1 to 8", stop, r)
				}
			}
			h.assertAnswered(asks, 8)
			h.assertHeld("after the turn", nil)
			if !h.waitWakes() {
				t.Fatal("the waiter did not wake the session for the asks left")
			}
		})
	}
}

// Every Stop of a turn counts, also one that only another Stop hook
// blocked: here the other hook blocks Stops 1 to 3 while this hook has no
// mail, and this hook blocks Stops 4 to 8 only. a13bb88 counted nothing
// and blocked at the 9th Stop.
func TestStopsThatAnotherHookBlockedCount(t *testing.T) {
	events := recordedShape(t, "3a")
	h := newMailHarness(t)
	h.replay(workerPane, events[0], nil)
	for i, ev := range events[1:4] {
		if r := h.replay(workerPane, ev, saying("Working.")); r != (hookResult{}) {
			t.Fatalf("Stop %d without mail: %+v", i+1, r)
		}
	}
	asks := h.sendAsks(10)
	for i, ev := range events[4:] {
		stop := i + 4
		r := h.replay(workerPane, ev, saying(fmt.Sprintf("DONE: task %d.", stop-4)))
		if r.code != ExitOK || (r.stdout != "") != (stop <= 8) {
			t.Fatalf("Stop %d: %+v, want a block only at Stops 4 to 8", stop, r)
		}
	}
	h.assertAnswered(asks, 5)
	h.assertHeld("after the turn", nil)
}

// CLAUDE_CODE_STOP_HOOK_BLOCK_CAP lowers the limit when it is set below 8.
// A higher, empty or malformed value leaves it at 8.
func TestALowerBlockCapFromTheEnvironment(t *testing.T) {
	for value, limit := range map[string]int{"3": 3, "1": 1, "20": 8, "0": 8, "x": 8} {
		t.Run(value, func(t *testing.T) {
			events := recordedShape(t, "3a")
			h := newMailHarness(t)
			h.hookEnv = map[string]string{"CLAUDE_CODE_STOP_HOOK_BLOCK_CAP": value}
			asks := h.sendAsks(10)
			h.replay(workerPane, events[0], nil)
			for i, ev := range events[1:] {
				stop := i + 1
				r := h.replay(workerPane, ev, saying(fmt.Sprintf("DONE: task %d.", stop-1)))
				if (r.stdout != "") != (stop <= limit) {
					t.Fatalf("Stop %d: %+v, want a block only at Stops 1 to %d", stop, r, limit)
				}
			}
			h.assertAnswered(asks, limit)
		})
	}
}

// Shapes 4 and 4b: the user types into the pane while the turn that holds
// an ask runs. Claude Code runs UserPromptSubmit at once, with the running
// turn's prompt ID, and the turn takes the input in (4) or runs it as a
// turn of its own after its Stop (4b). The UserPromptSubmit changes
// nothing, and the Stop of the same prompt ID files on the ask; that last
// message may answer the typed input as well. The turn of 4b that runs the
// typed input has no UserPromptSubmit, and its Stop files nothing. a13bb88
// released the ask at the typed UserPromptSubmit and filed the DONE
// nowhere.
func TestInputTakenInByARunningTurnLeavesItsAsk(t *testing.T) {
	for _, name := range []string{"4", "4b"} {
		t.Run(name, func(t *testing.T) {
			events := recordedShape(t, name)
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
			h.replay(workerPane, events[0], nil)
			assertBlock(t, h.replay(workerPane, events[1], saying("OK.")).stdout, filedOnAsk(a, "meta"))
			if r := h.replay(workerPane, events[2], nil); r != (hookResult{}) {
				t.Fatalf("the typed UserPromptSubmit: %+v, want nothing", r)
			}
			h.assertHeld("after the typed UserPromptSubmit", a)
			assertBlock(t, h.replay(workerPane, events[3], saying("DONE: built.")).stdout, "")
			if got := h.stateOf(a); got != "answered" {
				t.Fatalf("the ask is %s, want answered", got)
			}
			b := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "Build the lexer.")
			for _, ev := range events[4:] {
				r := h.replay(workerPane, ev, saying("DONE: answered the typed question."))
				if ev.Input["hook_event_name"] == "Stop" {
					assertBlock(t, r.stdout, filedOnAsk(b, "lead"))
				}
			}
			if got := h.rows(`SELECT count(*) FROM messages WHERE kind = 'reply'`); got[0] != "1" {
				t.Fatalf("%s replies, want only the one on the ask", got[0])
			}
		})
	}
}

// Shapes 5a and 11b: a background task finishes, or a waiter wakes the
// session, while a turn runs a tool. The turn takes the notification in,
// and Claude Code runs UserPromptSubmit with the running turn's prompt ID:
// it shows the unread replies and notes, and the turn's Stop shows the ask.
// In these recorded shapes no ask is held when the UserPromptSubmit runs,
// so a13bb88 did the same; shape 4 covers a held ask.
func TestANotificationTakenInByARunningTurn(t *testing.T) {
	for _, name := range []string{"5a", "11b"} {
		t.Run(name, func(t *testing.T) {
			events := recordedShape(t, name)
			h := newMailHarness(t)
			h.replay(workerPane, events[0], nil)
			n := h.send(leadPane, "--to", "w1", "--note", "Use the new API.")
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
			if r := h.replay(workerPane, events[1], nil); !strings.Contains(r.stdout, "--- note "+n["id"].(string)) {
				t.Fatalf("the notification's UserPromptSubmit: %+v, want the note shown", r)
			}
			assertBlock(t, h.replay(workerPane, events[2], saying("Background task done.")).stdout, filedOnAsk(a, "meta"))
		})
	}
}

// Shape 11b after shape 3b: the turn goes on past its 9th Stop because
// another Stop hook blocks it, and this hook recorded no turn running at
// that Stop. A waiter then wakes the session for new mail, and the running
// turn takes the wake in, with its prompt ID: the count of its Stops goes
// on, so this hook does not block its later Stops. The turn that the
// next wake starts shows the ask (11a). a13bb88 blocked at the 10th Stop.
func TestAWakeTakenInByARunningTurnKeepsItsStopCount(t *testing.T) {
	fastWait(t)
	events := recordedShape(t, "3b")
	h := newMailHarness(t)
	h.replay(workerPane, events[0], nil)
	for _, ev := range events[1:10] {
		h.replay(workerPane, ev, saying("Working."))
	}
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
	if !h.waitWakes() {
		t.Fatal("the waiter did not wake the session")
	}
	running := map[string]any{"prompt_id": events[0].Input["prompt_id"]}
	h.replay(workerPane, recordedShape(t, "11b")[1], running)
	for i, ev := range events[10:] {
		if r := h.replay(workerPane, ev, saying("Working.")); r != (hookResult{}) {
			t.Fatalf("Stop %d: %+v, want no block", i+10, r)
		}
	}
	if !h.waitWakes() {
		t.Fatal("the waiter did not wake the session after the turn")
	}
	woken := recordedShape(t, "11a")[2:]
	h.replay(workerPane, woken[0], nil)
	assertBlock(t, h.replay(workerPane, woken[1], saying("Woken.")).stdout, filedOnAsk(a, "meta"))
}

// Shapes 6a and 7: the user presses Esc, or the API fails, in a turn of a
// prompt ID of its own. After a failed Stop, the store still records an
// earlier turn as running and holding its ask: the Interrupt or
// StopFailure returns that ask to unread mail and tells its asker, and its
// own note goes to the role's parent. a13bb88 released the ask at the
// UserPromptSubmit before.
func TestATurnEndOfAnotherPromptReleasesTheHeldAsk(t *testing.T) {
	cases := map[string]struct {
		events []shapeEvent
		note   string
	}{
		"6a Esc":      {recordedShape(t, "6a"), "meta|0|w1: the turn was interrupted (source user, reason stop, via terminal)."},
		"7 API error": {recordedShape(t, "7")[1:], "meta|1|w1 stopped on an API error: model_not_found\nLast message: API Error: example."},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Delete the release branch.")
			h.showThenFailStop()
			h.replay(workerPane, tc.events[0], nil)
			h.assertHeld("after UserPromptSubmit", a)
			if r := h.replay(workerPane, tc.events[1], nil); r != (hookResult{}) {
				t.Fatalf("got %+v", r)
			}
			h.assertHeld("after the turn", nil)
			if got := h.stateOf(a); got != "sent" {
				t.Fatalf("the ask is %s, want unread", got)
			}
			got := h.rows(`SELECT recipient, wakes, body FROM messages WHERE sender = 'w1' ORDER BY seq`)
			if want := []string{releasedNote(a), tc.note}; !reflect.DeepEqual(got, want) {
				t.Fatalf("notes %q, want %q", got, want)
			}
		})
	}
}

// Shape 6b: Esc in the continuation after a block. The Interrupt has the
// held turn's prompt ID and sets the ask aside, as a13bb88 did.
func TestAnInterruptOfTheHeldTurnSetsTheAskAside(t *testing.T) {
	events := recordedShape(t, "6b")
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
	h.replay(workerPane, events[0], nil)
	assertBlock(t, h.replay(workerPane, events[1], saying("OK.")).stdout, filedOnAsk(a, "meta"))
	h.replay(workerPane, events[2], nil)
	h.assertHeld("after the Interrupt", nil)
	if got := h.stateOf(a); got != "delivered" {
		t.Fatalf("the ask is %s, want it set aside", got)
	}
	got := h.rows(`SELECT recipient, re, body FROM messages WHERE sender = 'w1'`)
	want := []string{"meta|" + a["id"].(string) + "|w1: the turn was interrupted (source user, reason stop, via terminal).\n" +
		"Your ask " + a["id"].(string) + " is set aside: it is shown again at the next Stop of this session."}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notes %q, want %q", got, want)
	}
}

// Shape 8: compaction. Between turns (8a) it has a prompt ID of its own
// and shows no ask, not even one that an earlier turn still holds after a
// failed Stop. Within a turn (8b, 8c) it has the turn's prompt ID, and
// shows the ask that the turn holds again. a13bb88 showed a held ask at
// every compaction of the session.
func TestCompactionShowsTheAskOnlyInItsTurn(t *testing.T) {
	t.Run("8a between turns", func(t *testing.T) {
		events := recordedShape(t, "8a")
		h := newMailHarness(t)
		a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
		h.showThenFailStop()
		if r := h.replay(workerPane, events[0], nil); r != (hookResult{}) {
			t.Fatalf("compaction between turns: %+v, want nothing", r)
		}
		h.replay(workerPane, events[1], nil)
		assertBlock(t, h.replay(workerPane, events[2], saying("OK.")).stdout, filedOnAsk(a, "meta"))
	})
	t.Run("8b in a turn without an ask", func(t *testing.T) {
		events := recordedShape(t, "8b")
		h := newMailHarness(t)
		h.replay(workerPane, events[0], nil)
		h.replay(workerPane, events[1], nil)
		a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
		for _, ev := range events[2:5] {
			if r := h.replay(workerPane, ev, nil); r != (hookResult{}) {
				t.Fatalf("compaction: %+v, want nothing", r)
			}
		}
		assertBlock(t, h.replay(workerPane, events[5], saying("OK.")).stdout, filedOnAsk(a, "meta"))
	})
	t.Run("8c in the continuation after a block", func(t *testing.T) {
		events := recordedShape(t, "8c")
		h := newMailHarness(t)
		a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
		h.replay(workerPane, events[0], nil)
		assertBlock(t, h.replay(workerPane, events[1], saying("OK.")).stdout, filedOnAsk(a, "meta"))
		for _, ev := range events[2:5] {
			if r := h.replay(workerPane, ev, nil); !strings.HasPrefix(r.stdout, compactedNotice) || !strings.Contains(r.stdout, filedOnAsk(a, "meta")) {
				t.Fatalf("compaction: %+v, want the ask shown again", r)
			}
		}
		assertBlock(t, h.replay(workerPane, events[5], saying("DONE: built.")).stdout, "")
		if got := h.stateOf(a); got != "answered" {
			t.Fatalf("the ask is %s, want answered", got)
		}
	})
}

// Shape 9: /clear starts a new session, which has no prompt ID at its
// start; the ask that the old session was shown goes back to unread mail,
// as a13bb88 did.
func TestClearReturnsTheAsk(t *testing.T) {
	events := recordedShape(t, "9")
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
	h.showAsks(workerPane)
	h.replay(workerPane, events[0], nil)
	if got := h.stateOf(a); got != "sent" {
		t.Fatalf("the ask is %s, want unread", got)
	}
	if got, want := h.turn("w1"), events[0].Input["session_id"].(string)+"|idle"; got != want {
		t.Fatalf("turn %q, want %q", got, want)
	}
}

// Shape 10: a session that was killed while its turn held an ask, and is
// resumed with the same ID, gets the ask again at the Stop of its next
// turn (10b); after /exit no ask is held (10a). a13bb88 did the same.
func TestResumeAfterAKillReturnsTheAsk(t *testing.T) {
	t.Run("10b kill in the continuation", func(t *testing.T) {
		events := recordedShape(t, "10b")
		h := newMailHarness(t)
		a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
		h.replay(workerPane, events[0], nil)
		assertBlock(t, h.replay(workerPane, events[1], saying("OK.")).stdout, filedOnAsk(a, "meta"))
		h.replay(workerPane, events[2], nil)
		h.assertHeld("after the resume", nil)
		if got := h.stateOf(a); got != "sent" {
			t.Fatalf("the ask is %s, want unread", got)
		}
		h.replay(workerPane, events[3], nil)
		assertBlock(t, h.replay(workerPane, events[4], saying("DONE: fixed the typo.")).stdout, filedOnAsk(a, "meta"))
		if got := h.rows(`SELECT count(*) FROM messages WHERE kind = 'reply'`); got[0] != "0" {
			t.Fatal("the resumed session's typed turn answered the ask")
		}
	})
	t.Run("10a exit", func(t *testing.T) {
		events := recordedShape(t, "10a")
		h := newMailHarness(t)
		for _, ev := range events {
			if r := h.replay(workerPane, ev, saying("OK.")); r != (hookResult{}) {
				t.Fatalf("%s: %+v", ev.Input["hook_event_name"], r)
			}
		}
		h.assertHeld("after the turn", nil)
	})
}

// Shapes 11a and 11c: a waiter wakes the idle session. The woken turn has
// a prompt ID of its own, and its first Stop has stop_hook_active set: it
// files nothing, and shows the ask that it was woken for. a13bb88 did the
// same.
func TestAWokenTurnHasAPromptOfItsOwn(t *testing.T) {
	for _, name := range []string{"11a", "11c"} {
		t.Run(name, func(t *testing.T) {
			fastWait(t)
			events := recordedShape(t, name)
			h := newMailHarness(t)
			h.replay(workerPane, events[0], nil)
			h.replay(workerPane, events[1], saying("OK."))
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
			if !h.waitWakes() {
				t.Fatal("the waiter did not wake the session")
			}
			h.replay(workerPane, events[2], nil)
			assertBlock(t, h.replay(workerPane, events[3], saying("DONE: woken.")).stdout, filedOnAsk(a, "meta"))
			h.replay(workerPane, events[3], saying("DONE: built."))
			if got := h.rows(`SELECT body FROM messages WHERE kind = 'reply'`); !reflect.DeepEqual(got, []string{"DONE: built."}) {
				t.Fatalf("replies %q", got)
			}
		})
	}
}

// Shape 12: the ask that a turn holds is no longer open when the turn
// ends: its asker closed it, or the agent answered it with mail send --re.
// The turn's last message goes to the asker in a note on the ask that
// wakes nobody. a13bb88 filed it nowhere.
func TestALastMessageOnAnAskThatLeftGoesToTheAsker(t *testing.T) {
	cases := map[string]struct {
		leave func(h *harness, a map[string]any)
		state string
	}{
		"closed by the asker": {func(h *harness, a map[string]any) {
			storetest.Exec(h.t, h.storeRoot(), fmt.Sprintf(`UPDATE messages SET state = 'closed' WHERE message_id = '%s'`, a["id"]))
		}, "closed"},
		"answered with mail send": {func(h *harness, a map[string]any) {
			h.send(workerPane, "--re", a["id"].(string), "Deleted.")
		}, "answered"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			events := recordedShape(t, "2")
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Delete the release branch.")
			h.replay(workerPane, events[0], nil)
			assertBlock(t, h.replay(workerPane, events[1], saying("OK.")).stdout, filedOnAsk(a, "meta"))
			tc.leave(h, a)
			assertBlock(t, h.replay(workerPane, events[2], saying("DONE: deleted the release branch.")).stdout, "")
			got := h.rows(`SELECT recipient, kind, wakes, re, body FROM messages WHERE sender = 'w1' AND kind = 'note'`)
			want := []string{"meta|note|0|" + a["id"].(string) + "|w1's turn on your ask " + a["id"].(string) +
				" ended after the ask was " + tc.state + ": DONE: deleted the release branch."}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("notes %q, want %q", got, want)
			}
			h.assertHeld("after the turn", nil)
		})
	}
}

// Stop, StopFailure and Interrupt input names the turn with prompt_id in
// Claude Code 2.1.347. Input without one is a fault, and changes nothing.
// a13bb88 did not read prompt_id.
func TestATurnEndWithoutAPromptIDIsAFault(t *testing.T) {
	for _, step := range []string{"stop", "stopfailure", "interrupt"} {
		t.Run(step, func(t *testing.T) {
			h := newMailHarness(t)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "Build the parser.")
			h.showAsks(workerPane)
			r := h.hook(workerPane, step, fixture(t, fixtureOf[step], map[string]any{"prompt_id": nil}))
			if r.code != ExitError || r.stdout != "" || !strings.Contains(r.stderr, "no prompt_id") || !strings.Contains(r.stderr, "2.1.347") {
				t.Fatalf("got %+v, want exit 1 naming the missing prompt_id", r)
			}
			h.assertHeld("after the fault", a)
			if got := h.rows(`SELECT count(*) FROM messages WHERE sender = 'w1'`); got[0] != "0" {
				t.Fatal("the fault filed mail")
			}
		})
	}
}
