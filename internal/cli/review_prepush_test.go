package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func runRealGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestReviewCLIAndPrePushGateEndToEnd(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "init", "-b", "main")
	runRealGit(t, repo, "config", "user.name", "Test")
	runRealGit(t, repo, "config", "user.email", "test@example.invalid")
	runRealGit(t, repo, "config", "commit.gpgsign", "false")
	runRealGit(t, repo, "remote", "add", "origin", "https://github.com/herdarchy-dev/example.git")
	os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\n"), 0o644)
	runRealGit(t, repo, "add", "app.go")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "initial")

	runRealGit(t, repo, "checkout", "-b", "feat/add-fn")
	os.WriteFile(filepath.Join(repo, "app.go"), []byte("package app\nfunc Greet() string { return \"hello\" }\n"), 0o644)
	runRealGit(t, repo, "add", "app.go")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "add Greet")
	head1 := runRealGit(t, repo, "rev-parse", "HEAD")

	// Fake agy script controlled via a state file.
	verdictFile := filepath.Join(home, "verdict.json")
	os.WriteFile(verdictFile, []byte(`{"status":"SUCCESS","structured_output":{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]}}`), 0o600)
	fakeAgy := filepath.Join(home, "fake-agy")
	os.WriteFile(fakeAgy, []byte("#!/bin/sh\ncat \""+verdictFile+"\"\n"), 0o755)
	settingsPath := filepath.Join(home, "agy-settings.json")
	os.WriteFile(settingsPath, []byte(`{}`), 0o600)

	h.env = map[string]string{"HOME": home}
	h.config(soloConfig + `
[worker]
diff_budget = 50

[review]
default_backend = "agy"
gitleaks = false
public_repo_rules = ["github.com/herdarchy-dev/*"]
private_repo_rules = ["github.com/org/private-*"]

[review.agy]
command = "` + fakeAgy + `"
model = "test-model"
settings_file = "` + settingsPath + `"
`)
	h.init("solo")

	realExec := command.Exec{}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" {
			if len(args) >= 2 && args[0] == "pane" && args[1] == "list" {
				return []byte(`{"result":{"panes":[]}}`), nil
			}
			return []byte(`{"result":{"agents":[]}}`), nil
		}
		return realExec.Run(context.Background(), name, args...)
	}

	// 1. Manual push (no agent env) passes through gate pre-push.
	h.stdin = "refs/heads/feat/add-fn " + head1 + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc := h.result("gate", "pre-push", "origin", "https://github.com/herdarchy-dev/example.git", "--cwd", repo)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("expected manual push passthrough, got exit=%d doc=%v", code, doc)
	}

	// 2. Agent push to default branch (main) is refused.
	h.env["HERDR_PANE_ID"] = "w1:p1"
	h.stdin = "refs/heads/main " + head1 + " refs/heads/main " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/herdarchy-dev/example.git", "--cwd", repo)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// 3. Agent push to public repo WITHOUT ACCEPT review is refused.
	h.stdin = "refs/heads/feat/add-fn " + head1 + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/herdarchy-dev/example.git", "--cwd", repo)
	assertError(t, code, doc, ExitRefused, store.CodeReviewRequired)

	// 4. Agent push to PRIVATE repo skips push-time review gate.
	h.stdin = "refs/heads/feat/add-fn " + head1 + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/org/private-app.git", "--cwd", repo)
	if code != ExitOK {
		t.Fatalf("expected private repo pre-push allowed without review, got exit=%d doc=%v", code, doc)
	}

	// 5. Run `herdarchy review` with --pr-body draft -> records ACCEPT & pr_body_hash -> public pre-push ALLOWED!
	prBodyPath := filepath.Join(home, "pr-body.md")
	os.WriteFile(prBodyPath, []byte("## Summary\nAdds Greet().\n"), 0o600)
	code, doc = h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Add Greet() helper", "--pr-body", prBodyPath)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("herdarchy review ACCEPT failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}

	h.stdin = "refs/heads/feat/add-fn " + head1 + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/herdarchy-dev/example.git", "--cwd", repo)
	if code != ExitOK {
		t.Fatalf("expected public pre-push allowed after ACCEPT, got exit=%d doc=%v", code, doc)
	}

	// 6. `gh pr create` with mismatched body is refused; matching body is allowed!
	code, doc = h.result("gate", "bash", "--cwd", repo, "--command", `gh pr create --title "Add Greet" --body "Different unreviewed body"`)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	code, doc = h.result("gate", "bash", "--cwd", repo, "--command", `gh pr create --title "Add Greet" --body-file "`+prBodyPath+`"`)
	if code != ExitOK {
		t.Fatalf("expected gh pr create with matching reviewed draft allowed, got exit=%d doc=%v", code, doc)
	}

	// 7. Rebase onto advanced main with zero patch change -> range-diff carry-over ALLOWS pre-push!
	runRealGit(t, repo, "checkout", "main")
	os.WriteFile(filepath.Join(repo, "DOCS.md"), []byte("unrelated\n"), 0o644)
	runRealGit(t, repo, "add", "DOCS.md")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "docs")
	runRealGit(t, repo, "checkout", "feat/add-fn")
	runRealGit(t, repo, "rebase", "main")
	head2 := runRealGit(t, repo, "rev-parse", "HEAD")

	h.stdin = "refs/heads/feat/add-fn " + head2 + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/herdarchy-dev/example.git", "--cwd", repo)
	if code != ExitOK {
		t.Fatalf("expected range-diff carry-over pre-push allowed, got exit=%d doc=%v", code, doc)
	}

	// 8. A REJECT verdict exits 2, preserves review/findings in --json data, and invalidates acceptance on head2.
	os.WriteFile(verdictFile, []byte(`{"status":"SUCCESS","structured_output":{"verdict":"REJECT","deletion_opportunity":"Drop Greet","findings":[{"severity":"blocker","location":"app.go:2","impact":"missing doc","evidence":"no comment"}]}}`), 0o600)
	code, doc = h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Add Greet() helper")
	if code != ExitRefused {
		t.Fatalf("expected exit %d on REJECT, got %d doc=%v", ExitRefused, code, doc)
	}
	errObj, _ := doc["error"].(map[string]any)
	if errObj["code"] != store.CodeReviewRejected {
		t.Fatalf("expected error code %s, got %v", store.CodeReviewRejected, errObj)
	}
	if dataMap, ok := doc["data"].(map[string]any); !ok || dataMap["review"] == nil {
		t.Fatalf("expected REJECT --json to preserve review data/findings, got %v", doc["data"])
	}

	// 8b. Partial-diff bypass via `--base HEAD~1` is refused by `review check` / `pre-push`!
	os.WriteFile(filepath.Join(repo, "second.go"), []byte("package app\nfunc Second() {}\n"), 0o644)
	runRealGit(t, repo, "add", "second.go")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "second commit")
	head3 := runRealGit(t, repo, "rev-parse", "HEAD")
	os.WriteFile(verdictFile, []byte(`{"status":"SUCCESS","structured_output":{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]}}`), 0o600)
	code, doc = h.result("review", "--cwd", repo, "--base", "HEAD~1", "--criteria-text", "Only inspect second commit")
	if code != ExitOK {
		t.Fatalf("review --base HEAD~1 failed: %d %v", code, doc)
	}
	h.stdin = "refs/heads/feat/add-fn " + head3 + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/herdarchy-dev/example.git", "--cwd", repo)
	assertError(t, code, doc, ExitRefused, store.CodeReviewRequired)

	// Re-review against real base (main) -> pre-push succeeds, and reset head2 to head3 for subsequent checks.
	code, doc = h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Add Greet and Second")
	if code != ExitOK {
		t.Fatalf("review --base main failed: %d %v", code, doc)
	}
	// Public gh pr create without --pr-body reviewed is refused fail-closed!
	code, doc = h.result("gate", "bash", "--cwd", repo, "--command", `gh pr create --title "Add" --body "Unreviewed body"`)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	head2 = head3

	// 9. Tracked worker with open parent ask cannot override --criteria-text.
	if err := store.Write(context.Background(), filepath.Join(h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.RegisterRole(store.RoleRecord{Role: "w-rev", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w1:p1", State: store.RoleActive}); err != nil {
			return err
		}
		due := h.now().Add(30 * time.Minute)
		_, err := tx.Send(store.Message{From: "meta", To: "w-rev", Kind: store.KindAsk, Due: &due, Body: "Locked parent criteria from meta"}, "meta")
		if err == nil {
			_, err = tx.Deliver("w-rev", "test")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" {
			return []byte(`{"result":{"agents":[{"name":"w-rev","pane_id":"w1:p1","agent":"codex","agent_status":"working"}]}}`), nil
		}
		return realExec.Run(context.Background(), name, args...)
	}
	code, doc = h.result("review", "--cwd", repo, "--base", "main", "--criteria-text", "Fake weak criteria")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// Without --criteria-text, worker review automatically uses parent ask and succeeds when reviewer accepts!
	os.WriteFile(verdictFile, []byte(`{"status":"SUCCESS","structured_output":{"verdict":"ACCEPT","deletion_opportunity":"None","findings":[]}}`), 0o600)
	code, doc = h.result("review", "--cwd", repo, "--base", "main")
	if code != ExitOK {
		t.Fatalf("expected worker review using locked parent ask to succeed, got exit=%d doc=%v", code, doc)
	}

	// 10. Gitleaks failure blocks pre-push when enabled.
	h.config(soloConfig + `
[review]
gitleaks = true
private_repo_rules = ["github.com/org/private-*"]
`)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "gitleaks" {
			return []byte("leaks found: 1"), errors.New("exit status 1")
		}
		return realExec.Run(context.Background(), name, args...)
	}
	h.stdin = "refs/heads/feat/add-fn " + head2 + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/org/private-app.git", "--cwd", repo)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// 10b. Added-line budget exceeded refuses pre-push unless HEAD-bound large_diff approval exists.
	h.config(soloConfig + `
[worker]
diff_budget = 1

[review]
gitleaks = false
private_repo_rules = ["github.com/org/private-*"]
`)
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		return realExec.Run(context.Background(), name, args...)
	}
	// Make a 3-line addition on feat/add-fn so it exceeds diff_budget=1.
	os.WriteFile(filepath.Join(repo, "big.go"), []byte("package app\n// line 1\n// line 2\n// line 3\n"), 0o644)
	runRealGit(t, repo, "add", "big.go")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "add big.go")
	headBig := runRealGit(t, repo, "rev-parse", "HEAD")

	h.stdin = "refs/heads/feat/add-fn " + headBig + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/org/private-app.git", "--cwd", repo)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	errInfo, _ := doc["error"].(map[string]any)
	if message, _ := errInfo["message"].(string); !strings.Contains(message, "added lines") {
		t.Fatalf("refusal message = %q, want added-line count", message)
	}

	code, _ = h.result("decision", "record", "--key", "push:big", "--operation", "large_diff", "--head", headBig, "approved")
	if code != ExitOK {
		t.Fatalf("large_diff decision record failed: %d", code)
	}
	h.stdin = "refs/heads/feat/add-fn " + headBig + " refs/heads/feat/add-fn " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/org/private-app.git", "--cwd", repo)
	if code != ExitOK {
		t.Fatalf("expected pre-push allowed with large_diff approval, got exit=%d doc=%v", code, doc)
	}

	// 11. `review hook-guard` allows inside repo and denies outside path.
	insidePayload, _ := json.Marshal(map[string]any{"toolCall": map[string]any{"name": "read_file", "args": map[string]any{"Path": filepath.Join(repo, "app.go")}}})
	h.stdin = string(insidePayload)
	if code := h.run("review", "hook-guard", "--repo", repo); code != ExitOK {
		t.Fatalf("hook-guard inside exit=%d", code)
	}
	if !strings.Contains(h.stdout.String(), `"decision":"allow"`) {
		t.Fatalf("expected allow for inside path, got %s", h.stdout.String())
	}
	outsidePayload, _ := json.Marshal(map[string]any{"toolCall": map[string]any{"name": "read_file", "args": map[string]any{"Path": settingsPath}}})
	h.stdin = string(outsidePayload)
	if code := h.run("review", "hook-guard", "--repo", repo); code != ExitOK {
		t.Fatalf("hook-guard outside exit=%d", code)
	}
	if !strings.Contains(h.stdout.String(), `"decision":"deny"`) {
		t.Fatalf("expected deny for outside path, got %s", h.stdout.String())
	}
}

