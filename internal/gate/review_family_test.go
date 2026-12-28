package gate

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestResolveReviewFamilies(t *testing.T) {
	ctx := context.Background()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	must(err)
	repo, nested := filepath.Join(root, "repo"), filepath.Join(root, "repo", "nested")
	must(os.MkdirAll(nested, 0o700))
	run := func(args ...string) string {
		out, err := (command.Exec{}).Run(ctx, "git", append([]string{"-C", repo}, args...)...)
		if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	run("config", "user.name", "Fixture Writer")
	run("config", "user.email", "writer@example.test")
	run("checkout", "-q", "-b", "main")
	run("commit", "--allow-empty", "-m", "base")
	run("branch", "base")
	base, link := run("rev-parse", "HEAD"), filepath.Join(root, "repo-link")
	must(os.Symlink(repo, link))
	seed, storeRoot := store.Seed{Target: "test", MachineID: "local"}, filepath.Join(root, "store")
	_, err = storetest.InitWithTemplate(ctx, storeRoot, seed, time.Now())
	must(err)
	check := func(cwd, pane, storePath, baseRef string, want ...string) error {
		got, err := ResolveReviewFamilies(ctx, command.Exec{}, storePath, seed, cwd, baseRef, run("rev-parse", "HEAD"), pane)
		if err != nil {
			return err
		}
		wantSet := map[string]struct{}{}
		for _, family := range want {
			wantSet[family] = struct{}{}
		}
		if !maps.Equal(got, wantSet) {
			t.Fatalf("families = %v, want %v", got, wantSet)
		}
		return nil
	}
	for trailer, family := range map[string]string{"Writer <noreply@openai.com>": "codex", "Claude <NOREPLY@ANTHROPIC.COM>": "claude", "Writer <noreply@google.com>": "agy", "Writer <antigravity@google.com>": "agy", "Claude <person@example.test>": ""} {
		run("reset", "--hard", base)
		args := []string{"commit", "--allow-empty", "-m", "fixture"}
		if trailer != "" {
			args = append(args, "-m", "Co-authored-by: "+trailer)
		}
		run(args...)
		var want []string
		if family != "" {
			want = []string{family}
		}
		must(check(repo, "", storeRoot, "base", want...))
	}
	must(store.Write(ctx, storeRoot, seed, time.Now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "meta-pane"}); err != nil {
			return err
		}
		_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-codex-caller", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "caller-pane", AgentKind: "codex", WorktreePath: filepath.Join(root, "other")})
		return err
	}))
	run("reset", "--hard", base)
	run("commit", "--allow-empty", "-m", "manual")
	must(check(repo, "caller-pane", storeRoot, "base", "codex"))
	must(store.Write(ctx, storeRoot, seed, time.Now(), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-codex-owner", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "owner-pane", AgentKind: "codex", WorktreePath: link})
		return err
	}))
	must(check(repo, "", storeRoot, "base", "codex"))
	run("reset", "--hard", base)
	run("commit", "--allow-empty", "-m", "fixture", "-m", "Co-authored-by: Writer <noreply@anthropic.com>")
	must(check(filepath.Join(link, "nested"), "", storeRoot, "base", "codex", "claude"))
	run("reset", "--hard", base)
	run("checkout", "-q", "-b", "side")
	run("commit", "--allow-empty", "-m", "fixture", "-m", "Co-authored-by: Writer <noreply@anthropic.com>")
	run("checkout", "-q", "-B", "main", base)
	run("commit", "--allow-empty", "-m", "manual")
	run("merge", "--no-ff", "--no-edit", "side")
	must(check(repo, "", storeRoot, "base", "codex", "claude"))
	if check(repo, "", storeRoot, "missing-ref") == nil {
		t.Fatal("unreadable range was accepted")
	}
	if check(repo, "", filepath.Join(root, "missing-store"), "base") == nil {
		t.Fatal("unreadable store was accepted")
	}
}
