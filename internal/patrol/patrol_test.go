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
		"blocked":    lead("lead-a", "blocked", nil),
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

// A missing Lead is stalled: after confirm_passes passes in a row it is
// notified once, and the text names the panes of agents with no name.
func TestMissingLeadIsNotifiedAsStalled(t *testing.T) {
	r := newRig(t, "lead-a") // confirm_passes = 2
	unnamed := herdr.Agent{Status: "idle", PaneID: "w1:p9"}
	r.agents.agents = []herdr.Agent{unnamed}
	rep := r.mustPass(t)
	if len(rep.Episodes) != 1 || rep.Episodes[0].Key != "local/lead-a/stalled" || rep.Episodes[0].Outcome != Pending {
		t.Fatalf("episodes = %+v, want a pending stalled episode", rep.Episodes)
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

// A missing pass counts toward the passes in a row: a Lead that is idle for
// one pass and then missing is notified on the second pass.
func TestStalledPassesInARowContinueThroughAMissingPass(t *testing.T) {
	r := newRig(t, "lead-a") // confirm_passes = 2
	r.agents.agents = []herdr.Agent{lead("lead-a", "idle", nil)}
	r.mustPass(t)
	r.agents.agents = nil
	rep := r.mustPass(t)
	if len(rep.Episodes) != 1 || rep.Episodes[0].Outcome != Notified || rep.Episodes[0].Passes != 2 {
		t.Fatalf("episodes = %+v, want the stall notified on the second pass in a row", rep.Episodes)
	}
	if len(r.notifier.sent) != 1 {
		t.Fatalf("sent %d notifications, want 1 after two passes in a row", len(r.notifier.sent))
	}
}

// A stall that continues through a missing pass is one episode, notified
// once. Once the Lead is seen working, a later stall is a new episode.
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
	if len(rep.Episodes) != 1 || rep.Episodes[0].Outcome != NotifiedBefore || rep.Episodes[0].Passes != 4 {
		t.Fatalf("episodes = %+v, want the same episode, notified before", rep.Episodes)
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