func TestPrePushAddedLineBudgetIgnoresDeletionsAndBinaryRows(t *testing.T) {
	h := newHarness(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(root, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "init", "-b", "main")
	runRealGit(t, repo, "config", "user.name", "Test")
	runRealGit(t, repo, "config", "user.email", "test@example.invalid")
	runRealGit(t, repo, "config", "commit.gpgsign", "false")
	runRealGit(t, repo, "remote", "add", "origin", "https://github.com/org/private-example.git")

	var oldLines strings.Builder
	for i := 0; i < 30; i++ {
		oldLines.WriteString("old line\n")
	}
	if err := os.WriteFile(filepath.Join(repo, "delete.txt"), []byte(oldLines.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "mixed.txt"), []byte(oldLines.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "binary.bin"), []byte{0, 1, 2, 3}, 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", ".")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "baseline")
	runRealGit(t, repo, "checkout", "-b", "feat/added-line-budget")

	if err := os.Remove(filepath.Join(repo, "delete.txt")); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", "-A")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "delete file")

	realExec := command.Exec{}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" {
			return []byte(`{"result":{"agents":[]}}`), nil
		}
		return realExec.Run(context.Background(), name, args...)
	}
	h.env = map[string]string{"HOME": root, "HERDR_PANE_ID": "w1:p1"}
	h.config(soloConfig + `
[worker]
diff_budget = 1

[review]
gitleaks = false
private_repo_rules = ["github.com/org/private-*"]
`)
	h.init("solo")

	head := runRealGit(t, repo, "rev-parse", "HEAD")
	h.stdin = "refs/heads/feat/added-line-budget " + head + " refs/heads/feat/added-line-budget " + zeroGitOID + "\n"
	code, doc := h.result("gate", "pre-push", "origin", "https://github.com/org/private-example.git", "--cwd", repo)
	if code != ExitOK {
		t.Fatalf("deletion-only change should pass added-line budget: exit=%d doc=%v", code, doc)
	}

	if err := os.WriteFile(filepath.Join(repo, "mixed.txt"), []byte("new line 1\nnew line 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "binary.bin"), []byte{0, 4, 5, 6}, 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", ".")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "replace text and binary")
	base := runRealGit(t, repo, "merge-base", "main", "HEAD")
	addedLines, ok := measureRangeDiffAddedLines(context.Background(), realExec, repo, base, "HEAD")
	if !ok || addedLines != 2 {
		t.Fatalf("measureRangeDiffAddedLines() = %d, %v; want 2 added lines", addedLines, ok)
	}

	// lint.max_diff_lines is an override for the same pre-push added-line budget.
	h.config(soloConfig + `
[worker]
diff_budget = 1

[lint]
max_diff_lines = 2

[review]
gitleaks = false
private_repo_rules = ["github.com/org/private-*"]
`)
	head = runRealGit(t, repo, "rev-parse", "HEAD")
	h.stdin = "refs/heads/feat/added-line-budget " + head + " refs/heads/feat/added-line-budget " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/org/private-example.git", "--cwd", repo)
	if code != ExitOK {
		t.Fatalf("2 additions with deletions and a binary row should pass budget 2: exit=%d doc=%v", code, doc)
	}

	if err := os.WriteFile(filepath.Join(repo, "mixed.txt"), []byte("new line 1\nnew line 2\nnew line 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", "mixed.txt")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "add one more line")
	head = runRealGit(t, repo, "rev-parse", "HEAD")
	h.stdin = "refs/heads/feat/added-line-budget " + head + " refs/heads/feat/added-line-budget " + zeroGitOID + "\n"
	code, doc = h.result("gate", "pre-push", "origin", "https://github.com/org/private-example.git", "--cwd", repo)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	errInfo, _ := doc["error"].(map[string]any)
	if message, _ := errInfo["message"].(string); !strings.Contains(message, "3 added lines") {
		t.Fatalf("refusal message = %q, want added-line count", message)
	}
}

