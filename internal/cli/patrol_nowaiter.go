package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// waiterState is what a probe of a session's waiter lock found.
type waiterState int

const (
	waiterUnknown waiterState = iota
	waiterLive
	waiterNone
)

// probeWaiter tells whether a live `mail hook wait` holds the lock of
// session under root. It never creates the file and only tries the lock: a
// shared lock that it gets is dropped at once. Any fault is unknown.
func probeWaiter(root, session string) waiterState {
	if session == "" {
		return waiterNone
	}
	path := filepath.Join(root, "waiters", url.PathEscape(session)+".lock")
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return waiterNone
	}
	if err != nil {
		return waiterUnknown
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	switch {
	case errors.Is(err, syscall.EWOULDBLOCK):
		return waiterLive
	case err != nil:
		return waiterUnknown
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	return waiterNone
}

// noWaiterIssues reports each active Claude Code role that has unread mail
// that wakes it, unread for at least after, and no live waiter for its
// session. A role with no recorded session has none. Only Claude Code
// roles have a waiter: Codex and agy roles, roles of no recorded kind and
// roles that are not active are left out. Any fault leaves the role out.
func noWaiterIssues(ctx context.Context, root, machine string, now time.Time, after time.Duration) []patrolIssue {
	var issues []patrolIssue
	_ = store.Read(ctx, root, func(s *store.Snapshot) error {
		issues = nil
		judged := map[string]bool{}
		roles, err := s.Roles()
		if err != nil {
			return err
		}
		for _, r := range roles {
			judged[r.Role] = r.State == store.RoleActive && r.AgentKind == "claude"
		}
		outbound, err := s.OutboundRelayMessageIDs()
		if err != nil {
			return err
		}
		msgs, err := s.SweepMessages()
		if err != nil {
			return err
		}
		type oldest struct {
			id    string
			since time.Time
		}
		var order []string
		byRole := map[string]oldest{}
		for _, m := range msgs {
			if m.State != store.StateSent || !m.Wakes || !judged[m.To] || outbound[m.ID] != "" {
				continue
			}
			since, err := s.UnreadSince(m.ID)
			if err != nil {
				continue
			}
			cur, seen := byRole[m.To]
			if !seen {
				order = append(order, m.To)
			}
			if !seen || since.Before(cur.since) {
				byRole[m.To] = oldest{m.ID, since}
			}
		}
		for _, role := range order {
			o := byRole[role]
			age := now.Sub(o.since)
			if age < after {
				continue
			}
			rt, err := s.Turn(role)
			if err != nil || probeWaiter(root, rt.Session) != waiterNone {
				continue
			}
			name := patrol.Printable(role)
			issues = append(issues, patrolIssue{
				Machine: machine,
				Kind:    "no_waiter",
				Subject: name,
				Title:   fmt.Sprintf("[%s] no_waiter: %s", machine, name),
				Detail: fmt.Sprintf("Mail that wakes %s is unread with no live waiter for its session; "+
					"the oldest, %s, has been unread for %s. Restart or resume the session so its hooks wait again.",
					name, o.id, age.Truncate(time.Minute)),
			})
		}
		return nil
	})
	return issues
}
