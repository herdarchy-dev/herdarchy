package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

const (
	testClaudeIdlePane  = "────────────\n❯ \n────────────"
	testClaudeTypedPane = "────────────\n❯ draft\n────────────"
)

// claudeNudge is a noWaiterHarness whose w-1 has the idle session s-1, with a
// herdr that shows w-1 as status and session say and its pane as pane says.
type claudeNudge struct {
	*harness
	status, session, pane string
	// twice lists w-1 two times.
	twice   bool
	prompts []string
}

func newClaudeNudge(t *testing.T) *claudeNudge {
	t.Helper()
	c := &claudeNudge{harness: noWaiterHarness(t), status: "idle", session: "s-1", pane: testClaudeIdlePane}
	c.setTurn(store.RoleTurn{Session: "s-1", Turn: store.TurnIdle})
	c.runner.Handle = func(name string, args []string) ([]byte, error) {
		switch {
		case name != "herdr" || len(args) < 2:
		case args[0] == "agent" && args[1] == "list":
			session := ""
			if c.session != "" {
				session = fmt.Sprintf(`,"agent_session":{"agent":"claude","kind":"id","source":"herdr:claude","value":%q}`, c.session)
			}
			entry := fmt.Sprintf(`{"name":"w-1","agent":"claude","pane_id":"w1:p2","agent_status":%q%s}`, c.status, session)
			if c.twice {
				entry += "," + entry
			}
			return []byte(`{"result":{"agents":[` + entry + `]}}`), nil
		case args[0] == "pane" && args[1] == "read":
			return []byte(c.pane), nil
		case args[0] == "agent" && args[1] == "prompt":
			c.prompts = append(c.prompts, args[2]+":"+args[3])
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, nil
	}
	return c
}

func (c *claudeNudge) setTurn(rt store.RoleTurn) {
	c.t.Helper()
	c.storeWrite(func(tx *store.Tx) error { return tx.SetTurn("w-1", rt) })
}

// sweepAt runs mail sweep at d after the mail was sent and returns the
// prompts that it sent.
func (c *claudeNudge) sweepAt(d time.Duration) []string {
	c.t.Helper()
	c.at, c.prompts = clock.Add(d), nil
	if code := c.run("mail", "sweep"); code != ExitOK {
		c.t.Fatalf("sweep exit=%d stderr=%s", code, c.stderr.String())
	}
	return c.prompts
}

func (c *claudeNudge) events() []string {
	c.t.Helper()
	return c.rows(`SELECT role || '|' || session_id || '|' || decision FROM enforcer_events WHERE enforcer = ?`, claudeNudgeEnforcer)
}

func TestMailSweepNudgesClaudeWithoutWaiter(t *testing.T) {
	want := []string{"w1:p2:" + nudgeText}
	for _, tc := range []struct{ status, session string }{{"idle", "s-1"}, {"done", "s-1"}, {"idle", ""}} {
		t.Run(tc.status+"/"+tc.session, func(t *testing.T) {
			c := newClaudeNudge(t)
			c.status, c.session = tc.status, tc.session
			if got := c.sweepAt(10*time.Minute - time.Second); len(got) != 0 {
				t.Fatalf("within the grace period: prompts=%v, want none", got)
			}
			if got := c.sweepAt(10 * time.Minute); !slices.Equal(got, want) {
				t.Fatalf("prompts=%v, want %v", got, want)
			}
			if strings.Contains(strings.Join(c.commands(), "\n"), "herdr pane list") {
				t.Fatalf("tracked Claude nudge called pane list: %v", c.commands())
			}
			if got := c.events(); !slices.Equal(got, []string{"w-1|s-1|allow"}) {
				t.Fatalf("events=%v, want one for w-1", got)
			}
			// The cooldown runs from the nudge, not from the mail.
			for _, d := range []time.Duration{11 * time.Minute, 20*time.Minute - time.Second} {
				if got := c.sweepAt(d); len(got) != 0 {
					t.Fatalf("in the cooldown at +%s: prompts=%v, want none", d, got)
				}
			}
			if got := c.sweepAt(20 * time.Minute); !slices.Equal(got, want) || len(c.events()) != 2 {
				t.Fatalf("after the cooldown: prompts=%v events=%v, want a second nudge", got, c.events())
			}
		})
	}
}

func TestMailSweepClaudeNudgeCooldownHasFloor(t *testing.T) {
	c := newClaudeNudge(t)
	c.config(soloConfig + "\n[patrol]\nno_waiter_after = \"1m\"\n")
	if got := c.sweepAt(time.Minute); len(got) != 1 {
		t.Fatalf("prompts=%v, want one after no_waiter_after", got)
	}
	if got := c.sweepAt(11*time.Minute - time.Second); len(got) != 0 {
		t.Fatalf("prompts=%v, want none within 10 minutes of the last nudge", got)
	}
	if got := c.sweepAt(11 * time.Minute); len(got) != 1 {
		t.Fatalf("prompts=%v, want one 10 minutes after the last nudge", got)
	}
}

func TestMailSweepLeavesClaudeAlone(t *testing.T) {
	lastEvent := func(c *claudeNudge) (id int64) {
		c.storeWrite(func(tx *store.Tx) error { var err error; id, err = tx.LastEvent(); return err })
		return id
	}
	for name, set := range map[string]func(*claudeNudge){
		"live waiter": func(c *claudeNudge) {
			path := c.waiterFile("s-1")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				c.t.Fatal(err)
			}
			f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
			if err != nil {
				c.t.Fatal(err)
			}
			c.t.Cleanup(func() { f.Close() })
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				c.t.Fatal(err)
			}
		},
		"unknown waiter": func(c *claudeNudge) {
			path := c.waiterFile("s-1")
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				c.t.Fatal(err)
			}
			// The probe refuses a symbolic link.
			if err := os.Symlink(filepath.Join(c.stateHome, "elsewhere"), path); err != nil {
				c.t.Fatal(err)
			}
			if got := probeWaiter(c.storeRoot(), "s-1"); got != waiterUnknown {
				c.t.Fatalf("probe=%v, want unknown", got)
			}
		},
		"typed input":     func(c *claudeNudge) { c.pane = testClaudeTypedPane },
		"unreadable pane": func(c *claudeNudge) { c.pane = "" },
		"working":         func(c *claudeNudge) { c.status = "working" },
		"blocked":         func(c *claudeNudge) { c.status = "blocked" },
		"unknown status":  func(c *claudeNudge) { c.status = "unknown" },
		"listed twice":    func(c *claudeNudge) { c.twice = true },
		"other session":   func(c *claudeNudge) { c.session = "s-2" },
		"no session": func(c *claudeNudge) {
			c.session = ""
			storetest.Exec(c.t, c.storeRoot(), `DELETE FROM role_turns WHERE role = 'w-1'`)
		},
		"busy turn": func(c *claudeNudge) {
			c.setTurn(store.RoleTurn{Session: "s-1", Turn: store.TurnBusy})
		},
		"pending retry": func(c *claudeNudge) {
			c.setTurn(store.RoleTurn{Session: "s-1", Turn: store.TurnIdle, RetryCount: 1, RetryAfter: store.Stamp(clock.Add(time.Hour))})
		},
		"muted mail": func(c *claudeNudge) {
			c.setTurn(store.RoleTurn{Session: "s-1", Turn: store.TurnIdle, Interrupted: true, WakeAfterEvent: lastEvent(c)})
		},
		"paused": func(c *claudeNudge) {
			c.storeWrite(func(tx *store.Tx) error { _, err := tx.PauseRole("w-1", clock.Add(2*time.Hour), ""); return err })
		},
		"collected": func(c *claudeNudge) {
			c.storeWrite(func(tx *store.Tx) error { _, err := tx.CollectRole("w-1", true, false); return err })
		},
		"relayed mail": func(c *claudeNudge) {
			id := c.rows(`SELECT message_id FROM messages WHERE recipient = 'w-1'`)[0]
			c.storeWrite(func(tx *store.Tx) error { _, err := tx.RecordOutboundRelay("box", "w-1", id); return err })
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newClaudeNudge(t)
			set(c)
			if got := c.sweepAt(30 * time.Minute); len(got) != 0 || len(c.events()) != 0 {
				t.Fatalf("prompts=%v events=%v, want none", got, c.events())
			}
		})
	}
}

