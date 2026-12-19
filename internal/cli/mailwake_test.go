package cli

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// promptWithWaiter starts a turn of w1 as Claude Code does: the waiter of
// its UserPromptSubmit runs beside it and outlives the turn. It returns the
// waiter's result. The test ends only after the waiter, which wakes or
// reaches the harness's bound.
func (h *harness) promptWithWaiter() <-chan hookResult {
	h.t.Helper()
	in := fixture(h.t, "user-prompt-submit", nil)
	done := make(chan hookResult, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done <- h.hook(workerPane, "wait", in)
	}()
	h.t.Cleanup(func() { <-ended })
	h.prompt(workerPane)
	return done
}

// assertAsleep checks that the waiter has not woken the session yet.
func assertAsleep(t *testing.T, waiter <-chan hookResult, why string) {
	t.Helper()
	select {
	case r := <-waiter:
		t.Fatalf("%s: %+v", why, r)
	case <-time.After(200 * time.Millisecond):
	}
}

// assertWoken checks that the waiter wakes the session for mail.
func assertWoken(t *testing.T, waiter <-chan hookResult, why string) {
	t.Helper()
	if r := <-waiter; r.code != ExitRefused || !strings.Contains(r.stderr, "new mail") {
		t.Fatalf("%s: %+v", why, r)
	}
}

// An API error ends a woken turn before its first Stop, so the ask that
// the turn was woken for was never shown and stays unread. The asker hears
// of the error once, in a note that wakes it. The waiter does not wake the
// role again for the mail it had when the error came: each such wake ran
// into the same error, and each error woke the asker again. Mail sent after
// the error wakes the role, and an error in that turn tells the asker in a
// note that wakes nobody. A Stop, which only a turn that reached the API
// runs, ends the episode: the mail left wakes the role again.
func TestAnAPIErrorEpisodeWakesTheAskerOnce(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "A: build the parser")
	if !h.waitWakes() {
		t.Fatal("the waiter did not wake the session for A")
	}
	waiter := h.promptWithWaiter()
	if r := h.endTurn(workerPane, "stopfailure", nil); r != (hookResult{}) {
		t.Fatalf("the first StopFailure: %+v", r)
	}
	assertAsleep(t, waiter, "the waiter woke the role again for A, which it had before the API error")
	b := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "B: try again")
	assertWoken(t, waiter, "the waiter did not wake the role for B, sent after the API error")
	waiter = h.promptWithWaiter()
	if r := h.endTurn(workerPane, "stopfailure", nil); r != (hookResult{}) {
		t.Fatalf("the second StopFailure: %+v", r)
	}
	assertAsleep(t, waiter, "the waiter woke the role again for A and B after the second API error")
	got := h.rows(`SELECT recipient, wakes, body FROM messages WHERE sender = 'w1' AND kind = 'note' ORDER BY seq`)
	body := "w1 stopped on an API error: rate_limit\nDetails: 429 Too Many Requests\nLast message: API Error: Rate limit reached" +
		fmt.Sprintf(silencedNote, "w1", markAtStart)
	if want := []string{"lead|1|" + body, "lead|0|" + body}; !reflect.DeepEqual(got, want) {
		t.Fatalf("notes %q, want one that wakes the asker, then one that wakes nobody: %q", got, want)
	}
	if h.stateOf(a) != "sent" || h.stateOf(b) != "sent" {
		t.Fatalf("A is %s and B %s, want both unread", h.stateOf(a), h.stateOf(b))
	}
	// A typed turn reaches the API: its Stop shows A and ends the episode,
	// and the waiter wakes the role for B.
	h.prompt(workerPane)
	assertBlock(t, h.stop(workerPane, "A typed turn ends.").stdout, filedOnAsk(a, "lead"))
	assertBlock(t, h.stopAgain(workerPane, "DONE: parser built.").stdout, "")
	assertWoken(t, waiter, "the waiter did not wake the role for B after a turn ended with a Stop")
	h.prompt(workerPane)
	if r := h.endTurn(workerPane, "stopfailure", nil); r != (hookResult{}) {
		t.Fatalf("the StopFailure of a new episode: %+v", r)
	}
	got = h.rows(`SELECT wakes FROM messages WHERE sender = 'w1' AND kind = 'note' ORDER BY seq DESC LIMIT 1`)
	if !reflect.DeepEqual(got, []string{"1"}) {
		t.Fatalf("the note of a new episode wakes %q, want it to wake the asker", got)
	}
}

