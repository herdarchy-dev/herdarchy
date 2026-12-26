package cli

import (
	"context"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// restoreDroppedAgentName restores a blank live name only when the local role
// record and current handoff state identify one safe, unambiguous role owner.
func restoreDroppedAgentName(ctx context.Context, client herdr.Client, d deployment, agents []herdr.Agent, index int, allAgents []herdr.Agent) bool {
	if index < 0 || index >= len(agents) {
		return false
	}
	a := agents[index]
	paneID := a.PaneID
	if strings.TrimSpace(a.Name) != "" || strings.TrimSpace(a.Agent) == "" || paneID == "" {
		return false
	}

	var role string
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		roles, err := s.Roles()
		if err != nil {
			return err
		}
		matches := 0
		for _, r := range roles {
			if r.Machine != d.local.MachineID || r.State != store.RoleActive || r.PaneID != paneID {
				continue
			}
			matches++
			if matches > 1 || store.ValidRole(r.Role) != nil || strings.TrimSpace(r.AgentKind) == "" ||
				!strings.EqualFold(strings.TrimSpace(r.AgentKind), strings.TrimSpace(a.Agent)) {
				role = ""
				return nil
			}
			role = r.Role
		}
		if matches != 1 {
			role = ""
			return nil
		}
		if allAgents == nil {
			allAgents = agents
		}
		for _, other := range allAgents {
			if strings.TrimSpace(other.Name) == role {
				role = ""
				return nil
			}
		}
		handoffs, err := s.Handoffs("", false)
		if err != nil {
			return err
		}
		for _, h := range handoffs {
			if h.Role == role || h.FromPaneID == paneID || h.ToPaneID == paneID {
				role = ""
				return nil
			}
		}
		return nil
	}); err != nil || role == "" {
		return false
	}
	if err := client.AgentRename(ctx, paneID, role); err != nil {
		return false
	}
	agents[index].Name = role
	return true
}
