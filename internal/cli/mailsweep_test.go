package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/inboxfeed"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// tokyo is the zone of the replays, which is not UTC, so that a line
// shows its times in the zone of the pass.
var tokyo = time.FixedZone("JST", 9*60*60)

// hm returns the time hh:mm:ss on the replay day.
func hm(t *testing.T, s string) time.Time {
	t.Helper()
	at, err := time.ParseInLocation("2006-01-02 15:04:05", "2030-01-01 "+s, tokyo)
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// panes are the panes of the roles a replay lists.
var panes = map[string]string{"meta": metaPane, "w1": workerPane, "lead": leadPane}

// replay drives the hooks, mail and sweep passes of one role setup over
// time, with a fake herdr.
type replay struct {
	*harness
	// status is the agent_status that herdr lists for each role; a role
	// that is not in it is not listed.
	status map[string]string
	// next is the time of the next sweep pass; passes are pass apart.
	next time.Time
	// timeline has one entry for each line of each pass, or "-" for a pass
	// with no line: "hh:mm:ss cause title".
	timeline []string
	// last has the lines of the last pass that passTo ran.
	last []sweepLine
	// down: herdr does not answer.
	down bool
}

const pass = 120 * time.Second

func newReplay(t *testing.T, start, firstPass time.Time) *replay {
	r := &replay{harness: newMailHarness(t), status: map[string]string{"meta": "idle", "w1": "idle"}, next: firstPass}
	r.at = start
	r.list()
	return r
}

func newActiveReplay(t *testing.T, start, firstPass time.Time) *replay {
	t.Helper()
	r := newReplay(t, start, firstPass)
	if err := store.Write(context.Background(), r.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, start, func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{
			Role: "w1", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local",
			PaneID: workerPane, TabID: "w1:t2", AgentKind: "claude",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestMailSweepTracksLiveConsultButNotUnlistedSubagent(t *testing.T) {
	t.Parallel()
	if !actor.CapabilitiesOf(actor.KindConsult).MailSweep || actor.CapabilitiesOf(actor.KindSubagent).MailSweep {
		t.Fatal("consult and subagent mail sweep capabilities diverged")
	}
	h := newMailHarness(t)
	consult := actor.ConsultRoleName("w-demo:p9")
	h.storeWrite(func(tx *store.Tx) error {
		for _, recipient := range []string{consult, "subagent-demo"} {
			if _, err := tx.Send(store.Message{From: store.Meta, To: recipient, Kind: store.KindNote, Wakes: true, Body: "Synthetic mail"}, "test"); err != nil {
				return err
			}
		}
		return nil
	})
	var findings []sweepFinding
	if err := store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
		var err error
		findings, err = sweepFindings(s, herdr.Roles{consult: herdr.Idle}, nil, h.now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(findings) != 1 || findings[0].Cause != store.CauseUnread || findings[0].MessageID == "" {
		t.Fatalf("sweep findings = %+v, want only the live consultation's unread note", findings)
	}
}

func TestMailSweepPrunesExpiredPolicyOverrides(t *testing.T) {
	h := newMailHarness(t)
	c, d := h.result("policy", "override", "set", "--max-concurrent", "codex=1", "--until", "+1s", "--reason", "fixture")
	if c != ExitOK || d["outcome"] != "ok" {
		t.Fatalf("set policy override: exit %d, %v", c, d)
	}
	h.at = h.now().Add(2 * time.Second)
	c, d = h.sweep()
	if c != ExitOK || d["outcome"] != "ok" {
		t.Fatalf("mail sweep: exit %d, %v", c, d)
	}
	if got := h.rows(`SELECT override_key || '|' || action || '|' || actor FROM policy_override_events ORDER BY event_id`); !reflect.DeepEqual(got, []string{"max_concurrent:codex|set|operator", "max_concurrent:codex|expired|sweep"}) {
		t.Fatalf("policy override events = %v", got)
	}
	if got := h.rows(`SELECT override_key FROM policy_overrides`); len(got) != 0 {
		t.Fatalf("expired overrides remain active: %v", got)
	}
}

// list makes herdr list the roles in status, unless herdr is down.
func (r *replay) list() {
	r.t.Helper()
	if r.down {
		return
	}
	var agents []map[string]any
	for _, role := range slices.Sorted(func(yield func(string) bool) {
		for role := range r.status {
			if !yield(role) {
				return
			}
		}
	}) {
		agents = append(agents, map[string]any{"name": role, "agent": "codex", "pane_id": panes[role], "tab_id": "w1:t1", "agent_status": r.status[role]})
	}
	data, err := json.Marshal(map[string]any{"result": map[string]any{"type": "agent_list", "agents": agents}})
	if err != nil {
		r.t.Fatal(err)
	}
	r.answer(string(data), nil)
}

// set makes herdr list role with status from now on, or not list it when
// status is "".
func (r *replay) set(role, status string) {
	if status == "" {
		delete(r.status, role)
	} else {
		r.status[role] = status
	}
	r.list()
}

// herdrDown makes 'herdr agent list' fail until herdrUp.
func (r *replay) herdrDown() {
	r.down = true
	r.answer("", fmt.Errorf("herdr: no server"))
}

// herdrGarbled makes 'herdr agent list' answer with output that does not
// parse, until herdrUp.
func (r *replay) herdrGarbled() {
	r.down = true
	r.answer(`{"result":{"agents":[{"name":"w1"`, nil)
}

// herdrUp makes herdr answer again, with the roles in status.
func (r *replay) herdrUp() {
	r.down = false
	r.list()
}

// home is HOME of the sweep: the Inbox feed is under it.
func (h *harness) home() string { return filepath.Join(filepath.Dir(h.stateHome), "home") }

func (h *harness) feedPath() string {
	return filepath.Join(h.home(), ".local", "state", "inbox", "feeds", inboxfeed.FileName)
}

// sweepLine is one line of a mail sweep result.
type sweepLine struct {
	MessageID string `json:"message_id"`
	Cause     string `json:"cause"`
	Passes    int    `json:"passes"`
	Title     string `json:"title"`
	Detail    string `json:"detail"`
}

// sweep runs mail sweep --json with optional extra args and returns its exit code and result.
func (h *harness) sweep(extra ...string) (int, map[string]any) {
	h.t.Helper()
	h.env = map[string]string{"HOME": h.home()}
	defer func() { h.env = nil }()
	args := append([]string{"mail", "sweep"}, extra...)
	return h.result(args...)
}

// sweepLines runs a pass and returns its lines, after checking that the
// feed file holds the same lines, stamped with the pass. The pass must
// succeed, or, while herdr is down, end partial with herdr_unavailable.
func (r *replay) sweepLines() []sweepLine {
	h := r.harness
	h.t.Helper()
	code, doc := h.sweep()
	switch {
	case !r.down && code == ExitOK && doc["outcome"] == "ok":
	case r.down && code == ExitTempFail && doc["outcome"] == "partial" && doc["error"].(map[string]any)["code"] == "herdr_unavailable":
	default:
		h.t.Fatalf("mail sweep with herdr down %v: exit %d, %v, stderr %q", r.down, code, doc, h.stderr.String())
	}
	data, err := json.Marshal(doc["data"].(map[string]any)["lines"])
	if err != nil {
		h.t.Fatal(err)
	}
	var lines []sweepLine
	if err := json.Unmarshal(data, &lines); err != nil {
		h.t.Fatal(err)
	}
	var feed struct {
		Source      string `json:"source"`
		DisplayName string `json:"displayName"`
		Target      string `json:"target"`
		NoExpiry    bool   `json:"noExpiry"`
		WrittenAt   int64  `json:"writtenAt"`
		Entries     []struct {
			Key, State, Title, Detail string
			At                        int64
		} `json:"entries"`
	}
	data, err = os.ReadFile(h.feedPath())
	if err != nil {
		h.t.Fatal(err)
	}
	if err := json.Unmarshal(data, &feed); err != nil {
		h.t.Fatal(err)
	}
	at := h.now().UnixMilli()
	entries := feed.Entries
	// With no herdr, the feed starts with a row that says so.
	if r.down {
		if len(entries) == 0 || entries[0].Key != "mail/sweep/herdr_unavailable" || entries[0].State != "working" || entries[0].At != at ||
			entries[0].Title != "The mail sweep cannot read herdr: it finds no new gone, unread or silent mail" ||
			!strings.HasPrefix(entries[0].Detail, "At "+h.now().Format("15:04")+", 'herdr agent list' failed: ") {
			h.t.Fatalf("feed entries %+v with no herdr, want the row that says so first", entries)
		}
		entries = entries[1:]
	}
	if feed.Source != inboxfeed.Source || feed.DisplayName != inboxfeed.DisplayName ||
		feed.Target != inboxfeed.TargetAsks || !feed.NoExpiry ||
		feed.WrittenAt != at || len(entries) != len(lines) {
		h.t.Fatalf("feed %+v with %d entries, want %d lines at %d", feed, len(entries), len(lines), at)
	}
	for i, e := range entries {
		l := lines[i]
		if e.Key != "mail/"+l.MessageID+"/"+l.Cause || e.State != "working" || e.Title != l.Title || e.Detail != l.Detail || e.At != at {
			h.t.Fatalf("feed entry %+v, want the line %+v at %d", e, l, at)
		}
	}
	return lines
}

// passTo runs the sweep passes due up to end, each at its time, and adds
// their lines to the timeline.
func (r *replay) passTo(end time.Time) {
	r.t.Helper()
	for !r.next.After(end) {
		r.at = r.next
		lines := r.sweepLines()
		r.last = lines
		at := r.at.Format("15:04:05")
		if r.down {
			at += " (no herdr)"
		}
		if len(lines) == 0 {
			r.timeline = append(r.timeline, at+" -")
		}
		for _, l := range lines {
			r.timeline = append(r.timeline, at+" "+l.Cause+" "+l.Title)
		}
		r.next = r.next.Add(pass)
	}
}

// do runs passes up to at, then sets the clock to at for what follows.
func (r *replay) do(at time.Time) {
	r.t.Helper()
	r.passTo(at)
	r.at = at
}

// as runs mail args from the pane of role with --json.
func (r *replay) as(role string, args ...string) (int, map[string]any) {
	r.t.Helper()
	r.env = map[string]string{"HERDR_PANE_ID": panes[role]}
	defer func() { r.env = nil }()
	return r.result(append([]string{"mail"}, args...)...)
}

// ask sends an ask from meta to w1, due in an hour, and returns its ID.
func (r *replay) ask(body string) string {
	r.t.Helper()
	return r.send(metaPane, "--to", "w1", "--ask", "--due", "+60m", body)["id"].(string)
}

// readMail runs a turn of meta, as its waiter does, whose Stop shows meta
// its mail.
func (r *replay) readMail() {
	r.t.Helper()
	r.prompt(metaPane)
	if res := r.stop(metaPane, "Read."); res.code != ExitOK {
		r.t.Fatalf("meta's Stop: %+v", res)
	}
}

// apiError is the error line that Claude Code 2.1.347 put in a StopFailure
// after a 500, without the sentence after it, which names the proxy that
// the measurement ran through.
const apiError = "API Error: 500 Internal server error. This is a server-side issue, usually temporary — try again in a moment."

// stopFailure ends the turn of w1 on an API error, with the input that
// Claude Code 2.1.347 gave the StopFailure hook after a 529 or a 500: error
// server_error, no error_details, and the error line as the last message.
func (r *replay) stopFailure() {
	r.t.Helper()
	var in map[string]any
	set := map[string]any{"error": "server_error", "last_assistant_message": apiError}
	if err := json.Unmarshal([]byte(r.turnInput(workerPane, fixtureOf["stopfailure"], set)), &in); err != nil {
		r.t.Fatal(err)
	}
	delete(in, "error_details")
	data, err := json.Marshal(in)
	if err != nil {
		r.t.Fatal(err)
	}
	if res := r.hook(workerPane, "stopfailure", string(data)); res.code != ExitOK {
		r.t.Fatalf("StopFailure: %+v", res)
	}
}

// filedBy returns the ID of the one message that role sent of kind.
func (r *replay) filedBy(role, kind string) string {
	r.t.Helper()
	ids := r.rows(`SELECT message_id FROM messages WHERE sender = ? AND kind = ?`, role, kind)
	if len(ids) != 1 {
		r.t.Fatalf("%s sent %d messages of kind %s, want 1", role, len(ids), kind)
	}
	return ids[0]
}

func (r *replay) assertTimeline(want []string) {
	r.t.Helper()
	if !slices.Equal(r.timeline, want) {
		r.t.Fatalf("timeline:\n%s\nwant:\n%s", strings.Join(r.timeline, "\n"), strings.Join(want, "\n"))
	}
}

// A worker stops on an API error while it holds an ask, and nothing
// restarts it. The line shows by 21:04, and it is past due at its due.
func TestMailSweepReplayStopOnAPIError(t *testing.T) {
	t.Parallel()
	r := newReplay(t, hm(t, "20:50:00"), hm(t, "20:52:30"))
	r.ask("Build the CLI parser")
	r.at = hm(t, "20:50:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "21:00:00"))
	r.stopFailure()
	r.set("w1", "idle")
	r.do(hm(t, "21:00:05"))
	r.readMail()
	r.passTo(hm(t, "21:04:30"))
	want := "The ask was shown at 20:50, and no reply or open ask on it was sent since. Its last turn ended at 21:00. " +
		"Last note from w1, at 21:00: w1 stopped on an API error: server_error Last message: " + apiError +
		" Your ask is set aside: after a DON…"
	if len(r.last) != 1 || r.last[0].Detail != want {
		t.Fatalf("lines %+v at 21:04:30, want one with the detail %q", r.last, want)
	}
	r.passTo(hm(t, "21:52:30"))
	timeline := []string{"20:52:30 -", "20:54:30 -", "20:56:30 -", "20:58:30 -", "21:00:30 -"}
	for at := hm(t, "21:02:30"); at.Before(hm(t, "21:50:00")); at = at.Add(pass) {
		timeline = append(timeline, at.Format("15:04:05")+" silent w1 is idle and has filed nothing on meta's ask: Build the CLI parser")
	}
	pastDue := "past_due w1 has not answered meta's ask, due 21:50: Build the CLI parser"
	r.assertTimeline(append(timeline, "21:50:30 "+pastDue, "21:52:30 "+pastDue))
}

// A worker sends a STATUS note, then stops on an API error at
// 22:08. The note does not hold the line back: it shows by 22:12, and it
// is past due at its due.
func TestMailSweepReplayStopAfterAStatusNote(t *testing.T) {
	t.Parallel()
	r := newReplay(t, hm(t, "21:50:00"), hm(t, "21:52:20"))
	r.ask("Fix the failing CI")
	r.at = hm(t, "21:50:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "21:55:06"))
	r.send(workerPane, "--to", "meta", "--note", "STATUS w1: the tests pass locally")
	r.do(hm(t, "22:08:00"))
	r.stopFailure()
	r.set("w1", "idle")
	r.do(hm(t, "22:08:05"))
	r.readMail()
	r.passTo(hm(t, "22:52:20"))
	want := []string{}
	for at := hm(t, "21:52:20"); at.Before(hm(t, "22:10:00")); at = at.Add(pass) {
		want = append(want, at.Format("15:04:05")+" -")
	}
	for at := hm(t, "22:10:20"); at.Before(hm(t, "22:50:00")); at = at.Add(pass) {
		want = append(want, at.Format("15:04:05")+" silent w1 is idle and has filed nothing on meta's ask: Fix the failing CI")
	}
	pastDue := "past_due w1 has not answered meta's ask, due 22:50: Fix the failing CI"
	r.assertTimeline(append(want, "22:50:20 "+pastDue, "22:52:20 "+pastDue))
}

// A worker ends its turn BLOCKED, then withdraws that ask in a turn the
// user typed, and the turn stops on an API error. The withdrawn ask leaves
// meta nothing to act on, so the worker is silent on meta's ask by 09:06,
// and past due at its due.
func TestMailSweepReplayStopAfterAWithdrawnAsk(t *testing.T) {
	t.Parallel()
	r := newReplay(t, hm(t, "09:00:00"), hm(t, "09:04:00"))
	r.ask("Port the store to schema 3")
	r.at = hm(t, "09:00:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "09:01:00"))
	r.stopAgain(workerPane, "BLOCKED w1: which schema version?")
	r.set("w1", "idle")
	r.do(hm(t, "09:01:05"))
	r.readMail()
	q1 := r.filedBy("w1", "ask")
	r.do(hm(t, "09:02:00"))
	r.set("w1", "working")
	r.prompt(workerPane)
	if code, doc := r.as("w1", "close", q1, "Found it; going on."); code != ExitOK {
		t.Fatalf("w1 withdraws its ask: %d %v", code, doc)
	}
	r.do(hm(t, "09:02:05"))
	r.readMail()
	r.do(hm(t, "09:03:00"))
	r.stopFailure()
	r.set("w1", "idle")
	r.do(hm(t, "09:03:05"))
	r.readMail()
	r.passTo(hm(t, "10:02:00"))
	want := []string{"09:04:00 -"}
	for at := hm(t, "09:06:00"); at.Before(hm(t, "10:00:00")); at = at.Add(pass) {
		want = append(want, at.Format("15:04:05")+" silent w1 is idle and has filed nothing on meta's ask: Port the store to schema 3")
	}
	pastDue := "past_due w1 has not answered meta's ask, due 10:00: Port the store to schema 3"
	r.assertTimeline(append(want, "10:00:00 "+pastDue, "10:02:00 "+pastDue))
}

// A worker ends its turn BLOCKED, which asks meta due 15
// minutes later, and meta holds the ask. One line shows by 22:03 and stays
// while the ask is open. Meta cannot close it; it leaves one pass after
// meta answers it.
func TestMailSweepReplayBlockedAskHeldByMeta(t *testing.T) {
	t.Parallel()
	r := newReplay(t, hm(t, "21:30:00"), hm(t, "21:31:30"))
	r.ask("Open the PR for the parser")
	r.at = hm(t, "21:30:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "21:46:00"))
	r.stopAgain(workerPane, "BLOCKED w1: the reviewer refuses long lines; waiting")
	r.set("w1", "idle")
	r.do(hm(t, "21:46:05"))
	r.readMail()
	q1 := r.filedBy("w1", "ask")
	r.do(hm(t, "22:06:00"))
	code, doc := r.as("meta", "close", q1, "parked until the reviewer is back")
	assertError(t, code, doc, ExitRefused, "mail_cannot_close")
	if next := doc["error"].(map[string]any)["next_action"]; next != "Answer it with 'herdarchy mail send --re "+q1+" BODY'." {
		t.Fatalf("next action %q", next)
	}
	r.do(hm(t, "22:08:00"))
	r.as("meta", "send", "--re", q1, "Split the long lines and push again.")
	r.do(hm(t, "22:09:40"))
	// The answer makes the ask w1 set aside unread again; w1's waiter wakes
	// it, and its Stop shows the answer and the ask.
	r.set("w1", "working")
	r.showAsks(workerPane)
	r.passTo(hm(t, "22:11:30"))
	pastDue := "past_due meta has not answered w1's ask, due 22:01: BLOCKED w1: the reviewer refuses long lines; waiting"
	want := []string{}
	for at := hm(t, "21:31:30"); at.Before(hm(t, "22:01:00")); at = at.Add(pass) {
		want = append(want, at.Format("15:04:05")+" -")
	}
	r.assertTimeline(append(want,
		"22:01:30 "+pastDue,
		"22:03:30 "+pastDue,
		"22:05:30 "+pastDue,
		"22:07:30 "+pastDue,
		"22:09:30 -",
		"22:11:30 -",
	))
}

// A worker ends its turn DONE, and meta holds the reply.
// One line shows by 22:05. Once meta closes the reply, the idle worker
// that holds no ask shows instead.
func TestMailSweepReplayDoneHeldByMeta(t *testing.T) {
	t.Parallel()
	r := newActiveReplay(t, hm(t, "21:30:00"), hm(t, "21:31:30"))
	r.ask("Open the PR for the lexer")
	r.at = hm(t, "21:30:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "21:48:00"))
	r.stopAgain(workerPane, "DONE w1: PR ready")
	r.set("w1", "idle")
	r.do(hm(t, "21:48:05"))
	r.readMail()
	reply := r.filedBy("w1", "reply")
	r.do(hm(t, "22:06:00"))
	if code, doc := r.as("meta", "close", reply, "Merged."); code != ExitOK {
		t.Fatalf("meta's close of the reply: exit %d, %v", code, doc)
	}
	r.passTo(hm(t, "22:09:30"))
	pastDue := "past_due meta has not acted on w1's DONE, due 22:03: DONE w1: PR ready"
	silent := "silent w1 is idle and holds no ask"
	want := []string{}
	for at := hm(t, "21:31:30"); at.Before(hm(t, "22:03:00")); at = at.Add(pass) {
		want = append(want, at.Format("15:04:05")+" -")
	}
	r.assertTimeline(append(want,
		"22:03:30 "+pastDue,
		"22:05:30 "+pastDue,
		"22:07:30 "+silent,
		"22:09:30 "+silent,
	))
}

func TestMailSweepDropsPastDueReplyFromEndedRole(t *testing.T) {
	t.Parallel()
	for _, state := range []string{store.RoleClosed, store.RoleCollected} {
		t.Run(state, func(t *testing.T) {
			r := newActiveReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
			r.ask("Build the parser")
			r.at = hm(t, "09:00:10")
			r.showAsks(workerPane)
			r.set("w1", "working")
			r.do(hm(t, "09:01:00"))
			r.stopAgain(workerPane, "DONE w1: parser ready")
			reply := r.filedBy("w1", "reply")

			r.set("w1", "working")
			if lines := r.sweepLinesAt(hm(t, "09:20:00")); !hasSweepLine(lines, reply, string(store.CausePastDue)) {
				t.Fatalf("active role's reply was not past due: %+v", lines)
			}
			if err := store.Write(context.Background(), r.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, r.at, func(tx *store.Tx) error {
				_, err := tx.CollectRole("w1", state == store.RoleClosed, true)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if lines := r.sweepLinesAt(hm(t, "09:22:00")); hasSweepLine(lines, reply, string(store.CausePastDue)) {
				t.Fatalf("ended role's reply remained past due: %+v", lines)
			}
		})
	}
}

func TestMailSweepDropsPastDueForIneligibleRecipient(t *testing.T) {
	t.Parallel()
	for _, state := range []string{store.RoleClosed, store.RoleCollected, "paused"} {
		t.Run(state, func(t *testing.T) {
			r := newActiveReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
			ask := r.send(metaPane, "--to", "w1", "--ask", "--due", "+1m", "Build the parser")["id"].(string)
			r.at = hm(t, "09:00:10")
			if err := store.Write(context.Background(), r.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, r.at, func(tx *store.Tx) error {
				if state == "paused" {
					_, err := tx.PauseRole("w1", hm(t, "09:30:00"), "fixture pause")
					return err
				}
				_, err := tx.CollectRole("w1", state == store.RoleClosed, true)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			for _, at := range []string{"09:02:00", "09:04:00"} {
				lines := r.sweepLinesAt(hm(t, at))
				if hasSweepLine(lines, ask, string(store.CausePastDue)) {
					t.Fatalf("ineligible recipient's ask remained past due at %s: %+v", at, lines)
				}
				if hasSweepLine(lines, ask, string(store.CauseUnread)) {
					t.Fatalf("ineligible recipient's ask was reported unread at %s: %+v", at, lines)
				}
			}
		})
	}
}

func hasSweepLine(lines []sweepLine, id, cause string) bool {
	for _, line := range lines {
		if line.MessageID == id && line.Cause == cause {
			return true
		}
	}
	return false
}

// A stale herdr: a worker stops on an API error, and herdr keeps showing it
// working for 3 hours. The ask to it shows one pass after its due and stays,
// also once herdr shows the worker idle.
func TestMailSweepReplayHerdrShowsAStoppedWorkerWorking(t *testing.T) {
	t.Parallel()
	r := newReplay(t, hm(t, "18:00:00"), hm(t, "18:01:00"))
	r.ask("Rebase the store branch")
	r.at = hm(t, "18:00:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "18:05:00"))
	r.stopFailure()
	r.do(hm(t, "18:05:05"))
	r.readMail()
	r.do(hm(t, "21:02:00"))
	r.set("w1", "idle")
	r.passTo(hm(t, "21:05:00"))
	want := []string{}
	for at := hm(t, "18:01:00"); !at.After(hm(t, "21:05:00")); at = at.Add(pass) {
		line := "-"
		if !at.Before(hm(t, "19:00:00")) {
			line = "past_due w1 has not answered meta's ask, due 19:00: Rebase the store branch"
		}
		want = append(want, at.Format("15:04:05")+" "+line)
	}
	r.assertTimeline(want)
	if want[30] != "19:01:00 past_due w1 has not answered meta's ask, due 19:00: Rebase the store branch" {
		t.Fatalf("the first line is %q, want it at 19:01:00", want[30])
	}
}

// herdr stops answering while a stopped worker holds an ask: from 09:05 to
// 09:21, and again from 09:49 to 10:03, across the ask's due at 10:00. The
// silent line stays while herdr is down and goes on with its count when
// herdr is back, and the past_due line shows at the first pass after the
// due, with herdr down.
func TestMailSweepReplayHerdrDownPastTheDue(t *testing.T) {
	t.Parallel()
	r := newReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
	r.ask("Review the parser")
	r.at = hm(t, "09:00:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "09:01:00"))
	r.stopFailure()
	r.set("w1", "idle")
	r.do(hm(t, "09:01:05"))
	r.readMail()
	r.do(hm(t, "09:05:00"))
	r.herdrDown()
	r.do(hm(t, "09:21:00"))
	r.herdrUp()
	r.do(hm(t, "09:49:00"))
	r.herdrDown()
	r.do(hm(t, "10:03:00"))
	r.herdrUp()
	r.passTo(hm(t, "10:06:00"))
	silent := " silent w1 is idle and has filed nothing on meta's ask: Review the parser"
	pastDue := " past_due w1 has not answered meta's ask, due 10:00: Review the parser"
	want := []string{"09:02:00 -", "09:04:00" + silent}
	for at := hm(t, "09:06:00"); !at.After(hm(t, "10:06:00")); at = at.Add(pass) {
		stamp := at.Format("15:04:05")
		if down := at.After(hm(t, "09:05:00")) && at.Before(hm(t, "09:21:00")) ||
			at.After(hm(t, "09:49:00")) && at.Before(hm(t, "10:03:00")); down {
			stamp += " (no herdr)"
		}
		line := silent
		if !at.Before(hm(t, "10:00:00")) {
			line = pastDue
		}
		want = append(want, stamp+line)
	}
	r.assertTimeline(want)
}

// A worker files DONE at 09:01, and meta reads it but leaves the reply
// open. Meta sends a new ask at 09:05, and the worker stops on an API error
// at 09:10 while it holds that ask. The worker is silent on the new ask at
// 09:14, the same pass as when meta closes the reply: the reply it waits on
// is older than the ask it holds.
func TestMailSweepReplayDoneLeftOpenThenANewAsk(t *testing.T) {
	t.Parallel()
	for _, closed := range []bool{true, false} {
		t.Run(fmt.Sprintf("reply closed %v", closed), func(t *testing.T) {
			r := newActiveReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
			r.ask("Write the docs")
			r.at = hm(t, "09:00:10")
			r.showAsks(workerPane)
			r.set("w1", "working")
			r.do(hm(t, "09:01:00"))
			r.stopAgain(workerPane, "DONE w1: the docs are written")
			r.set("w1", "idle")
			r.do(hm(t, "09:01:05"))
			r.readMail()
			if closed {
				r.as("meta", "close", r.filedBy("w1", "reply"), "Thanks.")
			}
			r.do(hm(t, "09:05:00"))
			r.ask("Then the tests")
			r.at = hm(t, "09:05:10")
			r.showAsks(workerPane)
			r.set("w1", "working")
			r.do(hm(t, "09:10:00"))
			r.stopFailure()
			r.set("w1", "idle")
			r.do(hm(t, "09:10:05"))
			r.readMail()
			r.passTo(hm(t, "09:20:00"))
			silent := " silent w1 is idle and has filed nothing on meta's ask: Then the tests"
			want := []string{"09:02:00 -", "09:04:00 -", "09:06:00 -", "09:08:00 -", "09:10:00 -", "09:12:00 -", "09:14:00" + silent}
			for _, at := range []string{"09:16:00", "09:18:00", "09:20:00"} {
				if !closed {
					want = append(want, at+" past_due meta has not acted on w1's DONE, due 09:16: DONE w1: the docs are written")
				}
				want = append(want, at+silent)
			}
			r.assertTimeline(want)
		})
	}
}

// A worker that holds an ask sends an ask of its own, on something else,
// and waits on it. It is not silent on the older ask it holds while its
// own ask is open, also once that is past due.
func TestMailSweepWaitsOnItsOwnAskOverAnOlderAsk(t *testing.T) {
	t.Parallel()
	r := newReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
	r.set("meta", "working")
	r.ask("Write the docs")
	r.at = hm(t, "09:00:10")
	r.showAsks(workerPane)
	r.do(hm(t, "09:01:00"))
	r.as("w1", "send", "--to", "meta", "--ask", "--due", "+30m", "Which format do the docs use?")
	r.passTo(hm(t, "09:36:00"))
	var want []string
	for at := hm(t, "09:02:00"); at.Before(hm(t, "09:31:00")); at = at.Add(pass) {
		want = append(want, at.Format("15:04:05")+" -")
	}
	for _, at := range []string{"09:32:00", "09:34:00", "09:36:00"} {
		want = append(want, at+" past_due meta has not answered w1's ask, due 09:31: Which format do the docs use?")
	}
	r.assertTimeline(want)
}

// Meta sends two asks at once. A Stop shows one ask, so the worker is
// shown the second in the turn after its DONE on the first, which meta
// reads and leaves open. The worker stops on an API error at 09:10 and is
// silent on the second ask at 09:14, the 2nd pass after the stop, though
// that ask was sent before the DONE.
func TestMailSweepReplaySecondAskAfterADoneLeftOpen(t *testing.T) {
	t.Parallel()
	r := newActiveReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
	r.ask("Write the docs")
	r.ask("Then the tests")
	r.at = hm(t, "09:00:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "09:01:00"))
	r.stopAgain(workerPane, "DONE w1: the docs are written")
	r.do(hm(t, "09:01:05"))
	r.readMail()
	// The worker's waiter wakes a new turn for the second ask.
	r.do(hm(t, "09:01:10"))
	if shown := r.showAsks(workerPane); !strings.Contains(shown, "Then the tests") {
		t.Fatalf("the second turn showed %q", shown)
	}
	r.do(hm(t, "09:10:00"))
	r.stopFailure()
	r.set("w1", "idle")
	r.do(hm(t, "09:10:05"))
	r.readMail()
	r.passTo(hm(t, "09:20:00"))
	silent := " silent w1 is idle and has filed nothing on meta's ask: Then the tests"
	pastDue := " past_due meta has not acted on w1's DONE, due 09:16: DONE w1: the docs are written"
	r.assertTimeline([]string{
		"09:02:00 -", "09:04:00 -", "09:06:00 -", "09:08:00 -", "09:10:00 -", "09:12:00 -",
		"09:14:00" + silent,
		"09:16:00" + pastDue, "09:16:00" + silent,
		"09:18:00" + pastDue, "09:18:00" + silent,
		"09:20:00" + pastDue, "09:20:00" + silent,
	})
}

// A worker with two open messages of its own waits on the newer one. Its
// DONE on the first ask is left open, and it is shown the second ask after
// the DONE. In that turn it sends meta an ask of its own, on something
// else, and stops on an API error. It waits on its own ask, sent after it
// was shown the second ask, so it is never silent on that ask: only the
// past_due lines of its DONE and of its own ask show.
func TestMailSweepReplayOwnAskAfterTheShownAskWithADoneLeftOpen(t *testing.T) {
	t.Parallel()
	r := newActiveReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
	r.ask("Write the docs")
	r.ask("Then the tests")
	r.at = hm(t, "09:00:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "09:01:00"))
	r.stopAgain(workerPane, "DONE w1: the docs are written")
	r.do(hm(t, "09:01:05"))
	r.readMail()
	r.do(hm(t, "09:01:10"))
	if shown := r.showAsks(workerPane); !strings.Contains(shown, "Then the tests") {
		t.Fatalf("the second turn showed %q", shown)
	}
	r.do(hm(t, "09:03:00"))
	r.as("w1", "send", "--to", "meta", "--ask", "--due", "+30m", "Which test runner?")
	r.do(hm(t, "09:04:00"))
	r.stopFailure()
	r.set("w1", "idle")
	r.do(hm(t, "09:04:05"))
	r.readMail()
	r.passTo(hm(t, "09:36:00"))
	var want []string
	for at := hm(t, "09:02:00"); at.Before(hm(t, "09:15:00")); at = at.Add(pass) {
		want = append(want, at.Format("15:04:05")+" -")
	}
	for at := hm(t, "09:16:00"); !at.After(hm(t, "09:36:00")); at = at.Add(pass) {
		want = append(want, at.Format("15:04:05")+" past_due meta has not acted on w1's DONE, due 09:16: DONE w1: the docs are written")
		if !at.Before(hm(t, "09:34:00")) {
			want = append(want, at.Format("15:04:05")+" past_due meta has not answered w1's ask, due 09:33: Which test runner?")
		}
	}
	r.assertTimeline(want)
}

// A worker stops on an API error on an ask, which is set aside. Its DONE on
// a newer ask, which meta reads and leaves open, brings the set-aside ask
// back, and the worker stops on it again at 09:06. It is silent on it at
// 09:10, the 2nd pass after the stop.
func TestMailSweepReplaySetAsideAskBackAfterADoneLeftOpen(t *testing.T) {
	t.Parallel()
	r := newActiveReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
	r.ask("Fix the CI")
	r.at = hm(t, "09:00:10")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "09:01:00"))
	r.stopFailure()
	r.set("w1", "idle")
	r.do(hm(t, "09:01:05"))
	r.readMail()
	r.do(hm(t, "09:02:30"))
	r.ask("Write the docs")
	r.at = hm(t, "09:02:40")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.do(hm(t, "09:03:00"))
	r.stopAgain(workerPane, "DONE w1: the docs are written")
	r.do(hm(t, "09:03:05"))
	r.readMail()
	// The DONE sent the set-aside ask back to unread; the waiter wakes a
	// new turn for it.
	r.do(hm(t, "09:03:10"))
	if shown := r.showAsks(workerPane); !strings.Contains(shown, "Fix the CI") {
		t.Fatalf("the third turn showed %q", shown)
	}
	r.do(hm(t, "09:06:00"))
	r.stopFailure()
	r.set("w1", "idle")
	r.do(hm(t, "09:06:05"))
	r.readMail()
	r.passTo(hm(t, "09:20:00"))
	silent := " silent w1 is idle and has filed nothing on meta's ask: Fix the CI"
	pastDue := " past_due meta has not acted on w1's DONE, due 09:18: DONE w1: the docs are written"
	r.assertTimeline([]string{
		"09:02:00 -", "09:04:00 -", "09:06:00 -", "09:08:00 -",
		"09:10:00" + silent, "09:12:00" + silent, "09:14:00" + silent, "09:16:00" + silent,
		"09:18:00" + pastDue, "09:18:00" + silent,
		"09:20:00" + pastDue, "09:20:00" + silent,
	})
}

// A worker that holds an ask and waits on an ask of its own is not silent
// on the older ask when an ask it has not read yet comes after its own:
// only an ask it was shown ends the wait. The unread ask gets its line.
func TestMailSweepAnUnreadAskDoesNotEndTheWait(t *testing.T) {
	t.Parallel()
	r := newReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
	r.set("meta", "working")
	r.ask("Write the docs")
	r.at = hm(t, "09:00:10")
	r.showAsks(workerPane)
	r.do(hm(t, "09:01:00"))
	r.as("w1", "send", "--to", "meta", "--ask", "--due", "+30m", "Which format do the docs use?")
	r.do(hm(t, "09:01:30"))
	r.ask("Then the tests")
	r.passTo(hm(t, "09:08:00"))
	unread := " unread w1 has not read 1 message(s) since 09:01"
	r.assertTimeline([]string{"09:02:00 -", "09:04:00" + unread, "09:06:00" + unread, "09:08:00" + unread})
}

// A pass with no herdr, whether the list fails or does not parse, keeps an
// unread line with its count, and the count goes on when herdr answers
// again.
func TestMailSweepHerdrDownKeepsUnread(t *testing.T) {
	t.Parallel()
	for name, fail := range map[string]func(*replay){
		"the list fails":          (*replay).herdrDown,
		"the list does not parse": (*replay).herdrGarbled,
	} {
		t.Run(name, func(t *testing.T) {
			r := newReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
			r.ask("Write the docs")
			r.do(hm(t, "09:05:00"))
			fail(r)
			r.do(hm(t, "09:09:00"))
			if got := r.rows(`SELECT cause, passes FROM mail_watch`); !slices.Equal(got, []string{"unread|2"}) {
				t.Fatalf("mail_watch = %q with no herdr, want unread at 2", got)
			}
			r.herdrUp()
			r.passTo(hm(t, "09:10:00"))
			if len(r.last) != 1 || r.last[0].Passes != 3 {
				t.Fatalf("lines %+v at 09:10, want one unread line at 3 passes", r.last)
			}
			unread := " unread w1 has not read 1 message(s) since 09:00"
			r.assertTimeline([]string{
				"09:02:00 -", "09:04:00" + unread,
				"09:06:00 (no herdr)" + unread, "09:08:00 (no herdr)" + unread,
				"09:10:00" + unread,
			})
		})
	}
}

// passLines runs one pass at at and returns its lines as "cause title".
func (r *replay) passLines(at time.Time) []string {
	r.t.Helper()
	r.at = at
	out := []string{}
	for _, l := range r.sweepLines() {
		out = append(out, l.Cause+" "+l.Title)
	}
	return out
}

func TestMailSweepGone(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.ask("Write the docs")
	r.set("w1", "")
	want := []string{"gone w1 is gone, with meta's ask open: Write the docs"}
	if got := r.passLines(clock.Add(pass)); !slices.Equal(got, want) {
		t.Fatalf("pass 1 = %q, want %q", got, want)
	}
	// Past due too, the ask keeps its one line.
	if got := r.passLines(clock.Add(time.Hour)); !slices.Equal(got, want) {
		t.Fatalf("past due = %q, want %q", got, want)
	}
	// Back, and busy: the line leaves.
	r.set("w1", "working")
	if got := r.passLines(clock.Add(time.Hour + pass)); !slices.Equal(got, []string{"past_due w1 has not answered meta's ask, due 10:00: Write the docs"}) {
		t.Fatalf("back = %q, want the past_due line alone", got)
	}
}

// Meta is never silent: an ask to it shows only once it is past due.
func TestMailSweepMetaIsNeverSilent(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("lead", "working")
	r.send(leadPane, "--to", "meta", "--ask", "--due", "+60m", "Approve the plan")
	r.readMail()
	for _, after := range []time.Duration{pass, 2 * pass, 3 * pass, 20 * time.Minute, 59 * time.Minute} {
		if got := r.passLines(clock.Add(after)); len(got) != 0 {
			t.Fatalf("%s after = %q, want no line", after, got)
		}
	}
	want := []string{"past_due meta has not answered lead's ask, due 10:00: Approve the plan"}
	if got := r.passLines(clock.Add(time.Hour)); !slices.Equal(got, want) {
		t.Fatalf("at the due time = %q, want %q", got, want)
	}
}

func TestMailSweepSilentWithNoAsk(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("lead", "idle")
	r.ask("Write the docs")
	r.showAsks(workerPane)
	// lead runs its hooks but is never sent an ask: there is nothing to
	// key a line on.
	r.prompt(leadPane)
	r.stop(leadPane, "Nothing to do.")
	if r.turn("lead") == "" {
		t.Fatal("the hooks of lead recorded no turn")
	}
	r.stopAgain(workerPane, "DONE w1: the docs are written")
	r.readMail()
	r.as("meta", "close", r.filedBy("w1", "reply"), "Thanks.")
	silent := []string{"silent w1 is idle and holds no ask"}
	for _, s := range []struct {
		after time.Duration
		want  []string
	}{
		{14*time.Minute + 59*time.Second, nil},
		{15 * time.Minute, silent},
		{2 * time.Hour, silent},
	} {
		if got := r.passLines(clock.Add(s.after)); !slices.Equal(got, s.want) && !(len(got) == 0 && s.want == nil) {
			t.Fatalf("%s after the turn ended = %q, want %q", s.after, got, s.want)
		}
	}
	lines := r.sweepLines()
	if want := "Its last ask, from meta, is answered: Write the docs. Its last turn ended at 09:00."; lines[0].Detail != want {
		t.Fatalf("detail %q, want %q", lines[0].Detail, want)
	}
	// A new ask ends it: w1 is busy with it.
	r.ask("Then the tests")
	r.set("w1", "working")
	if got := r.passLines(clock.Add(2*time.Hour + pass)); len(got) != 0 {
		t.Fatalf("with a new ask = %q, want no line", got)
	}
}

func TestMailSweepUnread(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.ask("Write the docs")
	r.send(metaPane, "--to", "w1", "--ask", "--due", "+2h", "Then the tests")
	r.set("w1", "working")
	// Busy: the Stop of its turn will show it.
	for i := 1; i <= 3; i++ {
		if got := r.passLines(clock.Add(time.Duration(i) * pass)); len(got) != 0 {
			t.Fatalf("pass %d with w1 working = %q", i, got)
		}
	}
	r.set("w1", "idle")
	if got := r.passLines(clock.Add(4 * pass)); len(got) != 0 {
		t.Fatalf("first idle pass = %q", got)
	}
	want := []string{"unread w1 has not read 2 message(s) since 09:00"}
	if got := r.passLines(clock.Add(5 * pass)); !slices.Equal(got, want) {
		t.Fatalf("second idle pass = %q, want %q", got, want)
	}
	// The first ask is past due: it has a line of its own at once, and
	// the unread line stands for the rest, counted again from 1.
	pastDue := "past_due w1 has not answered meta's ask, due 10:00: Write the docs"
	for i, want := range [][]string{
		{pastDue},
		{pastDue, "unread w1 has not read 1 message(s) since 09:00"},
	} {
		if got := r.passLines(clock.Add(time.Hour + time.Duration(i)*pass)); !slices.Equal(got, want) {
			t.Fatalf("pass %d past due = %q, want %q", i+1, got, want)
		}
	}
}

// The unread line counts from when its messages became unread. A DONE
// sends a set-aside ask, sent at 09:00, back to unread at 09:03. When the
// note of a withdrawn ask has been unread since 09:02:50, the line is about
// the note, unread the longest, and gives its time.
func TestMailSweepUnreadFromWhenAMessageWentBack(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name      string
		withdrawn bool
		line      string
		about     string
	}{
		{"the ask alone", false, " unread w1 has not read 1 message(s) since 09:03", "ask|Fix the CI"},
		{"with an older note", true, " unread w1 has not read 2 message(s) since 09:02", "note|Not needed."},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReplay(t, hm(t, "09:00:00"), hm(t, "09:02:00"))
			r.ask("Fix the CI")
			r.at = hm(t, "09:00:10")
			r.showAsks(workerPane)
			r.set("w1", "working")
			r.do(hm(t, "09:01:00"))
			r.stopFailure()
			r.set("w1", "idle")
			r.do(hm(t, "09:01:05"))
			r.readMail()
			r.do(hm(t, "09:02:30"))
			r.ask("Write the docs")
			r.at = hm(t, "09:02:40")
			r.showAsks(workerPane)
			r.set("w1", "working")
			if c.withdrawn {
				id := r.ask("Then the tests")
				r.at = hm(t, "09:02:50")
				if code, doc := r.as("meta", "close", id, "Not needed."); code != ExitOK {
					t.Fatalf("meta's close: exit %d, %v", code, doc)
				}
			}
			r.at = hm(t, "09:03:00")
			r.stopAgain(workerPane, "DONE w1: the docs are written")
			r.set("w1", "idle")
			r.do(hm(t, "09:03:05"))
			r.readMail()
			r.passTo(hm(t, "09:08:00"))
			r.assertTimeline([]string{"09:02:00 -", "09:04:00 -", "09:06:00" + c.line, "09:08:00" + c.line})
			if got := r.rows(`SELECT kind, body FROM messages WHERE message_id = '` + r.last[0].MessageID + `'`); !slices.Equal(got, []string{c.about}) {
				t.Fatalf("the unread line is about %q, want %q", got, c.about)
			}
		})
	}
}

func TestMailSweepMetaNotListening(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.ask("Write the docs")
	r.showAsks(workerPane)
	r.stopFailure()
	r.set("meta", "blocked")
	r.passLines(clock.Add(pass))
	got := r.passLines(clock.Add(2 * pass))
	want := []string{
		"unread meta is not listening: 1 message(s) unread since 09:00",
		"silent w1 is idle and has filed nothing on meta's ask: Write the docs",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("lines = %q, want %q", got, want)
	}
}
func TestMailSweepBlockedNoteAndHookFailure(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	ask := r.ask("Write the docs")
	r.showAsks(workerPane)
	addBlockedNote(t, r, "w1", ask, "Tried X and Y.\n\nBLOCKED: need creds")
	leadAsk := r.send(metaPane, "--to", "lead", "--ask", "--due", "+60m", "Review the release")["id"].(string)
	r.set("lead", "idle")
	r.showAsks(leadPane)
	r.set("lead", "working")
	r.set("w1", "done")
	r.hookFailurePane(codexHookReviewPaneOutput)
	r.passLines(clock.Add(pass))
	addBlockedNote(t, r, "lead", leadAsk, "**BLOCKED**: need creds")
	r.herdrDown()
	blocked := []string{"blocked w1 is blocked on meta's ask: BLOCKED: need creds", "blocked lead is blocked on meta's ask: **BLOCKED**: need creds", "hook_failure w1's Codex hooks need approval; approve them and restart the session"}
	if got := r.passLines(clock.Add(2 * pass)); !slices.Equal(got, blocked) {
		t.Fatalf("lines with herdr down = %q, want %q", got, blocked)
	}
}

func TestMailSweepBlockedRoleHookFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		paneOutput string
	}{
		{name: "review screen", paneOutput: codexHookReviewPaneOutput},
		{name: "stale approval", paneOutput: "• Hook failed\n  └ plugin contents changed; hook approval required"},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newReplay(t, clock, clock)
			r.ask("Write the docs")
			r.showAsks(workerPane)
			storetest.Exec(t, r.storeRoot(), "DELETE FROM roles WHERE role = 'w1'") // An active tracked blocked role files its own BLOCKED ask.
			r.set("w1", "blocked")
			r.hookFailurePane(tc.paneOutput)
			r.passLines(clock.Add(pass))
			if got := r.passLines(clock.Add(2 * pass)); !slices.Equal(got, []string{"hook_failure w1's Codex hooks need approval; approve them and restart the session"}) {
				t.Fatalf("lines = %q", got)
			}
		})
	}
}

// A BLOCKED note does not hide gone or past_due on the same ask.
func TestMailSweepGoneAndPastDueBeforeBlocked(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	ask := r.ask("Write the docs")
	r.showAsks(workerPane)
	addBlockedNote(t, r, "w1", ask, "BLOCKED: need creds")
	r.set("w1", "")
	if got, want := r.passLines(clock.Add(pass)), []string{"gone w1 is gone, with meta's ask open: Write the docs"}; !slices.Equal(got, want) {
		t.Fatalf("dead pane = %q, want %q", got, want)
	}
	r.set("w1", "working")
	if got, want := r.passLines(clock.Add(2*pass)), []string{"blocked w1 is blocked on meta's ask: BLOCKED: need creds"}; !slices.Equal(got, want) {
		t.Fatalf("back = %q, want %q", got, want)
	}
	if got, want := r.passLines(clock.Add(time.Hour+pass)), []string{"past_due w1 has not answered meta's ask, due 10:00: Write the docs"}; !slices.Equal(got, want) {
		t.Fatalf("past due = %q, want %q", got, want)
	}
}

// A past-due Worker ask wakes the parent Lead, not meta, and prompts it once.
func TestMailSweepPastDueWakesTheLeadFirst(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.storeWrite(func(tx *store.Tx) error {
		_, err := tx.MoveRole("w1", "", "", "", "lead")
		return err
	})
	r.ask("Write the docs")
	r.showAsks(workerPane)
	r.set("w1", "working")
	r.set("lead", "idle")
	r.hookFailurePane(testCodexIdlePane)
	r.at = clock.Add(time.Hour + pass)
	if code, doc := r.sweep("--notify-meta"); code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("mail sweep: exit %d, %v", code, doc)
	}
	if got := r.rows(`SELECT recipient || '|' || wakes FROM messages WHERE sender = 'patrol'`); !slices.Equal(got, []string{"lead|1"}) {
		t.Fatalf("notices = %v, want one waking note to the Lead", got)
	}
	if got := promptedPanes(r.harness); !slices.Equal(got, []string{leadPane}) {
		t.Fatalf("prompted panes = %v, want the Lead's pane once", got)
	}
}

const codexHookReviewPaneOutput = "Hooks need review\n  2. Trust all and continue"

func (r *replay) hookFailurePane(paneOutput string) {
	list := r.runner.Handle
	r.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) > 1 && args[0] == "pane" && args[1] == "read" {
			return []byte(paneOutput), nil
		}
		return list(name, args)
	}
}

func addBlockedNote(t *testing.T, r *replay, role, ask, body string) {
	if err := store.Write(context.Background(), r.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, r.at, func(tx *store.Tx) error {
		_, err := tx.Send(store.Message{From: role, To: "meta", Kind: store.KindNote, Re: &ask, Body: body}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
func TestMailSweepSilentNeedsTwoPassesInARow(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.ask("Write the docs")
	r.showAsks(workerPane)
	storetest.Exec(t, r.storeRoot(), "DELETE FROM roles WHERE role = 'w1'") // An active tracked blocked role files its own BLOCKED ask.
	for i, s := range []struct {
		status string
		want   []string
	}{
		{"idle", nil},
		{"working", nil},
		{"idle", nil},
		{"done", []string{"silent w1 is done and has filed nothing on meta's ask: Write the docs"}},
		{"unknown", nil},
		{"blocked", nil},
		{"blocked", []string{"silent w1 is blocked and has filed nothing on meta's ask: Write the docs"}},
	} {
		r.set("w1", s.status)
		if got := r.passLines(clock.Add(time.Duration(i+1) * pass)); !slices.Equal(got, s.want) && !(len(got) == 0 && s.want == nil) {
			t.Fatalf("pass %d, w1 %s = %q, want %q", i+1, s.status, got, s.want)
		}
	}
	// An ask filed on the ask ends it: w1 waits on meta, which has read the
	// ask, until it is past due.
	r.set("w1", "idle")
	if r.at != clock.Add(7*pass) {
		t.Fatalf("the QUESTION is at %s, want 09:14", r.at)
	}
	r.bindRole("w1", workerPane)
	r.stopAgain(workerPane, "QUESTION w1: which format?")
	r.readMail()
	for i := 8; i <= 15; i++ {
		want := []string{}
		if i == 15 {
			want = []string{"past_due meta has not answered w1's ask, due 09:29: QUESTION w1: which format?"}
		}
		if got := r.passLines(clock.Add(time.Duration(i) * pass)); !slices.Equal(got, want) {
			t.Fatalf("pass at %s after QUESTION = %q, want %q", r.at.Format("15:04"), got, want)
		}
	}
}

// When herdr does not answer, a pass keeps the lines that need herdr as
// the last pass that read it left them, with their counts, and writes the
// past_due lines. A gone line keeps its message from past_due.
func TestMailSweepHerdrUnavailable(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.ask("Write the docs")
	r.showAsks(workerPane)
	r.send(metaPane, "--to", "lead", "--ask", "--due", "+30m", "Plan the release")
	r.sweepLinesAt(clock.Add(pass))
	shown := r.sweepLinesAt(clock.Add(2 * pass))
	var titles []string
	for _, l := range shown {
		titles = append(titles, l.Cause+" "+l.Title)
	}
	if want := []string{
		"gone lead is gone, with meta's ask open: Plan the release",
		"silent w1 is idle and has filed nothing on meta's ask: Write the docs",
	}; !slices.Equal(titles, want) {
		t.Fatalf("lines with herdr = %q, want %q", titles, want)
	}
	watch := r.rows(`SELECT message_id, cause, passes FROM mail_watch ORDER BY 1, 2`)
	for i, fail := range []func(){
		r.herdrDown,
		r.herdrGarbled,
	} {
		fail()
		got := r.sweepLinesAt(clock.Add(time.Duration(3+i) * pass))
		if !reflect.DeepEqual(got, shown) {
			t.Fatalf("lines with no herdr = %+v, want %+v", got, shown)
		}
		if got := r.rows(`SELECT message_id, cause, passes FROM mail_watch ORDER BY 1, 2`); !reflect.DeepEqual(got, watch) {
			t.Fatalf("mail_watch = %q with no herdr, want %q", got, watch)
		}
	}
	// Past their due, lead's ask keeps its gone line, and w1's ask gets a
	// past_due line in place of its silent one.
	if got := r.passLines(clock.Add(time.Hour)); !slices.Equal(got, []string{
		"gone lead is gone, with meta's ask open: Plan the release",
		"past_due w1 has not answered meta's ask, due 10:00: Write the docs",
	}) {
		t.Fatalf("lines past the due with no herdr = %q", got)
	}
}

// sweepLinesAt runs one pass at at and returns its lines.
func (r *replay) sweepLinesAt(at time.Time) []sweepLine {
	r.t.Helper()
	r.at = at
	r.last = r.sweepLines()
	return r.last
}

// An odd agent list changes only the role it is odd about. An agent with a
// status that herdr does not document is unknown, and so is a name listed
// twice: that role gets no silent line, and every other line shows.
func TestMailSweepOddHerdrList(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.ask("Write the docs")
	r.showAsks(workerPane)
	agent := func(name, status string) string {
		return fmt.Sprintf(`{"name":%q,"pane_id":%q,"agent_status":%q}`, name, panes[name], status)
	}
	silent := "silent w1 is idle and has filed nothing on meta's ask: Write the docs"
	pastDue := "past_due w1 has not answered meta's ask, due 10:00: Write the docs"
	other := []string{agent("meta", "idle"), agent("w1", "idle"), agent("other", "paused")}
	twice := []string{agent("meta", "idle"), agent("w1", "idle"), agent("w1", "idle")}
	paused := []string{agent("meta", "idle"), agent("w1", "paused")}
	for i, s := range []struct {
		at     time.Duration
		agents []string
		want   []string
	}{
		// Another agent has a status herdr does not document: w1 is
		// silent at the second pass, as usual.
		{pass, other, nil},
		{2 * pass, other, []string{silent}},
		// w1 is listed twice, or with a status herdr does not document:
		// it is not silent, and it is past due at the due.
		{3 * pass, twice, nil},
		{4 * pass, paused, nil},
		{time.Hour, twice, []string{pastDue}},
		{time.Hour + pass, paused, []string{pastDue}},
	} {
		r.answer(`{"result":{"type":"agent_list","agents":[`+strings.Join(s.agents, ",")+`]}}`, nil)
		if got := r.passLines(clock.Add(s.at)); !slices.Equal(got, s.want) {
			t.Fatalf("pass %d at +%s: lines %q, want %q", i+1, s.at, got, s.want)
		}
	}
}

// feedKeys returns the keys of the feed file's rows, in their order.
func (r *replay) feedKeys() []string {
	r.t.Helper()
	data, err := os.ReadFile(r.feedPath())
	if err != nil {
		r.t.Fatal(err)
	}
	var feed struct {
		Entries []struct{ Key string } `json:"entries"`
	}
	if err := json.Unmarshal(data, &feed); err != nil {
		r.t.Fatal(err)
	}
	keys := []string{}
	for _, e := range feed.Entries {
		keys = append(keys, e.Key)
	}
	return keys
}

// findingKeys returns the keys of the feed rows that show findings,
// excluding rows about the sweep itself.
func (r *replay) findingKeys() []string {
	r.t.Helper()
	var keys []string
	for _, k := range r.feedKeys() {
		if !strings.HasPrefix(k, "mail/"+inboxfeed.SweepID+"/") {
			keys = append(keys, k)
		}
	}
	return keys
}

// Every pass with no herdr keeps all findings of the last pass that read
// herdr (even over 40), under the herdr_unavailable sweep row.
func TestMailSweepHerdrDownShowsAllFindingsOfTheLastHerdrPass(t *testing.T) {
	t.Parallel()
	for _, n := range []int{3, 45} {
		t.Run(fmt.Sprintf("%d lines", n), func(t *testing.T) {
			r := newReplay(t, clock, clock)
			for i := range n {
				r.send(metaPane, "--to", "lead", "--ask", "--due", "+30m", fmt.Sprintf("Plan step %d", i+1))
			}
			r.at = clock.Add(pass)
			if code, doc := r.sweep(); code != ExitOK {
				t.Fatalf("pass with herdr: exit %d, %v", code, doc)
			}
			shown := r.findingKeys()
			if len(shown) != n {
				t.Fatalf("pass with herdr wrote %d findings, want %d", len(shown), n)
			}
			r.herdrDown()
			for k := 2; k <= 3; k++ {
				r.at = clock.Add(time.Duration(k) * pass)
				if code, doc := r.sweep(); code != ExitTempFail {
					t.Fatalf("pass %d with no herdr: exit %d, %v", k, code, doc)
				}
				keys := r.feedKeys()
				if len(keys) != n+1 || keys[0] != "mail/"+inboxfeed.SweepID+"/herdr_unavailable" {
					t.Fatalf("pass %d with no herdr: %d rows starting with %q, want %d with herdr row first",
						k, len(keys), keys[0], n+1)
				}
				if got := r.findingKeys(); !slices.Equal(got, shown) {
					t.Fatalf("pass %d with no herdr shows %d findings, want %d", k, len(got), len(shown))
				}
			}
		})
	}
}

func lineCauses(t *testing.T, doc map[string]any) []string {
	t.Helper()
	var causes []string
	for _, l := range doc["data"].(map[string]any)["lines"].([]any) {
		causes = append(causes, l.(map[string]any)["cause"].(string))
	}
	return causes
}

func TestMailSweepHerdrDownKeepsGoneAndRecomputesPastDue(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	for i := range 42 {
		r.send(metaPane, "--to", "lead", "--ask", "--due", "+5m", fmt.Sprintf("Plan step %d", i+1))
	}
	r.send(metaPane, "--to", "w1", "--ask", "--due", "+3m", "Review docs")
	r.at = clock.Add(pass)
	if code, doc := r.sweep(); code != ExitOK {
		t.Fatalf("pass with herdr: exit %d, %v", code, doc)
	}
	r.herdrDown()
	r.at = clock.Add(3 * pass)
	code, doc := r.sweep()
	if code != ExitTempFail {
		t.Fatalf("pass with no herdr: exit %d, %v", code, doc)
	}
	causes := lineCauses(t, doc)
	goneCount, pastDueCount := 0, 0
	for _, c := range causes {
		switch c {
		case "gone":
			goneCount++
		case "past_due":
			pastDueCount++
		}
	}
	if goneCount != 42 || pastDueCount != 1 {
		t.Fatalf("causes = %d gone, %d past_due; want 42 gone and 1 past_due (gone keeps its messages)", goneCount, pastDueCount)
	}
}

func TestMailSweepEveryDeclaresStaleAfterAndRejectsNegative(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.at = clock.Add(pass)
	code, doc := r.sweep("--every", "2m")
	if code != ExitOK {
		t.Fatalf("sweep --every 2m: exit %d, %v", code, doc)
	}
	readStale := func() int64 {
		t.Helper()
		data, err := os.ReadFile(r.feedPath())
		if err != nil {
			t.Fatal(err)
		}
		var feed struct {
			StaleAfterMs int64 `json:"staleAfterMs"`
		}
		if err := json.Unmarshal(data, &feed); err != nil {
			t.Fatal(err)
		}
		return feed.StaleAfterMs
	}
	if got := readStale(); got != 240_000 {
		t.Fatalf("staleAfterMs = %d, want 240000", got)
	}
	// A failed pass with --every keeps staleAfterMs on the feed.
	unlock := storetest.LockExclusive(t, r.storeRoot())
	r.at = clock.Add(2 * pass)
	code, doc = r.sweep("--every", "2m")
	unlock()
	assertError(t, code, doc, ExitTempFail, "store_busy")
	if got := readStale(); got != 240_000 {
		t.Fatalf("staleAfterMs after failed pass = %d, want 240000", got)
	}
	// Negative --every is rejected.
	code, doc = r.sweep("--every", "-1m")
	assertError(t, code, doc, ExitError, "invalid_invocation")
}

// A pass with no herdr keeps no line from a feed that it cannot read.
func TestMailSweepHerdrDownKeepsNoLineOfAFeedItCannotRead(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.send(metaPane, "--to", "lead", "--ask", "--due", "+30m", "Plan the release")
	gone := []string{"gone lead is gone, with meta's ask open: Plan the release"}
	if got := r.passLines(clock.Add(pass)); !slices.Equal(got, gone) {
		t.Fatalf("pass with herdr = %q, want %q", got, gone)
	}
	if err := os.WriteFile(r.feedPath(), []byte("not a feed"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.herdrDown()
	if got := r.passLines(clock.Add(2 * pass)); len(got) != 0 {
		t.Fatalf("lines with no herdr and a feed it cannot read = %q, want none", got)
	}
	r.herdrUp()
	if got := r.passLines(clock.Add(3 * pass)); !slices.Equal(got, gone) {
		t.Fatalf("lines with herdr back = %q, want %q", got, gone)
	}
}

// A pass that fails on the store or the config counts nothing. It rewrites
// the feed with a row that says the sweep fails and why, then the rows the
// feed showed. The next pass that runs takes that row out.
func TestMailSweepAFailedPassSaysSoInTheFeed(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.send(metaPane, "--to", "lead", "--ask", "--due", "+30m", "Plan the release")
	gone := []string{"gone lead is gone, with meta's ask open: Plan the release"}
	first := r.sweepLinesAt(clock.Add(pass))
	if len(first) != 1 || first[0].Cause+" "+first[0].Title != gone[0] {
		t.Fatalf("pass 1 = %+v, want %q", first, gone)
	}
	goneKey := "mail/" + first[0].MessageID + "/gone"
	watch := r.rows(`SELECT message_id, cause, passes FROM mail_watch`)
	private := filepath.Join(r.configHome, "herdarchy", "private.toml")
	for i, s := range []struct {
		code      string
		exit      int
		fail, fix func()
	}{
		{"store_busy", ExitTempFail, nil, nil},
		{"schema_too_new", ExitError,
			func() { storetest.RecordNewerSchema(t, r.storeRoot()) },
			func() {
				storetest.Exec(t, r.storeRoot(), fmt.Sprintf(`DELETE FROM goose_db_version WHERE version_id = %d`, store.SchemaVersion+1))
			}},
		{"config_unprotected", ExitError,
			func() {
				if err := os.Chmod(private, 0o644); err != nil {
					t.Fatal(err)
				}
			},
			func() {
				if err := os.Chmod(private, 0o600); err != nil {
					t.Fatal(err)
				}
			}},
		{"config_missing", ExitError,
			func() {
				if err := os.Rename(private, private+".away"); err != nil {
					t.Fatal(err)
				}
			},
			func() {
				if err := os.Rename(private+".away", private); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		r.at = clock.Add(time.Duration(2+i) * pass)
		if s.fail == nil {
			unlock := storetest.LockExclusive(t, r.storeRoot())
			s.fail, s.fix = func() {}, unlock
		}
		s.fail()
		code, doc := r.sweep()
		s.fix()
		assertError(t, code, doc, s.exit, s.code)
		if got := r.rows(`SELECT message_id, cause, passes FROM mail_watch`); !slices.Equal(got, watch) {
			t.Fatalf("%s: mail_watch = %q, want %q", s.code, got, watch)
		}
		data, err := os.ReadFile(r.feedPath())
		if err != nil {
			t.Fatal(err)
		}
		var feed struct {
			WrittenAt int64 `json:"writtenAt"`
			Entries   []struct {
				Key, State, Title, Detail string
				At                        int64
			} `json:"entries"`
		}
		if err := json.Unmarshal(data, &feed); err != nil {
			t.Fatal(err)
		}
		at := r.at.UnixMilli()
		if keys := r.feedKeys(); feed.WrittenAt != at || !slices.Equal(keys, []string{"mail/sweep/failed", goneKey}) {
			t.Fatalf("%s: feed at %d with keys %q, want the failed row and the gone row at %d", s.code, feed.WrittenAt, keys, at)
		}
		e := feed.Entries[0]
		errInfo := doc["error"].(map[string]any)
		detail := "At " + r.at.Format("15:04") + ": " + strings.TrimSuffix(errInfo["message"].(string), ".") + ". " +
			errInfo["next_action"].(string) + " The other rows are as the feed showed them before this pass."
		if e.State != "working" || e.At != at || e.Title != "The mail sweep fails with "+s.code+": it finds no new mail" || e.Detail != detail {
			t.Fatalf("%s: failed row %+v, want the detail %q", s.code, e, detail)
		}
		if g := feed.Entries[1]; g.Title != "lead is gone, with meta's ask open: Plan the release" {
			t.Fatalf("%s: gone row %+v, want it as the feed showed it", s.code, g)
		}
	}
	// The next pass that runs counts again and takes the failed row out.
	if got := r.passLines(clock.Add(6 * pass)); !slices.Equal(got, gone) {
		t.Fatalf("pass after the failures = %q, want %q", got, gone)
	}
	if got := r.rows(`SELECT cause, passes FROM mail_watch`); !slices.Equal(got, []string{"gone|2"}) {
		t.Fatalf("mail_watch = %q after the failures, want gone at 2", got)
	}
}

// A pass that fails on the store after it waited for it leaves a feed that
// another pass wrote meanwhile: here while this pass read herdr, after it
// read the feed.
func TestMailSweepAFailedPassLeavesAFeedWrittenWhileItRan(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.send(metaPane, "--to", "lead", "--ask", "--due", "+30m", "Plan the release")
	if got := r.passLines(clock.Add(pass)); len(got) != 1 {
		t.Fatalf("pass 1 = %q, want one gone line", got)
	}
	dir := filepath.Dir(r.feedPath())
	list := r.runner.Handle
	r.runner.Handle = func(name string, args []string) ([]byte, error) {
		if err := inboxfeed.Write(dir, clock.Add(3*pass), inboxfeed.Options{}, []inboxfeed.Row{{MessageID: "m1", Cause: "gone", Title: "another pass"}}); err != nil {
			t.Error(err)
		}
		return list(name, args)
	}
	newer := inboxfeed.Current(dir)
	unlock := storetest.LockExclusive(t, r.storeRoot())
	r.at = clock.Add(2 * pass)
	code, doc := r.sweep()
	unlock()
	assertError(t, code, doc, ExitTempFail, "store_busy")
	if got := inboxfeed.Current(dir); string(got) == string(newer) {
		t.Fatal("the feed was not written while the pass ran")
	} else if keys := r.feedKeys(); !slices.Equal(keys, []string{"mail/m1/gone"}) {
		t.Fatalf("feed keys %q, want the feed that another pass wrote", keys)
	}
}

// A pass whose store commit fails after it wrote its lines to the feed says
// that it fails, above those lines.
func TestMailSweepAFailedCommitSaysSoInTheFeed(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.send(metaPane, "--to", "lead", "--ask", "--due", "+30m", "Plan the release")
	first := r.sweepLinesAt(clock.Add(pass))
	if len(first) != 1 {
		t.Fatalf("pass 1 = %+v, want one gone line", first)
	}
	watch := r.rows(`SELECT message_id, cause, passes FROM mail_watch`)
	// The pass waits for the lock on the feed directory inside its store
	// transaction; the context ends there, so the commit fails.
	d, err := os.Open(filepath.Dir(r.feedPath()))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.ctx = ctx
	defer func() { r.ctx = nil }()
	list := r.runner.Handle
	asked := make(chan struct{})
	r.runner.Handle = func(name string, args []string) ([]byte, error) {
		if slices.Equal(args, []string{"agent", "list"}) {
			close(asked)
		}
		return list(name, args)
	}
	r.at = clock.Add(2 * pass)
	type result struct {
		code int
		doc  map[string]any
	}
	done := make(chan result)
	go func() {
		code, doc := r.sweep()
		done <- result{code, doc}
	}()
	<-asked
	time.Sleep(2 * time.Second)
	cancel()
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	// The context ended, so the store is not corrupt: the command was
	// interrupted, which is store_busy.
	res := <-done
	assertError(t, res.code, res.doc, ExitTempFail, "store_busy")
	if got := r.rows(`SELECT message_id, cause, passes FROM mail_watch`); !slices.Equal(got, watch) {
		t.Fatalf("mail_watch = %q, want %q", got, watch)
	}
	if keys, want := r.feedKeys(), []string{"mail/sweep/failed", "mail/" + first[0].MessageID + "/gone"}; !slices.Equal(keys, want) {
		t.Fatalf("feed keys %q, want %q", keys, want)
	}
	// The row says that the store did not count the lines below it. A
	// pass whose context ended before its feed write would say that it
	// finds no new mail, so this also shows that the commit failed after
	// the write.
	data, err := os.ReadFile(r.feedPath())
	if err != nil {
		t.Fatal(err)
	}
	var feed struct {
		Entries []struct{ Title, Detail string } `json:"entries"`
	}
	if err := json.Unmarshal(data, &feed); err != nil {
		t.Fatal(err)
	}
	e := feed.Entries[0]
	if want := "The mail sweep fails with store_busy: the store did not count the rows below"; e.Title != want {
		t.Fatalf("failed row title %q, want %q", e.Title, want)
	}
	if want := "At " + r.at.Format("15:04") + ": the command stopped before the store committed: context canceled. " +
		"Run the command again: the store kept nothing of this run. " +
		"The other rows are this pass's lines, one pass ahead of the counts in the store."; e.Detail != want {
		t.Fatalf("failed row detail %q, want %q", e.Detail, want)
	}
}

func TestMailSweepFeedUnwritable(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.ask("Write the docs")
	r.set("w1", "")
	dir := filepath.Dir(r.feedPath())
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	code, doc := r.sweep()
	assertError(t, code, doc, ExitError, "feed_unwritable")
	if got := r.rows(`SELECT count(*) FROM mail_watch`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("mail_watch has %s rows after a failed pass, want 0", got)
	}
	if _, err := os.Stat(r.feedPath()); !os.IsNotExist(err) {
		t.Fatalf("feed file: %v, want none", err)
	}
}

func TestExcerpt(t *testing.T) {
	t.Parallel()
	const id = "0c8042d8-9497-45f7-b7b9-b112a9edf6c2"
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"Your ask " + id + " is set aside.", 100, "Your ask is set aside."},
		{"Answer " + id + ".", 100, "Answer."},
		{id + " first", 100, "first"},
		{"upper " + strings.ToUpper(id) + " too", 100, "upper too"},
		{"two\n\n  lines\tand tabs", 100, "two lines and tabs"},
		{"no 0c8042d8-9497-45f7 id", 100, "no 0c8042d8-9497-45f7 id"},
		{"cut here " + id + " please", 10, "cut here …"},
		{"日本語のテキスト", 4, "日本語…"},
	} {
		if got := excerpt(c.in, c.n); got != c.want {
			t.Errorf("excerpt(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}
