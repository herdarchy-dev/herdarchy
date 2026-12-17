package cli

import (
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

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
