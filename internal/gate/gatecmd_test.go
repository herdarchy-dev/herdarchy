package gate

import "testing"

func TestRefusesGitWorktreeRemoveManagedPaths(t *testing.T) {
	for command, want := range map[string]bool{
		"git --no-pager worktree remove ~/.herdr/worktrees/demo/wt":                                 true,
		"git -C /tmp --no-pager -c core.fsmonitor=false worktree remove ~/.herdr/worktrees/demo/wt": true,
		"git -C=/tmp -c=core.fsmonitor=false --super-prefix=/repo --super-prefix /repo --exec-path=/tmp/git-core --exec-path /tmp/git-core --config-env=core.pager=GIT_PAGER --config-env core.pager=GIT_PAGER --attr-source=HEAD --attr-source HEAD --bare -p -P --paginate --no-replace-objects --no-optional-locks --literal-pathspecs --glob-pathspecs --noglob-pathspecs --icase-pathspecs worktree remove ~/.herdr/worktrees/demo/wt": true,
		"git --git-dir=/tmp/r/.git worktree remove ~/.herdr/worktrees/demo/wt":           true,
		"exec git -C/tmp -cfoo=bar worktree remove ~/.herdr/worktrees/demo/wt":           true,
		"git -C/Users/test/.herdr/worktrees/demo worktree remove victim":                 true,
		"git worktree remove \"$HOME\"/.herdr/worktrees/demo/wt":                         true,
		"HOME=/tmp git worktree remove \"$HOME/../Users/test/.herdr/worktrees/demo/wt\"": true,
		"git --git-dir /repo/.git --work-tree=/repo --work-tree /repo --namespace=fc2 --namespace fc2 --exec-path=/usr/libexec/git-core worktree remove \"$HOME/.herdr/worktrees/demo/wt\"": true,
		"true; cd /Users/test/.herdr/worktrees/demo/one; git worktree remove ../victim":                                                                                                     true,
		"git --no-pager status; git --no-pager worktree list":                                                                                                                               false,
		"git --no-pager worktree remove /tmp/other":                                                                                                                                         false,
	} {
		if got := RefusesGitWorktreeRemove(command, "/Users/test", "/repo"); got != want {
			t.Errorf("RefusesGitWorktreeRemove(%q) = %v, want %v", command, got, want)
		}
	}
}
