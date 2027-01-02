package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

var errUnresolvedCaller = errors.New("caller pane has no active role")
var errCallerSessionCollision = errors.New("caller agent session collides with another active role")
var errActorPaneListUnavailable = errors.New("actor pane list unavailable")

// resolveCallerByPane uses the active role for this pane, except for exact Meta bootstrap.
func resolveCallerByPane(ctx context.Context, env Env, d deployment) (store.RoleRecord, error) {
	role, _, err := resolveCallerByPaneAndAgents(ctx, env, d)
	return role, err
}

func resolveCallerByPaneAndAgents(ctx context.Context, env Env, d deployment) (store.RoleRecord, []herdr.Agent, error) {
	resolved, agents, _, err := resolveCallerActorByPaneAndAgents(ctx, env, d)
	if err != nil {
		return store.RoleRecord{}, agents, err
	}
	role, err := callerRecord(resolved)
	return role, agents, err
}

func resolveCallerActorByPane(ctx context.Context, env Env, d deployment) (actor.Actor, error) {
	resolved, _, _, err := resolveCallerActorByPaneAndAgents(ctx, env, d)
	return resolved, err
}

func resolveCallerActorByPaneAndAgents(ctx context.Context, env Env, d deployment) (actor.Actor, []herdr.Agent, []herdr.Pane, error) {
	paneID := env.Getenv("HERDR_PANE_ID")
	if paneID == "" {
		return actor.Actor{Kind: actor.KindExternalCLI}, nil, nil, nil
	}
	agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx)
	if err != nil {
		return actor.Actor{}, nil, nil, err
	}
	resolved, err := resolveActorForPane(ctx, d, paneID, agents, nil)
	if err != nil || resolved.Kind != actor.KindUntracked {
		return resolved, agents, nil, err
	}
	var live *herdr.Agent
	for i := range agents {
		if agents[i].PaneID == paneID {
			live = &agents[i]
			break
		}
	}
	if !actorPaneListNeeded(live) {
		return resolved, agents, nil, nil
	}
	panes, err := (herdr.Client{Runner: env.Runner}).PaneList(ctx, "")
	if err != nil {
		return actor.Actor{}, agents, nil, err
	}
	resolved, err = resolveActorForPane(ctx, d, paneID, agents, panes)
	return resolved, agents, panes, err
}

func resolveActorForPane(ctx context.Context, d deployment, paneID string, agents []herdr.Agent, panes []herdr.Pane) (actor.Actor, error) {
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
	var resolved actor.Actor
	var roles []store.RoleRecord
	var turns map[string]store.RoleTurn
	var resolveErr error
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		resolved, roles, turns, resolveErr = resolveActorInSnapshot(s, actor.ResolveInput{
			PaneID: paneID, HookSessionID: session, LocalMachine: d.local.MachineID, Agents: agents, Panes: panes,
		})
		return nil
	}); err != nil {
		return actor.Actor{}, err
	}
	if errors.Is(resolveErr, actor.ErrSessionCollision) {
		role := activeRoleRecordOnPane(roles, paneID, d.local.MachineID)
		if role.Role == "" && metaBootstrap {
			role = store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, State: store.RoleActive, PaneID: paneID}
		}
		if role.Role != "" {
			if collisionErr := rejectCallerSessionCollision(role, paneID, session, roles, turns, agents, d.local.MachineID); collisionErr != nil {
				return actor.Actor{}, collisionErr
			}
		}
		return actor.Actor{}, fmt.Errorf("%w: caller pane %q shares its agent_session with another active role", errCallerSessionCollision, paneID)
	}
	if resolveErr != nil {
		return actor.Actor{}, resolveErr
	}
	return resolved, nil
}

func callerRecord(resolved actor.Actor) (store.RoleRecord, error) {
	if resolved.Record != nil {
		return *resolved.Record, nil
	}
	if resolved.Kind == actor.KindMeta {
		return store.RoleRecord{Role: resolved.Role, Tier: store.TierMeta, State: store.RoleActive, PaneID: resolved.PaneID}, nil
	}
	return store.RoleRecord{}, errUnresolvedCaller
}

