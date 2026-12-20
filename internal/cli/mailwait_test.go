package cli

import (
	"errors"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// A waiter that starts while herdr does not answer keeps waiting, and
// wakes the session once herdr answers and mail wakes the role.
func TestAWaiterOutlivesHerdrNotAnswering(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	var down atomic.Bool
	down.Store(true)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
			if down.Load() {
				return nil, errors.New("herdr: no server")
			}
			return []byte(mailAgents), nil
		}
		return nil, nil
	}
	done := make(chan hookResult, 1)
	go func() { done <- h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "5s") }()
	select {
	case r := <-done:
		t.Fatalf("the waiter ended while herdr did not answer: %+v", r)
	case <-time.After(200 * time.Millisecond):
	}
	down.Store(false)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	select {
	case r := <-done:
		if r.code != ExitRefused || !strings.Contains(r.stderr, "new mail for w1") {
			t.Fatalf("the waiter: %+v, want a wake for the ask", r)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiter is still waiting")
	}
}

// A waiter that asks herdr again ends with no output when its session goes,
// before its limit.
func TestAWaiterWaitingForHerdrStopsWhenItsParentIsGone(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	h.answer("", errors.New("herdr: no server"))
	saved := parentPID
	t.Cleanup(func() { parentPID = saved })
	var calls atomic.Int32
	parentPID = func() int {
		if calls.Add(1) <= 3 {
			return 100
		}
		return 1
	}
	before := len(h.commands())
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "5s"); r != (hookResult{}) {
		t.Fatalf("got %+v, want a silent exit 0", r)
	}
	if asked := len(h.commands()) - before; asked < 2 {
		t.Fatalf("herdr was asked %d times, want the waiter to ask again before its parent went", asked)
	}
}

// When the store still faults at the waiter's --for limit, wait reports
// the fault on standard error and exits 1 instead of exiting 0 silently.
func TestAWaiterReportsAStoreFaultAtItsLimit(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	saved := hookAttempts
	hookAttempts = 1
	t.Cleanup(func() { hookAttempts = saved })
	unlock := storetest.LockExclusive(t, h.storeRoot())
	defer unlock()
	r := h.hook(workerPane, "wait", fixture(t, "stop", nil), "--for", "100ms")
	if r.code != ExitError || !strings.Contains(r.stderr, "herdarchy mail hook wait:") {
		t.Fatalf("got %+v, want exit 1 with a fault on stderr", r)
	}
}

// A waiter follows the herdr agent name of its pane: after a rename from w1
// to w2 it wakes for mail to w2 and no longer for mail to w1.
func TestAWaiterFollowsARenameOfItsPane(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	var list atomic.Value
	list.Store(mailAgents)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
			return []byte(list.Load().(string)), nil
		}
		return nil, nil
	}
	done := make(chan hookResult, 1)
	go func() { done <- h.hook(workerPane, "wait", fixture(t, "stop", nil)) }()
	waitFor(t, func() bool { _, err := os.Stat(h.waiterFile(session)); return err == nil })
	list.Store(strings.Replace(mailAgents, `"name":"w1"`, `"name":"w2"`, 1))
	waitFor(t, func() bool { return h.turn("w2") == session+"|idle" })
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "for the old name")
	select {
	case r := <-done:
		t.Fatalf("woke for mail to the old name: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	h.send(metaPane, "--to", "w2", "--ask", "--due", "+1h", "for the new name")
	r := <-done
	if r.code != ExitRefused || !strings.Contains(r.stderr, "new mail for w2") {
		t.Fatalf("the waiter: %+v, want a wake for w2", r)
	}
	if got := h.turn("w2"); got != session+"|busy" {
		t.Fatalf("turn of w2 %q", got)
	}
}

// A waiter whose pane loses its name keeps waiting and does not wake for
// mail to the old name. While herdr does not answer, it keeps the last
// name it knew.
func TestAWaiterKeepsWaitingWhenItsPaneLosesItsName(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	var list atomic.Value
	list.Store(mailAgents)
	var down atomic.Bool
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
			if down.Load() {
				return nil, errors.New("herdr: no server")
			}
			return []byte(list.Load().(string)), nil
		}
		return nil, nil
	}
	done := make(chan hookResult, 1)
	go func() { done <- h.hook(workerPane, "wait", fixture(t, "stop", nil)) }()
	waitFor(t, func() bool { _, err := os.Stat(h.waiterFile(session)); return err == nil })
	list.Store(strings.Replace(mailAgents, `"name":"w1"`, `"name":null`, 1))
	time.Sleep(50 * time.Millisecond)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	select {
	case r := <-done:
		t.Fatalf("an unnamed pane woke for mail to its old name: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	down.Store(true)
	list.Store(mailAgents)
	select {
	case r := <-done:
		t.Fatalf("woke while herdr did not answer: %+v", r)
	case <-time.After(50 * time.Millisecond):
	}
	down.Store(false)
	if r := <-done; r.code != ExitRefused || !strings.Contains(r.stderr, "new mail for w1") {
		t.Fatalf("the waiter: %+v, want a wake for w1 once named again", r)
	}
}