// Mail that arrives while a turn runs wakes the role when that turn ends on
// an API error: the mark of the error is taken at the turn's start. Here a
// worker files DONE to meta while meta's turn runs, and that turn fails.
func TestMailDuringAFailedTurnWakesTheRole(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(metaPane)
	h.start(workerPane)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	h.prompt(workerPane)
	h.stopAgain(workerPane, "Working.")
	h.prompt(metaPane)
	h.stopAgain(workerPane, "DONE: the task is finished.")
	h.endTurn(metaPane, "stopfailure", nil)
	r := h.hook(metaPane, "wait", fixture(t, "stop", nil), "--for", "1s")
	if want := (hookResult{ExitRefused, "", fmt.Sprintf(wakeNotice, "meta")}); r != want {
		t.Fatalf("meta's waiter after the failed turn: %+v, want the wake for new mail %+v", r, want)
	}
}

// A turn that the waiter woke starts when the waiter wakes it: when it ends
// on an API error, the mail it was woken for does not wake the role again,
// and the waiter only wakes the session at its limit.
func TestAFailedWokenTurnIsNotWokenAgainForItsMail(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "A: build the parser")
	if !h.waitWakes() {
		t.Fatal("the waiter did not wake the session for A")
	}
	h.prompt(workerPane)
	h.endTurn(workerPane, "stopfailure", nil)
	r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "300ms")
	if want := (hookResult{ExitRefused, "", fmt.Sprintf(rearmNotice, "w1")}); r != want {
		t.Fatalf("the waiter after the failed woken turn: %+v, want only the wake at its limit %+v", r, want)
	}
}

// unrecordedTurn gives the next turn in the worker pane a prompt ID that no
// prompt hook ran for, as a turn that starts without UserPromptSubmit has.
func unrecordedTurn(h *harness) {
	h.prompts = map[string]string{workerPane: "00000000-0000-4000-a000-000000000099"}
}

