package patrol

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// fakeNotifier records delivered notifications. While failures > 0, each
// call fails and decrements it.
type fakeNotifier struct {
	sent     []Notification
	failures int
}

func (n *fakeNotifier) Notify(_ context.Context, msg Notification) error {
	if n.failures > 0 {
		n.failures--
		return errors.New("notifier down")
	}
	n.sent = append(n.sent, msg)
	return nil
}

// fakeAgents returns the agents set by the test, or err.
type fakeAgents struct {
	agents []herdr.Agent
	err    error
}

func (f *fakeAgents) AgentList(context.Context) ([]herdr.Agent, error) {
	return f.agents, f.err
}

// rig runs passes against fake agents and a fake notifier, with the episodes
// in a patrol state file in a temporary state directory.
type rig struct {
	agents   *fakeAgents
	state    StateFile
	notifier *fakeNotifier
	patrol   Patrol
	clock    time.Time
}

func newRig(t *testing.T, leads ...string) *rig {
	r := &rig{
		agents:   &fakeAgents{},
		state:    StateFile{Dir: filepath.Join(t.TempDir(), "state", "herdarchy")},
		notifier: &fakeNotifier{},
		clock:    now,
	}
	r.patrol = Patrol{Config: rules(leads...), Agents: r.agents, Store: r.state, Notifier: r.notifier}
	return r
}

// open returns the episodes stored in the state file.
func (r *rig) open(t *testing.T) map[string]Episode {
	t.Helper()
	open, err := r.state.Read()
	if err != nil {
		t.Fatal(err)
	}
	return open
}

// pass runs one pass, then moves the clock five minutes on.
func (r *rig) pass(t *testing.T) (Report, error) {
	t.Helper()
	rep, err := r.patrol.Pass(context.Background(), func() time.Time { return r.clock })
	r.clock = r.clock.Add(5 * time.Minute)
	return rep, err
}

func (r *rig) mustPass(t *testing.T) Report {
	t.Helper()
	rep, err := r.pass(t)
	if err != nil {
		t.Fatalf("Pass: %v", err)
	}
	return rep
}

func TestReplayStalledLeadNotifiesOnce(t *testing.T) {
	r := newRig(t, "lead-a")
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}

	start := r.clock
	var outcomes []string
	for range 6 {
		rep := r.mustPass(t)
		outcomes = append(outcomes, rep.Episodes[0].Outcome)
	}
	wantOutcomes := []string{Pending, Notified, NotifiedBefore, NotifiedBefore, NotifiedBefore, NotifiedBefore}
	if !reflect.DeepEqual(outcomes, wantOutcomes) {
		t.Fatalf("outcomes = %v, want %v", outcomes, wantOutcomes)
	}
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications over 6 passes, want 1: %+v", len(r.notifier.sent), r.notifier.sent)
	}
	n := r.notifier.sent[0]
	if n.Kind != Stalled || !strings.Contains(n.Text, "lead-a") || !strings.Contains(n.Text, "stalled") {
		t.Fatalf("notification = %+v, want a stalled notice naming lead-a", n)
	}
	for _, s := range []string{"First seen " + stamp(start), "last checked " + stamp(start.Add(5*time.Minute))} {
		if !strings.Contains(n.Text, s) {
			t.Fatalf("notification text %q does not contain %q", n.Text, s)
		}
	}

	// The Lead starts working: the episode closes without a notification.
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", nil)}
	rep := r.mustPass(t)
	if !reflect.DeepEqual(rep.Closed, []string{"local/lead-a/stalled"}) || len(r.open(t)) != 0 {
		t.Fatalf("closed = %v, open = %v; want the stalled episode closed", rep.Closed, r.open(t))
	}

	// Idle again: a new episode notifies exactly once more.
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}
	for range 4 {
		r.mustPass(t)
	}
	if len(r.notifier.sent) != 2 {
		t.Fatalf("sent %d notifications, want 2 after the Lead stalled again", len(r.notifier.sent))
	}
}

