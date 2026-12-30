package cli

import (
	"context"
	"fmt"
	"strconv"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func enforceWorkerSpawnConcurrency(ctx context.Context, env Env, root string, seed store.Seed, selection resolvedSpawnLaunch, kind string) *failure {
	var refused *failure
	err := store.Read(ctx, root, func(s *store.Snapshot) error {
		active, err := s.ActivePolicyOverrides(env.Now())
		if err != nil {
			return err
		}
		var engineCap, profileCap *int
		profileCap = selection.maxConcurrent
		engineKey := store.OverrideMaxConcurrentPrefix + kind
		profileKey := store.OverrideMaxConcurrentPrefix + "profile:" + selection.profileName
		for _, override := range active {
			if override.Key != engineKey && (selection.profileName == "" || override.Key != profileKey) {
				continue
			}
			limit, err := strconv.Atoi(override.Value)
			if err != nil {
				return &store.Error{Code: store.CodeCorrupt, Err: fmt.Errorf("invalid stored concurrency limit %q", override.Key)}
			}
			if override.Key == engineKey {
				engineCap = &limit
			} else {
				profileCap = &limit
			}
		}
		if engineCap != nil {
			count, err := s.ActiveLocalWorkerCountByKind(kind)
			if err != nil {
				return err
			}
			if count >= *engineCap {
				refused = concurrencyRefusal(engineKey, *engineCap, count)
				return nil
			}
		}
		if profileCap != nil {
			count, err := s.ActiveLocalRoleCountBySpawnProfile(selection.profileName)
			if err != nil {
				return err
			}
			if count >= *profileCap {
				refused = concurrencyRefusal(profileKey, *profileCap, count)
			}
		}
		return nil
	})
	if err != nil {
		f := storeFailure(err)
		return f
	}
	return refused
}

func concurrencyRefusal(key string, limit, active int) *failure {
	return &failure{
		code: store.CodePolicyRefused, scope: "policy", exit: ExitRefused,
		message: fmt.Sprintf("%s limit %d reached (%d active)", key, limit, active),
		next:    "Clear or raise the active concurrency limit, or wait for a role to finish.",
	}
}
