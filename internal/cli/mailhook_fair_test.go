package cli

import (
	"reflect"
	"strings"
	"testing"
)

// shownAsk returns the ID of the ask that a Stop block names as the one the
// turn is filed on, or "" when the block names none.
func shownAsk(stdout string) string {
	_, rest, ok := strings.Cut(stdout, "filed on ask ")
	if !ok {
		return ""
	}
	id, _, _ := strings.Cut(rest, " ")
	return id
}

// An old ask A from the parent is open by design and its turns end without
// a Stop, so it goes back to unread mail each time. It must not take every
// turn from a newer ask B from a child: the two take turns, B first.
func TestStopShowsEveryOpenAskInTurn(t *testing.T) {
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "A: long work")
	h.showAsks(workerPane)
	b := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "B: short question")
	var got, want []string
	for i := range 4 {
		h.prompt(workerPane)
		r := h.stop(workerPane, "")
		got = append(got, shownAsk(r.stdout))
		if i%2 == 0 {
			want = append(want, b["id"].(string))
		} else {
			want = append(want, a["id"].(string))
		}
		other := want[i]
		if other == b["id"].(string) {
			other = a["id"].(string)
		} else {
			other = b["id"].(string)
		}
		if line := "Other open asks waiting (1): " + other + " from "; !strings.Contains(r.stdout, line) {
			t.Fatalf("turn %d: the block lacks %q: %s", i, line, r.stdout)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("shown %v, want %v", got, want)
	}
}

// setAsideAndUnread leaves S, an ask from meta, set aside by an Interrupt,
// and U, an ask from lead, shown to one turn: the turn that the next prompt
// starts releases U to unread mail at its Stop.
func (h *harness) setAsideAndUnread() (s, u map[string]any) {
	h.t.Helper()
	s = h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "S: long work")
	h.showAsks(workerPane)
	if r := h.endTurn(workerPane, "interrupt", nil); r != (hookResult{}) {
		h.t.Fatalf("interrupt: %+v", r)
	}
	u = h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "U: question")
	h.prompt(workerPane)
	if got := shownAsk(h.stop(workerPane, "").stdout); got != u["id"] {
		h.t.Fatalf("U was not shown first, got %s", got)
	}
	return s, u
}

// An unread ask is shown before a set-aside one, whatever each was last
// shown: the set-aside ask would otherwise come back every other turn and
// wake its asker with a note each time.
func TestStopShowsUnreadBeforeSetAside(t *testing.T) {
	h := newMailHarness(t)
	_, u := h.setAsideAndUnread()
	for i := range 3 {
		h.prompt(workerPane)
		if got := shownAsk(h.stop(workerPane, "").stdout); got != u["id"] {
			t.Fatalf("turn %d showed %s, want the unread ask %s", i, got, u["id"])
		}
	}
	if got := h.rows(`SELECT count(*) FROM messages WHERE recipient = 'meta' AND kind = 'note' AND wakes = 1`)[0]; got != "0" {
		t.Fatalf("%s waking notes to meta, want none", got)
	}
}

// A DONE sends a set-aside ask back to unread mail only when no unread ask
// is left.
func TestDoneKeepsSetAsideWhileUnreadWaits(t *testing.T) {
	h := newMailHarness(t)
	s, u := h.setAsideAndUnread()
	x := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "X: typo")
	h.prompt(workerPane)
	if got := shownAsk(h.stop(workerPane, "").stdout); got != x["id"] {
		t.Fatalf("showed %s, want X %s", got, x["id"])
	}
	if r := h.stopAgain(workerPane, "DONE: fixed."); r != (hookResult{}) {
		t.Fatalf("the Stop that filed DONE: %+v, want nothing", r)
	}
	if got, want := h.stateOf(s), "delivered"; got != want {
		t.Fatalf("S is %s after the DONE, want %s while U %s is unread", got, want, h.stateOf(u))
	}
}

// The backlog line names the first 5 other open asks and counts the rest.
func TestBacklogLineIsCapped(t *testing.T) {
	h := newMailHarness(t)
	for range 8 {
		h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "ask")
	}
	r := h.showAsks(workerPane)
	if want := "Other open asks waiting (7): "; !strings.Contains(r, want) || !strings.Contains(r, ", and 2 more.") {
		t.Fatalf("the block lacks the capped backlog line: %s", r)
	}
}

// An ask that was answered with DONE is not shown again at the next turn.
func TestStopDoesNotShowAnAnsweredAsk(t *testing.T) {
	h := newMailHarness(t)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "A: build it")
	h.showAsks(workerPane)
	if r := h.stopAgain(workerPane, "DONE: built."); r != (hookResult{}) {
		t.Fatalf("the Stop that filed DONE: %+v, want nothing", r)
	}
	h.prompt(workerPane)
	if r := h.stop(workerPane, ""); r != (hookResult{}) {
		t.Fatalf("the Stop after DONE: %+v, want nothing", r)
	}
}
