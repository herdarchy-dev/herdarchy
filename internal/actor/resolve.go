package actor

import (
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type ResolveInput struct {
	PaneID, HookAgentID, HookSessionID, LocalMachine string
	ReviewMode                                       bool
	Agents                                           []herdr.Agent
	Panes                                            []herdr.Pane
	Roles                                            []store.RoleRecord
	Turns                                            map[string]store.RoleTurn
}

func Resolve(in ResolveInput) (Actor, error) {
	pane, session := strings.TrimSpace(in.PaneID), strings.TrimSpace(in.HookSessionID)
	if in.ReviewMode || strings.TrimSpace(in.HookAgentID) != "" {
		return Actor{Kind: KindSubagent, PaneID: pane, SessionID: session}, nil
	}
	if pane == "" {
		return Actor{Kind: KindExternalCLI, SessionID: session}, nil
	}

	var live *herdr.Agent
	for i := range in.Agents {
		if in.Agents[i].PaneID == pane {
			live = &in.Agents[i]
			break
		}
	}
	if live != nil && live.AgentSession != nil && live.AgentSession.Value != "" && session != "" && session != live.AgentSession.Value {
		return Actor{Kind: KindSubagent, PaneID: pane, SessionID: session}, nil
	}
	stale := false
	if live == nil && !ownsPane(in.Roles, pane, in.LocalMachine) && session != "" {
		var match *herdr.Agent
		for i := range in.Agents {
			a := &in.Agents[i]
			if a.AgentSession != nil && a.AgentSession.Value == session && a.PaneID != "" {
				if match != nil {
					return Actor{}, ErrSessionCollision
				}
				match = a
			}
		}
		if match != nil {
			pane, live, stale = match.PaneID, match, true
		}
	}

	var record *store.RoleRecord
	for i := range in.Roles {
		r := in.Roles[i]
		if r.State == store.RoleActive && r.PaneID == pane && machineMatches(r.Machine, in.LocalMachine) {
			record = &r
			break
		}
	}
	role, tier := "", ""
	if record != nil {
		role, tier = record.Role, record.Tier
	} else if live != nil && live.Name == store.Meta {
		role, tier = store.Meta, store.TierMeta
	}
	if role != "" {
		effective := session
		if live != nil && live.AgentSession != nil && live.AgentSession.Value != "" {
			effective = live.AgentSession.Value
		}
		if collides(role, pane, effective, in.Roles, in.Turns, in.Agents) {
			return Actor{}, ErrSessionCollision
		}
		kind := KindUntracked
		switch tier {
		case store.TierMeta:
			kind = KindMeta
		case store.TierLead:
			kind = KindLead
		case store.TierWorker:
			kind = KindWorker
		}
		return Actor{Kind: kind, Role: role, PaneID: pane, SessionID: effective, Record: record, StalePane: stale}, nil
	}

	name := ConsultRoleName(pane)
	token := false
	for _, p := range in.Panes {
		if p.PaneID == pane && p.Tokens[ConsultToken] == "1" {
			token = true
			break
		}
	}
	if live != nil && live.Tokens[ConsultToken] == "1" {
		token = true
	}
	nameExists := false
	for _, r := range in.Roles {
		if r.Role == name {
			nameExists = true
			break
		}
	}
	if token && !nameExists && (live == nil || strings.TrimSpace(live.Name) == "" || live.Name == name) {
		return Actor{Kind: KindConsult, Role: name, PaneID: pane, SessionID: session, StalePane: stale}, nil
	}
	return Actor{Kind: KindUntracked, PaneID: pane, SessionID: session, StalePane: stale}, nil
}

func machineMatches(roleMachine, localMachine string) bool {
	return localMachine == "" || roleMachine == "" || roleMachine == localMachine
}

func ownsPane(roles []store.RoleRecord, pane, machine string) bool {
	for _, r := range roles {
		if r.State == store.RoleActive && r.PaneID == pane && machineMatches(r.Machine, machine) {
			return true
		}
	}
	return false
}

func collides(role, pane, session string, roles []store.RoleRecord, turns map[string]store.RoleTurn, agents []herdr.Agent) bool {
	if session == "" {
		return false
	}
	for _, other := range roles {
		if other.State != store.RoleActive || other.Role == role {
			continue
		}
		if turns[other.Role].Session == session {
			return true
		}
		for _, a := range agents {
			if a.PaneID == other.PaneID && a.PaneID != "" && a.AgentSession != nil && a.AgentSession.Value == session {
				return true
			}
		}
	}
	for _, a := range agents {
		if a.PaneID != "" && a.PaneID != pane && a.AgentSession != nil && a.AgentSession.Value == session {
			return true
		}
	}
	return false
}
