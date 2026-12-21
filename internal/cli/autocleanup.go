package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type autoCleanupGuard struct {
	env   Env
	repos map[string]*autoCleanupRepo
}
type autoCleanupRepo struct {
	slug          string
	defaultBranch string
	initErr       error
	fetched       bool
	fetchErr      error
}

func (g *autoCleanupGuard) canRemove(ctx context.Context, role store.RoleRecord) (bool, string) {
	if role.WorktreePath == "" || role.RepoRoot == "" {
		return false, "repository or worktree path is missing"
	}
	run := func(name string, args ...string) (string, error) { return g.run(ctx, name, args...) }
	branch, branchErr := run("git", "-C", role.WorktreePath, "symbolic-ref", "--quiet", "--short", "HEAD")
	head, headErr := run("git", "-C", role.WorktreePath, "rev-parse", "HEAD")
	if headErr != nil || head == "" {
		return false, "cannot determine the worktree commit"
	}
	if branchErr != nil {
		branch = ""
	}
	repo, err := g.repo(ctx, role.RepoRoot)
	if err != nil {
		return false, "cannot verify GitHub repository or default branch"
	}
	prs := func(extra ...string) (string, error) {
		args := append([]string{"pr", "list", "--repo", repo.slug}, extra...)
		return run("gh", args...)
	}
	if branch != "" {
		open, err := prs("--head", branch, "--state", "open", "--limit", "100", "--json", "number", "--jq", "length")
		if err != nil {
			return false, "cannot verify open pull requests"
		}
		if open != "0" {
			return false, "branch has an open pull request"
		}
		merged, err := prs("--head", branch, "--state", "merged", "--limit", "100", "--json", "headRefOid,mergedAt", "--jq", fmt.Sprintf(`any(.[]; .mergedAt != null and .headRefOid == %q)`, head))
		if err != nil {
			return false, "cannot verify merged pull requests"
		}
		if merged == "true" {
			return true, "branch head was merged"
		}
	}
	// Detached HEADs and reused local branches (whose name differs from the PR
	// head branch) cannot be matched via --head. Match exact headRefOid across
	// open and merged PRs (covers squash merges too) before falling back to
	// default-branch ancestry.
	openByHead, err := prs("--state", "open", "--limit", "100", "--json", "headRefOid", "--jq", fmt.Sprintf(`any(.[]; .headRefOid == %q)`, head))
	if err != nil {
		return false, "cannot verify open pull requests"
	}
	if openByHead == "true" {
		return false, "commit has an open pull request"
	}
	mergedByHead, err := prs("--state", "merged", "--limit", "100", "--json", "headRefOid,mergedAt", "--jq", fmt.Sprintf(`any(.[]; .mergedAt != null and .headRefOid == %q)`, head))
	if err != nil {
		return false, "cannot verify merged pull requests"
	}
	if mergedByHead == "true" {
		return true, "branch head was merged"
	}
	if !repo.fetched {
		repo.fetched = true
		ref := "+refs/heads/" + repo.defaultBranch + ":refs/remotes/origin/" + repo.defaultBranch
		_, repo.fetchErr = run("git", "-C", role.RepoRoot, "fetch", "--quiet", "origin", ref)
	}
	if repo.fetchErr != nil {
		return false, "cannot refresh the default branch"
	}
	if _, err := run("git", "-C", role.WorktreePath, "merge-base", "--is-ancestor", "HEAD", "refs/remotes/origin/"+repo.defaultBranch); err != nil {
		return false, "branch head is not confirmed on the default branch"
	}
	return true, "branch head is on the default branch"
}
func (g *autoCleanupGuard) run(ctx context.Context, name string, args ...string) (string, error) {
	out, err := g.env.Runner.Run(ctx, name, args...)
	return strings.TrimSpace(string(out)), err
}
func (g *autoCleanupGuard) repo(ctx context.Context, root string) (*autoCleanupRepo, error) {
	if got := g.repos[root]; got != nil {
		return got, got.initErr
	}
	got := &autoCleanupRepo{}
	g.repos[root] = got
	remote, err := g.run(ctx, "git", "-C", root, "config", "--get", "remote.origin.url")
	slug := githubSlug(remote)
	if err != nil || slug == "" {
		got.initErr = fmt.Errorf("cannot determine GitHub repository")
		return nil, got.initErr
	}
	branch, err := g.run(ctx, "gh", "repo", "view", slug, "--json", "defaultBranchRef", "--jq", ".defaultBranchRef.name")
	if err != nil || branch == "" {
		got.initErr = fmt.Errorf("default branch unavailable")
		return nil, got.initErr
	}
	got.slug, got.defaultBranch = slug, branch
	return got, nil
}
func githubSlug(remote string) string {
	if !strings.HasPrefix(remote, "git@github.com:") && !strings.HasPrefix(remote, "https://github.com/") {
		return ""
	}
	remote = strings.TrimPrefix(strings.TrimPrefix(remote, "git@github.com:"), "https://github.com/")
	remote = strings.TrimSuffix(remote, ".git")
	parts := strings.Split(remote, "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.Contains(remote, "..") {
		return ""
	}
	return remote
}
