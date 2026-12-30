package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// prFixture answers the Git and GitHub queries of the worktree guard for one
// implementation branch. The zero value has no pull request and is not on the
// default branch.
type prFixture struct{ branchOpen, headOpen, branchMerged bool }

func (p prFixture) answer(name string, args []string) ([]byte, error, bool) {
	if name == "gh" {
		open := slices.Contains(args, "open")
		switch {
		case args[0] == "repo":
			return []byte("main\n"), nil, true
		case !slices.Contains(args, "--head"):
			return fmt.Appendln(nil, open && p.headOpen), nil, true
		case open && p.branchOpen:
			return []byte("1\n"), nil, true
		case open:
			return []byte("0\n"), nil, true
		}
		return fmt.Appendln(nil, p.branchMerged), nil, true
	}
	if name != "git" || len(args) < 3 {
		return nil, nil, false
	}
	if args[2] == "merge-base" {
		return nil, errors.New("not an ancestor"), true
	}
	out, ok := map[string]string{"symbolic-ref": "feature\n", "rev-parse": "abc123\n",
		"config": "https://github.com/example/project.git\n", "fetch": ""}[args[2]]
	return []byte(out), nil, ok
}

// cleanupTree is a store with two leads. Each finished worker owns a worktree
// in the workspace "ws-"+role, and each lead's workspace has an untracked tab.
type cleanupTree struct {
	*harness
	pr          prFixture
	removed     []string
	closed      []string
	panesClosed []string
	liveRole    string
	livePane    string
	dirty       bool
	worktree    string
}

func newCleanupTree(t *testing.T) *cleanupTree {
	c := &cleanupTree{harness: newPatrolHarness(t, ""), worktree: t.TempDir()}
	c.storeWrite(func(tx *store.Tx) error {
		for _, r := range [][3]string{
			{store.Meta, "", store.TierMeta},
			{"lead-alpha", store.Meta, store.TierLead}, {"lead-beta", store.Meta, store.TierLead},
			{"lead-nested", "lead-alpha", store.TierLead}, {"worker-live", "lead-alpha", store.TierWorker},
			{"worker-alpha", "lead-alpha", store.TierWorker}, {"worker-beta", "lead-beta", store.TierWorker},
			{"worker-nested", "lead-nested", store.TierWorker},
		} {
			rec := store.RoleRecord{Role: r[0], ParentRole: r[1], Tier: r[2], Machine: "local", AgentKind: "codex",
				PaneID: "pane-" + r[0], TabID: "tab-" + r[0], WorkspaceID: "ws-" + r[0]}
			finished := r[2] == store.TierWorker && r[0] != "worker-live"
			if finished {
				rec.WorktreePath, rec.RepoRoot = filepath.Join(c.worktree, r[0]), "/fixture/repository"
				if err := os.Mkdir(rec.WorktreePath, 0o755); err != nil {
					return err
				}
			}
			_, err := tx.AdoptRole(rec)
			if err == nil && finished {
				_, err = tx.CollectRole(rec.Role, false, false)
			}
			if err != nil {
				return err
			}
		}
		return nil
	})
	c.runner.Handle = func(name string, args []string) ([]byte, error) {
		if out, err, ok := c.pr.answer(name, args); ok {
			return out, err
		}
		if name == "git" && c.dirty && len(args) >= 3 && args[2] == "status" {
			return []byte(" M fixture.txt\n"), nil
		}
		if name != "herdr" {
			return nil, nil
		}
		target := args[len(args)-1]
		switch args[0] + " " + args[1] {
		case "agent list":
			var list []string
			for _, a := range [][3]string{
				{store.Meta, store.Meta, "working"}, {"lead-alpha", "lead-alpha", "idle"}, {"lead-beta", "lead-beta", "idle"},
				{"lead-nested", "lead-nested", "idle"}, {"worker-live", "worker-live", "working"},
				{"stray-alpha", "lead-alpha", "done"}, {"stray-beta", "lead-beta", "done"},
			} {
				list = append(list, fmt.Sprintf(`{"name":%q,"agent":"codex","pane_id":"pane-%s","tab_id":"tab-%s","workspace_id":"ws-%s","agent_status":%q}`, a[0], a[0], a[0], a[1], a[2]))
			}
			if c.liveRole != "" {
				pane := c.livePane
				if pane == "" {
					pane = "pane-" + c.liveRole
				}
				list = append(list, fmt.Sprintf(`{"name":%q,"agent":"codex","pane_id":%q,"tab_id":"tab-%s","workspace_id":"ws-%s","agent_status":"idle"}`, c.liveRole, pane, c.liveRole, c.liveRole))
			}
			return []byte(`{"result":{"agents":[` + strings.Join(list, ",") + `]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[]}}`), nil
		case "worktree remove":
			role := strings.TrimPrefix(target, "ws-")
			c.removed = append(c.removed, role)
			return []byte(`{"result":{"type":"ok"}}`), os.Remove(filepath.Join(c.worktree, role))
		case "tab close":
			c.closed = append(c.closed, target)
		case "pane close":
			c.panesClosed = append(c.panesClosed, target)
		}
		return nil, nil
	}
	return c
}

