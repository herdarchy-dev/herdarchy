package patrol

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// Episode is a condition on one Lead, open from the first pass that sees it
// until the first successful pass that no longer does.
type Episode struct {
	Key         string    `json:"key"`
	Kind        Kind      `json:"kind"`
	Lead        string    `json:"lead"`
	Due         string    `json:"due,omitempty"`
	FirstSeen   time.Time `json:"first_seen"`
	LastChecked time.Time `json:"last_checked"`
	// Passes counts the passes in a row that saw the condition.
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
	Pending        = "pending"         // seen, but not on enough passes in a row yet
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

// Report is the result of one pass.
type Report struct {
	Result
	// Episodes and Closed are nil when the report comes from Evaluate alone.
	Episodes []EpisodeReport `json:"episodes,omitzero"`
	// Closed are the keys of episodes whose condition no longer holds.
	Closed []string `json:"closed,omitzero"`
}

// Patrol runs passes.
type Patrol struct {
	Config   config.Patrol
	Agents   AgentLister
	Store    Store
	Notifier Notifier
}

// Pass reads the agents once, updates the episodes and notifies each episode
// once, after Config.ConfirmPasses passes in a row for a stalled Lead and on
// the first pass for any other kind.
//
// If the agents cannot be read, the error wraps herdr.ErrUnavailable and the
// stored episodes are left unchanged. If a notification fails, the pass still
// stores the episodes and returns its report with an error wrapping ErrDelivery.
func (p Patrol) Pass(ctx context.Context, now time.Time) (Report, error) {
	agents, err := p.Agents.AgentList(ctx)
	if err != nil {
		return Report{}, err
	}
	now = now.UTC().Truncate(time.Second)
	res := Evaluate(p.Config, agents, now)
	rep := Report{Result: res, Episodes: []EpisodeReport{}, Closed: []string{}}
	failures := 0
	err = p.Store.Update(ctx, func(open map[string]Episode) error {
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
			er := EpisodeReport{Outcome: NotifiedBefore}
			switch {
			case !ep.NotifiedAt.IsZero():
			case ep.Passes < p.passesNeeded(f.Kind):
				er.Outcome = Pending
			default:
				// A notification that succeeds is not repeated, unless storing
				// the episodes afterwards fails.
				if err := p.Notifier.Notify(ctx, Notification{Kind: f.Kind, Text: message(ep, f)}); err != nil {
					er.Outcome, er.Error = Failed, err.Error()
					failures++
				} else {
					er.Outcome, ep.NotifiedAt = Notified, now
				}
			}
			open[key] = ep
			er.Episode = ep
			rep.Episodes = append(rep.Episodes, er)
		}
		for key := range open {
			if !current[key] {
				delete(open, key)
				rep.Closed = append(rep.Closed, key)
			}
		}
		sort.Strings(rep.Closed)
		return nil
	})
	if err != nil {
		return Report{}, fmt.Errorf("patrol state: %w", err)
	}
	if failures > 0 {
		return rep, fmt.Errorf("%w: %d of %d", ErrDelivery, failures, len(rep.Episodes))
	}
	return rep, nil
}

func (p Patrol) passesNeeded(k Kind) int {
	if k == Stalled {
		return p.Config.ConfirmPasses
	}
	return 1
}

func message(ep Episode, f Finding) string {
	var what string
	switch f.Kind {
	case DuePassed:
		what = fmt.Sprintf("%s passed its due time %s (status %s)", f.Lead, f.Due, f.Status)
	case Stalled:
		what = fmt.Sprintf("%s is stalled: status %s, no waiting reason and no due time", f.Lead, f.Status)
	case InvalidDue:
		what = fmt.Sprintf("%s has an invalid due value %q; expected a UTC time like 2030-01-31T09:00:00Z", f.Lead, f.Due)
	default:
		what = fmt.Sprintf("%s: %s", f.Lead, f.Kind)
	}
	return fmt.Sprintf("%s. First seen %s, last checked %s.", what, stamp(ep.FirstSeen), stamp(ep.LastChecked))
}

func stamp(t time.Time) string {
	return t.UTC().Format(DueLayout)
}