// An API error marks the mail that was unread when its turn started: that
// mail does not wake the role again, and the note says so. Mail sent while
// the turn ran wakes the role, and the note says nothing of it. A Stop that
// keeps the turn going keeps its start, and records it as its own time when
// no hook recorded one. When no start of the turn was recorded, the mark is
// taken at the error.
func TestAnAPIErrorMarksTheMailOfItsTurnsStart(t *testing.T) {
	rearm := hookResult{ExitRefused, "", fmt.Sprintf(rearmNotice, "w1")}
	woken := hookResult{ExitRefused, "", fmt.Sprintf(wakeNotice, "w1")}
	ask := func(h *harness, body string) map[string]any {
		return h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", body)
	}
	for _, c := range []struct {
		name     string
		run      func(h *harness)
		silenced bool
		want     hookResult
	}{
		{"mail sent while the turn ran", func(h *harness) {
			h.prompt(workerPane)
			ask(h, "B: mid-turn mail")
		}, false, woken},
		{"mail older than a typed turn", func(h *harness) {
			ask(h, "A: older mail")
			h.prompt(workerPane)
		}, true, rearm},
		{"mail older than a turn that a Stop kept going", func(h *harness) {
			a := ask(h, "A: older mail")
			ask(h, "C: older mail")
			h.prompt(workerPane)
			assertBlock(h.t, h.stop(workerPane, "Looking.").stdout, a["id"].(string))
		}, true, rearm},
		{"mail sent before a Stop kept the turn going", func(h *harness) {
			h.prompt(workerPane)
			a := ask(h, "A: mid-turn mail")
			ask(h, "C: mid-turn mail")
			assertBlock(h.t, h.stop(workerPane, "Looking.").stdout, a["id"].(string))
		}, false, woken},
		{"mail older than the block of a turn that no prompt hook recorded", func(h *harness) {
			a := ask(h, "A: older mail")
			ask(h, "C: older mail")
			unrecordedTurn(h)
			assertBlock(h.t, h.stop(workerPane, "Looking.").stdout, a["id"].(string))
		}, true, rearm},
		{"mail sent after the block of a turn that no prompt hook recorded", func(h *harness) {
			a := ask(h, "A: older mail")
			ask(h, "C: older mail")
			unrecordedTurn(h)
			assertBlock(h.t, h.stop(workerPane, "Looking.").stdout, a["id"].(string))
			ask(h, "B: mail after the block")
		}, true, woken},
		{"no recorded start of the turn", func(h *harness) {
			ask(h, "A: older mail")
		}, true, rearm},
		{"typed turn after a woken turn that never started", func(h *harness) {
			ask(h, "A: first mail")
			if !h.waitWakes() {
				h.t.Fatal("the waiter did not wake the session for A")
			}
			ask(h, "B: mail before the typed turn")
			h.prompt(workerPane)
		}, true, rearm},
		{"mail during a typed turn after a woken turn that never started", func(h *harness) {
			ask(h, "A: first mail")
			if !h.waitWakes() {
				h.t.Fatal("the waiter did not wake the session for A")
			}
			ask(h, "B: mail before the typed turn")
			h.prompt(workerPane)
			ask(h, "C: mail during the typed turn")
		}, true, woken},
		{"typed turn after an earlier turn whose Stop hook failed", func(h *harness) {
			h.prompt(workerPane)
			h.failStop("Turn 1 ends.")
			ask(h, "B: mail before the typed turn")
			h.prompt(workerPane)
		}, true, rearm},
		{"mail during a typed turn after an earlier turn whose Stop hook failed", func(h *harness) {
			h.prompt(workerPane)
			h.failStop("Turn 1 ends.")
			ask(h, "B: mail before the typed turn")
			h.prompt(workerPane)
			ask(h, "C: mail during the typed turn")
		}, true, woken},
		{"message typed mid-turn keeps the running turn's start", func(h *harness) {
			h.prompt(workerPane)
			ask(h, "B: mail before the mid-turn message")
			h.hook(workerPane, "prompt", h.turnInput(workerPane, "user-prompt-submit", nil))
		}, false, woken},
		{"unrecorded turn after a failed Stop records its own start at its block", func(h *harness) {
			h.prompt(workerPane)
			h.failStop("Turn 1 ends.")
			a := ask(h, "A: older mail")
			ask(h, "C: mail before the unrecorded turn's block")
			unrecordedTurn(h)
			assertBlock(h.t, h.stop(workerPane, "Looking.").stdout, a["id"].(string))
		}, true, rearm},
		{"unrecorded turn after an unstarted woken turn does not inherit the wake's start", func(h *harness) {
			ask(h, "A: first mail")
			if !h.waitWakes() {
				h.t.Fatal("the waiter did not wake the session for A")
			}
			ask(h, "B: mail before the unrecorded turn")
			unrecordedTurn(h)
		}, true, rearm},
		{"unrecorded turn after an unstarted woken turn records its own start at its block", func(h *harness) {
			a := ask(h, "A: first mail")
			if !h.waitWakes() {
				h.t.Fatal("the waiter did not wake the session for A")
			}
			ask(h, "B: mail before the unrecorded turn's block")
			unrecordedTurn(h)
			assertBlock(h.t, h.stop(workerPane, "Looking.").stdout, a["id"].(string))
		}, true, rearm},
	} {
		t.Run(c.name, func(t *testing.T) {
			fastWait(t)
			h := newMailHarness(t)
			h.start(workerPane)
			c.run(h)
			h.endTurn(workerPane, "stopfailure", nil)
			note := h.rows(`SELECT body FROM messages WHERE sender = 'w1' AND kind = 'note' ORDER BY seq DESC LIMIT 1`)[0]
			if got := strings.Contains(note, "is not woken again"); got != c.silenced {
				t.Fatalf("the note %q says that unread mail does not wake w1: %v, want %v", note, got, c.silenced)
			}
			if r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "300ms"); r != c.want {
				t.Fatalf("the waiter after the API error: %+v, want %+v", r, c.want)
			}
		})
	}
}

