package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const mergeGateApprovalKey = "example-org/example-repo:pr-7:merge"

type mergeGateFixture struct {
	h         *harness
	repo      string
	oldBase   string
	oldHead   string
	base      string
	head      string
	commonDir string
	ghJSON    []byte
	ghErr     error
	ghArgs    []string
}

func newMergeGateFixture(t *testing.T) *mergeGateFixture {
	t.Helper()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig + "\n[worker]\ndiff_budget = 500\n")
	h.init("solo")

	repo := filepath.Join(home, "example-repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "init", "-b", "main")
	runRealGit(t, repo, "config", "user.name", "Test")
	runRealGit(t, repo, "config", "user.email", "test@example.invalid")
	runRealGit(t, repo, "config", "commit.gpgsign", "false")
	runRealGit(t, repo, "remote", "add", "origin", "https://github.com/example-org/example-repo.git")
	writeAndCommit := func(name, content, message string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(repo, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		runRealGit(t, repo, "add", name)
		runRealGit(t, repo, "commit", "--no-verify", "-m", message)
		return runRealGit(t, repo, "rev-parse", "HEAD")
	}
	writeAndCommit("app.txt", "initial\n", "initial")
	oldBase := runRealGit(t, repo, "rev-parse", "HEAD")
	runRealGit(t, repo, "checkout", "-b", "feature/pr-head")
	oldHead := writeAndCommit("app.txt", "initial\nchange\n", "feature")
	runRealGit(t, repo, "checkout", "main")
	writeAndCommit("docs.txt", "unrelated\n", "advance base")
	runRealGit(t, repo, "checkout", "feature/pr-head")
	runRealGit(t, repo, "rebase", "main")
	head := runRealGit(t, repo, "rev-parse", "HEAD")
	commonDir := runRealGit(t, repo, "rev-parse", "--git-common-dir")
	base := runRealGit(t, repo, "merge-base", "main", "HEAD")
	if !filepath.IsAbs(commonDir) {
		commonDir = filepath.Join(repo, commonDir)
	}
	fx := &mergeGateFixture{h: h, repo: repo, oldBase: oldBase, oldHead: oldHead, base: base, head: head, commonDir: commonDir}
	realExec := command.Exec{}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "gh" {
			fx.ghArgs = append([]string(nil), args...)
			return fx.ghJSON, fx.ghErr
		}
		return realExec.Run(context.Background(), name, args...)
	}
	fx.setPR("feature/pr-head", head)
	return fx
}

func (f *mergeGateFixture) setPR(branch, head string) {
	f.ghJSON, _ = json.Marshal(map[string]string{"headRefName": branch, "headRefOid": head})
	f.ghErr = nil
}

