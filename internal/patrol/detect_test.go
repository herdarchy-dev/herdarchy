package patrol

import (
	"reflect"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

var now = time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

func rules(leads ...string) config.Patrol {
	return config.Patrol{
		Leads:         leads,
		DueToken:      "due",
		ConfirmPasses: 2,
	}
}

func lead(name, status string, tokens map[string]string) herdr.Agent {
	return herdr.Agent{Name: name, PaneID: "w1:p1", TabID: "w1:t1", Status: status, Tokens: tokens}
}

func TestEvaluate(t *testing.T) {
	cases := []struct {
		name  string
		agent herdr.Agent
		want  []Finding
	}{
		{
			name:  "idle without due is stalled",
			agent: lead("lead-a", "idle", nil),
			want:  []Finding{{Kind: Stalled, Lead: "lead-a", PaneID: "w1:p1", Status: "idle"}},
		},
		{
			name:  "done counts as idle",
			agent: lead("lead-a", "done", nil),
			want:  []Finding{{Kind: Stalled, Lead: "lead-a", PaneID: "w1:p1", Status: "done"}},
		},
		{
			name:  "working is not stalled",
			agent: lead("lead-a", "working", nil),
		},
		{
			name:  "blocked counts as idle",
			agent: lead("lead-a", "blocked", nil),
			want:  []Finding{{Kind: Stalled, Lead: "lead-a", PaneID: "w1:p1", Status: "blocked"}},
		},
		{
			name:  "unknown status is not stalled",
			agent: lead("lead-a", "unknown", nil),
		},
		{
			name:  "a token other than due does not stop a stall",
			agent: lead("lead-a", "idle", map[string]string{"example-waiting": "1"}),
			want:  []Finding{{Kind: Stalled, Lead: "lead-a", PaneID: "w1:p1", Status: "idle"}},
		},
		{
			name:  "idle with future due",
			agent: lead("lead-a", "idle", map[string]string{"due": "2030-01-01T09:00:01Z"}),
		},
		{
			name:  "due passed",
			agent: lead("lead-a", "working", map[string]string{"due": "2030-01-01T08:59:59Z"}),
			want:  []Finding{{Kind: DuePassed, Lead: "lead-a", PaneID: "w1:p1", Status: "working", Due: "2030-01-01T08:59:59Z"}},
		},
		{
			name:  "due equal to now has passed",
			agent: lead("lead-a", "idle", map[string]string{"due": "2030-01-01T09:00:00Z"}),
			want:  []Finding{{Kind: DuePassed, Lead: "lead-a", PaneID: "w1:p1", Status: "idle", Due: "2030-01-01T09:00:00Z"}},
		},
		{
			name:  "invalid due",
			agent: lead("lead-a", "idle", map[string]string{"due": "tomorrow"}),
			want:  []Finding{{Kind: InvalidDue, Lead: "lead-a", PaneID: "w1:p1", Status: "idle", Due: "tomorrow"}},
		},
		{
			name:  "blocked with future due is blocked",
			agent: lead("lead-a", "blocked", map[string]string{"due": "2030-01-01T09:00:01Z"}),
			want:  []Finding{{Kind: Blocked, Lead: "lead-a", PaneID: "w1:p1", Status: "blocked"}},
		},
		{
			name:  "blocked past due is due_passed",
			agent: lead("lead-a", "blocked", map[string]string{"due": "2030-01-01T08:59:59Z"}),
			want:  []Finding{{Kind: DuePassed, Lead: "lead-a", PaneID: "w1:p1", Status: "blocked", Due: "2030-01-01T08:59:59Z"}},
		},
		{
			name:  "blocked with invalid due is invalid_due",
			agent: lead("lead-a", "blocked", map[string]string{"due": "tomorrow"}),
			want:  []Finding{{Kind: InvalidDue, Lead: "lead-a", PaneID: "w1:p1", Status: "blocked", Due: "tomorrow"}},
		},
		{
			name:  "blocked agent with no name is blocked under its pane; the Lead is missing",
			agent: herdr.Agent{PaneID: "w1:p9", Status: "blocked"},
			want: []Finding{
				{Kind: Stalled, Lead: "lead-a", Status: StatusMissing},
				{Kind: Blocked, Lead: "pane:w1:p9", PaneID: "w1:p9", Status: "blocked"},
			},
		},
		{
			name:  "agent that is not a Lead gives no finding; the Lead is missing",
			agent: lead("worker-a", "idle", nil),
			want:  []Finding{{Kind: Stalled, Lead: "lead-a", Status: StatusMissing}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(rules("lead-a"), []herdr.Agent{tc.agent}, now)
			want := tc.want
			if want == nil {
				want = []Finding{}
			}
			if !reflect.DeepEqual(got.Findings, want) {
				t.Fatalf("findings = %+v, want %+v", got.Findings, want)
			}
		})
	}
}

// A configured Lead that no live agent has the name of is stalled, with
// status missing, and the panes of agents with no name are listed.
func TestEvaluateCountsAMissingLeadAsStalled(t *testing.T) {
	agents := []herdr.Agent{lead("lead-a", "working", nil), {Status: "idle", PaneID: "w1:p9"}, {Status: "working", PaneID: "w2:p3"}}
	got := Evaluate(rules("lead-a", "lead-b", "lead-b"), agents, now)
	want := []Finding{{Kind: Stalled, Lead: "lead-b", Status: StatusMissing}}
	if !reflect.DeepEqual(got.Findings, want) {
		t.Fatalf("findings = %+v, want %+v", got.Findings, want)
	}
	if !reflect.DeepEqual(got.MissingLeads, []string{"lead-b"}) {
		t.Fatalf("missing = %v, want [lead-b]", got.MissingLeads)
	}
	if !reflect.DeepEqual(got.UnnamedPanes, []string{"w1:p9", "w2:p3"}) {
		t.Fatalf("unnamed panes = %v, want [w1:p9 w2:p3]", got.UnnamedPanes)
	}
}

func TestEvaluateUsesConfiguredDueToken(t *testing.T) {
	cfg := rules("lead-a")
	cfg.DueToken = "next-due"
	agent := lead("lead-a", "idle", map[string]string{"next-due": "2029-01-01T00:00:00Z", "due": "2031-01-01T00:00:00Z"})
	got := Evaluate(cfg, []herdr.Agent{agent}, now)
	if len(got.Findings) != 1 || got.Findings[0].Kind != DuePassed {
		t.Fatalf("findings = %+v, want one due_passed from next-due", got.Findings)
	}
}

// A Lead listed twice by herdr is unknown in either order, as herdr.RolesOf
// defines it, so patrol reports nothing regardless of order.
func TestEvaluateDuplicateLeadIsUnknownInEitherOrder(t *testing.T) {
	idle := lead("lead-a", "idle", nil)
	working := herdr.Agent{Name: "lead-a", PaneID: "w1:p2", TabID: "w1:t1", Status: "working"}
	for name, agents := range map[string][]herdr.Agent{
		"idle then working": {idle, working},
		"working then idle": {working, idle},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Evaluate(rules("lead-a"), agents, now); len(got.Findings) != 0 {
				t.Fatalf("findings = %+v, want none", got.Findings)
			}
		})
	}
}

