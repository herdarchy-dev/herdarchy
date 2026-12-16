// Package patrol finds Leads that need attention and notifies once per episode.
package patrol

import (
	"regexp"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// Kind names a condition that patrol reports.
type Kind string

const (
	// DuePassed: the Lead's due time is now or earlier.
	DuePassed Kind = "due_passed"
	// Stalled: the Lead is idle or done, records no reason to wait and has no due time.
	Stalled Kind = "stalled"
	// InvalidDue: the Lead's due value is not a UTC time in the required format.
	InvalidDue Kind = "invalid_due"
)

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
	// MissingLeads are configured Leads with no live agent of that name.
	// They are reported but not notified: a Lead that has finished and closed
	// its pane looks the same.
	MissingLeads []string `json:"missing_leads"`
}

// Evaluate checks each configured Lead in agents at time now.
// Agents that are not configured Leads are ignored.
func Evaluate(cfg config.Patrol, agents []herdr.Agent, now time.Time) Result {
	byName := make(map[string]herdr.Agent, len(agents))
	for _, a := range agents {
		if a.Name != "" {
			byName[a.Name] = a
		}
	}
	res := Result{Findings: []Finding{}, MissingLeads: []string{}}
	seen := make(map[string]bool, len(cfg.Leads))
	for _, lead := range cfg.Leads {
		if seen[lead] {
			continue
		}
		seen[lead] = true
		a, ok := byName[lead]
		if !ok {
			res.MissingLeads = append(res.MissingLeads, lead)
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
		case (a.Status == "idle" || a.Status == "done") && !waiting(a, cfg.WaitingTokens):
			f.Kind = Stalled
		default:
			continue
		}
		res.Findings = append(res.Findings, f)
	}
	return res
}

// waiting reports whether a records a reason to wait in one of the tokens.
func waiting(a herdr.Agent, tokens []string) bool {
	for _, name := range tokens {
		if v := strings.TrimSpace(a.Tokens[name]); v != "" && v != "0" {
			return true
		}
	}
	return false
}
