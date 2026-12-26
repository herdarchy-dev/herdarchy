package cli

import (
	"context"
	"errors"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

var errUnresolvedCaller = errors.New("caller pane has no active role")

// resolveCallerByPane uses the active role for this pane, except for exact Meta bootstrap.
func resolveCallerByPane(ctx context.Context, env Env, d deployment) (store.RoleRecord, error) {
	paneID := env.Getenv("HERDR_PANE_ID")
	if paneID == "" {
		return store.RoleRecord{}, errUnresolvedCaller
	}
	var role store.RoleRecord
	var found bool
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var err error
		role, found, err = s.RoleByPane(paneID)
		return err
	}); err != nil {
		return store.RoleRecord{}, err
	}
	if found {
		return role, nil
	}
	agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx)
	if err != nil {
		return store.RoleRecord{}, err
	}
	for _, agent := range agents {
		if agent.PaneID == paneID && agent.Name == store.Meta {
			return store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, State: store.RoleActive, PaneID: paneID}, nil
		}
	}
	return store.RoleRecord{}, errUnresolvedCaller
}

func callerIdentityFailure(err error) *failure {
	if errors.Is(err, errUnresolvedCaller) {
		return &failure{code: "mail_no_caller", scope: "caller", exit: ExitRefused,
			message: err.Error(), next: "Run it from a pane with an active role in the local store."}
	}
	if errors.Is(err, herdr.ErrUnavailable) {
		return &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(),
			next: "Retry when 'herdr agent list' answers."}
	}
	return storeFailure(err)
}