// Mail that a mark mutes does not lend its age to newer mail that wakes.
func TestMailSweepClaudeNudgeAgesOnlyWakingMail(t *testing.T) {
	c := newClaudeNudge(t)
	c.at = clock.Add(25 * time.Minute)
	c.storeWrite(func(tx *store.Tx) error {
		mark, err := tx.LastEvent()
		if err != nil {
			return err
		}
		if err := tx.SetTurn("w-1", store.RoleTurn{Session: "s-1", Turn: store.TurnIdle, Interrupted: true, WakeAfterEvent: mark}); err != nil {
			return err
		}
		_, err = tx.Send(store.Message{From: store.Meta, To: "w-1", Kind: store.KindNote, Body: "newer", Wakes: true}, store.Meta)
		return err
	})
	if got := c.sweepAt(30 * time.Minute); len(got) != 0 {
		t.Fatalf("prompts=%v, want none while the newer mail is young", got)
	}
	if got := c.sweepAt(35 * time.Minute); len(got) != 1 {
		t.Fatalf("prompts=%v, want one for the newer mail", got)
	}
}

func TestMailSendNeverNudgesClaudeWithoutWaiter(t *testing.T) {
	c := newClaudeNudge(t)
	c.at = clock.Add(30 * time.Minute)
	c.env["HERDR_PANE_ID"] = "w1:p1"
	if code := c.run("mail", "send", "--to", "w-1", "--ask", "--due", "+30m", "Check the build."); code != ExitOK {
		t.Fatalf("send exit=%d stderr=%s", code, c.stderr.String())
	}
	if len(c.prompts) != 0 || len(c.events()) != 0 {
		t.Fatalf("prompts=%v events=%v, want none from mail send", c.prompts, c.events())
	}
	if got := strings.Join(c.sweepAt(30*time.Minute), ","); got != "w1:p2:"+nudgeText {
		t.Fatalf("prompts=%q, want the sweep to nudge the same role", got)
	}
}