func TestStalledNotNotifiedWhenDueOrWorking(t *testing.T) {
	cases := map[string]herdr.Agent{
		"future due": lead("lead-a", "idle", map[string]string{"due": "2031-01-01T00:00:00Z"}),
		"working":    lead("lead-a", "working", nil),
	}
	for name, agent := range cases {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, "lead-a")
			r.agents.agents = []herdr.Agent{agent}
			for range 6 {
				r.mustPass(t)
			}
			if len(r.notifier.sent) != 0 {
				t.Fatalf("sent %+v, want nothing", r.notifier.sent)
			}
		})
	}
}

func TestConfirmPassesOneNotifiesOnFirstPass(t *testing.T) {
	r := newRig(t, "lead-a")
	r.patrol.Config.ConfirmPasses = 1
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}
	r.mustPass(t)
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1 on the first pass", len(r.notifier.sent))
	}
}

func TestDuePassedNotifiesOncePerDueValue(t *testing.T) {
	r := newRig(t, "lead-a")
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", map[string]string{"due": "2030-01-01T08:00:00Z"})}
	for range 5 {
		r.mustPass(t)
	}
	if len(r.notifier.sent) != 1 || r.notifier.sent[0].Kind != DuePassed {
		t.Fatalf("sent %+v, want one due_passed notification", r.notifier.sent)
	}
	if !strings.Contains(r.notifier.sent[0].Text, "2030-01-01T08:00:00Z") {
		t.Fatalf("text %q does not name the due value", r.notifier.sent[0].Text)
	}

	// The Lead sets a new due that has also passed: a new episode.
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", map[string]string{"due": "2030-01-01T09:05:00Z"})}
	rep := r.mustPass(t)
	if len(r.notifier.sent) != 2 {
		t.Fatalf("sent %d notifications, want 2 after the due value changed", len(r.notifier.sent))
	}
	if !reflect.DeepEqual(rep.Closed, []string{"local/lead-a/due_passed/2030-01-01T08:00:00Z"}) {
		t.Fatalf("closed = %v, want the old due episode", rep.Closed)
	}
}

func TestInvalidDueNotifiesOnce(t *testing.T) {
	r := newRig(t, "lead-a")
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", map[string]string{"due": "2030-01-01T09:00:00+09:00"})}
	for range 3 {
		r.mustPass(t)
	}
	if len(r.notifier.sent) != 1 || r.notifier.sent[0].Kind != InvalidDue {
		t.Fatalf("sent %+v, want one invalid_due notification", r.notifier.sent)
	}
}

func TestHerdrFailureChangesNothing(t *testing.T) {
	r := newRig(t, "lead-a")
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}
	r.mustPass(t)
	before, err := os.ReadFile(r.state.Path())
	if err != nil {
		t.Fatal(err)
	}

	r.agents.err = fmt.Errorf("%w: exit status 1", herdr.ErrUnavailable)
	for range 3 {
		if _, err := r.pass(t); !errors.Is(err, herdr.ErrUnavailable) {
			t.Fatalf("error = %v, want ErrUnavailable", err)
		}
	}
	if after, err := os.ReadFile(r.state.Path()); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("state file changed while herdr was unavailable (err %v):\n%s", err, after)
	}
	if len(r.notifier.sent) != 0 {
		t.Fatalf("sent %+v while herdr was unavailable", r.notifier.sent)
	}

	// herdr comes back: the episode continues where it was.
	r.agents.err = nil
	r.mustPass(t)
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1 after herdr came back", len(r.notifier.sent))
	}
}

func TestFailedNotificationIsRetriedOnce(t *testing.T) {
	r := newRig(t, "lead-a")
	r.patrol.Config.ConfirmPasses = 1
	r.notifier.failures = 1
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}

	rep, err := r.pass(t)
	if !errors.Is(err, ErrDelivery) {
		t.Fatalf("error = %v, want ErrDelivery", err)
	}
	if rep.Episodes[0].Outcome != Failed || rep.Episodes[0].Error == "" {
		t.Fatalf("episode = %+v, want a failed outcome with its error", rep.Episodes[0])
	}
	if ep := r.open(t)["local/lead-a/stalled"]; ep.Passes != 1 || !ep.NotifiedAt.IsZero() {
		t.Fatalf("stored episode = %+v, want one pass and no notification", ep)
	}

	for range 3 {
		r.mustPass(t)
	}
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want exactly 1 after the retry", len(r.notifier.sent))
	}
}

