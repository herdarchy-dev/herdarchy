package patrol

import (
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

func TestPlanPreviewsWithoutChangingEpisodes(t *testing.T) {
	earlier := now.Add(-5 * time.Minute)
	open := map[string]Episode{
		"local/lead-a/stalled": {Key: "local/lead-a/stalled", Kind: Stalled, Lead: "lead-a", FirstSeen: earlier, LastChecked: earlier, Passes: 1},
		"local/lead-b/stalled": {Key: "local/lead-b/stalled", Kind: Stalled, Lead: "lead-b", FirstSeen: earlier, LastChecked: earlier, Passes: 3, NotifiedAt: earlier},
		"local/lead-c/stalled": {Key: "local/lead-c/stalled", Kind: Stalled, Lead: "lead-c", FirstSeen: earlier, LastChecked: earlier, Passes: 1},
	}
	before := maps.Clone(open)
	agents := []herdr.Agent{
		lead("lead-a", "idle", nil),
		lead("lead-b", "idle", nil),
		lead("lead-c", "working", nil),
		lead("lead-d", "idle", nil),
	}

	rep := Plan(rules("lead-a", "lead-b", "lead-c", "lead-d"), open, agents, now)

	got := map[string]string{}
	for _, er := range rep.Episodes {
		got[er.Lead] = er.Outcome
	}
	want := map[string]string{"lead-a": WouldNotify, "lead-b": NotifiedBefore, "lead-d": Pending}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("outcomes = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(rep.Closed, []string{"local/lead-c/stalled"}) {
		t.Fatalf("closed = %v, want lead-c's episode", rep.Closed)
	}
	if a := rep.Episodes[0]; a.Passes != 2 || !a.FirstSeen.Equal(earlier) || !a.LastChecked.Equal(now) || !a.NotifiedAt.IsZero() {
		t.Fatalf("lead-a episode = %+v, want the stored episode advanced by one pass and not notified", a)
	}
	if !reflect.DeepEqual(open, before) {
		t.Fatalf("Plan changed the open episodes:\n got %+v\nwant %+v", open, before)
	}
}
