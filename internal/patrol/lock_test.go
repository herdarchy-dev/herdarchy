package patrol

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

// lockSpy wraps a Store and records whether a pass is inside Update, that is,
// holding the state lock.
type lockSpy struct {
	inner Store
	held  bool
}

func (s *lockSpy) Update(ctx context.Context, fn func(map[string]Episode) error) error {
	return s.inner.Update(ctx, func(open map[string]Episode) error {
		s.held = true
		defer func() { s.held = false }()
		return fn(open)
	})
}

// lockObserver lists agents and records whether the state lock was held at
// each read.
type lockObserver struct {
	spy        *lockSpy
	agents     []herdr.Agent
	heldAtRead []bool
}

func (o *lockObserver) AgentList(context.Context) ([]herdr.Agent, error) {
	o.heldAtRead = append(o.heldAtRead, o.spy.held)
	return o.agents, nil
}

// A pass must read the clock and herdr while it holds the state lock.
// Otherwise two passes can observe in one order and store in the other, and
// the later writer stores findings from an older observation over newer ones.
func TestPassObservesWhileHoldingStateLock(t *testing.T) {
	spy := &lockSpy{inner: StateFile{Dir: filepath.Join(t.TempDir(), "herdarchy")}}
	obs := &lockObserver{spy: spy, agents: []herdr.Agent{lead("lead-a", "idle", nil)}}
	p := Patrol{Config: rules("lead-a"), Agents: obs, Store: spy, Notifier: &fakeNotifier{}}
	var heldAtClock []bool
	clock := func() time.Time {
		heldAtClock = append(heldAtClock, spy.held)
		return now
	}
	for range 2 {
		if _, err := p.Pass(context.Background(), clock); err != nil {
			t.Fatalf("Pass: %v", err)
		}
	}
	want := []bool{true, true}
	if !reflect.DeepEqual(obs.heldAtRead, want) {
		t.Fatalf("state lock held at each herdr read = %v, want %v", obs.heldAtRead, want)
	}
	if !reflect.DeepEqual(heldAtClock, want) {
		t.Fatalf("state lock held at each clock read = %v, want %v", heldAtClock, want)
	}
}
