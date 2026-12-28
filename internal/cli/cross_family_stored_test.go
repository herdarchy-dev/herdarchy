package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestStoredReviewCrossFamilyCommandGates(t *testing.T) {
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig + "\n[worker]\ndiff_budget = 500\n[review]\npublic_repo_rules = [\"github.com/herdarchy-dev/*\"]\n")
	h.init("solo")
	realExec := command.Exec{}
	runReal := func(name string, args []string) ([]byte, error) {
		if name == "herdr" && strings.Join(args, " ") == "agent list" {
			return []byte(`{"result":{"agents":[]}}`), nil
		}
		if name == "gitleaks" {
			return nil, nil
		}
		if name == "git" {
			return realExec.Run(context.Background(), name, args...)
		}
		return nil, errors.New("unexpected executable: " + name)
	}
	h.runner.Handle = runReal
	repo := filepath.Join(home, "example-repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "init", "-b", "main")
	runRealGit(t, repo, "config", "user.name", "Fixture Writer")
	runRealGit(t, repo, "config", "user.email", "fixture@example.invalid")
	runRealGit(t, repo, "remote", "add", "origin", "https://github.com/herdarchy-dev/example.git")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", "app.txt")
	runRealGit(t, repo, "commit", "-m", "base")
	base := runRealGit(t, repo, "rev-parse", "HEAD")
	runRealGit(t, repo, "checkout", "-b", "feature")
	if err := os.WriteFile(filepath.Join(repo, "app.txt"), []byte("base\nchange\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", "app.txt")
	runRealGit(t, repo, "commit", "-m", "change")
	head := runRealGit(t, repo, "rev-parse", "HEAD")
	h.env["HERDR_PANE_ID"] = "worker-pane"
	common := runRealGit(t, repo, "rev-parse", "--git-common-dir")
	if !filepath.IsAbs(common) {
		common = filepath.Join(repo, common)
	}
	bodyPath := filepath.Join(home, "pr-body.md")
	body := "## Summary\nChanges app behavior.\n"
	if err := os.WriteFile(bodyPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h.storeWrite(func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "meta-pane", AgentKind: "codex"}); err != nil {
			return err
		}
		_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-codex-feature", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "worker-pane", AgentKind: "codex", WorktreePath: repo, Workflow: store.WorkflowImplReview, State: store.RoleActive})
		return err
	})
	record := func(backend string) {
		t.Helper()
		h.storeWrite(func(tx *store.Tx) error {
			_, err := tx.RecordReview(store.ReviewRecord{GitCommonDir: common, Branch: "feature", BaseSHA: base, HeadSHA: head, Backend: backend, Verdict: store.VerdictAccept, PRBodyHash: review.HashText(body)})
			return err
		})
	}
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{Role: "worker-codex-feature", Kind: store.EvidenceRun, HeadSHA: head, Status: store.EvidencePass, Summary: "verified"})
		return err
	})
	// Record the ACCEPT with the rule off, then enable it to exercise stored reviews.
	record("codex")
	h.config(soloConfig + "\n[worker]\ndiff_budget = 500\n[review]\nrequire_different_family = true\npublic_repo_rules = [\"github.com/herdarchy-dev/*\"]\n")

	code, doc := h.result("review", "check", "--cwd", repo)
	assertError(t, code, doc, ExitRefused, "review_same_family")
	h.stdin = "refs/heads/feature " + head + " refs/heads/feature " + strings.Repeat("0", 40) + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/herdarchy-dev/example.git", "--cwd", repo)
	assertError(t, code, doc, ExitRefused, "review_same_family")
	code, doc = h.result("gate", "bash", "--cwd", repo, "--command", `gh pr create --title "Example" --body-file "`+bodyPath+`"`)
	assertError(t, code, doc, ExitRefused, "review_same_family")
	code, doc = h.result("decision", "ask", "--key", "herdarchy-dev/example:pr-7:merge", "--kind", "approval", "--repo", "herdarchy-dev/example#7", "--operation", "merge", "--head", head, "--cwd", repo, "Approve merge?")
	assertError(t, code, doc, ExitRefused, "review_same_family")
	code, doc = h.result("gate", "bash", "--cwd", repo, "--approval-key", "herdarchy-dev/example:pr-7:merge", "--command", "gh pr merge 7 --squash --match-head-commit "+head)
	assertError(t, code, doc, ExitRefused, "review_same_family")

	// A newer stored ACCEPT from another family passes the same verification paths.
	record("agy")
	code, doc = h.result("review", "check", "--cwd", repo)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("different-family review check: exit=%d doc=%v", code, doc)
	}
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/herdarchy-dev/example.git", "--cwd", repo)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("different-family pre-push: exit=%d doc=%v", code, doc)
	}
	code, doc = h.result("gate", "bash", "--cwd", repo, "--command", `gh pr create --title "Example" --body-file "`+bodyPath+`"`)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("different-family PR creation: exit=%d doc=%v", code, doc)
	}
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{Role: store.Meta, Kind: store.EvidencePR, Target: "https://github.com/herdarchy-dev/example/pull/7", HeadSHA: head, Status: store.EvidencePass, Summary: "green"})
		return err
	})
	code, doc = h.result("decision", "ask", "--key", "herdarchy-dev/example:pr-7:merge", "--kind", "approval", "--repo", "herdarchy-dev/example#7", "--operation", "merge", "--head", head, "--cwd", repo, "Approve merge?")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("different-family decision ask: exit=%d doc=%v", code, doc)
	}
	code, doc = h.result("decision", "record", "--key", "herdarchy-dev/example:pr-7:merge", "--head", head, "approved")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("record merge approval: exit=%d doc=%v", code, doc)
	}
	ghJSON, _ := json.Marshal(map[string]string{"headRefName": "feature", "headRefOid": head})
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "gh" {
			return ghJSON, nil
		}
		return runReal(name, args)
	}
	code, doc = h.result("gate", "bash", "--cwd", repo, "--approval-key", "herdarchy-dev/example:pr-7:merge", "--command", "gh pr merge 7 --squash --match-head-commit "+head)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("different-family merge: exit=%d doc=%v", code, doc)
	}

	// With a workflow role, a refused raw ACCEPT does not advance past verification.
	d, f := loadDeployment(Env{Getenv: func(key string) string {
		if value := h.env[key]; value != "" {
			return value
		}
		return map[string]string{"XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome, "HOME": home}[key]
	}, Runner: harnessRunner{delegate: h.runner}, Now: h.now})
	if f != nil {
		t.Fatal(f.message)
	}
	// Replace the latest ACCEPT with one from the implementing family again.
	record("codex")
	wf, enabled, err := workflowFor(context.Background(), Env{Runner: harnessRunner{delegate: h.runner}, Now: h.now}, d, "", "worker-pane", repo, head)
	if err != nil || !enabled || wf.reviewCheckErr == nil || wf.view.Stage == "reviewed" {
		t.Fatalf("same-family workflow review advanced: enabled=%v stage=%s reviewErr=%v err=%v", enabled, wf.view.Stage, wf.reviewCheckErr, err)
	}

	// Missing Git common directories close both direct stored-review paths.
	original := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" && strings.Contains(strings.Join(args, " "), "--git-common-dir") {
			return nil, errors.New("common directory unavailable")
		}
		return original(name, args)
	}
	code, doc = h.result("decision", "ask", "--key", "herdarchy-dev/example:pr-8:merge", "--kind", "approval", "--repo", "herdarchy-dev/example#8", "--operation", "merge", "--head", head, "--cwd", repo, "Approve merge?")
	assertError(t, code, doc, ExitRefused, "review_family_unavailable")
	code, doc = h.result("gate", "bash", "--cwd", repo, "--approval-key", "herdarchy-dev/example:pr-7:merge", "--command", "gh pr merge 7 --squash --match-head-commit "+head)
	assertError(t, code, doc, ExitRefused, "review_family_unavailable")
}
