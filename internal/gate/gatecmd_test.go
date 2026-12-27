package gate

import "testing"

func TestRefusesGitWorktreeRemoveManagedPaths(t *testing.T) {
	for command, want := range map[string]bool{
		"git worktree remove ~/.herdr/worktrees/demo/wt": true,
		"git --literal-pathspecs --glob-pathspecs --noglob-pathspecs --icase-pathspecs worktree remove /.herdr/worktrees/demo/wt":                                                                              true,
		"git --no-pager --no-optional-locks -C /repo -c safe.directory=/repo worktree remove -- /Users/test/.herdr/worktrees/demo":                                                                             true,
		"git --git-dir /repo/.git --work-tree=/repo --namespace=fc2 --config-env=core.pager=GIT_PAGER --attr-source=HEAD --exec-path=/usr/libexec/git-core worktree remove \"$HOME/.herdr/worktrees/demo/wt\"": true,
		"git --no-pager worktree remove /tmp/demo/wt":              false,
		"git worktree remove /Users/other/.herdr/worktrees/demo":   false,
		"echo 'git worktree remove ~/.herdr/worktrees/demo/wt'":    false,
		"bash -c 'git worktree remove ~/.herdr/worktrees/demo/wt'": true,
	} {
		if got := RefusesGitWorktreeRemove(command, "/Users/test", "/repo"); got != want {
			t.Errorf("RefusesGitWorktreeRemove(%q) = %v, want %v", command, got, want)
		}
	}
}
