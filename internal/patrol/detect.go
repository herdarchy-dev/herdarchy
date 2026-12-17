// Package patrol finds Leads that need attention and agents that are blocked,
// and notifies once per episode.
package patrol

import (
	"regexp"
	"strconv"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// Kind names a condition that patrol reports.
type Kind string

const (
	// DuePassed: the Lead's due time is now or earlier.
	DuePassed Kind = "due_passed"
	// Stalled: the Lead is idle, done or blocked and has no due time, or no
	// live agent has its name.
	Stalled Kind = "stalled"
	// InvalidDue: the Lead's due value is not a UTC time in the required format.
	InvalidDue Kind = "invalid_due"
	// Blocked: an agent, Lead or not, is blocked and has no other finding: it
	// waits for someone at its pane, such as at a prompt of its own.
	Blocked Kind = "blocked"
)

// noName and a pane ID stand for the name of a blocked agent with no name.
// A herdr agent name cannot hold a colon, so it never matches a named agent.
const noName = "pane:"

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

// Finding is one condition seen on one Lead or agent in one pass. Lead holds
// its name, or, for a blocked agent with no name, noName and its pane ID.
type Finding struct {
	Kind   Kind   `json:"kind"`
	Lead   string `json:"lead"`
	PaneID string `json:"pane_id"`
	Status string `json:"status"`
	Due    string `json:"due,omitempty"`
}

// Key identifies the episode the finding belongs to. A due finding is keyed
// by its due value, so a new due value starts a new episode. The stalled
// finding of a missing Lead has a key of its own, so a Lead notified as
// idle is notified again when it goes missing.
func (f Finding) Key() string {
	k := "local/" + f.Lead + "/" + string(f.Kind)
	switch {
	case f.Kind != Stalled && f.Kind != Blocked:
		k += "/" + f.Due
	case f.Status == StatusMissing:
		k += "/" + StatusMissing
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

// Evaluate checks each configured Lead in agents at time now, and finds each
// agent that is blocked and has no other finding.
func Evaluate(cfg config.Patrol, agents []herdr.Agent, now time.Time) Result {
	res := Result{Findings: []Finding{}, MissingLeads: []string{}, UnnamedPanes: []string{}}
	roles := herdr.RolesOf(agents)
	byName := make(map[string]herdr.Agent, len(roles))
	dup := make(map[string]bool)
	for _, a := range agents {
		if a.Name == "" {
			res.UnnamedPanes = append(res.UnnamedPanes, a.PaneID)
			continue
		}
		if _, ok := byName[a.Name]; ok {
			dup[a.Name] = true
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
		state := roles.State(lead)
		if state == herdr.Gone {
			res.MissingLeads = append(res.MissingLeads, lead)
			res.Findings = append(res.Findings, Finding{Kind: Stalled, Lead: lead, Status: StatusMissing})
			continue
		}
		if dup[lead] {
			continue
		}
		a := byName[lead]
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
		case state.Waiting():
			f.Kind = Stalled
		default:
			continue
		}
		res.Findings = append(res.Findings, f)
	}
	found := make(map[string]bool, len(res.Findings))
	for _, f := range res.Findings {
		found[f.Lead] = true
	}
	for _, a := range agents {
		if herdr.State(a.Status) != herdr.Blocked {
			continue
		}
		f := Finding{Kind: Blocked, Lead: a.Name, PaneID: a.PaneID, Status: a.Status}
		if a.Name == "" {
			f.Lead = noName + a.PaneID
		}
		if found[f.Lead] {
			continue
		}
		found[f.Lead] = true
		res.Findings = append(res.Findings, f)
	}
	return res
}

// Printable returns s for text that people read. Values that come from herdr
// or the config may hold control characters, such as a newline or an ANSI
// escape, that would forge lines or drive the terminal: such a value, or one
// that is not valid UTF-8, is returned as a quoted Go string with those
// characters escaped.
func Printable(s string) string {
	if !utf8.ValidString(s) {
		return strconv.Quote(s)
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return strconv.Quote(s)
		}
	}
	return s
}
