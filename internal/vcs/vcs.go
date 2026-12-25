// Package vcs contains shared Git and GitHub pull request queries.
package vcs

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

func gitArgs(dir string, args ...string) []string {
	if strings.TrimSpace(dir) != "" {
		return append([]string{"-C", dir}, args...)
	}
	return args
}

func Head(ctx context.Context, runner command.Runner, dir string) (string, error) {
	out, err := runGit(ctx, runner, dir, "rev-parse", "HEAD")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

func ResolveHead(ctx context.Context, runner command.Runner, dir string) string {
	head, _ := Head(ctx, runner, dir)
	return head
}

func ResolveHeadUnix(ctx context.Context, runner command.Runner, dir string) (int64, bool) {
	out, err := runGit(ctx, runner, dir, "show", "-s", "--format=%ct", "HEAD")
	if err != nil {
		return 0, false
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
	return n, err == nil
}

func ResolveBranch(ctx context.Context, runner command.Runner, dir string) string {
	out, err := runGit(ctx, runner, dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	branch := strings.TrimSpace(string(out))
	if branch == "HEAD" {
		return ""
	}
	return branch
}

func ResolveSymbolicBranch(ctx context.Context, runner command.Runner, dir string) (string, error) {
	out, err := runGit(ctx, runner, dir, "symbolic-ref", "--quiet", "--short", "HEAD")
	return strings.TrimSpace(string(out)), err
}

func ResolveGitCommonDir(ctx context.Context, runner command.Runner, repoDir string) (string, error) {
	if runner == nil {
		return "", errors.New("command runner unavailable")
	}
	out, err := runner.Run(ctx, "git", gitArgs(repoDir, "rev-parse", "--path-format=absolute", "--git-common-dir")...)
	if err == nil {
		raw := strings.TrimSpace(string(out))
		if raw == "" {
			return "", errors.New("empty git common dir")
		}
		if real, err := filepath.EvalSymlinks(raw); err == nil {
			return real, nil
		}
		return raw, nil
	}
	// Fall back for Git versions that do not support --path-format=absolute.
	out, err = runner.Run(ctx, "git", gitArgs(repoDir, "rev-parse", "--git-common-dir")...)
	if err != nil {
		return "", fmt.Errorf("resolve git common dir: %w", err)
	}
	raw := strings.TrimSpace(string(out))
	if raw == "" {
		return "", errors.New("empty git common dir")
	}
	if !filepath.IsAbs(raw) {
		base := repoDir
		if base == "" {
			base = "."
		}
		raw = filepath.Join(base, raw)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return raw, nil
	}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		return real, nil
	}
	return abs, nil
}

func ResolveFirstRef(ctx context.Context, runner command.Runner, dir string, refs []string) string {
	for _, ref := range refs {
		if out, err := runGit(ctx, runner, dir, "rev-parse", "--verify", "--quiet", ref); err == nil && strings.TrimSpace(string(out)) != "" {
			return ref
		}
	}
	return ""
}

func ResolveFirstMergeBase(ctx context.Context, runner command.Runner, dir string, refs []string, head string) string {
	for _, ref := range refs {
		if out, err := runGit(ctx, runner, dir, "merge-base", ref, head); err == nil && strings.TrimSpace(string(out)) != "" {
			return strings.TrimSpace(string(out))
		}
	}
	return ""
}

func IsAncestor(ctx context.Context, runner command.Runner, dir, base, head string) error {
	_, err := runGit(ctx, runner, dir, "merge-base", "--is-ancestor", base, head)
	return err
}

func ResolveBaseSHA(ctx context.Context, runner command.Runner, dir, baseRef, head string) (string, error) {
	if out, err := runGit(ctx, runner, dir, "merge-base", baseRef, head); err == nil && strings.TrimSpace(string(out)) != "" {
		return strings.TrimSpace(string(out)), nil
	}
	out, err := runGit(ctx, runner, dir, "rev-parse", "--verify", baseRef)
	if err != nil {
		return "", fmt.Errorf("resolve base ref %q: %w", baseRef, err)
	}
	sha := strings.TrimSpace(string(out))
	if sha == "" {
		return "", fmt.Errorf("base ref %q resolved to empty SHA", baseRef)
	}
	return sha, nil
}

func ResolveDefaultBranchRefs(ctx context.Context, runner command.Runner, dir, remote string) map[string]bool {
	refs := map[string]bool{"refs/heads/main": true, "refs/heads/master": true}
	out, err := runGit(ctx, runner, dir, "symbolic-ref", "--quiet", "refs/remotes/"+remote+"/HEAD")
	target := strings.TrimSpace(string(out))
	prefix := "refs/remotes/" + remote + "/"
	branch := strings.TrimPrefix(target, prefix)
	if err == nil && strings.HasPrefix(target, prefix) && branch != "" {
		refs["refs/heads/"+branch] = true
	}
	return refs
}

func NormalizeRepoRef(remoteURL string) (hostPath, ownerRepo string) {
	s := strings.TrimSpace(remoteURL)
	if s == "" {
		return "", ""
	}
	if idx := strings.Index(s, "://"); idx >= 0 {
		s = s[idx+3:]
		if at := strings.Index(s, "@"); at >= 0 {
			if slash := strings.Index(s, "/"); slash < 0 || at < slash {
				s = s[at+1:]
			}
		}
		if slash := strings.Index(s, "/"); slash > 0 {
			host := s[:slash]
			if colon := strings.LastIndex(host, ":"); colon > 0 {
				host = host[:colon]
			}
			s = host + s[slash:]
		}
	} else if at := strings.Index(s, "@"); at >= 0 {
		s = strings.Replace(s[at+1:], ":", "/", 1)
	}
	s = strings.TrimSuffix(strings.TrimSuffix(s, "/"), ".git")
	s = strings.ToLower(s)
	parts := strings.Split(s, "/")
	if len(parts) < 3 {
		return s, s
	}
	return s, strings.Join(parts[1:], "/")
}

func GitHubSlug(remote string) string {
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

func PRViewArgs(ctx context.Context, runner command.Runner, cwd, prRef, repo, fields string) []string {
	args := []string{"pr", "view", prRef, "--json", fields}
	if repo == "" && strings.TrimSpace(cwd) != "" && !strings.Contains(prRef, "://") && runner != nil {
		if out, err := runner.Run(ctx, "git", "-C", cwd, "remote", "get-url", "origin"); err == nil {
			if _, ownerRepo := NormalizeRepoRef(string(out)); strings.Contains(ownerRepo, "/") {
				repo = ownerRepo
			}
		}
	}
	if repo != "" {
		args = append(args, "--repo", repo)
	}
	return args
}

func PRView(ctx context.Context, runner command.Runner, cwd, prRef, repo, fields string) ([]byte, error) {
	if runner == nil {
		return nil, errors.New("command runner unavailable")
	}
	return runner.Run(ctx, "gh", PRViewArgs(ctx, runner, cwd, prRef, repo, fields)...)
}

func PRList(ctx context.Context, runner command.Runner, repo string, args ...string) ([]byte, error) {
	if runner == nil {
		return nil, errors.New("command runner unavailable")
	}
	ghArgs := append([]string{"pr", "list", "--repo", repo}, args...)
	return runner.Run(ctx, "gh", ghArgs...)
}

func runGit(ctx context.Context, runner command.Runner, dir string, args ...string) ([]byte, error) {
	if runner == nil {
		return nil, errors.New("command runner unavailable")
	}
	return runner.Run(ctx, "git", gitArgs(dir, args...)...)
}
