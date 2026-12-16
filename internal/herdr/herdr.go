// Package herdr reads live agent state from the herdr CLI.
package herdr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

// ErrUnavailable means herdr could not be asked for its state,
// or answered with output that does not match the expected shape.
var ErrUnavailable = errors.New("herdr state unavailable")

// Agent is one entry of `herdr agent list`.
// Name is empty for agents that were started without a name.
type Agent struct {
	Name   string            `json:"name"`
	PaneID string            `json:"pane_id"`
	TabID  string            `json:"tab_id"`
	Status string            `json:"agent_status"`
	Tokens map[string]string `json:"tokens"`
}

// Client calls the herdr binary on PATH through a Runner.
type Client struct {
	Runner command.Runner
}

// AgentList returns the agents of the current herdr server.
// Every failure wraps ErrUnavailable.
func (c Client) AgentList(ctx context.Context) ([]Agent, error) {
	out, err := c.Runner.Run(ctx, "herdr", "agent", "list")
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	var resp struct {
		Result *struct {
			Agents *[]Agent `json:"agents"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("%w: agent list: %v", ErrUnavailable, err)
	}
	if resp.Result == nil || resp.Result.Agents == nil {
		return nil, fmt.Errorf("%w: agent list: no result.agents in the output", ErrUnavailable)
	}
	return *resp.Result.Agents, nil
}