func newPrePushAddedLineBudgetFixture(t *testing.T, deletedLines, addedLines int) (*harness, string, string) {
	t.Helper()

	h := newHarness(t)
	repo := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "init", "-b", "main")
	runRealGit(t, repo, "config", "user.name", "Test")
	runRealGit(t, repo, "config", "user.email", "test@example.invalid")
	runRealGit(t, repo, "config", "commit.gpgsign", "false")
	runRealGit(t, repo, "remote", "add", "origin", "https://github.com/org/private-example.git")
	if err := os.WriteFile(filepath.Join(repo, "baseline.txt"), []byte("baseline\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if deletedLines > 0 {
		if err := os.WriteFile(filepath.Join(repo, "deleted.txt"), []byte(strings.Repeat("old line\n", deletedLines)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runRealGit(t, repo, "add", ".")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "baseline")
	runRealGit(t, repo, "checkout", "-b", "feat/added-line-budget-boundary")
	if deletedLines > 0 {
		if err := os.Remove(filepath.Join(repo, "deleted.txt")); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(repo, "added.txt"), []byte(strings.Repeat("new line\n", addedLines)), 0o644); err != nil {
		t.Fatal(err)
	}
	runRealGit(t, repo, "add", "-A")
	runRealGit(t, repo, "commit", "--no-verify", "-m", "change line counts")
	head := runRealGit(t, repo, "rev-parse", "HEAD")

	realExec := command.Exec{}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" {
			return []byte(`{"result":{"agents":[]}}`), nil
		}
		return realExec.Run(context.Background(), name, args...)
	}
	h.env = map[string]string{"HOME": t.TempDir(), "HERDR_PANE_ID": "w1:p1"}
	h.config(soloConfig + `
[worker]
diff_budget = 400

[review]
gitleaks = false
private_repo_rules = ["github.com/org/private-*"]
`)
	h.init("solo")
	return h, repo, head
}

