package gate

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestRefusesGitWorktreeRemove(t *testing.T) {
	home := t.TempDir()
	managed := filepath.Join(home, ".herdr", "worktrees", "project", "wt")
	if err := os.MkdirAll(managed, 0o700); err != nil {
		t.Fatal(err)
	}
	external := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(external, 0o700); err != nil {
		t.Fatal(err)
	}
	managedAlias := filepath.Join(t.TempDir(), "managed-link")
	if err := os.Symlink(filepath.Join(home, ".herdr"), managedAlias); err != nil {
		t.Fatal(err)
	}
	symlinkedManaged := filepath.Join(managedAlias, "worktrees", "project", "wt")

	tests := map[string]bool{
		"git worktree remove ~/.herdr/worktrees/project/wt":                          true,
		"git worktree remove \"$HOME\"/.herdr/worktrees/project/wt":                  true,
		fmt.Sprintf("git worktree remove %q", managed):                               true,
		"git worktree remove victim":                                                 true,
		"cd /tmp && git worktree remove victim":                                      true,
		"git -C /tmp worktree remove victim":                                         true,
		"cd " + filepath.Dir(managed) + " && git worktree remove wt":                 true,
		fmt.Sprintf("git worktree remove %q", filepath.Join(t.TempDir(), "missing")): true,
		fmt.Sprintf("git worktree remove %q", symlinkedManaged):                      true,
		fmt.Sprintf("exec git worktree remove %q", managed):                          true,
		fmt.Sprintf("cd /tmp && git worktree remove %q", managed):                    true,
		fmt.Sprintf("HOME=/tmp/alternate git worktree remove %q", external):          true,
		fmt.Sprintf("env HOME=/tmp/alternate git worktree remove %q", external):      true,
		fmt.Sprintf("sudo HOME=/tmp/alternate git worktree remove %q", external):     true,
		fmt.Sprintf("remove_wt() { git worktree remove %q; }; remove_wt", external):  true,
		fmt.Sprintf("(git worktree remove %q)", external):                            true,
		fmt.Sprintf("git worktree remove %q || true", external):                      true,
		fmt.Sprintf("echo \"$(git worktree remove %s)\"", external):                  true,
		fmt.Sprintf("sudo -D /tmp git worktree remove %q", external):                 true,
		fmt.Sprintf("env -S 'git worktree remove %s'", external):                     true,
		fmt.Sprintf("git --git-dir=\"$UNKNOWN\" worktree remove %q", external):       true,
		fmt.Sprintf("git --unknown-option worktree remove %q", external):             true,
		"git worktree remove \"$UNKNOWN\"":                                           true,
		"git worktree remove /.herdr/worktrees/not-existing":                         true,
		fmt.Sprintf("git worktree remove %q", external):                              false,
		fmt.Sprintf("cd /tmp && git worktree remove %q", external):                   false,
		fmt.Sprintf("git worktree remove --force %q", external):                      false,
		fmt.Sprintf("git --no-pager worktree remove %q", external):                   false,
		fmt.Sprintf("git -C /tmp --no-pager worktree remove %q", external):           false,
		fmt.Sprintf("sudo git worktree remove %q", external):                         false,
		fmt.Sprintf("g''it worktree remove %q", external):                            false,
		fmt.Sprintf("env FOO=1 git worktree remove %q", external):                    false,
		"git --no-pager status":                                                      false,
		"git --no-pager worktree list":                                               false,
		"git worktree prune":                                                         false,
		"echo 'git worktree remove /tmp/outside'":                                    false,
	}
	for command, want := range tests {
		if got := RefusesGitWorktreeRemove(command, home); got != want {
			t.Errorf("RefusesGitWorktreeRemove(%q) = %v, want %v", command, got, want)
		}
	}
	caseVariant := filepath.Join(home, ".HERDR", "WORKTREES", "project", "wt")
	if _, err := os.Stat(caseVariant); err == nil && !RefusesGitWorktreeRemove(fmt.Sprintf("git worktree remove %q", caseVariant), home) {
		t.Error("a case-variant path to a managed worktree should be refused")
	}
	if !managedWorktreePath("/.herdr/worktrees/project/wt", "") {
		t.Error("the system managed-worktree root should be recognized")
	}
}

func TestRefusesLongForegroundSleep(t *testing.T) {
	for command, want := range map[string]bool{
		"sleep 60": true, "sleep 120": true, "sleep 1m": true, "sleep 1.5m": true, "sleep 1h": true, "sleep 1d": true,
		"sleep 30 && sleep 30": true, "bash -c 'sleep 60'": true,
		"sleep 5": false, "sleep 59": false, "sleep 20 && sleep 30": false,
		"sleep 30s": false, "sleep 0.5m": false,
		"echo \"sleep 120\"": false, "rg \"sleep 60\"": false, "sleep 120 &": false,
	} {
		if got := RefusesLongForegroundSleep(command, false); got != want {
			t.Errorf("RefusesLongForegroundSleep(%q, false) = %t, want %t", command, got, want)
		}
	}
	if RefusesLongForegroundSleep("sleep 120", true) {
		t.Error("background hook execution was refused")
	}
}

func TestRefusesLeadGitWrite(t *testing.T) {
	for command, want := range map[string]string{
		"git commit -m x": "commit", "git push origin topic": "push", "git cherry-pick abc123": "cherry-pick",
		"git revert HEAD": "revert", "git am fix.patch": "am",
		"git -C /repo commit": "commit", "git -c k=v push": "push", "git --git-dir=/repo/.git commit": "commit",
		"git --git-dir /repo/.git --no-pager commit": "commit", `git -C "$REPO" -c "k=$V" push`: "push",
		`git --git-dir="$REPO/.git" commit`: "commit", "/usr/bin/git commit": "commit",
		"FOO=1 git commit": "commit", "env FOO=1 git commit": "commit", "command git push": "push",
		"sh -c 'git commit -m x'": "commit", `env bash -lc "sh -c 'git push'"`: "push",
		"cd /repo && git push": "push", "git status; git add . && git commit -m x": "commit",
		"(git push) || true": "push", "out=$(git commit -m x)": "commit",
		"git status": "", "git diff": "", "git log --grep commit": "", "git fetch origin": "", "git show HEAD": "",
		"git rev-parse HEAD": "", "git merge-base HEAD main": "", "git branch push": "", "git stash push": "",
		"git -C commit status": "", "git -c alias.x=push status": "", "git": "", "git $SUB commit": "",
		`echo "git commit"`: "", `rg "git push"`: "", "sh -c 'echo git commit'": "", "command -v git commit": "",
		`herdarchy mail send --to worker-a --note "git commit"`: "", "gh pr merge 1": "", "chezmoi apply": "",
	} {
		if got, refused := RefusesLeadGitWrite(command); got != want || refused != (want != "") {
			t.Errorf("RefusesLeadGitWrite(%q) = (%q, %t), want %q", command, got, refused, want)
		}
	}
	if got := leadGitWrite("git status", maxShellCommandDepth+1); got == "" {
		t.Error("a payload nested past the depth limit was allowed")
	}
}