// The delivery error counts notifications, not findings.
func TestDeliveryErrorCountsNotifications(t *testing.T) {
	r := newRig(t, "lead-a", "lead-b", "lead-c") // confirm_passes = 2
	r.notifier.failures = 1
	r.agents.agents = []herdr.Agent{
		lead("lead-a", "working", map[string]string{"due": "2030-01-01T08:00:00Z"}),
		lead("lead-b", "idle", nil),
	}
	rep, err := r.pass(t)
	if len(rep.Episodes) != 3 || err == nil || !strings.HasSuffix(err.Error(), ": 1 of 1 notifications") {
		t.Fatalf("episodes = %d, error = %v; want 3 episodes and 1 of 1 notifications failed", len(rep.Episodes), err)
	}
}

// Lead names, statuses and pane IDs in a notification are escaped as in the
// text output.
func TestNotificationEscapesControlCharacters(t *testing.T) {
	r := newRig(t, "lead-a", "lead\x1b[2J")
	r.patrol.Config.ConfirmPasses = 1
	r.agents.agents = []herdr.Agent{
		lead("lead-a", "working\x1b[2J", map[string]string{"due": "2030-01-01T08:00:00Z"}),
		{Status: "idle", PaneID: "w1:p9\n"},
	}
	r.mustPass(t)
	if len(r.notifier.sent) != 2 {
		t.Fatalf("sent %+v, want 2 notifications", r.notifier.sent)
	}
	want := []string{`(status "working\x1b[2J")`, `"lead\x1b[2J" is missing`, `no name: "w1:p9\n".`}
	text := r.notifier.sent[0].Text + r.notifier.sent[1].Text
	for _, w := range want {
		if !strings.Contains(text, w) {
			t.Errorf("notifications %q do not contain %q", text, w)
		}
	}
	if strings.ContainsAny(text, "\x1b\n") {
		t.Errorf("notifications %q hold a control character", text)
	}
}

func TestCorruptStateFileIsReportedAndKept(t *testing.T) {
	r := newRig(t, "lead-a")
	r.patrol.Config.ConfirmPasses = 1
	corrupt := []byte(`{"episodes": [`)
	if err := os.MkdirAll(r.state.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.state.Path(), corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}
	_, err := r.pass(t)
	if err == nil || !strings.Contains(err.Error(), "not a valid patrol state file") {
		t.Fatalf("error = %v, want the state file error", err)
	}
	if errors.Is(err, herdr.ErrUnavailable) || errors.Is(err, ErrDelivery) {
		t.Fatalf("error = %v, want neither a temporary nor a delivery error", err)
	}
	if len(r.notifier.sent) != 0 {
		t.Fatalf("sent %+v, want nothing", r.notifier.sent)
	}
	if got, _ := os.ReadFile(r.state.Path()); !bytes.Equal(got, corrupt) {
		t.Fatalf("state file = %q, want it kept as it was", got)
	}
}

// A missing Lead is stalled: after confirm_passes passes it is
// notified once, and the text names the panes of agents with no name.
func TestMissingLeadIsNotifiedAsStalled(t *testing.T) {
	r := newRig(t, "lead-a") // confirm_passes = 2
	unnamed := herdr.Agent{Status: "idle", PaneID: "w1:p9"}
	r.agents.agents = []herdr.Agent{unnamed}
	rep := r.mustPass(t)
	if len(rep.Episodes) != 1 || rep.Episodes[0].Key != "local/lead-a/stalled/missing" || rep.Episodes[0].Outcome != Pending {
		t.Fatalf("episodes = %+v, want a pending missing episode", rep.Episodes)
	}
	if len(r.notifier.sent) != 0 {
		t.Fatalf("sent %+v, want nothing after one pass", r.notifier.sent)
	}
	rep = r.mustPass(t)
	if len(rep.Episodes) != 1 || rep.Episodes[0].Outcome != Notified || len(rep.Closed) != 0 {
		t.Fatalf("report = %+v, want the stall notified and nothing closed", rep)
	}
	want := "lead-a is missing: no live agent has that name. Panes of agents with no name: w1:p9. If lead-a has finished, remove it from patrol.leads."
	if len(r.notifier.sent) != 1 || r.notifier.sent[0].Kind != Stalled || !strings.HasPrefix(r.notifier.sent[0].Text, want) {
		t.Fatalf("sent %+v, want one stalled notification starting %q", r.notifier.sent, want)
	}
	r.mustPass(t)
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1 for one episode", len(r.notifier.sent))
	}
}