func TestParseDue(t *testing.T) {
	valid := []string{"2030-01-01T09:00:00Z", "2030-12-31T23:59:59Z", "2032-02-29T00:00:00Z"}
	for _, s := range valid {
		if _, ok := ParseDue(s); !ok {
			t.Errorf("ParseDue(%q) rejected a valid value", s)
		}
	}
	invalid := []string{
		"", "2030-01-01", "2030-01-01T09:00:00", "2030-01-01T09:00:00+00:00",
		"2030-01-01T09:00:00.5Z", "2030-01-01t09:00:00z", "2030-01-01 09:00:00Z",
		"2030-01-01T24:00:00Z", "2030-01-01T23:59:60Z", "2030-02-30T00:00:00Z", " 2030-01-01T09:00:00Z",
	}
	for _, s := range invalid {
		if _, ok := ParseDue(s); ok {
			t.Errorf("ParseDue(%q) accepted an invalid value", s)
		}
	}
}

func TestFindingKey(t *testing.T) {
	cases := map[string]Finding{
		"local/lead-a/stalled":                         {Kind: Stalled, Lead: "lead-a"},
		"local/lead-a/due_passed/2030-01-01T09:00:00Z": {Kind: DuePassed, Lead: "lead-a", Due: "2030-01-01T09:00:00Z"},
		"local/lead-a/invalid_due/soon":                {Kind: InvalidDue, Lead: "lead-a", Due: "soon"},
		"local/worker-a/blocked":                       {Kind: Blocked, Lead: "worker-a", PaneID: "w1:p2", Status: "blocked"},
		"local/pane:w1:p4/blocked":                     {Kind: Blocked, Lead: "pane:w1:p4", PaneID: "w1:p4", Status: "blocked"},
	}
	for want, f := range cases {
		if got := f.Key(); got != want {
			t.Errorf("Key() = %q, want %q", got, want)
		}
	}
}
