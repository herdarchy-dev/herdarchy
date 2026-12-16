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
		WaitingTokens: []string{"example-waiting"},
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
			name:  "blocked is not stalled",
			agent: lead("lead-a", "blocked", nil),
		},
		{
			name:  "unknown status is not stalled",
			agent: lead("lead-a", "unknown", nil),
		},
		{
			name:  "waiting token set",
			agent: lead("lead-a", "idle", map[string]string{"example-waiting": "2"}),
		},
		{
			name:  "waiting token zero still stalls",
			agent: lead("lead-a", "idle", map[string]string{"example-waiting": "0"}),
			want:  []Finding{{Kind: Stalled, Lead: "lead-a", PaneID: "w1:p1", Status: "idle"}},
		},
		{
			name:  "unconfigured token does not count as waiting",
			agent: lead("lead-a", "idle", map[string]string{"other": "1"}),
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
			name:  "due passed while waiting is still reported",
			agent: lead("lead-a", "idle", map[string]string{"due": "2029-12-31T00:00:00Z", "example-waiting": "1"}),
			want:  []Finding{{Kind: DuePassed, Lead: "lead-a", PaneID: "w1:p1", Status: "idle", Due: "2029-12-31T00:00:00Z"}},
		},
		{
			name:  "invalid due",
			agent: lead("lead-a", "idle", map[string]string{"due": "tomorrow"}),
			want:  []Finding{{Kind: InvalidDue, Lead: "lead-a", PaneID: "w1:p1", Status: "idle", Due: "tomorrow"}},
		},
		{
			name:  "agent that is not a Lead",
			agent: lead("worker-a", "idle", nil),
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

func TestEvaluateReportsMissingLeadsWithoutFindings(t *testing.T) {
	agents := []herdr.Agent{lead("lead-a", "working", nil), {Status: "idle", PaneID: "w1:p9"}}
	got := Evaluate(rules("lead-a", "lead-b", "lead-b"), agents, now)
	if len(got.Findings) != 0 {
		t.Fatalf("findings = %+v, want none", got.Findings)
	}
	if !reflect.DeepEqual(got.MissingLeads, []string{"lead-b"}) {
		t.Fatalf("missing = %v, want [lead-b]", got.MissingLeads)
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
	}
	for want, f := range cases {
		if got := f.Key(); got != want {
			t.Errorf("Key() = %q, want %q", got, want)
		}
	}
}