// A pass that finds the Lead missing neither counts toward nor ends its idle
// stall: a Lead that is idle, then missing, then idle again is notified on
// its second idle pass. The missing pass opens a missing episode, which
// closes when the Lead comes back.
func TestStalledPassesContinueAcrossAMissingPass(t *testing.T) {
	r := newRig(t, "lead-a") // confirm_passes = 2
	idle := []herdr.Agent{lead("lead-a", "idle", nil)}
	r.agents.agents = idle
	r.mustPass(t)
	r.agents.agents = nil
	rep := r.mustPass(t)
	if len(rep.Episodes) != 1 || rep.Episodes[0].Key != "local/lead-a/stalled/missing" || rep.Episodes[0].Outcome != Pending {
		t.Fatalf("episodes = %+v, want a pending missing episode", rep.Episodes)
	}
	if ep, ok := r.open(t)["local/lead-a/stalled"]; !ok || ep.Passes != 1 {
		t.Fatalf("idle episode = %+v, %v; want it open with one pass", ep, ok)
	}
	r.agents.agents = idle
	rep = r.mustPass(t)
	if len(rep.Episodes) != 1 || rep.Episodes[0].Outcome != Notified || rep.Episodes[0].Passes != 2 ||
		!reflect.DeepEqual(rep.Closed, []string{"local/lead-a/stalled/missing"}) {
		t.Fatalf("report = %+v, want the idle stall notified on its second pass and the missing episode closed", rep)
	}
	if len(r.notifier.sent) != 1 || !strings.Contains(r.notifier.sent[0].Text, "status idle") {
		t.Fatalf("sent %+v, want one notification of the idle stall", r.notifier.sent)
	}
}

// A Lead already notified as idle that then loses its name is notified once
// more, as missing, with the panes of agents with no name.
func TestLeadNotifiedAsIdleIsNotifiedAgainWhenMissing(t *testing.T) {
	r := newRig(t, "lead-a") // confirm_passes = 2
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}
	r.mustPass(t)
	r.mustPass(t)
	r.agents.agents = []herdr.Agent{{Status: "idle", PaneID: "w1:p1"}}
	for range 3 {
		r.mustPass(t)
	}
	if len(r.notifier.sent) != 2 || !strings.HasPrefix(r.notifier.sent[1].Text, "lead-a is missing: no live agent has that name. Panes of agents with no name: w1:p1.") {
		t.Fatalf("sent %+v, want the idle stall and then the missing Lead, once each", r.notifier.sent)
	}
}

// A missing Lead that comes back working closes its stalls.
func TestMissingLeadThatComesBackWorkingClosesItsStalls(t *testing.T) {
	r := newRig(t, "lead-a") // confirm_passes = 2
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}
	r.mustPass(t)
	r.agents.agents = nil
	r.mustPass(t)
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", nil)}
	rep := r.mustPass(t)
	if want := []string{"local/lead-a/stalled", "local/lead-a/stalled/missing"}; !reflect.DeepEqual(rep.Closed, want) || len(r.open(t)) != 0 {
		t.Fatalf("closed = %v, open = %v; want %v closed and nothing open", rep.Closed, r.open(t), want)
	}
	if len(r.notifier.sent) != 0 {
		t.Fatalf("sent %+v, want nothing", r.notifier.sent)
	}
}

