package notify

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
)

var note = patrol.Notification{Kind: patrol.Stalled, Text: "lead-a is stalled. First seen 2030-01-01T09:00:00Z."}

func TestHerdrNotify(t *testing.T) {
	fake := &commandtest.Fake{}
	if err := (Herdr{Runner: fake, Title: "herdarchy"}).Notify(context.Background(), note); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	want := []string{"notification", "show", "herdarchy", "--body", note.Text}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Name != "herdr" || !slices.Equal(calls[0].Args, want) {
		t.Fatalf("calls = %+v, want herdr %v", calls, want)
	}
}

func TestQueueNotify(t *testing.T) {
	fake := &commandtest.Fake{}
	if err := (Queue{Runner: fake, Command: "/usr/local/bin/example-queue"}).Notify(context.Background(), note); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	want := []string{"add", "--kind", "stalled", "--from", "herdarchy", "--", note.Text}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Name != "/usr/local/bin/example-queue" || !slices.Equal(calls[0].Args, want) {
		t.Fatalf("calls = %+v, want the queue command with %v", calls, want)
	}
}

func TestNotifyReturnsCommandError(t *testing.T) {
	fail := &commandtest.Fake{Handle: func(string, []string) ([]byte, error) { return nil, errors.New("exit status 2") }}
	if err := (Herdr{Runner: fail, Title: "t"}).Notify(context.Background(), note); err == nil {
		t.Fatal("Herdr.Notify succeeded, want the command error")
	}
	if err := (Queue{Runner: fail, Command: "q"}).Notify(context.Background(), note); err == nil {
		t.Fatal("Queue.Notify succeeded, want the command error")
	}
}
