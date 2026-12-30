package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

var errUnresolvedCaller = errors.New("caller pane has no active role")
var errCallerSessionCollision = errors.New("caller agent session collides with another active role")

// resolveCallerByPane uses the active role for this pane, except for exact Meta bootstrap.
func resolveCallerByPane(ctx context.Context, env Env, d deployment) (store.RoleRecord, error) {
	role, _, err := resolveCallerByPaneAndAgents(ctx, env, d)
	return role, err
}

func resolveCallerByPaneAndAgents(ctx context.Context, env Env, d deployment) (store.RoleRecord, []herdr.Agent, error) {
	paneID := env.Getenv("HERDR_PANE_ID")
	if paneID == "" {
		return store.RoleRecord{}, nil, errUnresolvedCaller
	}
	agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx)
	if err != nil {
		return store.RoleRecord{}, nil, err
	}
	var session string
	metaBootstrap := false
	for _, agent := range agents {
		if agent.PaneID != paneID {
			continue
		}
		if session == "" && agent.AgentSession != nil {
			session = agent.AgentSession.Value
		}
		if agent.Name == store.Meta {
			metaBootstrap = true
		}
	}
	var role store.RoleRecord
	var found bool
	var roles []store.RoleRecord
	turns := make(map[string]store.RoleTurn)
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var err error
		role, found, err = s.RoleByPane(paneID)
		if err != nil || session == "" || (!found && !metaBootstrap) {
			return err
		}
		roles, err = s.Roles()
		if err != nil {
			return err
		}
		for _, record := range roles {
			if record.State != store.RoleActive {
				continue
			}
			turn, err := s.Turn(record.Role)
			if err != nil {
				return err
			}
			turns[record.Role] = turn
		}
		return nil
	}); err != nil {
		return store.RoleRecord{}, agents, err
	}
	if !found {
		if !metaBootstrap {
			return store.RoleRecord{}, agents, errUnresolvedCaller
		}
		role = store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, State: store.RoleActive, PaneID: paneID}
	}
	if err := rejectCallerSessionCollision(role, paneID, session, roles, turns, agents, d.local.MachineID); err != nil {
		return store.RoleRecord{}, agents, err
	}
	return role, agents, nil
}

func resolveStaleCallerBySession(ctx context.Context, d deployment, stalePane, session string, agents []herdr.Agent) (store.RoleRecord, bool, error) {
	if stalePane == "" {
		return store.RoleRecord{}, false, errUnresolvedCaller
	}
	for _, agent := range agents {
		if agent.PaneID == stalePane {
			return store.RoleRecord{}, false, errUnresolvedCaller
		}
	}
	var matches []herdr.Agent
	if session != "" {
		for _, agent := range agents {
			if agent.AgentSession != nil && agent.AgentSession.Value == session {
				matches = append(matches, agent)
			}
		}
	}
	var role store.RoleRecord
	var stale bool
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, found, err := s.RoleByPane(stalePane); err != nil || found {
			return err
		}
		stale = true
		if session == "" || len(matches) != 1 {
			return nil
		}
		var roles []store.RoleRecord
		var err error
		if roles, err = s.Roles(); err != nil {
			return err
		}
		turns := make(map[string]store.RoleTurn)
		for _, record := range roles {
			if record.State != store.RoleActive {
				continue
			}
			if turns[record.Role], err = s.Turn(record.Role); err != nil {
				return err
			}
		}
		a := matches[0]
		var found bool
		if role, found, err = s.RoleByPane(a.PaneID); err != nil {
			return err
		} else if !found {
			if a.Name != store.Meta {
				return nil
			}
			role = store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, State: store.RoleActive, PaneID: a.PaneID}
		}
		return rejectCallerSessionCollision(role, a.PaneID, session, roles, turns, agents, d.local.MachineID)
	})
	if err != nil {
		return store.RoleRecord{}, stale, err
	}
	if !stale {
		return store.RoleRecord{}, false, errUnresolvedCaller
	}
	if session == "" || len(matches) == 0 {
		return store.RoleRecord{}, true, errUnresolvedCaller
	}
	if len(matches) > 1 {
		return store.RoleRecord{}, true, errCallerSessionCollision
	}
	if role.Role == "" {
		return store.RoleRecord{}, true, errUnresolvedCaller
	}
	return role, true, nil
}

func rejectCallerSessionCollision(caller store.RoleRecord, paneID, session string, roles []store.RoleRecord, turns map[string]store.RoleTurn, agents []herdr.Agent, localMachine string) error {
	if session == "" {
		return nil
	}
	for _, ref := range activeRoleSessionRefs(roles, turns, agents, localMachine) {
		if ref.Session == session && ref.Role != caller.Role {
			return fmt.Errorf("%w: caller pane %q shares its agent_session with %s", errCallerSessionCollision, paneID, describeRoleSessionRef(ref))
		}
	}
	return nil
}

func callerIdentityFailure(err error) *failure {
	if errors.Is(err, errUnresolvedCaller) {
		return &failure{code: "mail_no_caller", scope: "caller", exit: ExitRefused,
			message: err.Error(), next: "Run it from a pane with an active role in the local store."}
	}
	if errors.Is(err, errCallerSessionCollision) {
		return &failure{code: "caller_session_collision", scope: "caller", exit: ExitRefused,
			message: err.Error(), next: "Resolve the duplicate session association between active roles before retrying."}
	}
	if errors.Is(err, herdr.ErrUnavailable) {
		return &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(),
			next: "Retry when 'herdr agent list' answers."}
	}
	return storeFailure(err)
}
