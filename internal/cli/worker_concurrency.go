package cli

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type spawnConcurrencyReader interface {
	ActivePolicyOverrides(time.Time) ([]store.PolicyOverride, error)
	ActiveLocalWorkerCountByKind(string) (int, error)
	ActiveLocalRoleCountBySpawnProfile(string) (int, error)
}

func enforceWorkerSpawnConcurrency(ctx context.Context, env Env, root string, seed store.Seed, selection resolvedSpawnLaunch, kind string) *failure {
	err := store.Read(ctx, root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(seed); err != nil {
			return err
		}
		return checkWorkerSpawnConcurrency(s, env.Now(), selection, kind)
	})
	if err != nil {
		return storeFailure(err)
	}
	return nil
}

func checkWorkerSpawnConcurrency(s spawnConcurrencyReader, now time.Time, selection resolvedSpawnLaunch, kind string) error {
	active, err := s.ActivePolicyOverrides(now)
	if err != nil {
		return err
	}
	engineKey := store.OverrideMaxConcurrentPrefix + kind
	profileKey := store.OverrideMaxConcurrentPrefix + "profile:" + selection.profileName
	var engineCap, profileCap *int
	profileCap = selection.maxConcurrent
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
			return concurrencyRefusal(engineKey, *engineCap, count)
		}
	}
	if profileCap != nil {
		count, err := s.ActiveLocalRoleCountBySpawnProfile(selection.profileName)
		if err != nil {
			return err
		}
		if count >= *profileCap {
			return concurrencyRefusal(profileKey, *profileCap, count)
		}
	}
	return nil
}

func concurrencyRefusal(key string, limit, active int) error {
	return &store.Error{Code: store.CodePolicyRefused, Err: fmt.Errorf("%s limit %d reached (%d active)", key, limit, active),
		Next: "Clear or raise the active concurrency limit, or wait for a role to finish."}
}
