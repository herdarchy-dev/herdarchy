package gate

import "testing"

func TestRefusesGitWorktreeRemoveManagedPaths(t *testing.T) {
	for command, want := range map[string]bool{
		"git worktree remove ~/.herdr/worktrees/demo/wt":                    true,
		"git worktree remove /.herdr/worktrees/demo/wt":                     true,
		"git -C /repo worktree remove -- /Users/test/.herdr/worktrees/demo": true,
		"git worktree remove \"$HOME/.herdr/worktrees/demo/wt\"":            true,
		"git worktree remove /tmp/demo/wt":                                  false,
		"git worktree remove /Users/other/.herdr/worktrees/demo":            false,
		"echo 'git worktree remove ~/.herdr/worktrees/demo/wt'":             false,
		"bash -c 'git worktree remove ~/.herdr/worktrees/demo/wt'":          true,
	} {
		if got := RefusesGitWorktreeRemove(command, "/Users/test", "/repo"); got != want {
			t.Errorf("RefusesGitWorktreeRemove(%q) = %v, want %v", command, got, want)
		}
	}
}
