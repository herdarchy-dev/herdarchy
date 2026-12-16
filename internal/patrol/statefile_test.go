package patrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newStateFile(t *testing.T) StateFile {
	return StateFile{Dir: filepath.Join(t.TempDir(), "herdarchy")}
}

func TestStateFileMissingStartsEmpty(t *testing.T) {
	s := newStateFile(t)
	err := s.Update(context.Background(), func(open map[string]Episode) error {
		if len(open) != 0 {
			t.Fatalf("open = %v, want empty", open)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
}

func TestStateFileReadCreatesNothing(t *testing.T) {
	s := newStateFile(t)
	open, err := s.Read()
	if err != nil || len(open) != 0 {
		t.Fatalf("Read = %v, %v; want no episodes and no error", open, err)
	}
	if _, err := os.Stat(s.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Read created %s (err %v)", s.Dir, err)
	}

	content := []byte(`{"episodes": [{"key": "local/lead-a/stalled", "kind": "stalled", "lead": "lead-a", "passes": 1}]}`)
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(), content, 0o600); err != nil {
		t.Fatal(err)
	}
	open, err = s.Read()
	if err != nil || open["local/lead-a/stalled"].Passes != 1 {
		t.Fatalf("Read = %v, %v; want the stored episode", open, err)
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != StateFileName {
		t.Fatalf("state directory holds %v after Read, want only %s", entries, StateFileName)
	}
	if got, _ := os.ReadFile(s.Path()); !bytes.Equal(got, content) {
		t.Fatalf("state file = %q after Read, want it unchanged", got)
	}
}

func TestStateFileRoundTrip(t *testing.T) {
	s := newStateFile(t)
	b := Episode{Key: "local/lead-b/stalled", Kind: Stalled, Lead: "lead-b", FirstSeen: now, LastChecked: now, Passes: 2, NotifiedAt: now}
	a := Episode{Key: "local/lead-a/due_passed/2030-01-01T08:00:00Z", Kind: DuePassed, Lead: "lead-a", Due: "2030-01-01T08:00:00Z", FirstSeen: now, LastChecked: now, Passes: 1}
	err := s.Update(context.Background(), func(open map[string]Episode) error {
		open[b.Key] = b
		open[a.Key] = a
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	err = s.Update(context.Background(), func(open map[string]Episode) error {
		if len(open) != 2 || open[a.Key] != a || open[b.Key] != b {
			t.Fatalf("open = %+v, want the two stored episodes", open)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}

	data, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Episodes []map[string]any `json:"episodes"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("state file is not JSON: %v", err)
	}
	if len(doc.Episodes) != 2 || doc.Episodes[0]["key"] != a.Key || doc.Episodes[1]["key"] != b.Key {
		t.Fatalf("episodes = %v, want them sorted by key", doc.Episodes)
	}
	if _, ok := doc.Episodes[0]["notified_at"]; ok {
		t.Fatalf("unnotified episode has notified_at: %v", doc.Episodes[0])
	}

	for path, want := range map[string]os.FileMode{s.Dir: 0o700, s.Path(): 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode().Perm(); got != want {
			t.Errorf("%s mode = %v, want %v", path, got, want)
		}
	}
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() != StateFileName && e.Name() != LockFileName {
			t.Errorf("unexpected file %s left in the state directory", e.Name())
		}
	}
}

func TestStateFileWritesNothingWhenFnFails(t *testing.T) {
	s := newStateFile(t)
	boom := errors.New("boom")
	err := s.Update(context.Background(), func(open map[string]Episode) error {
		open["local/lead-a/stalled"] = Episode{Key: "local/lead-a/stalled"}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("error = %v, want fn's error", err)
	}
	if _, err := os.Stat(s.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state file exists after a failed update (err %v)", err)
	}
}

func TestStateFileRejectsInvalidContent(t *testing.T) {
	cases := map[string]string{
		"not json":      `{"episodes": [`,
		"empty":         ``,
		"unknown field": `{"episodes": [], "cursor": 3}`,
		"trailing data": `{"episodes": []} {}`,
		"no key":        `{"episodes": [{"kind": "stalled"}]}`,
		"duplicate key": `{"episodes": [{"key": "k"}, {"key": "k"}]}`,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			s := newStateFile(t)
			if err := os.MkdirAll(s.Dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(s.Path(), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			called := false
			err := s.Update(context.Background(), func(map[string]Episode) error {
				called = true
				return nil
			})
			if err == nil || !strings.Contains(err.Error(), "not a valid patrol state file") {
				t.Fatalf("error = %v, want an invalid state file error", err)
			}
			if called {
				t.Fatal("fn ran on an invalid state file")
			}
			if got, _ := os.ReadFile(s.Path()); !bytes.Equal(got, []byte(content)) {
				t.Fatalf("state file = %q, want it kept as it was", got)
			}
		})
	}
}

func TestStateFileSerializesUpdates(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "herdarchy")
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each goroutine opens its own lock file, as separate processes would.
			errs <- StateFile{Dir: dir}.Update(context.Background(), func(open map[string]Episode) error {
				ep := open["k"]
				ep.Key = "k"
				ep.Passes++
				open["k"] = ep
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
	}
	open, err := StateFile{Dir: dir}.Read()
	if err != nil {
		t.Fatal(err)
	}
	if got := open["k"].Passes; got != n {
		t.Fatalf("passes = %d, want %d: updates interleaved", got, n)
	}
}