// After an API error the note says nothing of unread mail when the role
// has none that wakes it.
func TestAnAPIErrorNoteWithNoUnreadMail(t *testing.T) {
	h := newMailHarness(t)
	h.prompt(workerPane)
	h.endTurn(workerPane, "stopfailure", nil)
	if got := h.rows(`SELECT body FROM messages WHERE sender = 'w1'`); len(got) != 1 || strings.Contains(got[0], "not woken again") {
		t.Fatalf("notes %q, want one that does not speak of unread mail", got)
	}
}

// An Interrupt in an episode of API errors neither ends it nor starts a
// new one: the next API error before a Stop wakes nobody.
func TestAnInterruptKeepsTheAPIErrorEpisode(t *testing.T) {
	h := newMailHarness(t)
	h.prompt(workerPane)
	h.endTurn(workerPane, "stopfailure", nil)
	h.prompt(workerPane)
	h.endTurn(workerPane, "interrupt", nil)
	h.prompt(workerPane)
	h.endTurn(workerPane, "stopfailure", nil)
	got := h.rows(`SELECT wakes, substr(body, 1, 30) FROM messages WHERE sender = 'w1' ORDER BY seq`)
	want := []string{"1|w1 stopped on an API error: ra", "0|w1: the turn was interrupted (", "0|w1 stopped on an API error: ra"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("notes %q, want %q", got, want)
	}
}

// A resumed session is the same session: what an API error or an Esc left
// unread does not wake it, also when it was killed in a later turn. At its
// limit the waiter still wakes the idle session once, so that a new waiter
// starts, with the notice that says so and not the one of new mail, and
// after the Esc that turn is shown no mail.
func TestAResumedSessionKeepsTheMarkOfAnEsc(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	h.prompt(workerPane)
	h.endTurn(workerPane, "interrupt", nil)
	h.prompt(workerPane)
	h.hook(workerPane, "start", fixture(t, "session-start", map[string]any{"source": "resume"}))
	if got := h.turn("w1"); got != session+"|idle" {
		t.Fatalf("after the resume: %q, want idle", got)
	}
	r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "300ms")
	if want := (hookResult{ExitRefused, "", fmt.Sprintf(rearmNotice, "w1")}); r != want {
		t.Fatalf("the waiter of the resumed session: %+v, want only the wake at its limit %+v", r, want)
	}
	h.prompt(workerPane)
	if r := h.stopAgain(workerPane, "Ending as told."); r != (hookResult{}) {
		t.Fatalf("a Stop of the turn the limit started in the resumed session: %+v, want no mail", r)
	}
}

// runLimitTurn runs the waiter of the role in pane to its limit and the
// turn that its wake starts, which another Stop hook keeps going once. That
// turn starts with a prompt hook when withPrompt is set, and without one
// otherwise. It shows no mail.
func (h *harness) runLimitTurn(pane, role string, withPrompt bool) {
	h.t.Helper()
	rearm := hookResult{ExitRefused, "", fmt.Sprintf(rearmNotice, role)}
	if r := h.hook(pane, "wait", fixture(h.t, "stop", nil), "--for", "300ms"); r != rearm {
		h.t.Fatalf("the waiter after the Esc: %+v, want only the wake at its limit %+v", r, rearm)
	}
	if withPrompt {
		if r := h.prompt(pane); r != (hookResult{}) {
			h.t.Fatalf("the prompt of the turn the limit started showed %+v, want no mail", r)
		}
	} else {
		h.turns++
		h.prompts[pane] = fmt.Sprintf("00000000-0000-4000-a000-%012d", h.turns)
	}
	for _, last := range []string{"Ending as told.", "Still ending."} {
		if r := h.stopAgain(pane, last); r != (hookResult{}) {
			h.t.Fatalf("a Stop of the turn the limit started: %+v, want no mail", r)
		}
	}
}

