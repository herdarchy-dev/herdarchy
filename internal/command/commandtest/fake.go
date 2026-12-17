// Package commandtest provides a fake command.Runner for tests.
package commandtest

import (
	"context"
	"slices"
	"sync"
)

// Call is one recorded Run call.
type Call struct {
	Name string
	Args []string
}

// Fake records every call and answers through Handle.
type Fake struct {
	// Handle returns the output of a call. A nil Handle returns no output and no error.
	Handle func(name string, args []string) ([]byte, error)

	mu    sync.Mutex
	calls []Call
}

// Run records the call and returns what Handle returns.
func (f *Fake) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, Call{Name: name, Args: slices.Clone(args)})
	f.mu.Unlock()
	if f.Handle == nil {
		return nil, nil
	}
	return f.Handle(name, args)
}

// Calls returns a copy of the recorded calls.
func (f *Fake) Calls() []Call {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.calls)
}