func (c *cleanupTree) item(role string, args ...string) map[string]any {
	c.t.Helper()
	code, doc := c.result(append([]string{"cleanup"}, args...)...)
	if code != ExitOK {
		c.t.Fatalf("cleanup %v exit=%d doc=%v", args, code, doc)
	}
	for _, raw := range doc["data"].(map[string]any)["items"].([]any) {
		if it := raw.(map[string]any); it["role"] == role {
			return it
		}
	}
	c.t.Fatalf("cleanup %v has no item for %s: %v", args, role, doc)
	return nil
}

func TestCleanupGuardsImplementationWorktree(t *testing.T) {
	branch, head, merged := prFixture{branchOpen: true}, prFixture{headOpen: true}, prFixture{branchMerged: true}
	for _, tc := range []struct {
		flags  string
		pr     prFixture
		ask    bool
		action string
		reason string
	}{
		{"--dry-run", branch, false, "keep_worktree", reasonBranchOpenPR},
		{"--apply", branch, false, "keep_worktree", reasonBranchOpenPR},
		{"--apply --force", branch, false, "keep_worktree", reasonBranchOpenPR},
		{"--apply --force", branch, true, "keep_worktree", reasonBranchOpenPR},
		{"--dry-run", head, false, "keep_worktree", reasonCommitOpenPR},
		{"--apply", head, false, "keep_worktree", reasonCommitOpenPR},
		{"--apply --force", head, false, "keep_worktree", reasonCommitOpenPR},
		{"--dry-run", merged, false, "remove_worktree", ""},
		{"--apply", merged, false, "remove_worktree", ""},
		{"--dry-run", prFixture{}, false, "keep_worktree", "pass --apply --force"},
		{"--apply", prFixture{}, false, "keep_worktree", "pass --apply --force"},
		{"--apply --force", prFixture{}, false, "remove_worktree", ""},
	} {
		t.Run(fmt.Sprintf("%s %+v ask=%v", tc.flags, tc.pr, tc.ask), func(t *testing.T) {
			c := newCleanupTree(t)
			c.pr = tc.pr
			if tc.ask {
				due := c.now().Add(time.Hour)
				c.storeWrite(func(tx *store.Tx) error {
					_, err := tx.Send(store.Message{From: store.Meta, To: "worker-alpha", Kind: store.KindAsk, Body: "task", Due: &due}, "test")
					return err
				})
			}
			it := c.item("worker-alpha", strings.Fields(tc.flags)...)
			reason, applied := it["reason"].(string), tc.action == "remove_worktree" && tc.flags != "--dry-run"
			if it["action"] != tc.action || it["applied"] != applied || slices.Contains(c.removed, "worker-alpha") != applied || !strings.Contains(reason, tc.reason) {
				t.Fatalf("item=%v removed=%v, want action=%s applied=%v reason %q", it, c.removed, tc.action, applied, tc.reason)
			}
			if (tc.pr.branchOpen || tc.pr.headOpen) && (it["risk"] != RiskHigh || !strings.Contains(reason, "worker collect worker-alpha")) {
				t.Fatalf("item=%v, want high risk and the worker collect hint", it)
			}
		})
	}
}