// An Esc holds past the waiter's limit. At its limit the waiter still wakes
// the idle session, so that a new waiter starts, but the turn that this
// wake starts shows none of the mail that was unread at the Esc, with or
// without a prompt hook, also when another Stop hook keeps it going. That
// mail stays unread, and the next waiter again only wakes the session at
// its limit.
func TestAnEscHoldsPastTheWaitersLimit(t *testing.T) {
	for _, withPrompt := range []bool{true, false} {
		t.Run(fmt.Sprintf("prompt hook %v", withPrompt), func(t *testing.T) {
			fastWait(t)
			h := newMailHarness(t)
			h.start(workerPane)
			a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "A: build the parser")
			if !h.waitWakes() {
				t.Fatal("the waiter did not wake the session for A")
			}
			h.prompt(workerPane)
			n := h.send(leadPane, "--to", "w1", "--note", "N: the spec moved")
			h.endTurn(workerPane, "interrupt", nil)
			h.runLimitTurn(workerPane, "w1", withPrompt)
			h.runLimitTurn(workerPane, "w1", withPrompt)
			if h.stateOf(a) != "sent" || h.stateOf(n) != "sent" {
				t.Fatalf("A is %s and N %s, want both unread", h.stateOf(a), h.stateOf(n))
			}
		})
	}
}

// Mail sent after an Esc that held past the waiter's limit still wakes the
// role, so no deadline passes unseen. A worker is woken for a new ask, and
// the Stop of that turn shows the oldest unread ask, the one the Esc left.
// Meta is woken for a reply.
func TestNewMailWakesARoleWhoseEscHeldPastTheLimit(t *testing.T) {
	t.Run("worker, new ask", func(t *testing.T) {
		fastWait(t)
		h := newMailHarness(t)
		h.start(workerPane)
		a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "A: build the parser")
		h.prompt(workerPane)
		h.endTurn(workerPane, "interrupt", nil)
		h.runLimitTurn(workerPane, "w1", true)
		h.send(leadPane, "--to", "w1", "--ask", "--due", "+30m", "B: then the tests")
		if !h.waitWakes() {
			t.Fatal("the waiter did not wake the session for B")
		}
		h.prompt(workerPane)
		assertBlock(t, h.stopAgain(workerPane, "Woken.").stdout, filedOnAsk(a, "lead"))
	})
	t.Run("meta, reply", func(t *testing.T) {
		fastWait(t)
		h := newMailHarness(t)
		h.start(metaPane)
		x := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "X: build it")
		h.prompt(metaPane)
		h.endTurn(metaPane, "interrupt", nil)
		h.runLimitTurn(metaPane, "meta", true)
		h.send(workerPane, "--re", x["id"].(string), "DONE: built.")
		if r, want := h.hook(metaPane, "wait", fixture(t, "stop", nil)), (hookResult{ExitRefused, "", fmt.Sprintf(wakeNotice, "meta")}); r != want {
			t.Fatalf("meta's waiter after the reply: %+v, want %+v", r, want)
		}
	})
}

// The due time of an ask that an Esc left unread still shows in the sweep
// after the waiter's limit, though no turn is shown the ask.
func TestMailSweepShowsTheDueOfAnAskAnEscHeldPastTheLimit(t *testing.T) {
	fastWait(t)
	r := newReplay(t, hm(t, "20:50:00"), hm(t, "20:52:30"))
	r.start(workerPane)
	r.ask("Build the CLI parser")
	r.at = hm(t, "20:50:10")
	if !r.waitWakes() {
		t.Fatal("the waiter did not wake the session")
	}
	r.prompt(workerPane)
	r.endTurn(workerPane, "interrupt", nil)
	r.runLimitTurn(workerPane, "w1", true)
	want := "past_due w1 has not answered meta's ask, due 21:50: Build the CLI parser"
	if got := r.passLines(hm(t, "21:51:00")); !slices.Contains(got, want) {
		t.Fatalf("lines past the due %q, want %q", got, want)
	}
}

