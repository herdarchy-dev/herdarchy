package cli

import (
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
// turn from a newer ask B from a child: B is shown within two turns.
func TestStopShowsEveryOpenAskInTurn(t *testing.T) {
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "A: long work")
	h.showAsks(workerPane)
	b := h.send(leadPane, "--to", "w1", "--ask", "--due", "+1h", "B: short question")
	seen := map[string]int{}
	for i := range 4 {
		h.prompt(workerPane)
		r := h.stop(workerPane, "")
		id := shownAsk(r.stdout)
		seen[id]++
		other := b["id"].(string)
		if id == other {
			other = a["id"].(string)
		}
		if want := "Other open asks waiting (1), shown at later turns: " + other + " from "; !strings.Contains(r.stdout, want) {
			t.Fatalf("turn %d: the block lacks %q: %s", i, want, r.stdout)
		}
	}
	if seen[b["id"].(string)] == 0 {
		t.Fatalf("B was never shown in 4 turns; shown counts %v (A is %v)", seen, a["id"])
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
