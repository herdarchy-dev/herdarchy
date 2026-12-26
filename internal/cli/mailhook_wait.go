package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// runWait waits until no turn of its session runs and the role has unread
// mail that wakes it, then prints wakeNotice on standard error and returns
// ExitRefused, which tells Claude Code to wake the session. On a newer store
// schema or replaced executable, it prints waitRestartNotice and returns
// ExitWaitRestart, which the plugin maps to ExitRefused. At limit it wakes an
// idle session in the same way with rearmNotice. It returns ExitOK
// at once when another waiter holds its session, and without waking on a
// signal, at limit when a turn runs, or when its session has gone: its
// parent process changed, or another session of the role started. Every
// followEvery polls it asks herdr for the pane name and follows a rename,
// as waiter.follow describes. While herdr does not answer at its start,
// it asks again every poll, and reports that fault
// with exit 1 only at limit. A store fault on the first read is reported
// with exit 1; later ones are waited out and reported with exit 1 if they
// still hold at limit.
func runWait(ctx context.Context, env Env, limit time.Duration) int {
	return runWaitWithExecutable(ctx, env, limit, executableFileInfo)
}

func runWaitWithExecutable(
	ctx context.Context,
	env Env,
	limit time.Duration,
	executableInfo func() (os.FileInfo, error),
) int {
	startedExecutable, err := executableInfo()
	if err != nil {
		return hookExit(env, "wait", fmt.Errorf("read executable identity: %w", err))
	}
	parent := parentPID()
	in, err := readHookInput(env.Stdin)
	// Drain the rest so that a write by Claude Code never blocks.
	go io.Copy(io.Discard, env.Stdin)
	if err != nil {
		return hookExit(env, "wait", err)
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	// herdr names the role. A waiter that ended while herdr did not answer
	// would leave an idle session that no hook wakes, so it asks again.
	h, err := resolveHook(ctx, env, in.SessionID, in.Cwd, hostClaude)
	for isHerdrDown(err) {
		select {
		case <-ctx.Done():
			return ExitOK
		case <-deadline.C:
			return hookExit(env, "wait", err)
		case <-time.After(waitPoll):
		}
		if parentPID() != parent {
			return ExitOK
		}
		h, err = resolveHook(ctx, env, in.SessionID, in.Cwd, hostClaude)
	}
	if err == nil && in.SessionID == "" {
		err = errNoSession
	}
	if err != nil {
		return hookExit(env, "wait", err)
	}
	dir, err := store.PrivateDir(h.d.root, "waiters")
	if err != nil {
		return hookExit(env, "wait", err)
	}
	release, err := lockWaiter(filepath.Join(dir, url.PathEscape(in.SessionID)+".lock"))
	if err != nil {
		return hookExit(env, "wait", err)
	}
	if release == nil {
		return ExitOK
	}
	released := false
	releaseWaiter := func() {
		if !released {
			release()
			released = true
		}
	}
	defer releaseWaiter()
	w := waiter{h: h, session: in.SessionID, atStart: in.HookEventName == "SessionStart", started: time.Now()}
	for poll := 0; ; poll++ {
		first := poll == 0
		if parentPID() != parent {
			return ExitOK
		}
		currentExecutable, err := executableInfo()
		if err != nil || executableChanged(startedExecutable, currentExecutable) {
			return restartWaiter(env, releaseWaiter)
		}
		if !first && poll%followEvery == 0 {
			w.follow(ctx, env)
		}
		var woke bool
		if !w.unnamed {
			woke, err = w.once(ctx, env, false)
		}
		if isStoreCode(err, store.CodeSchemaTooNew) {
			return restartWaiter(env, releaseWaiter)
		}
		switch {
		case woke:
			return ExitRefused
		case w.gone:
			return ExitOK
		case err != nil && first && !isStoreCode(err, store.CodeBusy):
			return hookExit(env, "wait", err)
		}
		select {
		case <-ctx.Done():
			return ExitOK
		case <-deadline.C:
			if parentPID() != parent || w.unnamed {
				return ExitOK
			}
			woke, err := w.once(ctx, env, true)
			switch {
			case woke:
				return ExitRefused
			case isStoreCode(err, store.CodeSchemaTooNew):
				return restartWaiter(env, releaseWaiter)
			case err != nil:
				return hookExit(env, "wait", err)
			}
			return ExitOK
		case <-time.After(waitPoll):
		}
	}
}

func executableFileInfo() (os.FileInfo, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return os.Stat(path)
}

func executableChanged(started, current os.FileInfo) bool {
	return !os.SameFile(started, current) || started.Size() != current.Size() ||
		!started.ModTime().Equal(current.ModTime())
}

func restartWaiter(env Env, release func()) int {
	release()
	_, _ = fmt.Fprint(env.Stderr, waitRestartNotice)
	return ExitWaitRestart
}

// waiter is the state of one wait.
type waiter struct {
	h       hook
	session string
	// atStart: SessionStart started the waiter, at the same time as the
	// start hook that records its session.
	atStart bool
	// started is when the waiter started.
	started time.Time
	// seen: a hook of the session has recorded it.
	seen bool
	// gone: another session of the role has started since.
	gone bool
	// unnamed: herdr last listed the pane with no role name.
	unnamed bool
}

// followEvery is how many polls apart wait asks herdr for its pane's name,
// and followTimeout bounds each ask.
var (
	followEvery   = 5
	followTimeout = 3 * time.Second
)

// follow asks herdr for the agent name of the waiter's pane, so that the
// waiter waits on the role that the pane has now. A pane that herdr no
// longer lists under its ID, as after a move to another workspace, is
// found again by its session, as resolveHook does; if that fails too, the
// waiter keeps the last name. A pane listed with no role name sets
// unnamed, which wakes nobody. While herdr does not answer, or the store
// fails, the waiter keeps the last name.
//
// When the name changes, the new role's turn record names this session
// from then on, with the marks of the old record, so that an Interrupt or
// an API error still holds. It does not move while a turn of this session
// is recorded as running, since that turn's hooks record the new name. A
// record of another session, idle or not, is taken over: herdr keeps names
// unique among live agents, so that session has died or been renamed. As
// at any hook of a new session, the asks shown to it go back to unread.
func (w *waiter) follow(ctx context.Context, env Env) {
	ctx, cancel := context.WithTimeout(ctx, followTimeout)
	defer cancel()
	agents, err := herdr.Client{Runner: env.Runner}.AgentList(ctx)
	if err != nil {
		return
	}
	pane, listed := herdr.Agent{}, false
	for _, a := range agents {
		if a.PaneID == w.h.paneID {
			pane, listed = a, true
			break
		}
	}
	if !listed {
		if pane, listed = matchAgentBySession(ctx, w.h.d, agents, w.session); !listed {
			return
		}
		w.h.paneID = pane.PaneID
	}
	name := pane.Name
	w.unnamed = name == "" || store.ValidRole(name) != nil
	if w.unnamed || name == w.h.role {
		return
	}
	next := w.h
	next.role = name
	var moved bool
	err = next.write(ctx, env, func(tx *store.Tx) error {
		moved = false
		rt, err := tx.Turn(name)
		if err != nil {
			return err
		}
		if rt.Session != w.session {
			old, err := tx.Turn(w.h.role)
			if err != nil {
				return err
			}
			if old.Session == w.session && old.Turn != store.TurnIdle {
				return nil
			}
			if _, err := enterSession(tx, next, w.session, false, "hook:wait"); err != nil {
				return err
			}
			if old.Session == w.session {
				err := tx.SetTurn(name, store.RoleTurn{
					Session:        w.session,
					Turn:           store.TurnIdle,
					WakeAfterEvent: old.WakeAfterEvent,
					APIError:       old.APIError,
					Interrupted:    old.Interrupted,
					RetryCount:     old.RetryCount,
					RetryAfter:     old.RetryAfter,
				})
				if err != nil {
					return err
				}
			}
		}
		moved = true
		return nil
	})
	if err == nil && moved {
		w.h, w.seen = next, true
	}
}

// startGrace is how long a waiter that SessionStart started waits for its
// session to be recorded while the store names another session: the start
// hook records it within its own timeout.
var startGrace = 30 * time.Second

// once wakes the session when it is ready; at limit, when no turn of it
// runs. A read finds out first, so an idle wait takes no write lock.
func (w *waiter) once(ctx context.Context, env Env, limit bool) (bool, error) {
	var ready bool
	err := store.Read(ctx, w.h.d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(w.h.d.seed()); err != nil {
			return err
		}
		var err error
		ready, err = w.ready(s, limit)
		return err
	})
	if err != nil || !ready {
		return false, err
	}
	var woke bool
	err = w.h.write(ctx, env, func(tx *store.Tx) error {
		woke = false
		if ready, err := w.ready(tx.Snapshot, limit); err != nil || !ready {
			return err
		}
		// A wake that the running turn takes in goes on with its prompt
		// ID, so the record keeps its count of Stops.
		rt, err := tx.Turn(w.h.role)
		if err != nil {
			return err
		}
		waking, err := tx.Waking(w.h.role, rt.WakeAfterEvent)
		if err != nil {
			return err
		}
		rt.Turn, rt.TurnID = store.TurnBusy, ""
		if rt.StartEvent, err = tx.LastEvent(); err != nil {
			return err
		}
		// A wake at the limit after an Interrupt starts a turn that is shown
		// no mail; its prompt hook or first Stop records its ID.
		if rt.Rearm = !waking && rt.Interrupted; rt.Rearm {
			rt.Prompt, rt.Stops, rt.Filed = "", 0, ""
		}
		if err := tx.SetTurn(w.h.role, rt); err != nil {
			return err
		}
		notice := wakeNotice
		if !waking {
			notice = rearmNotice
		}
		if _, err := fmt.Fprintf(env.Stderr, notice, w.h.role); err != nil {
			return err
		}
		woke = true
		return nil
	})
	return woke && err == nil, err
}

