package cli

import (
	"fmt"
	"slices"
	"strings"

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

// activeRoleSessionRefs joins live pane sessions to active local roles by pane
// ID or, for roles without a recorded pane, by the live Herdr role name. It
// includes recorded sessions for every active role.
func activeRoleSessionRefs(roles []store.RoleRecord, turns map[string]store.RoleTurn, agents []herdr.Agent, localMachine string) []roleSessionRef {
	rolesByPane := make(map[string][]string)
	rolesByName := make(map[string]string)
	refs := make([]roleSessionRef, 0, len(roles)*2)
	for _, role := range roles {
		if role.State != store.RoleActive {
			continue
		}
		if turn := turns[role.Role]; turn.Session != "" {
			refs = append(refs, roleSessionRef{Role: role.Role, PaneID: role.PaneID, Session: turn.Session, Source: "recorded role_turns session"})
		}
		if !roleIsLocalToMachine(role, localMachine) {
			continue
		}
		if role.PaneID == "" {
			rolesByName[role.Role] = role.Role
			continue
		}
		rolesByPane[role.PaneID] = append(rolesByPane[role.PaneID], role.Role)
	}
	for _, agent := range agents {
		if agent.PaneID == "" || agent.AgentSession == nil || agent.AgentSession.Value == "" {
			continue
		}
		roleNames := rolesByPane[agent.PaneID]
		if len(roleNames) == 0 {
			if role, ok := rolesByName[agent.Name]; ok {
				roleNames = []string{role}
			}
		}
		for _, role := range roleNames {
			refs = append(refs, roleSessionRef{Role: role, PaneID: agent.PaneID, Session: agent.AgentSession.Value, Source: "live pane"})
		}
	}
	return refs
}

func roleIsLocalToMachine(role store.RoleRecord, localMachine string) bool {
	return role.Machine == "" || role.Machine == "local" || localMachine == "" || role.Machine == localMachine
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
			if a.Role != b.Role {
				return strings.Compare(a.Role, b.Role)
			}
			if a.Source != b.Source {
				return strings.Compare(a.Source, b.Source)
			}
			return strings.Compare(a.PaneID, b.PaneID)
		})
		out = append(out, roleSessionCollision{Session: session, Refs: sessionRefs})
	}
	slices.SortFunc(out, func(a, b roleSessionCollision) int { return strings.Compare(a.Session, b.Session) })
	return out
}
