package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// noWaiterHarness is a solo store with a note that wakes w-1, sent at the
// harness clock, and a herdr list that shows w-1 idle.
func noWaiterHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")
	if err := os.MkdirAll(filepath.Join(home, ".local", "state", "inbox", "feeds"), 0o700); err != nil {
		t.Fatal(err)
	}
	h.answer(`{"result":{"agents":[{"name":"w-1","agent":"claude","pane_id":"w1:p2","agent_status":"idle"}]}}`, nil)
	h.storeWrite(func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{
			Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "w1:p1", TabID: "w1:t1", AgentKind: "claude",
		}); err != nil {
			return err
		}
		if _, err := tx.RegisterRole(store.RoleRecord{Role: "w-1", ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: "w1:p2", TabID: "w1:t2", AgentKind: "claude", State: store.RoleActive}); err != nil {
			return err
		}
		_, err := tx.Send(store.Message{From: store.Meta, To: "w-1", Kind: store.KindNote, Body: "DONE", Wakes: true}, store.Meta)
		return err
	})
	return h
}

func (h *harness) storeWrite(fn func(tx *store.Tx) error) {
	h.t.Helper()
	seed := store.Seed{Target: "solo", MachineID: "local"}
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), fn); err != nil {
		h.t.Fatal(err)
	}
}

// noWaiterPass runs one local patrol pass after d and returns its
// no_waiter issues and how many no_waiter notes it filed to meta.
func (h *harness) noWaiterPass(d time.Duration) ([]patrolIssue, int) {
	h.t.Helper()
	before := h.noWaiterNotes()
	h.at = clock.Add(d)
	if code := h.run("patrol", "--local-only", "--json"); code != ExitOK {
		h.t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		h.t.Fatalf("decode report: %v", err)
	}
	var out []patrolIssue
	for _, iss := range rep.Issues {
		// Patrol's own notes to meta, unread with no waiter, are left out.
		if iss.Kind == "no_waiter" && iss.Subject != store.Meta {
			out = append(out, iss)
		}
	}
	return out, h.noWaiterNotes() - before
}

func (h *harness) noWaiterNotes() int {
	h.t.Helper()
	return len(h.rows(`SELECT message_id FROM messages WHERE sender = ? AND recipient = ? AND body LIKE '%no_waiter:%'`,
		store.Patrol, store.Meta))
}

func TestPatrolNoWaiterNotifiesOncePerEpisode(t *testing.T) {
	h := noWaiterHarness(t)
	issues, notified := h.noWaiterPass(11 * time.Minute)
	if len(issues) != 1 || issues[0].Subject != "w-1" || notified != 1 {
		t.Fatalf("pass 1: issues=%+v notified=%d, want one no_waiter for w-1 and one note", issues, notified)
	}
	if d := issues[0].Detail; !strings.Contains(d, "11m0s") || !strings.Contains(d, "Restart or resume") {
		t.Fatalf("detail %q lacks age or advice", d)
	}
	for i := range 2 {
		issues, notified = h.noWaiterPass(time.Duration(13+2*i) * time.Minute)
		if len(issues) != 1 || notified != 0 {
			t.Fatalf("repeat pass %d: issues=%d notified=%d, want 1 issue and no new note", i, len(issues), notified)
		}
	}
	// Reading the mail ends the episode; new unread mail opens a new one.
	h.storeWrite(func(tx *store.Tx) error { _, err := tx.Deliver("w-1", "w-1"); return err })
	if issues, _ = h.noWaiterPass(20 * time.Minute); len(issues) != 0 {
		t.Fatalf("after read: issues=%+v, want none", issues)
	}
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.Send(store.Message{From: store.Meta, To: "w-1", Kind: store.KindNote, Body: "again", Wakes: true}, store.Meta)
		return err
	})
	if issues, notified = h.noWaiterPass(40 * time.Minute); len(issues) != 1 || notified != 1 {
		t.Fatalf("recurrence: issues=%d notified=%d, want a new episode", len(issues), notified)
	}
}