func TestCleanupScopeFollowsCallerRole(t *testing.T) {
	everything := "worker-alpha worker-beta worker-nested tab-stray-alpha tab-stray-beta"
	apply := "--apply --include-untracked"
	for _, tc := range []struct{ name, pane, flags, want, refusal string }{
		{name: "lead", pane: "pane-lead-alpha", flags: apply, want: "worker-alpha worker-nested tab-stray-alpha"},
		{name: "lead with --all", pane: "pane-lead-alpha", flags: apply + " --all", want: everything},
		{name: "meta", pane: "pane-meta", flags: apply, want: everything},
		{name: "operator shell", flags: apply, want: everything},
		{name: "worker", pane: "pane-worker-live", flags: apply, refusal: store.CodeHierarchyRefused},
		{name: "worker with --all", pane: "pane-worker-live", flags: "--dry-run --all", refusal: store.CodeHierarchyRefused},
		{name: "worker dry run", pane: "pane-worker-live", flags: "--dry-run"},
		{name: "unregistered pane", pane: "pane-unknown", flags: apply, refusal: "mail_no_caller"},
		{name: "unregistered pane with --all", pane: "pane-unknown", flags: apply + " --all", want: everything},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCleanupTree(t)
			c.pr.branchMerged = true
			c.env["HERDR_PANE_ID"] = tc.pane
			code, doc := c.result(append([]string{"cleanup"}, strings.Fields(tc.flags)...)...)
			if tc.refusal != "" {
				if code != ExitRefused || !strings.Contains(c.stdout.String(), tc.refusal) {
					t.Fatalf("exit=%d doc=%v, want refusal %s", code, doc, tc.refusal)
				}
			} else if code != ExitOK {
				t.Fatalf("exit=%d doc=%v", code, doc)
			}
			if got := strings.Join(append(slices.Sorted(slices.Values(c.removed)), c.closed...), " "); got != tc.want {
				t.Fatalf("cleaned %q, want %q", got, tc.want)
			}
		})
	}
	// The periodic sweep covers every lead's workers even from a lead's pane.
	c := newCleanupTree(t)
	c.pr.branchMerged = true
	c.env["HERDR_PANE_ID"] = "pane-lead-alpha"
	if code := c.run("mail", "sweep", "--auto-cleanup"); code != ExitOK || !slices.Contains(c.removed, "worker-beta") {
		t.Fatalf("auto-cleanup exit=%d removed=%v stderr=%s", code, c.removed, c.stderr.String())
	}
}

func TestCleanupReconcileKeepsUnsafeWorktreesAndClosesLivePane(t *testing.T) {
	for _, tc := range []struct {
		name, live, pane, action   string
		pr                         prFixture
		dirty, applied, paneClosed bool
	}{
		{name: "open_pr reused pane", live: "worker-other", pane: "pane-worker-alpha", pr: prFixture{branchOpen: true}, action: "keep_worktree"},
		{name: "dirty live role", live: "worker-alpha", dirty: true, action: "close_pane_keep_worktree", applied: true, paneClosed: true},
		{name: "dirty absent role", dirty: true, action: "keep_worktree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCleanupTree(t)
			c.liveRole, c.livePane, c.pr, c.dirty = tc.live, tc.pane, tc.pr, tc.dirty
			if tc.dirty {
				c.pr.branchMerged = true
			}
			item := c.item("worker-alpha", "--apply", "--force")
			if item["action"] != tc.action || item["applied"] != tc.applied {
				t.Fatalf("cleanup item = %v, want action=%s applied=%v", item, tc.action, tc.applied)
			}
			if slices.Contains(c.panesClosed, "pane-worker-alpha") != tc.paneClosed || len(c.closed) != 0 || slices.Contains(c.removed, "worker-alpha") {
				t.Fatalf("closed panes=%v closed tabs=%v removed=%v", c.panesClosed, c.closed, c.removed)
			}
			if tc.dirty {
				reason := item["reason"].(string)
				if !strings.Contains(reason, "uncommitted changes") || strings.Contains(reason, "branch head was merged") {
					t.Fatalf("dirty worktree reason = %q, want the dirty changes as the retention cause", reason)
				}
			}
			if got := c.rows("SELECT state FROM roles WHERE role='worker-alpha'"); !slices.Contains(got, store.RoleCollected) {
				t.Fatalf("role state = %v, want collected", got)
			}
		})
	}
}

func TestAutoCleanupCountsDirtyWorktreesAsKept(t *testing.T) {
	c := newCleanupTree(t)
	c.pr.branchMerged, c.dirty = true, true
	if code := c.run("mail", "sweep", "--auto-cleanup"); code != ExitOK {
		t.Fatalf("auto-cleanup exit=%d stderr=%s", code, c.stderr.String())
	}
	if len(c.removed) != 0 || !strings.Contains(c.stderr.String(), "auto-cleanup applied=0 kept=3 failed=0") {
		t.Fatalf("auto-cleanup removed=%v stderr=%s, want all dirty worktrees kept and counted", c.removed, c.stderr.String())
	}
	c = newCleanupTree(t)
	c.pr.branchOpen, c.liveRole = true, "worker-alpha"
	if code := c.run("mail", "sweep", "--auto-cleanup"); code != ExitOK || !strings.Contains(c.stderr.String(), "auto-cleanup applied=0 kept=3 failed=0") {
		t.Fatalf("open-PR auto-cleanup exit=%d stderr=%s", code, c.stderr.String())
	}
}

func TestCleanupScopeProtectsPaneMetadataConsultCaller(t *testing.T) {
	h := newConsultHandoffHarness(t, true)
	code, doc := h.result("cleanup", "--apply", "--all")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
}
