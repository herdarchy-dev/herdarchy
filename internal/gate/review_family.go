package gate

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/vcs"
)

var reviewBackendFamilies = map[string]string{"codex": "codex", "claude": "claude", "agy": "agy"}

// ReviewFamilyForBackend maps backend names to review families.
func ReviewFamilyForBackend(backend string) string {
	return reviewBackendFamilies[strings.ToLower(strings.TrimSpace(backend))]
}

// ResolveReviewFamilies returns active worktree and commit-trailer families.
func ResolveReviewFamilies(ctx context.Context, runner command.Runner, root string, seed store.Seed, cwd, baseRef, headSHA, callerPane string) (map[string]struct{}, error) {
	if runner == nil {
		return nil, fmt.Errorf("git command runner unavailable")
	}
	git := func(args ...string) ([]byte, error) {
		if strings.TrimSpace(cwd) != "" {
			args = append([]string{"-C", cwd}, args...)
		}
		return runner.Run(ctx, "git", args...)
	}
	pathOut, err := git("rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("resolve review worktree: %w", err)
	}
	worktree, err := filepath.EvalSymlinks(strings.TrimSpace(string(pathOut)))
	if err != nil {
		return nil, fmt.Errorf("resolve review worktree symlinks: %w", err)
	}
	families := make(map[string]struct{})
	var roles []store.RoleRecord
	var caller store.RoleRecord
	var callerFound bool
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(seed); err != nil {
			return err
		}
		roles, err = s.Roles()
		if err != nil || strings.TrimSpace(callerPane) == "" {
			return err
		}
		resolved, resolveErr := actor.Resolve(actor.ResolveInput{
			PaneID: callerPane, LocalMachine: seed.MachineID, Roles: roles,
		})
		if resolveErr != nil {
			return resolveErr
		}
		if resolved.Record != nil {
			caller, callerFound = *resolved.Record, true
		}
		return err
	}); err != nil {
		return nil, fmt.Errorf("read review role store: %w", err)
	}
	owned := false
	for _, role := range roles {
		path, pathErr := filepath.EvalSymlinks(role.WorktreePath)
		if role.State != store.RoleActive || pathErr != nil || filepath.Clean(path) != worktree {
			continue
		}
		owned = true
		if family := ReviewFamilyForBackend(role.AgentKind); family != "" {
			families[family] = struct{}{}
		}
	}
	if !owned && callerFound && caller.Tier == store.TierWorker && caller.WorktreePath != "" {
		if family := ReviewFamilyForBackend(caller.AgentKind); family != "" {
			families[family] = struct{}{}
		}
	}
	ref := strings.TrimSpace(baseRef)
	if ref == "" {
		ref = vcs.ResolveFirstRef(ctx, runner, cwd, []string{"origin/HEAD", "origin/main", "origin/master", "main", "master"})
		if ref == "" {
			ref = "HEAD~1"
		}
	}
	baseOut, err := git("merge-base", ref, headSHA)
	if err != nil {
		return nil, fmt.Errorf("resolve review merge base for %q and HEAD %s: %w", ref, headSHA, err)
	}
	if strings.TrimSpace(string(baseOut)) == "" {
		return nil, fmt.Errorf("resolve review merge base for %q and HEAD %s: empty merge base", ref, headSHA)
	}
	rangeSpec := strings.TrimSpace(string(baseOut)) + ".." + headSHA
	format := "format:%(trailers:key=Co-authored-by,valueonly=true,separator=%x1f)%x1e"
	logOut, err := git("log", "--format="+format, rangeSpec)
	if err != nil {
		return nil, fmt.Errorf("read review commit trailers in %s: %w", rangeSpec, err)
	}
	trailers := strings.ReplaceAll(string(logOut), "\x1e", "\x1f")
	for _, trailer := range strings.Split(trailers, "\x1f") {
		value := strings.TrimSpace(trailer)
		if left, right := strings.Index(value, "<"), strings.Index(value, ">"); left >= 0 && right > left {
			value = value[left+1 : right]
		}
		switch strings.ToLower(strings.TrimSpace(value)) {
		case "noreply@openai.com":
			families["codex"] = struct{}{}
		case "noreply@anthropic.com":
			families["claude"] = struct{}{}
		case "noreply@google.com", "antigravity@google.com":
			families["agy"] = struct{}{}
		}
	}
	return families, nil
}