// ready reports whether the role's session is this one, no turn of it
// runs, and the role has unread mail that wakes it or limit is set. After
// an API error or an Interrupt only mail that became unread after the mark
// counts. A
// record of another session means that this one has gone, since a hook of
// the session recorded it before the waiter started. A waiter that
// SessionStart started is the exception: the start hook records its
// session at the same time, so it waits for that record, up to startGrace,
// unless it has seen it already. With no record at all, the waiter waits.
func (w *waiter) ready(s *store.Snapshot, limit bool) (bool, error) {
	rt, err := s.Turn(w.h.role)
	if err != nil {
		return false, err
	}
	if rt.Session != w.session {
		if rt.Session != "" && (!w.atStart || w.seen || time.Since(w.started) > startGrace) {
			w.gone = true
		}
		return false, nil
	}
	w.seen = true
	if rt.Turn != store.TurnIdle {
		return false, nil
	}
	if limit {
		return true, nil
	}
	return s.Waking(w.h.role, rt.WakeAfterEvent)
}

// lockWaiter takes the waiter lock at path. It returns a nil release when
// another live waiter holds the lock.
// Release removes the file and drops the lock; a waiter that dies drops
// the lock with it.
func lockWaiter(path string) (func(), error) {
	for range 3 {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, err
		}
		if err := flockRetry(f); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, nil
			}
			return nil, err
		}
		// A waiter that was exiting may have removed the file between the
		// open and the lock: then lock the file now at path.
		opened, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		if current, err := os.Lstat(path); err != nil || !os.SameFile(opened, current) {
			f.Close()
			continue
		}
		return func() {
			os.Remove(path)
			f.Close()
		}, nil
	}
	return nil, fmt.Errorf("%s keeps changing", path)
}

// wakeNotice is what wait prints when mail wakes the role. The mail itself
// is shown by the hooks of the woken turn, one ask per turn. When the turn
// that takes the wake in can show no more, because it filed its end or is
// past its 8th Stop, the next turn shows it. With several asks unread, each
// is shown in a woken turn of its own, which gets a notice of its own.
const wakeNotice = "Herdarchy: new mail for %s. It is shown by the end of this turn or of a later one.\n"

// rearmNotice is what wait prints when it wakes an idle session at its
// limit: the Stop hook of that turn starts a new waiter.
const rearmNotice = "Herdarchy: the mail waiter for %s has reached its time limit. " +
	"This turn only starts a new one: end it.\n"

// waitRestartNotice is what wait prints when the executable was replaced or
// the store schema is newer than this build.
const waitRestartNotice = "Herdarchy: the mail waiter is restarting because the herdarchy executable or store schema was updated. " +
	"This turn only restarts the mail waiter; there is no new mail. End this turn.\n"

// flockRetry tries the waiter lock of f a few times: patrol's probe holds
// it for an instant, and a waiter that starts then must not take the probe
// for a live waiter.
func flockRetry(f *os.File) error {
	var err error
	for range 3 {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}