// An idle stall that continues through a missing pass is one episode,
// notified once. Once the Lead is seen working, a later stall is a new
// episode.
func TestStallThroughAMissingPassIsOneEpisode(t *testing.T) {
	r := newRig(t, "lead-a")
	idle := []herdr.Agent{lead("lead-a", "idle", nil)}
	r.agents.agents = idle
	r.mustPass(t)
	r.mustPass(t)
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1", len(r.notifier.sent))
	}
	r.agents.agents = nil
	r.mustPass(t)
	r.agents.agents = idle
	rep := r.mustPass(t)
	if len(rep.Episodes) != 1 || rep.Episodes[0].Outcome != NotifiedBefore || rep.Episodes[0].Passes != 3 ||
		!reflect.DeepEqual(rep.Closed, []string{"local/lead-a/stalled/missing"}) {
		t.Fatalf("report = %+v, want the same episode, notified before, and the missing episode closed", rep)
	}
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1 for one stall", len(r.notifier.sent))
	}
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", nil)}
	if rep := r.mustPass(t); !reflect.DeepEqual(rep.Closed, []string{"local/lead-a/stalled"}) {
		t.Fatalf("closed = %v, want the stall closed once the Lead works", rep.Closed)
	}
	r.agents.agents = idle
	r.mustPass(t)
	r.mustPass(t)
	if len(r.notifier.sent) != 2 {
		t.Fatalf("sent %d notifications, want 2 for two stalls", len(r.notifier.sent))
	}
}

// Episodes of a Lead removed from the config close on the next pass.
func TestRemovedLeadClosesItsEpisodes(t *testing.T) {
	r := newRig(t, "lead-a")
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", map[string]string{"due": "2030-01-01T08:00:00Z"})}
	r.mustPass(t)
	r.patrol.Config = rules("lead-b")
	rep := r.mustPass(t)
	if !reflect.DeepEqual(rep.Closed, []string{"local/lead-a/due_passed/2030-01-01T08:00:00Z"}) {
		t.Fatalf("closed = %v, want the removed Lead's episode", rep.Closed)
	}
}

// A clock set back between passes must not make the state file unreadable.
func TestClockSetBackKeepsPatrolWorking(t *testing.T) {
	r := newRig(t, "lead-a")
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}
	r.mustPass(t)
	r.clock = r.clock.Add(-time.Hour)
	r.mustPass(t)
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1 after two passes in a row", len(r.notifier.sent))
	}
	ep := r.open(t)["local/lead-a/stalled"]
	if !ep.LastChecked.Before(ep.FirstSeen) {
		t.Fatalf("episode = %+v, want last_checked as the clock said it, before first_seen", ep)
	}
	r.clock = r.clock.Add(-time.Hour)
	if _, err := r.pass(t); err != nil {
		t.Fatalf("a later pass failed: %v", err)
	}
	if _, err := r.state.Read(); err != nil {
		t.Fatalf("Read: %v", err)
	}
}

// A Lead that is missing for a pass and comes back with the same due is not
// notified again; once it comes back without the condition, the episode closes.
func TestDueNotifiedOnceAcrossAMissingPass(t *testing.T) {
	r := newRig(t, "lead-a")
	due := map[string]string{"due": "2030-01-01T08:00:00Z"}
	key := "local/lead-a/due_passed/2030-01-01T08:00:00Z"
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", due)}
	r.mustPass(t)
	r.agents.agents = nil
	r.mustPass(t)
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", due)}
	rep := r.mustPass(t)
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1 for one due", len(r.notifier.sent))
	}
	if len(rep.Episodes) != 1 || rep.Episodes[0].Outcome != NotifiedBefore {
		t.Fatalf("episodes = %+v, want the due notified before", rep.Episodes)
	}

	r.agents.agents = []herdr.Agent{lead("lead-a", "working", nil)}
	rep = r.mustPass(t)
	if !reflect.DeepEqual(rep.Closed, []string{key}) {
		t.Fatalf("closed = %v, want the due episode", rep.Closed)
	}
}

