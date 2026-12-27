package gate

import "testing"

func TestRefusesGitWorktreeRemove(t *testing.T) {
	tests := map[string]bool{
		"git worktree remove ~/.herdr/worktrees/p/wt":                       true,
		"git worktree remove /home/example/.herdr/worktrees/p/wt":           true,
		"git worktree remove \"$HOME\"/.herdr/worktrees/p/wt":               true,
		"git --no-pager -C ~/.herdr/worktrees/p worktree remove wt":         true,
		"cd ~/.herdr/worktrees/p && git worktree remove wt":                 true,
		"exec git worktree remove ~/.herdr/worktrees/p/wt":                  true,
		"HOME=/tmp/alt git worktree remove \"$HOME\"/.herdr/worktrees/p/wt": true,
		"remove_wt() { git worktree remove /tmp/x; }; remove_wt":            true,
		"sudo -D /tmp git worktree remove victim":                           true,
		"env -S 'git worktree remove /home/example/.herdr/worktrees/p/wt'":  true,
		"git --paginate worktree remove /tmp/other":                         true,
		"git --git-dir=\"$UNKNOWN\" worktree remove /tmp/x":                 true,
		"git worktree remove \"$UNKNOWN\"":                                  true,
		"git worktree remove /tmp/literal\\*name":                           true,
		"echo \"$(git worktree remove /tmp/x)\"":                            true,
		"cd /tmp || git worktree remove victim":                             true,
		"g''it worktree remove /home/example/.herdr/worktrees/p/wt":         true,
		"git worktree remove /tmp/other":                                    false,
		"cd /tmp && git worktree remove victim":                             false,
		"git -C /tmp --no-pager worktree remove victim":                     false,
		"sudo git worktree remove /tmp/other":                               false,
		"g''it worktree remove /tmp/other":                                  false,
		"env FOO=1 git worktree remove /tmp/other":                          false,
		"git --no-pager status":                                             false,
		"git --no-pager worktree list":                                      false,
		"git --paginate status":                                             false,
		"echo 'git worktree remove /tmp/x'":                                 false,
	}
	for command, want := range tests {
		if got := RefusesGitWorktreeRemove(command, "/home/example", "/repo"); got != want {
			t.Errorf("RefusesGitWorktreeRemove(%q) = %v, want %v", command, got, want)
		}
	}
}
