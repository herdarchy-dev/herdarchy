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
	session := liveAgentSessionForPane(paneID, agents)
	metaBootstrap := false
	for _, agent := range agents {
		if agent.PaneID == paneID && agent.Name == store.Meta {
			metaBootstrap = true
			break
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
	if found {
		if err := rejectCallerSessionCollision(role, paneID, session, roles, turns, agents, d.local.MachineID); err != nil {
			return store.RoleRecord{}, agents, err
		}
		return role, agents, nil
	}
	if metaBootstrap {
		role := store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, State: store.RoleActive, PaneID: paneID}
		if err := rejectCallerSessionCollision(role, paneID, session, roles, turns, agents, d.local.MachineID); err != nil {
			return store.RoleRecord{}, agents, err
		}
		return role, agents, nil
	}
	return store.RoleRecord{}, agents, errUnresolvedCaller
}

func liveAgentSessionForPane(paneID string, agents []herdr.Agent) string {
	for _, agent := range agents {
		if agent.PaneID == paneID && agent.AgentSession != nil && agent.AgentSession.Value != "" {
			return agent.AgentSession.Value
		}
	}
	return ""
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