// An agent that is not a Lead and is blocked, such as a worker that waits at a
// prompt of its own after herdr resumed it, is notified once per episode after
// confirm_passes passes. An agent with no name is keyed by its pane. Agents
// that are not blocked are not notified.
func TestBlockedAgentThatIsNotALeadIsNotifiedOnce(t *testing.T) {
	r := newRig(t, "lead-a")
	worker := herdr.Agent{Name: "worker-a", PaneID: "w1:p2", TabID: "w1:t1", Status: "blocked"}
	r.agents.agents = []herdr.Agent{
		lead("lead-a", "working", nil),
		worker,
		{Name: "worker-b", PaneID: "w1:p3", TabID: "w1:t1", Status: "idle"},
		{PaneID: "w1:p4", TabID: "w1:t1", Status: "blocked"},
	}
	start := r.clock
	var outcomes []string
	for range 3 {
		rep := r.mustPass(t)
		if len(rep.Episodes) != 2 || rep.Episodes[0].Key != "local/worker-a/blocked" ||
			rep.Episodes[1].Key != "local/pane:w1:p4/blocked" || rep.Episodes[1].Outcome != rep.Episodes[0].Outcome {
			t.Fatalf("episodes = %+v, want one for worker-a and one for pane w1:p4, with the same outcome", rep.Episodes)
		}
		outcomes = append(outcomes, rep.Episodes[0].Outcome)
	}
	if want := []string{Pending, Notified, NotifiedBefore}; !reflect.DeepEqual(outcomes, want) {
		t.Fatalf("outcomes = %v, want %v", outcomes, want)
	}
	seen := ". First seen " + stamp(start) + ", last checked " + stamp(start.Add(5*time.Minute)) + "."
	want := []Notification{
		{Kind: Blocked, Text: "worker-a is blocked in pane w1:p2: it waits for someone there" + seen},
		{Kind: Blocked, Text: "An agent with no name is blocked in pane w1:p4: it waits for someone there" + seen},
	}
	if !reflect.DeepEqual(r.notifier.sent, want) {
		t.Fatalf("sent %+v, want %+v", r.notifier.sent, want)
	}

	// The agent goes on working: the episode closes, and a new block is a
	// new episode.
	worker.Status = "working"
	r.agents.agents[1] = worker
	if rep := r.mustPass(t); !reflect.DeepEqual(rep.Closed, []string{"local/worker-a/blocked"}) {
		t.Fatalf("closed = %v, want the blocked episode", rep.Closed)
	}
	worker.Status = "blocked"
	r.agents.agents[1] = worker
	for range 2 {
		r.mustPass(t)
	}
	if len(r.notifier.sent) != 3 || !strings.HasPrefix(r.notifier.sent[2].Text, "worker-a is blocked in pane w1:p2") {
		t.Fatalf("sent %+v, want a third notification, about worker-a, after it blocked again", r.notifier.sent)
	}
}