func runAddedLineBudgetPrePush(h *harness, repo, head string) (int, map[string]any) {
	h.t.Helper()
	h.stdin = "refs/heads/feat/added-line-budget-boundary " + head + " refs/heads/feat/added-line-budget-boundary " + zeroGitOID + "\n"
	return h.result("gate", "pre-push", "origin", "https://github.com/org/private-example.git", "--cwd", repo)
}

func TestPrePushAddedLineBudgetAllows390AddedAnd100Deleted(t *testing.T) {
	h, repo, head := newPrePushAddedLineBudgetFixture(t, 100, 390)
	code, doc := runAddedLineBudgetPrePush(h, repo, head)
	if code != ExitOK {
		t.Fatalf("+390/-100 diff should pass the 400 added-line budget: exit=%d doc=%v", code, doc)
	}
}

func TestPrePushAddedLineBudgetRefuses401AddedAndZeroDeleted(t *testing.T) {
	h, repo, head := newPrePushAddedLineBudgetFixture(t, 0, 401)
	code, doc := runAddedLineBudgetPrePush(h, repo, head)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	errInfo, _ := doc["error"].(map[string]any)
	if message, _ := errInfo["message"].(string); !strings.Contains(message, "401 added lines (budget 400)") {
		t.Fatalf("refusal message = %q, want the +401 count and budget", message)
	}
}

func TestPrePushAddedLineBudgetApprovalAllows401AddedAndZeroDeleted(t *testing.T) {
	h, repo, head := newPrePushAddedLineBudgetFixture(t, 0, 401)
	code, doc := runAddedLineBudgetPrePush(h, repo, head)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	code, doc = h.result("decision", "record", "--key", "push:added-line-boundary", "--operation", "large_diff", "--head", head, "approved")
	if code != ExitOK {
		t.Fatalf("large_diff approval record failed: exit=%d doc=%v", code, doc)
	}
	code, doc = runAddedLineBudgetPrePush(h, repo, head)
	if code != ExitOK {
		t.Fatalf("+401/-0 diff should pass with a HEAD-bound approval: exit=%d doc=%v", code, doc)
	}
}
