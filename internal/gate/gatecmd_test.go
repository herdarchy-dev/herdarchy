package gate

import "testing"

func TestRefusesGitWorktreeRemove(t *testing.T) {
	tests := map[string]bool{
		"git worktree remove ~/.herdr/worktrees/p/wt":               true,
		"git worktree remove \"$HOME\"/.herdr/worktrees/p/wt":       true,
		"git --no-pager -C ~/.herdr/worktrees/p worktree remove wt": true,
		"git --git-dir=\"$UNKNOWN\" --config-env=core.fsmonitor=\"$UNKNOWN\" -c\"core.fsmonitor=$UNKNOWN\" worktree remove /home/example/.herdr/worktrees/p/wt": true,
		"git -C /tmp -C../home/example/.herdr/worktrees/p worktree remove wt":                                                                                   true,
		"exec git worktree remove /home/example/.herdr/worktrees/p/wt":                                                                                          true,
		"env FOO=1 git -c core.fsmonitor=false worktree remove /home/example/.herdr/worktrees/p/wt":                                                             true,
		"sudo -D /home/example/.herdr/worktrees/p git worktree remove wt":                                                                                       true,
		"cd ~/.herdr/worktrees/p && git worktree remove wt":                                                                                                     true,
		"echo \"$(cd /home/example/.herdr/worktrees/p && git worktree remove wt)\"":                                                                             true,
		"git worktree remove \"$UNKNOWN\"":                                                                                                                      true,
		"cd \"$UNKNOWN\" && git worktree remove victim":                                                                                                         true,
		"git worktree remove /.herdr/worktrees/p/wt":                                                                                                            true,
		"git worktree remove -f --force -- /home/example/.herdr/worktrees/p/wt":                                                                                 true,
		"git --no-pager -P --paginate --bare --no-replace-objects --literal-pathspecs --glob-pathspecs --noglob-pathspecs --icase-pathspecs --no-optional-locks --no-advice --no-lazy-fetch -C=/home/example/.herdr/worktrees/p -c=core.fsmonitor=false --git-dir=/tmp/g --work-tree=/tmp/w --namespace=ns --super-prefix=p --exec-path=/tmp/e --config-env=key=ENV --attr-source=HEAD worktree remove wt": true,
		"git --git-dir /tmp/g --work-tree /tmp/w --namespace ns --super-prefix p --exec-path /tmp/e --config-env key=ENV --attr-source HEAD worktree remove /home/example/.herdr/worktrees/p/wt":                                                                                                                                                                                                           true,
		"cd /tmp && git worktree remove victim": false,
		"cd /tmp\ngit worktree remove victim":   false,
		"git worktree remove /tmp/other; git worktree remove /tmp/literal\\*name; git --no-pager status; git --no-pager worktree list; HOME=/tmp/alt git worktree remove \"$HOME\"/wt": false,
	}
	for command, want := range tests {
		if got := RefusesGitWorktreeRemove(command, "/home/example", "/repo"); got != want {
			t.Errorf("RefusesGitWorktreeRemove(%q) = %v, want %v", command, got, want)
		}
	}
}
