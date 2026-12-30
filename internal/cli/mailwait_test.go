package cli

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestWaiterExitsWhenStoreSchemaIsNewer(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	storetest.Exec(t, h.storeRoot(), fmt.Sprintf(
		`UPDATE goose_db_version SET version_id = %d WHERE version_id = %d`,
		store.SchemaVersion+1, store.SchemaVersion))

	r := h.hook(workerPane, "wait", fixture(t, "stop", nil))
	if r.code != ExitWaitRestart {
		t.Fatalf("got exit %d, want exit %d", r.code, ExitWaitRestart)
	}
	assertWaitRestartNotice(t, r.stderr)
}

func TestWaiterExitsWhenExecutableIsReplaced(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	binDir := t.TempDir()
	startedPath := filepath.Join(binDir, "herdarchy-started")
	replacementPath := filepath.Join(binDir, "herdarchy-replacement")
	for _, path := range []string{startedPath, replacementPath} {
		if err := os.WriteFile(path, []byte(filepath.Base(path)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	startedInfo, err := os.Stat(startedPath)
	if err != nil {
		t.Fatal(err)
	}
	replacementInfo, err := os.Stat(replacementPath)
	if err != nil {
		t.Fatal(err)
	}
	var executableChecks int
	executableInfo := func() (os.FileInfo, error) {
		executableChecks++
		if executableChecks <= 2 {
			return startedInfo, nil
		}
		return replacementInfo, nil
	}
	envVars := map[string]string{
		"XDG_CONFIG_HOME": h.configHome,
		"XDG_STATE_HOME":  h.stateHome,
		"HOME":            "/nonexistent",
		"HERDR_PANE_ID":   workerPane,
	}
	var stderr bytes.Buffer
	env := Env{
		Stdin:  strings.NewReader(fixture(t, "stop", nil)),
		Stderr: &stderr,
		Getenv: func(key string) string { return envVars[key] },
		Runner: h.runner,
		Now:    h.now,
	}
	code := runWaitWithExecutable(t.Context(), env, time.Second, executableInfo)
	if code != ExitWaitRestart {
		t.Fatalf("got exit %d, want exit %d", code, ExitWaitRestart)
	}
	assertWaitRestartNotice(t, stderr.String())
}

func assertWaitRestartNotice(t *testing.T, stderr string) {
	t.Helper()
	if stderr != waitRestartNotice {
		t.Fatalf("got stderr %q, want %q", stderr, waitRestartNotice)
	}
	if strings.Contains(stderr, "new mail is waiting") || strings.Contains(stderr, "new mail for") {
		t.Fatalf("wait restart notice looks like a new-mail prompt: %q", stderr)
	}
	if !strings.Contains(stderr, "restarting") || !strings.Contains(stderr, "no new mail") {
		t.Fatalf("wait restart notice does not explain the restart and lack of new mail: %q", stderr)
	}
	if isUserPrompt(waitRestartNotice) {
		t.Fatalf("wait restart notice was classified as user input: %q", waitRestartNotice)
	}
}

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
	done := goWait(t, h, "--for", "5s")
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

// A waiter that starts while the store is busy keeps waiting for it.
func TestAWaiterOutlivesABusyStoreAtStart(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	saved := hookAttempts
	hookAttempts = 1
	t.Cleanup(func() { hookAttempts = saved })
	unlock := storetest.LockExclusive(t, h.storeRoot())
	done := goWait(t, h)
	time.Sleep(store.BusyTimeout * 3 / 2)
	unlock()
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	assertWokeFor(t, done, "w1")
}

// fakePanes is a fake herdr whose agent list a test changes while a waiter
// waits.
type fakePanes struct {
	t     *testing.T
	list  atomic.Value
	down  atomic.Bool
	calls atomic.Int32
}

// followPanes starts h's herdr listing mailAgents, with a waiter that asks
// herdr at every poll.
func followPanes(t *testing.T, h *harness) *fakePanes {
	saved := followEvery
	followEvery = 1
	t.Cleanup(func() { followEvery = saved })
	p := &fakePanes{t: t}
	p.list.Store(mailAgents)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"pane", "list"}) {
			return []byte(`{"result":{"panes":[{"pane_id":"` + workerPane + `","tokens":{}}]}}`), nil
		}
		if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
			p.calls.Add(1)
			if p.down.Load() {
				return nil, errors.New("herdr: no server")
			}
			return []byte(p.list.Load().(string)), nil
		}
		return nil, nil
	}
	return p
}

// set makes herdr list the worker pane as old is replaced by new in
// mailAgents, and returns after the waiter has advanced past the first
// follow that can see the change. resolveHook can ask for two lists when the
// pane has no active role, so the third call starts only after that follow
// has completed. A waiter with a short limit can finish first; its caller
// checks that result after set returns.
func (p *fakePanes) set(old, new string, done <-chan hookResult) {
	p.list.Store(strings.Replace(mailAgents, old, new, 1))
	n := p.calls.Load()
	waitFor(p.t, func() bool { return p.calls.Load() >= n+3 || len(done) > 0 })
}

// goWait starts the waiter of the worker pane and returns its result. The
// test waits for the waiter to end before it cleans up, so that a waiter
// of a failed test does not outlive it.
func goWait(t *testing.T, h *harness, extra ...string) chan hookResult {
	done, ended := make(chan hookResult, 1), make(chan struct{})
	in := fixture(t, "stop", nil)
	go func() {
		defer close(ended)
		done <- h.hook(workerPane, "wait", in, extra...)
	}()
	t.Cleanup(func() { <-ended })
	return done
}

// waitIn is goWait that returns once the waiter holds its lock.
func waitIn(t *testing.T, h *harness, extra ...string) chan hookResult {
	done := goWait(t, h, extra...)
	waitFor(t, func() bool { _, err := os.Stat(h.waiterFile(session)); return err == nil })
	return done
}

