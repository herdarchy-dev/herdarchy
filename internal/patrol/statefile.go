package patrol

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// File names in the state directory.
const (
	// StateFileName is the patrol state file.
	StateFileName = "patrol.json"
	// LockFileName is locked while a pass reads and replaces the state file.
	LockFileName = "patrol.lock"
)

// StateFile is the patrol state file: a single JSON document in the state
// directory that keeps patrol's state between passes.
//
// Update holds an exclusive flock on LockFileName for its whole run, so
// passes never interleave, and replaces the state file by atomic rename,
// so a crash leaves either the old or the new file.
type StateFile struct {
	Dir string
}

type stateDoc struct {
	Episodes []Episode `json:"episodes"`
}

// Path returns the path of the state file.
func (s StateFile) Path() string {
	return filepath.Join(s.Dir, StateFileName)
}

// lockPoll is how often Update retries a lock held by another pass.
const lockPoll = 50 * time.Millisecond

// Update implements Store. A state file that cannot be parsed is an error
// and is left as it is. While another pass holds the lock, Update waits until
// it is released or ctx is done.
func (s StateFile) Update(ctx context.Context, fn func(open map[string]Episode) error) error {
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(s.Dir, LockFileName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	// Closing the lock file releases the lock.
	defer lock.Close()
	if err := lockExclusive(ctx, lock); err != nil {
		return fmt.Errorf("lock %s: %w", lock.Name(), err)
	}
	open, err := s.Read()
	if err != nil {
		return err
	}
	if err := fn(open); err != nil {
		return err
	}
	return s.write(open)
}

// lockExclusive takes an exclusive flock on f without blocking in the
// system call, so that a done ctx (an interrupt, for example) ends the wait.
func lockExclusive(ctx context.Context, f *os.File) error {
	ticker := time.NewTicker(lockPoll)
	defer ticker.Stop()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for another pass: %w", ctx.Err())
		case <-ticker.C:
		}
	}
}

// Read returns the stored episodes without taking the lock and without
// creating or writing anything. A missing state file reads as no episodes.
// Because Update replaces the file by atomic rename, Read sees either the
// state before an update or the state after it, never a mix. A state file
// that cannot be parsed is an error.
func (s StateFile) Read() (map[string]Episode, error) {
	path := s.Path()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]Episode{}, nil
	}
	if err != nil {
		return nil, err
	}
	invalid := func(err error) error {
		return fmt.Errorf("%s is not a valid patrol state file; fix or remove it: %w", path, err)
	}
	// A pointer tells a missing or null episodes list from an empty one.
	var doc struct {
		Episodes *[]Episode `json:"episodes"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, invalid(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, invalid(errors.New("data after the JSON document"))
	}
	if doc.Episodes == nil {
		return nil, invalid(errors.New(`no "episodes" list`))
	}
	open := make(map[string]Episode, len(*doc.Episodes))
	for i, ep := range *doc.Episodes {
		if err := ep.check(); err != nil {
			return nil, invalid(fmt.Errorf("episode %d: %w", i+1, err))
		}
		if _, dup := open[ep.Key]; dup {
			return nil, invalid(fmt.Errorf("episode %q appears twice", ep.Key))
		}
		open[ep.Key] = ep
	}
	return open, nil
}

// check reports a stored episode that a pass could not have written.
func (ep Episode) check() error {
	if ep.Key == "" {
		return errors.New("no key")
	}
	switch ep.Kind {
	case Stalled:
		if ep.Due != "" {
			return fmt.Errorf("kind %s with a due value", ep.Kind)
		}
	case DuePassed, InvalidDue:
		if ep.Due == "" {
			return fmt.Errorf("kind %s without a due value", ep.Kind)
		}
	default:
		return fmt.Errorf("unknown kind %q", ep.Kind)
	}
	if ep.Lead == "" {
		return errors.New("no lead")
	}
	// A stalled episode is either a stall seen on the Lead or the Lead missing.
	f := Finding{Kind: ep.Kind, Lead: ep.Lead, Due: ep.Due}
	missing := f
	missing.Status = StatusMissing
	if ep.Key != f.Key() && (ep.Kind != Stalled || ep.Key != missing.Key()) {
		return fmt.Errorf("key %q does not match its kind, lead and due (%q)", ep.Key, f.Key())
	}
	// The times are not compared: they are what the clock said, and a clock
	// set back makes last_checked earlier than first_seen.
	if ep.FirstSeen.IsZero() || ep.LastChecked.IsZero() {
		return errors.New("first_seen and last_checked must be set")
	}
	if ep.Passes < 1 {
		return errors.New("passes must be at least 1")
	}
	return nil
}

func (s StateFile) write(open map[string]Episode) (err error) {
	doc := stateDoc{Episodes: make([]Episode, 0, len(open))}
	for _, ep := range open {
		doc.Episodes = append(doc.Episodes, ep)
	}
	sort.Slice(doc.Episodes, func(i, j int) bool { return doc.Episodes[i].Key < doc.Episodes[j].Key })
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.Dir, "."+StateFileName+".*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(append(data, '\n')); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), s.Path())
}
