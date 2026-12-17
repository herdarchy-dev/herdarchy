package patrol

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// Episode is a condition on one Lead or agent, open from the first pass that
// sees it until the first successful pass that sees the Lead or agent without
// it. A pass that finds a Lead missing opens or continues its missing episode
// and leaves its other episodes open; a pass after the Lead is removed from
// the config closes its episodes, except a blocked one while the agent is
// still blocked.
type Episode struct {
	Key         string    `json:"key"`
	Kind        Kind      `json:"kind"`
	Lead        string    `json:"lead"`
	Due         string    `json:"due,omitempty"`
	FirstSeen   time.Time `json:"first_seen"`
	LastChecked time.Time `json:"last_checked"`
	// Passes counts the passes that saw the condition. A pass that finds the
	// Lead missing sees neither the condition nor its end.
	Passes int `json:"passes"`
	// NotifiedAt is set once a notification about the episode was delivered.
	NotifiedAt time.Time `json:"notified_at,omitzero"`
}

// Store keeps the open episodes between passes. StateFile is the store the
// CLI uses.
type Store interface {
	// Update calls fn once with the open episodes, keyed by Episode.Key, while
	// no other Update runs. If fn returns nil, the map as fn left it is stored.
	// If fn returns an error, nothing is stored and Update returns that error.
	Update(ctx context.Context, fn func(open map[string]Episode) error) error
}

// Notification is one message about one episode.
type Notification struct {
	Kind Kind
	Text string
}

// Notifier delivers notifications.
type Notifier interface {
	Notify(ctx context.Context, n Notification) error
}

// AgentLister returns the live agents.
type AgentLister interface {
	AgentList(ctx context.Context) ([]herdr.Agent, error)
}

// ErrDelivery means at least one notification could not be delivered.
// The episode stays unnotified, so the next pass tries again.
var ErrDelivery = errors.New("notification delivery failed")

// Outcome of an episode in a pass.
const (
	Pending        = "pending"         // seen, but not on enough passes yet
	WouldNotify    = "would_notify"    // a notification is due; Plan's answer before delivery
	Notified       = "notified"        // notification delivered in this pass
	NotifiedBefore = "notified_before" // notification delivered in an earlier pass
	Failed         = "failed"          // notification due but not delivered
)

// EpisodeReport is an episode as it stands after a pass.
type EpisodeReport struct {
	Episode
	Outcome string `json:"outcome"`
	Error   string `json:"error,omitempty"`
}

// Report is the result of one pass, or of Plan.
type Report struct {
	Result
	// Episodes holds one entry per finding, in the same order.
	Episodes []EpisodeReport `json:"episodes"`
	// Closed are the keys of the episodes that end in this pass: see Episode.
	Closed []string `json:"closed"`
}

// Patrol runs passes.
type Patrol struct {
	Config   config.Patrol
	Agents   AgentLister
	Store    Store
	Notifier Notifier
}

// Plan evaluates agents at now against the open episodes and reports what a
// pass would do: the episode each finding advances or opens, with the outcome
// Pending, WouldNotify or NotifiedBefore, and the episodes that close. A
// stalled Lead or a blocked agent is due for notification after
// cfg.ConfirmPasses passes that see it, any other kind on its first pass.
// A pass that finds a Lead missing neither counts nor ends its other
// episodes. Plan changes nothing; open is only read.
func Plan(cfg config.Patrol, open map[string]Episode, agents []herdr.Agent, now time.Time) Report {
	now = now.UTC().Truncate(time.Second)
	res := Evaluate(cfg, agents, now)
	rep := Report{Result: res, Episodes: []EpisodeReport{}, Closed: []string{}}
	current := make(map[string]bool, len(res.Findings))
	for _, f := range res.Findings {
		key := f.Key()
		current[key] = true
		ep, ok := open[key]
		if !ok {
			ep = Episode{Key: key, Kind: f.Kind, Lead: f.Lead, Due: f.Due, FirstSeen: now}
		}
		ep.LastChecked = now
		ep.Passes++
		er := EpisodeReport{Episode: ep, Outcome: NotifiedBefore}
		switch {
		case !ep.NotifiedAt.IsZero():
		case ep.Passes < passesNeeded(cfg, f.Kind):
			er.Outcome = Pending
		default:
			er.Outcome = WouldNotify
		}
		rep.Episodes = append(rep.Episodes, er)
	}
	// A missing Lead has a missing episode of its own. Its other episodes stay
	// open, so a Lead that comes back with the same due or the same stall is
	// not notified again.
	missing := make(map[string]bool, len(res.MissingLeads))
	for _, lead := range res.MissingLeads {
		missing[lead] = true
	}
	for key, ep := range open {
		if !current[key] && !missing[ep.Lead] {
			rep.Closed = append(rep.Closed, key)
		}
	}
	sort.Strings(rep.Closed)
	return rep
}