// A turn that the user starts, after the turn that the waiter started at
// its limit or during it, is shown the mail that the Esc left: the user is
// back. Its prompt shows the note and its Stop the ask.
func TestATypedTurnShowsWhatAnEscHeldPastTheLimit(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprintf("during the limit turn %v", during), func(t *testing.T) {
			fastWait(t)
			h := newMailHarness(t)
			h.start(workerPane)
			a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "A: build the parser")
			h.prompt(workerPane)
			h.send(leadPane, "--to", "w1", "--note", "N: the spec moved")
			h.endTurn(workerPane, "interrupt", nil)
			if during {
				rearm := hookResult{ExitRefused, "", fmt.Sprintf(rearmNotice, "w1")}
				if r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "300ms"); r != rearm {
					t.Fatalf("the waiter after the Esc: %+v, want %+v", r, rearm)
				}
				if r := h.prompt(workerPane); r != (hookResult{}) {
					t.Fatalf("the prompt of the turn the limit started showed %+v, want no mail", r)
				}
			} else {
				h.runLimitTurn(workerPane, "w1", true)
			}
			if r := h.prompt(workerPane); !strings.Contains(r.stdout, "N: the spec moved") {
				t.Fatalf("the typed prompt showed %+v, want the note N", r)
			}
			assertBlock(t, h.stopAgain(workerPane, "Looking.").stdout, filedOnAsk(a, "lead"))
		})
	}
}

// The turn that the waiter starts at its limit after an API error alone is
// shown the mail, as before; once an Esc followed the API error, it is not.
func TestOnlyAnEscHoldsPastTheLimit(t *testing.T) {
	for _, esc := range []bool{false, true} {
		t.Run(fmt.Sprintf("Esc %v", esc), func(t *testing.T) {
			fastWait(t)
			h := newMailHarness(t)
			h.start(workerPane)
			a := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "A: build the parser")
			h.prompt(workerPane)
			h.endTurn(workerPane, "stopfailure", nil)
			if esc {
				h.prompt(workerPane)
				h.endTurn(workerPane, "interrupt", nil)
				h.runLimitTurn(workerPane, "w1", true)
				return
			}
			rearm := hookResult{ExitRefused, "", fmt.Sprintf(rearmNotice, "w1")}
			if r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "300ms"); r != rearm {
				t.Fatalf("the waiter after the API error: %+v, want %+v", r, rearm)
			}
			h.prompt(workerPane)
			assertBlock(t, h.stopAgain(workerPane, "Ending as told.").stdout, filedOnAsk(a, "lead"))
		})
	}
}

// The ask that an API error or an Esc left unread stays visible: the sweep
// shows it as unread mail of the idle role.
func TestMailSweepShowsTheAskThatATurnEndLeftUnread(t *testing.T) {
	for _, step := range []string{"stopfailure", "interrupt"} {
		t.Run(step, func(t *testing.T) {
			fastWait(t)
			r := newReplay(t, hm(t, "20:50:00"), hm(t, "20:52:30"))
			r.start(workerPane)
			r.ask("Build the CLI parser")
			r.at = hm(t, "20:50:10")
			if !r.waitWakes() {
				t.Fatal("the waiter did not wake the session")
			}
			r.prompt(workerPane)
			r.set("w1", "working")
			r.do(hm(t, "20:51:00"))
			if step == "stopfailure" {
				r.stopFailure()
			} else if res := r.endTurn(workerPane, step, nil); res != (hookResult{}) {
				t.Fatalf("Interrupt: %+v", res)
			}
			r.set("w1", "idle")
			r.readMail()
			if r.waitWakes() {
				t.Fatal("the waiter woke the role again for the ask")
			}
			r.passTo(hm(t, "20:54:30"))
			r.assertTimeline([]string{"20:52:30 -", "20:54:30 unread w1 has not read 1 message(s) since 20:50"})
		})
	}
}