// A blocked Lead with no due stays stalled, and an agent listed twice gives
// one finding.
func TestEvaluateBlockedAgents(t *testing.T) {
	agents := []herdr.Agent{
		lead("lead-a", "blocked", nil),
		{Name: "worker-a", PaneID: "w1:p2", Status: "blocked"},
		{Name: "worker-a", PaneID: "w1:p3", Status: "blocked"},
	}
	got := Evaluate(rules("lead-a"), agents, now).Findings
	want := []Finding{
		{Kind: Stalled, Lead: "lead-a", PaneID: "w1:p1", Status: "blocked"},
		{Kind: Blocked, Lead: "worker-a", PaneID: "w1:p2", Status: "blocked"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findings = %+v, want %+v", got, want)
	}
}

// A blocked Lead whose due time is still ahead, such as one that herdr
// resumed at a prompt of its own, is notified as blocked after confirm_passes
// passes, once per episode.
func TestBlockedLeadWithFutureDueIsNotifiedOnce(t *testing.T) {
	r := newRig(t, "lead-a") // confirm_passes = 2
	r.agents.agents = []herdr.Agent{lead("lead-a", "blocked", map[string]string{"due": "2031-01-01T00:00:00Z"})}
	start := r.clock
	var outcomes []string
	for range 3 {
		rep := r.mustPass(t)
		if len(rep.Episodes) != 1 || rep.Episodes[0].Key != "local/lead-a/blocked" || rep.Episodes[0].Due != "" {
			t.Fatalf("episodes = %+v, want one blocked episode for lead-a, without a due", rep.Episodes)
		}
		outcomes = append(outcomes, rep.Episodes[0].Outcome)
	}
	if want := []string{Pending, Notified, NotifiedBefore}; !reflect.DeepEqual(outcomes, want) {
		t.Fatalf("outcomes = %v, want %v", outcomes, want)
	}
	want := []Notification{{Kind: Blocked, Text: "lead-a is blocked in pane w1:p1: it waits for someone there. First seen " +
		stamp(start) + ", last checked " + stamp(start.Add(5*time.Minute)) + "."}}
	if !reflect.DeepEqual(r.notifier.sent, want) {
		t.Fatalf("sent %+v, want %+v", r.notifier.sent, want)
	}

	// The Lead works with the same due: the episode closes.
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", map[string]string{"due": "2031-01-01T00:00:00Z"})}
	if rep := r.mustPass(t); !reflect.DeepEqual(rep.Closed, []string{"local/lead-a/blocked"}) || len(rep.Findings) != 0 {
		t.Fatalf("report = %+v, want no finding and the blocked episode closed", rep)
	}
	if len(r.open(t)) != 0 || len(r.notifier.sent) != 1 {
		t.Fatalf("open = %v, sent %+v; want nothing open and one notification", r.open(t), r.notifier.sent)
	}
}

// A blocked agent with no name is keyed by its pane: its lead is pane: and the
// pane ID. It is notified once after confirm_passes passes, with a text that
// says it has no name, and its episode closes when it is no longer blocked.
func TestBlockedAgentWithNoNameIsNotifiedOnce(t *testing.T) {
	r := newRig(t, "lead-a") // confirm_passes = 2
	unnamed := herdr.Agent{PaneID: "w1:p4", TabID: "w1:t1", Status: "blocked"}
	r.agents.agents = []herdr.Agent{lead("lead-a", "working", nil), unnamed}
	start := r.clock
	key := "local/pane:w1:p4/blocked"
	var outcomes []string
	for range 3 {
		rep := r.mustPass(t)
		wantFindings := []Finding{{Kind: Blocked, Lead: "pane:w1:p4", PaneID: "w1:p4", Status: "blocked"}}
		if !reflect.DeepEqual(rep.Findings, wantFindings) || len(rep.Episodes) != 1 || rep.Episodes[0].Key != key {
			t.Fatalf("findings = %+v, episodes = %+v; want %+v and its episode %s", rep.Findings, rep.Episodes, wantFindings, key)
		}
		outcomes = append(outcomes, rep.Episodes[0].Outcome)
	}
	if want := []string{Pending, Notified, NotifiedBefore}; !reflect.DeepEqual(outcomes, want) {
		t.Fatalf("outcomes = %v, want %v", outcomes, want)
	}
	stored := r.open(t)[key]
	if stored.Kind != Blocked || stored.Lead != "pane:w1:p4" || stored.Due != "" || stored.Passes != 3 || stored.NotifiedAt.IsZero() {
		t.Fatalf("stored episode = %+v, want a notified blocked episode with lead pane:w1:p4 and 3 passes", stored)
	}
	want := []Notification{{Kind: Blocked, Text: "An agent with no name is blocked in pane w1:p4: it waits for someone there. First seen " +
		stamp(start) + ", last checked " + stamp(start.Add(5*time.Minute)) + "."}}
	if !reflect.DeepEqual(r.notifier.sent, want) {
		t.Fatalf("sent %+v, want %+v", r.notifier.sent, want)
	}

	// The agent works: the episode closes, and a new block is a new episode.
	unnamed.Status = "working"
	r.agents.agents[1] = unnamed
	if rep := r.mustPass(t); !reflect.DeepEqual(rep.Closed, []string{key}) || len(r.open(t)) != 0 {
		t.Fatalf("closed = %v, open = %v; want %s closed and nothing open", rep.Closed, r.open(t), key)
	}
	unnamed.Status = "blocked"
	r.agents.agents[1] = unnamed
	for range 2 {
		r.mustPass(t)
	}
	again := "An agent with no name is blocked in pane w1:p4: it waits for someone there. First seen "
	if len(r.notifier.sent) != 2 || !strings.HasPrefix(r.notifier.sent[1].Text, again) {
		t.Fatalf("sent %+v, want a second no-name notification after the agent blocked again", r.notifier.sent)
	}
}