func (f *mergeGateFixture) addReview(t *testing.T, branch, base, head string) {
	t.Helper()
	if err := store.Write(context.Background(), filepath.Join(f.h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, f.h.now(), func(tx *store.Tx) error {
		_, err := tx.RecordReview(store.ReviewRecord{
			GitCommonDir: f.commonDir,
			Branch:       branch,
			BaseSHA:      base,
			HeadSHA:      head,
			Backend:      "agy",
			Verdict:      store.VerdictAccept,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func (f *mergeGateFixture) addMergeApproval(t *testing.T) {
	t.Helper()
	if err := store.Write(context.Background(), filepath.Join(f.h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, f.h.now(), func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{
			Role: store.Meta, Kind: store.EvidencePR,
			Target:  "https://github.com/example-org/example-repo/pull/7",
			HeadSHA: f.head, Status: store.EvidencePass, Summary: "all PR checks passed",
		})
		return err
	}); err != nil {
		t.Fatalf("seed passing PR evidence: %v", err)
	}
	code, doc := f.h.result("decision", "ask", "--key", mergeGateApprovalKey, "--kind", "approval", "--repo", "example-org/example-repo#7", "--operation", "merge", "--head", f.head, "--cwd", f.repo, "Approve merge of PR #7?")
	if code != ExitOK {
		t.Fatalf("ask for merge approval: exit=%d doc=%v", code, doc)
	}
	code, doc = f.h.result("decision", "record", "--key", mergeGateApprovalKey, "--head", f.head, "approved")
	if code != ExitOK {
		t.Fatalf("record merge approval: exit=%d doc=%v", code, doc)
	}
	// The gate must use the PR's head branch from GitHub, not this local branch.
	runRealGit(t, f.repo, "branch", "-m", "merge-7")
}

func (f *mergeGateFixture) runGate() (int, map[string]any) {
	return f.h.result("gate", "bash", "--cwd", f.repo, "--approval-key", mergeGateApprovalKey, "--command",
		fmt.Sprintf("gh pr merge 7 --squash --match-head-commit %s", f.head))
}

func (f *mergeGateFixture) assertPRViewQueried(t *testing.T) {
	t.Helper()
	joined := strings.Join(f.ghArgs, " ")
	if len(f.ghArgs) == 0 || !strings.Contains(joined, "pr view 7") {
		t.Fatalf("gate did not query PR metadata: args=%v", f.ghArgs)
	}
	if !strings.Contains(joined, "--repo example-org/example-repo") {
		t.Fatalf("gh pr view did not use the origin repository: args=%v", f.ghArgs)
	}
	if !strings.Contains(joined, "headRefName,headRefOid") {
		t.Fatalf("gh pr view did not request head branch and oid: args=%v", f.ghArgs)
	}
}

func TestGateMergeUsesPRHeadBranchForRebaseCarryOver(t *testing.T) {
	fx := newMergeGateFixture(t)
	fx.addReview(t, "feature/pr-head", fx.oldBase, fx.oldHead)
	fx.addMergeApproval(t)

	code, doc := fx.runGate()
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("expected unchanged rebase review to allow merge, got exit=%d doc=%v", code, doc)
	}
	fx.assertPRViewQueried(t)
}

func TestGateMergeGHFailureFallsBackToCwdBranch(t *testing.T) {
	fx := newMergeGateFixture(t)
	fx.addReview(t, "feature/pr-head", fx.oldBase, fx.oldHead)
	fx.addMergeApproval(t)
	fx.ghErr = errors.New("gh unavailable")

	code, doc := fx.runGate()
	assertError(t, code, doc, ExitRefused, store.CodeReviewRequired)
	fx.assertPRViewQueried(t)
}

func TestGateMergeRefusesPRHeadOIDMismatch(t *testing.T) {
	fx := newMergeGateFixture(t)
	fx.addReview(t, "feature/pr-head", fx.oldBase, fx.oldHead)
	fx.addReview(t, "feature/pr-head", fx.base, fx.head)
	fx.addMergeApproval(t)
	fx.setPR("feature/pr-head", strings.Repeat("f", 40))

	code, doc := fx.runGate()
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	errObj, _ := doc["error"].(map[string]any)
	if !strings.Contains(fmt.Sprint(errObj["message"]), "does not match current HEAD") {
		t.Fatalf("expected clear PR head mismatch message, got %v", errObj)
	}
	fx.assertPRViewQueried(t)
}

func TestGateMergeExactHeadAcceptStillAllows(t *testing.T) {
	fx := newMergeGateFixture(t)
	fx.addReview(t, "feature/pr-head", fx.base, fx.head)
	fx.addMergeApproval(t)

	code, doc := fx.runGate()
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("expected exact-HEAD ACCEPT to allow merge, got exit=%d doc=%v", code, doc)
	}
	fx.assertPRViewQueried(t)
}

func TestExtractGHPRMergeRef(t *testing.T) {
	for _, tt := range []struct {
		command string
		want    string
	}{
		{command: "gh pr merge 7 --squash", want: "7"},
		{command: "gh pr merge https://github.com/example-org/example-repo/pull/7 --squash", want: "https://github.com/example-org/example-repo/pull/7"},
		{command: "gh pr merge feature/pr-head --match-head-commit abc", want: "feature/pr-head"},
		{command: "gh pr merge --match-head-commit abc 7 --squash", want: "7"},
		{command: "gh pr merge --match-head-commit abc --squash", want: ""},
	} {
		t.Run(tt.command, func(t *testing.T) {
			if got := extractGHPRMergeRef(tt.command); got != tt.want {
				t.Fatalf("extractGHPRMergeRef(%q) = %q, want %q", tt.command, got, tt.want)
			}
		})
	}
}