func resolveActorInSnapshot(s *store.Snapshot, in actor.ResolveInput) (actor.Actor, []store.RoleRecord, map[string]store.RoleTurn, error) {
	roles, err := s.Roles()
	if err != nil {
		return actor.Actor{}, nil, nil, err
	}
	if in.PaneID != strings.TrimSpace(in.PaneID) {
		return actor.Actor{Kind: actor.KindExternalCLI, SessionID: in.HookSessionID}, roles, nil, nil
	}
	for i := range in.Agents {
		live := &in.Agents[i]
		if live.PaneID != strings.TrimSpace(in.PaneID) {
			continue
		}
		if live.AgentSession == nil || strings.TrimSpace(live.AgentSession.Value) == "" {
			in.HookSessionID = ""
		}
		break
	}
	if activeRoleRecordOnPane(roles, in.PaneID, in.LocalMachine).Role != "" && !hasLiveAgentOnPane(in.Agents, in.PaneID) {
		in.HookSessionID = ""
	}
	session := strings.TrimSpace(in.HookSessionID)
	if session == "" {
		for i := range in.Agents {
			live := &in.Agents[i]
			if live.PaneID == in.PaneID && live.AgentSession != nil {
				session = live.AgentSession.Value
				break
			}
		}
	}
	turns := make(map[string]store.RoleTurn)
	if session != "" {
		for _, record := range roles {
			if record.State != store.RoleActive {
				continue
			}
			if turns[record.Role], err = s.Turn(record.Role); err != nil {
				return actor.Actor{}, nil, nil, err
			}
		}
	}
	in.Roles, in.Turns = roles, turns
	resolved, err := actor.Resolve(in)
	return resolved, roles, turns, err
}

// actorPaneListCache loads panes only when a live agent might be an untracked
// consultation pane. One cache can be shared across a sweep pass and its
// transactional rechecks.
type actorPaneListCache struct {
	client herdr.Client
	loaded bool
	panes  []herdr.Pane
	err    error
}

func newActorPaneListCache(env Env) *actorPaneListCache {
	return &actorPaneListCache{client: herdr.Client{Runner: env.Runner}}
}

func (c *actorPaneListCache) resolve(ctx context.Context, s *store.Snapshot, in actor.ResolveInput, live herdr.Agent) (actor.Actor, error) {
	resolved, _, _, err := resolveActorInSnapshot(s, in)
	if err != nil || resolved.Kind != actor.KindUntracked || !actorPaneListNeeded(&live) {
		return resolved, err
	}
	if !c.loaded {
		c.loaded = true
		c.panes, c.err = c.client.PaneList(ctx, "")
	}
	if c.err != nil {
		return actor.Actor{}, actorPaneListError{err: c.err}
	}
	in.Panes = c.panes
	resolved, _, _, err = resolveActorInSnapshot(s, in)
	return resolved, err
}

func actorPaneListNeeded(live *herdr.Agent) bool {
	if live == nil {
		return true
	}
	if live.Tokens[actor.ConsultToken] == "1" {
		return false
	}
	return strings.TrimSpace(live.Name) == "" || live.Name == actor.ConsultRoleName(live.PaneID)
}

type actorPaneListError struct{ err error }

func (e actorPaneListError) Error() string        { return e.err.Error() }
func (e actorPaneListError) Unwrap() error        { return e.err }
func (e actorPaneListError) Is(target error) bool { return target == errActorPaneListUnavailable }

func hasLiveAgentOnPane(agents []herdr.Agent, paneID string) bool {
	for _, agent := range agents {
		if agent.PaneID == paneID {
			return true
		}
	}
	return false
}

func actorIsSubagent(resolved actor.Actor) bool {
	return resolved.Kind == actor.KindSubagent && actor.CapabilitiesOf(resolved.Kind).MailHook == actor.MailHookNoop
}

func activeRoleRecordOnPane(roles []store.RoleRecord, paneID, localMachine string) store.RoleRecord {
	for _, role := range roles {
		if role.State == store.RoleActive && role.PaneID == paneID &&
			(localMachine == "" || role.Machine == "" || role.Machine == "local" || role.Machine == localMachine) {
			return role
		}
	}
	return store.RoleRecord{}
}

func resolveStaleCallerBySession(ctx context.Context, d deployment, stalePane, session string, agents []herdr.Agent) (store.RoleRecord, error) {
	if stalePane == "" {
		return store.RoleRecord{}, errUnresolvedCaller
	}
	var resolved actor.Actor
	var resolveErr error
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		resolved, _, _, resolveErr = resolveActorInSnapshot(s, actor.ResolveInput{
			PaneID: stalePane, HookSessionID: session, LocalMachine: d.local.MachineID, Agents: agents,
		})
		return nil
	})
	if err != nil {
		return store.RoleRecord{}, err
	}
	if errors.Is(resolveErr, actor.ErrSessionCollision) {
		return store.RoleRecord{}, errCallerSessionCollision
	}
	if resolveErr != nil {
		return store.RoleRecord{}, resolveErr
	}
	if !resolved.StalePane || resolved.Role == "" || (resolved.Record == nil && resolved.Kind != actor.KindMeta) {
		return store.RoleRecord{}, errUnresolvedCaller
	}
	if resolved.Record != nil {
		return *resolved.Record, nil
	}
	return store.RoleRecord{Role: resolved.Role, Tier: store.TierMeta, State: store.RoleActive, PaneID: resolved.PaneID}, nil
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
