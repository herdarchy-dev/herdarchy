// Package notify delivers patrol notifications through external commands.
package notify

import (
	"context"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
)

// Sender is the name a Queue notifier gives as the message author.
const Sender = "herdarchy"

// Herdr shows each notification with `herdr notification show`.
type Herdr struct {
	Runner command.Runner
	Title  string
}

// Notify runs `herdr notification show <title> --body <text>`.
func (h Herdr) Notify(ctx context.Context, n patrol.Notification) error {
	_, err := h.Runner.Run(ctx, "herdr", "notification", "show", h.Title, "--body", n.Text)
	return err
}

// Queue hands each notification to a message queue command.
type Queue struct {
	Runner  command.Runner
	Command string
}

// Notify runs `<command> add --kind <kind> --from herdarchy -- <text>`.
func (q Queue) Notify(ctx context.Context, n patrol.Notification) error {
	_, err := q.Runner.Run(ctx, q.Command, "add", "--kind", string(n.Kind), "--from", Sender, "--", n.Text)
	return err
}