// Pass reads the clock and the agents once, updates the episodes as Plan says
// and delivers each due notification.
//
// The clock and the agents are read while the store's lock is held, so a pass
// never stores findings from an observation older than that of a pass that
// stored before it. If the agents cannot be read, the error wraps
// herdr.ErrUnavailable and the stored episodes are left unchanged. If a
// notification fails, the pass still stores the episodes and returns its
// report with an error wrapping ErrDelivery.
func (p Patrol) Pass(ctx context.Context, clock func() time.Time) (Report, error) {
	var rep Report
	var observeErr error
	attempts, failures := 0, 0
	err := p.Store.Update(ctx, func(open map[string]Episode) error {
		now := clock()
		agents, err := p.Agents.AgentList(ctx)
		if err != nil {
			observeErr = err
			return err
		}
		rep = Plan(p.Config, open, agents, now)
		for i := range rep.Episodes {
			er := &rep.Episodes[i]
			if er.Outcome == WouldNotify {
				attempts++
				// A notification that succeeds is not repeated, unless storing
				// the episodes afterwards fails.
				note := Notification{
					Kind: er.Kind,
					Text: message(er.Episode, rep.Findings[i], rep.UnnamedPanes),
				}
				if err := p.Notifier.Notify(ctx, note); err != nil {
					er.Outcome, er.Error = Failed, err.Error()
					failures++
				} else {
					er.Outcome, er.NotifiedAt = Notified, er.LastChecked
				}
			}
			open[er.Key] = er.Episode
		}
		for _, key := range rep.Closed {
			delete(open, key)
		}
		return nil
	})
	if observeErr != nil {
		return Report{}, observeErr
	}
	if err != nil {
		return Report{}, fmt.Errorf("patrol state: %w", err)
	}
	if failures > 0 {
		return rep, fmt.Errorf("%w: %d of %d notifications", ErrDelivery, failures, attempts)
	}
	return rep, nil
}

func passesNeeded(cfg config.Patrol, k Kind) int {
	if k == Stalled || k == Blocked {
		return cfg.ConfirmPasses
	}
	return 1
}

// message is the notification text of an episode. Lead names, pane IDs and
// statuses go through Printable, as in the text output.
func message(ep Episode, f Finding, unnamed []string) string {
	lead, status := Printable(f.Lead), Printable(f.Status)
	var what string
	switch {
	case f.Kind == DuePassed:
		what = fmt.Sprintf("%s passed its due time %s (status %s)", lead, f.Due, status)
	case f.Kind == Stalled && f.Status == StatusMissing:
		panes := "none"
		if len(unnamed) > 0 {
			quoted := make([]string, len(unnamed))
			for i, p := range unnamed {
				quoted[i] = Printable(p)
			}
			panes = strings.Join(quoted, ", ")
		}
		what = fmt.Sprintf(
			"%s is missing: no live agent has that name. Panes of agents with no name: %s. "+
				"If %s has finished, remove it from patrol.leads",
			lead, panes, lead)
	case f.Kind == Stalled:
		what = fmt.Sprintf("%s is stalled: status %s and no due time", lead, status)
	case f.Kind == Blocked && strings.HasPrefix(f.Lead, noName):
		what = fmt.Sprintf("An agent with no name is blocked in pane %s: it waits for someone there",
			Printable(f.PaneID))
	case f.Kind == Blocked:
		what = fmt.Sprintf("%s is blocked in pane %s: it waits for someone there", lead, Printable(f.PaneID))
	case f.Kind == InvalidDue:
		what = fmt.Sprintf("%s has an invalid due value %q; expected a UTC time like 2030-01-31T09:00:00Z", lead, f.Due)
	default:
		what = fmt.Sprintf("%s: %s", lead, f.Kind)
	}
	return fmt.Sprintf("%s. First seen %s, last checked %s.", what, stamp(ep.FirstSeen), stamp(ep.LastChecked))
}

func stamp(t time.Time) string {
	return t.UTC().Format(DueLayout)
}
