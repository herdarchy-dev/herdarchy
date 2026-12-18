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
	Agent  string            `json:"agent"`
	PaneID string            `json:"pane_id"`
	TabID  string            `json:"tab_id"`
	Status string            `json:"agent_status"`
	Tokens map[string]string `json:"tokens"`
}

// SupportsNudge reports whether agentCLI is a host without asyncRewake that
// Herdarchy wakes with an empty-input-guarded nudge when idle.
// Claude Code uses asyncRewake and is never nudged.
func SupportsNudge(agentCLI string) bool {
	return agentCLI == "codex" || agentCLI == "agy"
}

// State is the lifecycle state of a role in one agent list.
type State string

// The states herdr reports, and Gone for a role it does not list.
const (
	Working State = "working"
	Idle    State = "idle"
	Done    State = "done"
	// Blocked: herdr recognized an approval or question dialog.
	Blocked State = "blocked"
	// Unknown: an agent is there, but herdr cannot tell what it is doing.
	Unknown State = "unknown"
	Gone    State = "gone"
)

// Waiting reports whether the role is waiting for input: idle, done or
// blocked. A working role and an unknown one are not.
func (s State) Waiting() bool { return s == Idle || s == Done || s == Blocked }

// Roles is the state of each named agent in one agent list.
type Roles map[string]State

// RolesOf indexes the named agents of a list by name. A status herdr does
// not document is Unknown, and so is a name listed twice, since the list
// then cannot tell which agent is the role. Either changes that role only.
// Agents without a name are left out.
func RolesOf(agents []Agent) Roles {
	roles := Roles{}
	for _, a := range agents {
		if a.Name == "" {
			continue
		}
		s := State(a.Status)
		switch s {
		case Working, Idle, Done, Blocked, Unknown:
		default:
			s = Unknown
		}
		if _, dup := roles[a.Name]; dup {
			s = Unknown
		}
		roles[a.Name] = s
	}
	return roles
}

// State returns the state of role, or Gone when the list does not have it.
func (r Roles) State(role string) State {
	if s, ok := r[role]; ok {
		return s
	}
	return Gone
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

// PaneRead returns the raw visible text (including ANSI sequences) of paneID.
// Every failure wraps ErrUnavailable.
func (c Client) PaneRead(ctx context.Context, paneID string) (string, error) {
	out, err := c.Runner.Run(ctx, "herdr", "pane", "read", "--source", "visible", "--raw", paneID)
	if err != nil {
		return "", fmt.Errorf("%w: pane read %s: %v", ErrUnavailable, paneID, err)
	}
	return string(out), nil
}

// AgentPrompt submits text to target via `herdr agent prompt`.
// Every failure wraps ErrUnavailable.
func (c Client) AgentPrompt(ctx context.Context, target, text string) error {
	if _, err := c.Runner.Run(ctx, "herdr", "agent", "prompt", target, text); err != nil {
		return fmt.Errorf("%w: agent prompt %s: %v", ErrUnavailable, target, err)
	}
	return nil
}