func TestPatrolNoWaiterSkipsLiveWaiterAndYoungMail(t *testing.T) {
	h := noWaiterHarness(t)
	if issues, _ := h.noWaiterPass(9 * time.Minute); len(issues) != 0 {
		t.Fatalf("young mail: issues=%+v, want none", issues)
	}
	h.storeWrite(func(tx *store.Tx) error {
		return tx.SetTurn("w-1", store.RoleTurn{Session: "s-1", Turn: store.TurnIdle})
	})
	if err := os.MkdirAll(filepath.Dir(h.waiterFile("s-1")), 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(h.waiterFile("s-1"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if issues, _ := h.noWaiterPass(30 * time.Minute); len(issues) != 0 {
		t.Fatalf("held lock: issues=%+v, want none", issues)
	}
	// The holder still holds the lock after the probe: another open file
	// cannot take it.
	other, err := os.Open(h.waiterFile("s-1"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != syscall.EWOULDBLOCK {
		t.Fatalf("lock from another file = %v, want EWOULDBLOCK", err)
	}
	// A lock file that no waiter holds is no waiter.
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if issues, _ := h.noWaiterPass(31 * time.Minute); len(issues) != 1 {
		t.Fatalf("stale lock file: issues=%+v, want one", issues)
	}
}

func TestPatrolNoWaiterLeavesOutCodexRoles(t *testing.T) {
	h := noWaiterHarness(t)
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{Role: "w-2", ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: "w1:p3", TabID: "w1:t3", AgentKind: "codex", State: store.RoleActive})
		if err != nil {
			return err
		}
		_, err = tx.Send(store.Message{From: store.Meta, To: "w-2", Kind: store.KindNote, Body: "hi", Wakes: true}, store.Meta)
		return err
	})
	issues, _ := h.noWaiterPass(30 * time.Minute)
	if len(issues) != 1 || issues[0].Subject != "w-1" {
		t.Fatalf("issues=%+v, want only w-1, not the codex role", issues)
	}
}

func TestPatrolNoWaiterLeavesOutCollectedRoles(t *testing.T) {
	h := noWaiterHarness(t)
	h.storeWrite(func(tx *store.Tx) error { _, err := tx.CollectRole("w-1", true, false); return err })
	for _, d := range []time.Duration{11 * time.Minute, 600 * time.Minute} {
		if issues, notified := h.noWaiterPass(d); len(issues) != 0 || notified != 0 {
			t.Fatalf("at +%s: issues=%+v notified=%d, want none for a closed role", d, issues, notified)
		}
	}
}

func TestPatrolNoWaiterLeavesOutRolesWithNoKind(t *testing.T) {
	h := noWaiterHarness(t)
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.Send(store.Message{From: store.Meta, To: "w-unknown", Kind: store.KindNote, Body: "hi", Wakes: true}, store.Meta)
		return err
	})
	issues, _ := h.noWaiterPass(30 * time.Minute)
	if len(issues) != 1 || issues[0].Subject != "w-1" {
		t.Fatalf("issues=%+v, want only w-1, not a role with no record", issues)
	}
}

func TestMailSweepWithPatrolReportsNoWaiter(t *testing.T) {
	h := noWaiterHarness(t)
	h.at = clock.Add(11 * time.Minute)
	if code := h.run("mail", "sweep", "--with-patrol"); code != ExitOK {
		t.Fatalf("sweep exit=%d stderr=%s", code, h.stderr.String())
	}
	notes := h.rows(`SELECT body FROM messages WHERE sender = ? AND recipient = ?`, store.Patrol, store.Meta)
	if n := strings.Count(strings.Join(notes, "\n"), "no_waiter: w-1"); n != 1 {
		t.Fatalf("notes to meta %q, want one no_waiter note for w-1", notes)
	}
}
