// Package patrol finds Leads that need attention and notifies once per episode.
package patrol

import (
	"regexp"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// Kind names a condition that patrol reports.
type Kind string

const (
	// DuePassed: the Lead's due time is now or earlier.
	DuePassed Kind = "due_passed"
	// Stalled: the Lead is idle or done and has no due time, or no live agent
	// has its name.
	Stalled Kind = "stalled"
	// InvalidDue: the Lead's due value is not a UTC time in the required format.
	InvalidDue Kind = "invalid_due"
)

// StatusMissing is the status of the stalled finding of a configured Lead
// that no live agent has the name of.
const StatusMissing = "missing"

// DueLayout is the only accepted due format: a UTC time with whole seconds.
const DueLayout = "2006-01-02T15:04:05Z"

var dueRE = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$`)

// ParseDue parses a due value in DueLayout. It rejects offsets, fractions and
// out-of-range fields such as hour 24 or second 60.
func ParseDue(s string) (time.Time, bool) {
	if !dueRE.MatchString(s) {
		return time.Time{}, false
	}
	t, err := time.Parse(DueLayout, s)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// Finding is one condition seen on one Lead in one pass.
type Finding struct {
	Kind   Kind   `json:"kind"`
	Lead   string `json:"lead"`
	PaneID string `json:"pane_id"`
	Status string `json:"status"`
	Due    string `json:"due,omitempty"`
}

// Key identifies the episode the finding belongs to.
// A due finding is keyed by its due value, so a new due value starts a new episode.
func (f Finding) Key() string {
	k := "local/" + f.Lead + "/" + string(f.Kind)
	if f.Kind != Stalled {
		k += "/" + f.Due
	}
	return k
}

// Result is what one look at the agent list found.
type Result struct {
	Findings []Finding `json:"findings"`
	// MissingLeads are configured Leads with no live agent of that name. Each
	// also has a stalled finding with status StatusMissing: a Lead that lost
	// its name or stopped is not seen working, and one that has finished
	// should be removed from the config.
	MissingLeads []string `json:"missing_leads"`
	// UnnamedPanes are the panes of live agents with no name, where a Lead
	// that lost its name may be.
	UnnamedPanes []string `json:"unnamed_panes"`
}

// Evaluate checks each configured Lead in agents at time now.
// Agents that are not configured Leads are ignored.
func Evaluate(cfg config.Patrol, agents []herdr.Agent, now time.Time) Result {
	res := Result{Findings: []Finding{}, MissingLeads: []string{}, UnnamedPanes: []string{}}
	byName := make(map[string]herdr.Agent, len(agents))
	for _, a := range agents {
		if a.Name == "" {
			res.UnnamedPanes = append(res.UnnamedPanes, a.PaneID)
			continue
		}
		byName[a.Name] = a
	}
	seen := make(map[string]bool, len(cfg.Leads))
	for _, lead := range cfg.Leads {
		if seen[lead] {
			continue
		}
		seen[lead] = true
		a, ok := byName[lead]
		if !ok {
			res.MissingLeads = append(res.MissingLeads, lead)
			res.Findings = append(res.Findings, Finding{Kind: Stalled, Lead: lead, Status: StatusMissing})
			continue
		}
		f := Finding{Lead: lead, PaneID: a.PaneID, Status: a.Status, Due: a.Tokens[cfg.DueToken]}
		switch {
		case f.Due != "":
			due, ok := ParseDue(f.Due)
			switch {
			case !ok:
				f.Kind = InvalidDue
			case !due.After(now):
				f.Kind = DuePassed
			default:
				continue
			}
		case a.Status == "idle" || a.Status == "done":
			f.Kind = Stalled
		default:
			continue
		}
		res.Findings = append(res.Findings, f)
	}
	return res
}