// failStop runs the Stop hook of the turn in workerPane on a locked store,
// so that it fails and the store still records the turn as running.
func (h *harness) failStop(last string) {
	h.t.Helper()
	saved := hookAttempts
	hookAttempts = 1
	defer func() { hookAttempts = saved }()
	unlock := storetest.LockExclusive(h.t, h.storeRoot())
	defer unlock()
	if r := h.stopAgain(workerPane, last); r.code != ExitError {
		h.t.Fatalf("the Stop on a locked store: %+v, want exit 1", r)
	}
}

// A Stop hook that fails leaves the turn recorded as running, and the
// waiter does not wake a running turn. The sweep shows what waits on the
// role once herdr shows it idle: mail sent to it as unread, and an ask
// that the turn held as silent.
func TestMailSweepShowsARoleThatAFailedStopLeftRunning(t *testing.T) {
	t.Run("mail sent after the failed Stop", func(t *testing.T) {
		fastWait(t)
		r := newReplay(t, hm(t, "20:50:00"), hm(t, "20:52:30"))
		r.prompt(workerPane)
		r.failStop("A typed turn ends.")
		r.ask("Build the CLI parser")
		if r.waitWakes() {
			t.Fatal("the waiter woke a role recorded as running")
		}
		r.passTo(hm(t, "20:54:30"))
		r.assertTimeline([]string{"20:52:30 -", "20:54:30 unread w1 has not read 1 message(s) since 20:50"})
	})
	t.Run("the ask the turn held", func(t *testing.T) {
		r := newReplay(t, hm(t, "20:50:00"), hm(t, "20:52:30"))
		r.ask("Build the CLI parser")
		r.showAsks(workerPane)
		r.failStop("DONE: built.")
		r.passTo(hm(t, "20:54:30"))
		r.assertTimeline([]string{"20:52:30 -", "20:54:30 silent w1 is idle and has filed nothing on meta's ask: Build the CLI parser"})
	})
}

// StopFailure and Interrupt input with no prompt_id is a fault that
// changes nothing in the store, so the turn stays recorded as running.
// The sweep shows what waits on the role once herdr shows it idle: the ask
// the turn held as silent, and unread mail as unread.
func TestMailSweepShowsARoleThatATurnEndWithoutAPromptIDLeftRunning(t *testing.T) {
	for _, step := range []string{"stopfailure", "interrupt"} {
		t.Run(step+", the ask the turn held", func(t *testing.T) {
			r := newReplay(t, hm(t, "20:50:00"), hm(t, "20:52:30"))
			r.ask("Build the CLI parser")
			r.showAsks(workerPane)
			if res := r.hook(workerPane, step, fixture(t, fixtureOf[step], map[string]any{"prompt_id": nil})); res.code != ExitError {
				t.Fatalf("got %+v, want exit 1", res)
			}
			r.passTo(hm(t, "20:54:30"))
			r.assertTimeline([]string{"20:52:30 -", "20:54:30 silent w1 is idle and has filed nothing on meta's ask: Build the CLI parser"})
		})
		t.Run(step+", unread mail", func(t *testing.T) {
			fastWait(t)
			r := newReplay(t, hm(t, "20:50:00"), hm(t, "20:52:30"))
			r.prompt(workerPane)
			r.ask("Build the CLI parser")
			if res := r.hook(workerPane, step, fixture(t, fixtureOf[step], map[string]any{"prompt_id": nil})); res.code != ExitError {
				t.Fatalf("got %+v, want exit 1", res)
			}
			if r.waitWakes() {
				t.Fatal("the waiter woke a role recorded as running")
			}
			r.passTo(hm(t, "20:54:30"))
			r.assertTimeline([]string{"20:52:30 -", "20:54:30 unread w1 has not read 1 message(s) since 20:50"})
		})
	}
}