func assertAsleepFor(t *testing.T, done chan hookResult, why string) {
	t.Helper()
	select {
	case r := <-done:
		t.Fatalf("%s: %+v", why, r)
	case <-time.After(50 * time.Millisecond):
	}
}

func assertWokeFor(t *testing.T, done chan hookResult, role string) hookResult {
	t.Helper()
	r := <-done
	if r.code != ExitRefused || !strings.Contains(r.stderr, "new mail for "+role) {
		t.Fatalf("the waiter: %+v, want a wake for %s", r, role)
	}
	return r
}

// A waiter follows the active role of its pane: after a rename from w1
// to w2 it wakes for mail to w2 and no longer for mail to w1.
func TestAWaiterFollowsARenameOfItsPane(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	p := followPanes(t, h)
	done := waitIn(t, h)
	h.closeRoles("w1")
	h.bindRole("w2", workerPane)
	p.set(`"name":"w1"`, `"name":"w2"`, done)
	waitFor(t, func() bool { return h.turn("w2") == session+"|idle" })
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "for the old name")
	assertAsleepFor(t, done, "woke for mail to the old name")
	h.send(metaPane, "--to", "w2", "--ask", "--due", "+1h", "for the new name")
	assertWokeFor(t, done, "w2")
	if got := h.turn("w2"); got != session+"|busy" {
		t.Fatalf("turn of w2 %q", got)
	}
}

// A waiter whose pane has no active role keeps waiting and does not wake;
// once the role is active again, it wakes, even with a blank live name.
func TestAWaiterKeepsWaitingWhenItsPaneLosesItsRole(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	p := followPanes(t, h)
	done := waitIn(t, h)
	h.closeRoles("w1")
	p.set(`"name":"w1"`, `"name":null`, done)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	assertAsleepFor(t, done, "a pane with no active role woke for mail to its old role")
	h.bindRole("w1", workerPane)
	assertWokeFor(t, done, "w1")
}

// While herdr does not answer, a waiter keeps the last name it knew. The
// mail is sent while a turn runs, and the turn ends while herdr is down.
func TestAWaiterKeepsItsNameWhileHerdrIsDown(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.prompt(workerPane)
	p := followPanes(t, h)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	done := waitIn(t, h)
	p.down.Store(true)
	p.set("", "", done)
	// The waiter reads the store meanwhile, so the write tries again.
	waitFor(t, func() bool {
		return storetest.TryExec(h.storeRoot(), `UPDATE role_turns SET turn = 'idle' WHERE role = 'w1'`) == nil
	})
	assertWokeFor(t, done, "w1")
}

// If herdr no longer lists the waiter's pane ID, it keeps the last known
// role; mail still wakes it, and its limit still rearms it.
func TestAWaiterKeepsLastRoleWhenItsPaneIDChanges(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	p := followPanes(t, h)
	done := waitIn(t, h)
	p.set(`"pane_id":"w1:p2"`, `"pane_id":"w9:p7"`, done)
	h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
	assertWokeFor(t, done, "w1")

	h = newMailHarness(t)
	h.start(workerPane)
	p = followPanes(t, h)
	done = waitIn(t, h, "--for", "300ms")
	p.set(`"pane_id":"w1:p2"`, `"pane_id":"w9:p7"`, done)
	if r := <-done; r.code != ExitRefused || !strings.Contains(r.stderr, "has reached its time limit") {
		t.Fatalf("the waiter at its limit: %+v, want a rearm wake", r)
	}
}

// A waiter takes the new name over from a session that died mid-turn
// under it: mail to the new name still wakes this session.
func TestAWaiterTakesARoleWhoseSessionDiedMidTurn(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	p := followPanes(t, h)
	other := "00000000-0000-4000-8000-0000000000a2"
	h.closeRoles("lead")
	h.bindRole("w2", leadPane)
	p.list.Store(strings.Replace(mailAgents, `"name":"lead"`, `"name":"w2"`, 1))
	h.hook(leadPane, "prompt", h.turnInput(leadPane, "user-prompt-submit", map[string]any{"session_id": other}))
	if got := h.turn("w2"); got != other+"|busy" {
		t.Fatalf("turn of w2 %q", got)
	}
	p.list.Store(strings.Replace(mailAgents, `"name":"lead"`, `"name":null`, 1))
	done := waitIn(t, h)
	h.send(metaPane, "--to", "w2", "--ask", "--due", "+1h", "the task")
	h.closeRoles("w1", "w2")
	h.bindRole("w2", workerPane)
	p.list.Store(strings.Replace(strings.Replace(mailAgents, `"name":"lead"`, `"name":null`, 1), `"name":"w1"`, `"name":"w2"`, 1))
	assertWokeFor(t, done, "w2")
}

// The marks of an Interrupt carry over to the new name: mail that was
// unread at the Esc does not wake the session after a rename.
func TestAWaiterKeepsTheInterruptMarkAcrossARename(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	h.start(workerPane)
	h.send(metaPane, "--to", "w2", "--ask", "--due", "+1h", "before the Esc")
	h.prompt(workerPane)
	h.endTurn(workerPane, "interrupt", nil)
	p := followPanes(t, h)
	done := waitIn(t, h)
	h.closeRoles("w1")
	h.bindRole("w2", workerPane)
	p.set(`"name":"w1"`, `"name":"w2"`, done)
	waitFor(t, func() bool { return h.turn("w2") == session+"|idle" })
	assertAsleepFor(t, done, "woke for mail that the Esc held")
	h.send(metaPane, "--to", "w2", "--ask", "--due", "+1h", "after the Esc")
	assertWokeFor(t, done, "w2")
}
