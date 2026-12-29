package cli

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type roleSessionRef struct {
	Role    string
	PaneID  string
	Session string
	Source  string
}

type roleSessionCollision struct {
	Session string
	Refs    []roleSessionRef
}

func describeRoleSessionRef(ref roleSessionRef) string {
	if ref.PaneID == "" {
		return fmt.Sprintf("role %q's %s", ref.Role, ref.Source)
	}
	return fmt.Sprintf("role %q's %s on pane %q", ref.Role, ref.Source, ref.PaneID)
}

// activeRoleSessionRefs matches live sessions by pane ID or by name when the
// role has no pane, and includes recorded sessions for active roles.
func activeRoleSessionRefs(roles []store.RoleRecord, turns map[string]store.RoleTurn, agents []herdr.Agent, localMachine string) []roleSessionRef {
	rolesByPane := make(map[string][]string)
	rolesByName := make(map[string]bool)
	refs := make([]roleSessionRef, 0, len(roles)*2)
	for _, role := range roles {
		if role.State != store.RoleActive {
			continue
		}
		if turn := turns[role.Role]; turn.Session != "" {
			refs = append(refs, roleSessionRef{Role: role.Role, PaneID: role.PaneID, Session: turn.Session, Source: "recorded role_turns session"})
		}
		if role.Machine != "" && role.Machine != "local" && localMachine != "" && role.Machine != localMachine {
			continue
		}
		if role.PaneID == "" {
			rolesByName[role.Role] = true
			continue
		}
		rolesByPane[role.PaneID] = append(rolesByPane[role.PaneID], role.Role)
	}
	for _, agent := range agents {
		if agent.PaneID == "" || agent.AgentSession == nil || agent.AgentSession.Value == "" {
			continue
		}
		roleNames := rolesByPane[agent.PaneID]
		if len(roleNames) == 0 && rolesByName[agent.Name] {
			roleNames = []string{agent.Name}
		}
		// Meta can identify a bootstrap session before its role row exists.
		if agent.Name == store.Meta {
			if !slices.Contains(roleNames, store.Meta) {
				roleNames = append(roleNames, store.Meta)
			}
		}
		for _, role := range roleNames {
			refs = append(refs, roleSessionRef{Role: role, PaneID: agent.PaneID, Session: agent.AgentSession.Value, Source: "live pane"})
		}
	}
	return refs
}

func findRoleSessionCollisions(refs []roleSessionRef) []roleSessionCollision {
	bySession := make(map[string][]roleSessionRef)
	for _, ref := range refs {
		if ref.Session == "" || ref.Role == "" {
			continue
		}
		bySession[ref.Session] = append(bySession[ref.Session], ref)
	}

	out := make([]roleSessionCollision, 0)
	for session, sessionRefs := range bySession {
		roles := make(map[string]bool)
		for _, ref := range sessionRefs {
			roles[ref.Role] = true
		}
		if len(roles) < 2 {
			continue
		}
		slices.SortFunc(sessionRefs, func(a, b roleSessionRef) int {
			return cmp.Or(cmp.Compare(a.Role, b.Role), cmp.Compare(a.Source, b.Source), cmp.Compare(a.PaneID, b.PaneID))
		})
		out = append(out, roleSessionCollision{Session: session, Refs: sessionRefs})
	}
	slices.SortFunc(out, func(a, b roleSessionCollision) int { return cmp.Compare(a.Session, b.Session) })
	return out
}
