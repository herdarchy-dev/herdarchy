package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestWorkerSpawnPolicyInjectionAndRefusal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{
		"HOME":          home,
		"HERDR_PANE_ID": "w1:p1",
	}
	h.config(soloConfig + `
[worker]
default_model = "claude-opus-4-7"
default_effort = "xhigh"
default_permission_mode = "acceptEdits"
[naming.engines]
"claude-*" = "opus"
`)
	h.init("solo")

	var capturedStartArgs []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 {
			switch args[0] + " " + args[1] {
			case "agent list":
				return []byte(`{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","workspace_id":"w1","cwd":"/tmp","agent_status":"working"}]}}`), nil
			case "tab create":
				return []byte(`{"result":{"tab":{"tab_id":"w1:t2"},"root_pane":{"pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1"}}}`), nil
			case "pane process-info":
				return []byte(`{"result":{"process_info":{"pane_id":"w1:p2","shell_pid":100,"foreground_process_group_id":100,"foreground_processes":[{"pid":100,"name":"zsh"}]},"type":"pane_process_info"}}`), nil
			case "agent start":
				capturedStartArgs = append([]string(nil), args...)
				return []byte(`{"result":{"ok":true}}`), nil
			}
		}
		return nil, errors.New("unexpected command: " + name)
	}

	// 1. Conflicting --model override without --allow-policy-override is refused before pane creation.
	code := h.run("worker", "spawn", "w-bad", "--kind", "claude", "--json", "--", "--model", "claude-sonnet-4-6")
	var doc map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode refusal: %v (%s)", err, h.stdout.String())
	}
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	if len(capturedStartArgs) != 0 {
		t.Fatalf("policy refusal must happen before agent start, got %v", capturedStartArgs)
	}

	// 2. Spawning without explicit flags auto-injects model, effort, and permission mode.
	code, doc = h.result("worker", "spawn", "worker-opus-good", "--kind", "claude", "--task", "good")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("worker spawn failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	for _, want := range []string{"--model", "claude-opus-4-7", "--effort", "xhigh", "--permission-mode", "acceptEdits"} {
		if !slices.Contains(capturedStartArgs, want) {
			t.Fatalf("expected injected arg %q in %v", want, capturedStartArgs)
		}
	}

	// 3. Codex spawn refuses conflicting bypass flag unless --allow-policy-override is passed.
	capturedStartArgs = nil
	code = h.run("worker", "spawn", "w-codex-bad", "--kind", "codex", "--json", "--", "--dangerously-bypass-approvals-and-sandbox")
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode codex refusal: %v (%s)", err, h.stdout.String())
	}
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	if len(capturedStartArgs) != 0 {
		t.Fatalf("codex policy refusal must happen before agent start, got %v", capturedStartArgs)
	}

	// 4. --allow-policy-override permits explicit model override.
	code = h.run("worker", "spawn", "worker-opus-override", "--kind", "claude", "--task", "override", "--allow-policy-override", "--json", "--", "--model", "claude-sonnet-4-6")
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode override result: %v (%s)", err, h.stdout.String())
	}
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("override spawn failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	if !slices.Contains(capturedStartArgs, "claude-sonnet-4-6") {
		t.Fatalf("expected overridden model in %v", capturedStartArgs)
	}

	// 5. Repeated --model, Claude --dangerously-skip-permissions, and Codex -s + --approve-for-me / -c=... are all refused.
	capturedStartArgs = nil
	code = h.run("worker", "spawn", "w-dup-model", "--kind", "claude", "--json", "--", "--model", "claude-opus-4-7", "--model", "claude-sonnet-4-6")
	doc = nil
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode dup model refusal: %v", err)
	}
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	code = h.run("worker", "spawn", "w-skip-perm", "--kind", "claude", "--json", "--", "--dangerously-skip-permissions")
	doc = nil
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode skip perm refusal: %v", err)
	}
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	code = h.run("worker", "spawn", "w-codex-combo", "--kind", "codex", "--json", "--", "-s", "acceptEdits", "--approve-for-me")
	doc = nil
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode codex combo refusal: %v", err)
	}
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	code = h.run("worker", "spawn", "w-codex-effort", "--kind", "codex", "--json", "--", "-c=model_reasoning_effort=low")
	doc = nil
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode codex effort refusal: %v", err)
	}
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	if len(capturedStartArgs) != 0 {
		t.Fatalf("refused spawns must never call agent start, got %v", capturedStartArgs)
	}
}

func TestGateBashAndTextEnforcers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	denyFile := filepath.Join(home, "private-deny.txt")
	if err := os.WriteFile(denyFile, []byte("secret-internal-host\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig + "\n[worker]\ndiff_budget = 50\n[lint]\ndenylist_file = \"" + denyFile + "\"\n")
	h.init("solo")

	currentHead := "aaaa111122223333"
	diffNumstat := "10\t5\tmain.go\n"
	var seenGitArgs [][]string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "git" {
			seenGitArgs = append(seenGitArgs, append([]string(nil), args...))
			joined := strings.Join(args, " ")
			if strings.Contains(joined, "rev-parse HEAD") {
				return []byte(currentHead + "\n"), nil
			}
			if strings.Contains(joined, "remote get-url origin") {
				return []byte("https://github.com/acme/widgets.git\n"), nil
			}
			if strings.Contains(joined, "diff --numstat") {
				return []byte(diffNumstat), nil
			}
		}
		return nil, errors.New("unexpected command: " + name)
	}

	// 1. Direct `herdr agent start` and `git worktree add` are refused.
	code, doc := h.result("gate", "bash", "--command", "herdr agent start foo claude w1:p2")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	code, doc = h.result("gate", "bash", "--command", "git worktree add ../wt feat/x")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// 2. `gh pr merge` requires --match-head-commit, ACCEPT review, and HEAD-bound approval.
	code, doc = h.result("gate", "bash", "--command", "gh pr merge 25 --squash")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	code, doc = h.result("gate", "bash", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
	assertError(t, code, doc, ExitRefused, store.CodeReviewRequired)

	if err := store.Write(context.Background(), filepath.Join(h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RecordReview(store.ReviewRecord{
			GitCommonDir: "/repo/.git",
			HeadSHA:      currentHead,
			Backend:      "agy",
			Verdict:      store.VerdictAccept,
		})
		if err != nil {
			return err
		}
		_, err = tx.RecordEvidence(store.EvidenceRecord{
			Role: store.Meta, Kind: store.EvidencePR, Target: "https://github.com/o/r/pull/25",
			HeadSHA: currentHead, Status: store.EvidencePass, Summary: "green",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	code, doc = h.result("gate", "bash", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
	assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)

	// Recording a merge approval without a prior ask is refused.
	code, doc = h.result("decision", "record", "--key", "acme/widgets:pr-25:merge", "--repo", "acme/widgets#25", "--operation", "merge", "--head", currentHead, "approved")
	assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)
	code, doc = h.result("decision", "ask", "--key", "acme/widgets:pr-25:merge", "--kind", "approval", "--repo", "acme/widgets#25", "--operation", "merge", "--head", currentHead, "Merge PR #25?")
	if code != ExitOK {
		t.Fatalf("decision ask failed: exit=%d doc=%v", code, doc)
	}
	code, _ = h.result("decision", "record", "--key", "acme/widgets:pr-25:merge", "--repo", "acme/widgets#25", "--operation", "merge", "--prompt", "Merge PR #25?", "--head", currentHead, "approved")
	if code != ExitOK {
		t.Fatalf("decision record failed: %d", code)
	}
	code, doc = h.result("gate", "bash", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("expected gh pr merge allowed with matching HEAD approval & ACCEPT review, got exit=%d doc=%v", code, doc)
	}

	// 1 commit lands -> stale HEAD refused!
	oldHead := currentHead
	currentHead = "bbbb444455556666"
	code, doc = h.result("gate", "bash", "--command", "gh pr merge 25 --squash --match-head-commit "+oldHead)
	assertError(t, code, doc, ExitRefused, store.CodeApprovalStaleHead)

	// 3. Git hook bypasses are refused by gate bash.
	for _, bypass := range []string{
		"git commit --no-verify -m clean",
		"git commit -anm clean",
		"git push --no-verify origin feat/x",
		"git -c core.hooksPath=/dev/null push origin feat/x",
		`git -c "core.hooksPath=/dev/null" push origin feat/x`,
		"git config core.hooksPath /dev/null",
		"GIT_CONFIG_GLOBAL=/dev/null git push origin feat/x",
		"env -u HERDR_PANE_ID git push origin feat/x",
		"HUSKY=0 git push origin feat/x",
	} {
		code, doc = h.result("gate", "bash", "--command", bypass)
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	}
	// Chained gh pr merge without --match-head-commit on second command is refused.
	code, doc = h.result("gate", "bash", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead+" && gh pr merge 26 --squash")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// 4. Outbound PR body containing denylisted term is refused via PreToolUse stdin JSON.
	h.stdin = `{"tool_name":"Bash","tool_input":{"command":"gh pr create --title \"Test\" --body \"mentions secret-internal-host\""}}`
	code, doc = h.result("gate", "bash")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// 4b. Relative --body-file is resolved against cwd from PreToolUse payload.
	prBodyDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(prBodyDir, "pr.md"), []byte("Leaks secret-internal-host here.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.stdin = `{"tool_name":"Bash","cwd":"` + prBodyDir + `","tool_input":{"command":"gh pr create --title \"Test\" --body-file pr.md"}}`
	code, doc = h.result("gate", "bash")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// 4c. `chezmoi apply` requires apply approval.
	code, doc = h.result("gate", "bash", "--command", "chezmoi apply --init")
	assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)
	code, _ = h.result("decision", "record", "--key", "dotfiles:apply", "--operation", "apply", "--head", currentHead, "approved")
	if code != ExitOK {
		t.Fatalf("apply approval failed: %d", code)
	}
	code, doc = h.result("gate", "bash", "--command", "chezmoi apply --init")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("expected chezmoi apply allowed with approval, got exit=%d doc=%v", code, doc)
	}

	// 5. `gate text` catches denylist term and passes clean text.
	h.stdin = "This mentions secret-internal-host."
	code, doc = h.result("gate", "text")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	h.stdin = "Clean summary with no private references.\n"
	code, doc = h.result("gate", "text")
	if code != ExitOK {
		t.Fatalf("clean gate text failed: exit=%d doc=%v", code, doc)
	}

	// 6. Malformed PreToolUse JSON on stdin fails closed (ExitRefused).
	h.stdin = `{not valid json`
	code, doc = h.result("gate", "bash")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// 7. Heredoc with --title + --body-file - and combined -am flag are still linted.
	code, doc = h.result("gate", "bash", "--command", "gh pr create --title \"Clean\" --body-file - <<'EOF'\nmentions secret-internal-host\nEOF")
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	code, doc = h.result("gate", "bash", "--command", `git commit -am "mentions secret-internal-host" -m "clean"`)
	assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

	// 8. --approval-key for operation=apply cannot authorize `gh pr merge` (seed ACCEPT for currentHead first).
	if err := store.Write(context.Background(), filepath.Join(h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RecordReview(store.ReviewRecord{
			GitCommonDir: "/repo/.git",
			HeadSHA:      currentHead,
			Backend:      "agy",
			Verdict:      store.VerdictAccept,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, doc = h.result("gate", "bash", "--approval-key", "dotfiles:apply", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
	assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)

	// 9. Expanded outbound lint covers gh pr comment, gh issue create, and gh release create (--title + --notes).
	for _, leakCmd := range []string{
		`gh pr comment 25 --body "mentions secret-internal-host"`,
		`gh issue create --title "Bug" --body "mentions secret-internal-host"`,
		`gh release create v1.0.0 --title "Clean Release" --notes "mentions secret-internal-host"`,
	} {
		code, doc = h.result("gate", "bash", "--command", leakCmd)
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
	}
	_ = seenGitArgs
	_ = diffNumstat

	// 10. Malformed public config fails closed (config_invalid) in gate bash and gate text.
	badCfgPath := filepath.Join(h.configHome, "herdarchy", "herdarchy.toml")
	if err := os.WriteFile(badCfgPath, []byte("[lint\nbroken = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, doc = h.result("gate", "bash", "--command", "echo hello")
	assertError(t, code, doc, ExitError, "config_invalid")
	h.stdin = "Clean text.\n"
	code, doc = h.result("gate", "text")
	assertError(t, code, doc, ExitError, "config_invalid")
}

func TestGateMergeApprovalUsesExactRepoAndPRKey(t *testing.T) {
	t.Parallel()
	const currentHead = "aaaa111122223333"
	const expectedKey = "acme/widgets:pr-25:merge"

	newMergeHarness := func(t *testing.T) *harness {
		t.Helper()
		h := newHarness(t)
		home := filepath.Dir(h.configHome)
		h.env = map[string]string{"HOME": home}
		h.config(soloConfig)
		h.init("solo")
		h.runner.Handle = func(name string, args []string) ([]byte, error) {
			if name != "git" {
				return nil, nil
			}
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "rev-parse HEAD"):
				return []byte(currentHead + "\n"), nil
			case strings.Contains(joined, "--git-common-dir"):
				return []byte("/repo/.git\n"), nil
			case strings.Contains(joined, "remote get-url origin"):
				return []byte("https://github.com/acme/widgets.git\n"), nil
			default:
				return nil, nil
			}
		}
		if err := store.Write(context.Background(), filepath.Join(h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
			_, err := tx.RecordReview(store.ReviewRecord{
				GitCommonDir: "/repo/.git",
				HeadSHA:      currentHead,
				Backend:      "test",
				Verdict:      store.VerdictAccept,
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return h
	}

	addApproval := func(t *testing.T, h *harness, key, repoRef, head, prompt string) {
		t.Helper()
		if err := store.Write(context.Background(), filepath.Join(h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
			if _, err := tx.RecordEvidence(store.EvidenceRecord{
				Role: store.Meta, Kind: store.EvidencePR, Target: "https://github.com/acme/widgets/pull/25",
				HeadSHA: head, Status: store.EvidencePass, Summary: "green",
			}); err != nil {
				return err
			}
			if _, err := tx.RecordReview(store.ReviewRecord{
				GitCommonDir: "/repo/.git",
				HeadSHA:      head,
				Backend:      "test",
				Verdict:      store.VerdictAccept,
			}); err != nil {
				return err
			}
			if _, err := tx.AskDecision(store.DecisionRecord{
				DecisionKey:  key,
				Kind:         store.DecisionApproval,
				RepoRef:      repoRef,
				Operation:    "merge",
				HeadSHA:      head,
				Prompt:       prompt,
				GitCommonDir: "/repo/.git",
			}); err != nil {
				return err
			}
			_, err := tx.RecordDecision(store.DecisionRecord{DecisionKey: key, Answer: "approved"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("approval for another PR does not match", func(t *testing.T) {
		h := newMergeHarness(t)
		addApproval(t, h, "acme/widgets:pr-24:merge", "acme/widgets#24", currentHead, "Approve PR 24?")
		code, doc := h.result("gate", "bash", "--cwd", "/repo", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
		assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)
		message := doc["error"].(map[string]any)["message"].(string)
		if !strings.Contains(message, "no approval for this PR") || !strings.Contains(message, expectedKey) || strings.Contains(message, "HEAD") {
			t.Fatalf("message = %q, want missing approval for %s without a HEAD mismatch", message, expectedKey)
		}
	})

	t.Run("approval for another repo does not match explicit repo", func(t *testing.T) {
		h := newMergeHarness(t)
		addApproval(t, h, "acme/widgets:pr-25:merge", "acme/widgets#25", currentHead, "Approve PR 25?")
		code, doc := h.result("gate", "bash", "--cwd", "/repo", "--command", "gh pr merge 25 --repo acme/other --squash --match-head-commit "+currentHead)
		assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)
		message := doc["error"].(map[string]any)["message"].(string)
		if !strings.Contains(message, "no approval for this PR") || !strings.Contains(message, "acme/other:pr-25:merge") || strings.Contains(message, "HEAD") {
			t.Fatalf("message = %q, want missing approval for the command's repo and PR without a HEAD mismatch", message)
		}
	})

	t.Run("direct record without an ask is refused", func(t *testing.T) {
		h := newMergeHarness(t)
		code, doc := h.result("decision", "record", "--key", expectedKey, "--repo", "acme/widgets#25", "--operation", "merge", "--head", currentHead, "approved")
		assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)
		message := doc["error"].(map[string]any)["message"].(string)
		if !strings.Contains(message, expectedKey) || !strings.Contains(message, "ask") {
			t.Fatalf("message = %q, want missing ask for %s", message, expectedKey)
		}
		code, doc = h.result("gate", "bash", "--cwd", "/repo", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
		assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)
	})

	t.Run("the exact key keeps the HEAD mismatch refusal", func(t *testing.T) {
		h := newMergeHarness(t)
		addApproval(t, h, expectedKey, "acme/widgets#25", "bbbb444455556666", "Approve PR 25?")
		code, doc := h.result("gate", "bash", "--cwd", "/repo", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
		assertError(t, code, doc, ExitRefused, store.CodeApprovalStaleHead)
		message := doc["error"].(map[string]any)["message"].(string)
		if !strings.Contains(message, expectedKey) || !strings.Contains(message, "was granted for HEAD") {
			t.Fatalf("message = %q, want HEAD mismatch for the exact key %s", message, expectedKey)
		}
	})

	t.Run("the exact key and HEAD pass", func(t *testing.T) {
		h := newMergeHarness(t)
		addApproval(t, h, expectedKey, "acme/widgets#25", currentHead, "Approve PR 25?")
		code, doc := h.result("gate", "bash", "--cwd", "/repo", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
		if code != ExitOK || doc["outcome"] != "ok" {
			t.Fatalf("expected exact approval to pass, got exit=%d doc=%v", code, doc)
		}
	})

	t.Run("leading cd uses that directory origin for the PR key", func(t *testing.T) {
		const effectiveDir = "/fixture/checkout"
		const rawCwd = "/fixture/workspace"
		h := newMergeHarness(t)
		addApproval(t, h, expectedKey, "acme/widgets#25", currentHead, "Approve PR 25?")
		var headDir, remoteDir string
		h.runner.Handle = func(name string, args []string) ([]byte, error) {
			if name != "git" {
				return nil, nil
			}
			joined := strings.Join(args, " ")
			switch {
			case strings.Contains(joined, "rev-parse HEAD"):
				if strings.Contains(joined, effectiveDir) {
					headDir = effectiveDir
				}
				return []byte(currentHead + "\n"), nil
			case strings.Contains(joined, "--git-common-dir"):
				return []byte("/repo/.git\n"), nil
			case strings.Contains(joined, "remote get-url origin"):
				if strings.Contains(joined, effectiveDir) {
					remoteDir = effectiveDir
					return []byte("https://github.com/acme/widgets.git\n"), nil
				}
				return []byte("https://github.com/acme/other.git\n"), nil
			default:
				return nil, nil
			}
		}
		command := "cd " + effectiveDir + " && gh pr merge 25 --squash --match-head-commit=" + currentHead
		code, doc := h.result("gate", "bash", "--cwd", rawCwd, "--command", command)
		if code != ExitOK || doc["outcome"] != "ok" {
			t.Fatalf("expected approval from effective directory origin to pass, got exit=%d doc=%v", code, doc)
		}
		if headDir != effectiveDir || remoteDir != effectiveDir {
			t.Fatalf("merge used HEAD directory %q and origin directory %q, want %q for both", headDir, remoteDir, effectiveDir)
		}
	})
}

func TestGateBashHostAdapters(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")

	// 1. Invalid --host fails with ExitError.
	if code := h.run("gate", "bash", "--host", "unknown", "--command", "echo ok"); code != ExitError {
		t.Fatalf("invalid --host exit=%d, want 1", code)
	}

	// 2. --host claude and --host codex: quiet exit 0 on allow, exit 2 + stderr on deny.
	for _, host := range []string{hostClaude, hostCodex} {
		h.stdin = `{"tool_name":"Bash","tool_input":{"command":"git status"}}`
		if code := h.run("gate", "bash", "--host", host); code != ExitOK || h.stdout.String() != "" {
			t.Fatalf("--host %s allow: code=%d stdout=%q stderr=%q", host, code, h.stdout.String(), h.stderr.String())
		}
		h.stdin = `{"tool_name":"Bash","tool_input":{"command":"herdr agent start w1 claude w1:p2"}}`
		if code := h.run("gate", "bash", "--host", host); code != ExitRefused || !strings.Contains(h.stderr.String(), "--as worker") {
			t.Fatalf("--host %s deny: code=%d stdout=%q stderr=%q", host, code, h.stdout.String(), h.stderr.String())
		}
	}

	// 3. --host agy: parses toolCall.args.CommandLine and outputs JSON decision with exit 0.
	h.stdin = `{"toolCall":{"name":"run_command","args":{"CommandLine":"git status"}}}`
	if code := h.run("gate", "bash", "--host", hostAgy); code != ExitOK || strings.TrimSpace(h.stdout.String()) != `{"decision":"allow"}` {
		t.Fatalf("--host agy allow: code=%d stdout=%q stderr=%q", code, h.stdout.String(), h.stderr.String())
	}
	h.stdin = `{"toolCall":{"name":"run_command","args":{"CommandLine":"git push --no-verify origin feat/x"}}}`
	if code := h.run("gate", "bash", "--host", hostAgy); code != ExitOK {
		t.Fatalf("--host agy deny exit=%d, want 0 (stdout=%q stderr=%q)", code, h.stdout.String(), h.stderr.String())
	}
	var agyResp map[string]string
	if err := json.Unmarshal(h.stdout.Bytes(), &agyResp); err != nil {
		t.Fatalf("decode agy deny JSON: %v (%q)", err, h.stdout.String())
	}
	if agyResp["decision"] != "deny" || !strings.Contains(agyResp["reason"], "--no-verify") {
		t.Fatalf("unexpected agy deny payload: %+v", agyResp)
	}
}

func TestGateBashHierarchyEnforceMode(t *testing.T) {
	t.Parallel()
	cmds := []struct {
		name  string
		cmd   string
		inert string
	}{
		{name: "tab create", cmd: "herdr tab create --workspace w1", inert: "echo 'herdr tab create'"},
		{name: "workspace create", cmd: "herdr workspace create --label proj", inert: "echo 'herdr workspace create'"},
		{name: "workspace rename", cmd: "herdr workspace rename w2 topic-branch", inert: "echo 'herdr workspace rename w2 topic-branch'"},
		{name: "pane move workspace", cmd: "herdr pane move w1:p2 --workspace w2 --new-tab --no-focus", inert: "echo 'ok; herdr pane move w1:p2 --workspace w2'"},
		{name: "agent rename", cmd: "herdr agent rename old new", inert: "echo 'herdr agent rename'"},
	}

	t.Run("enforce blocks direct herdr commands unless internal or inert", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
		h.config(soloConfig + "\n[hierarchy]\nmode = \"enforce\"\n")
		h.init("solo")

		for _, tc := range cmds {
			code, doc := h.result("gate", "bash", "--command", tc.cmd)
			assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
			if tc.name == "tab create" {
				errObj := doc["error"].(map[string]any)
				if !strings.Contains(errObj["next_action"].(string), "herdarchy tab create") {
					t.Fatalf("tab create refusal next_action=%q, want hint for herdarchy tab create", errObj["next_action"])
				}
			}
			if tc.name == "workspace rename" {
				next := doc["error"].(map[string]any)["next_action"].(string)
				if !strings.Contains(next, "herdarchy role rename") || !strings.Contains(next, "herdarchy worker spawn") {
					t.Fatalf("workspace rename refusal next_action=%q, want hints for role rename and worker spawn", next)
				}
			}
			if tc.name == "pane move workspace" {
				next := doc["error"].(map[string]any)["next_action"].(string)
				if !strings.Contains(next, "herdarchy role move") {
					t.Fatalf("pane move refusal next_action=%q, want hint for herdarchy role move", next)
				}
			}

			code, doc = h.result("gate", "bash", "--command", tc.inert)
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("inert %s should be allowed in enforce mode: exit=%d doc=%v", tc.name, code, doc)
			}
		}

		for _, cmd := range []string{
			"/usr/local/bin/herdr workspace rename w2 topic-branch",
			"FOO=1 herdr workspace rename w2 topic-branch",
			"true && herdr workspace rename w2 topic-branch",
			"/usr/local/bin/herdr pane move w1:p2 --workspace=w2",
			"FOO=1 herdr pane move w1:p2 --new-workspace",
			"true && herdr pane move w1:p2 --new-workspace --no-focus",
			"herdr pane move w1:p2 \\\n  --workspace w2",
		} {
			code, doc := h.result("gate", "bash", "--command", cmd)
			assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)
		}

		for _, cmd := range []string{
			"herdarchy tab create --workspace w1 --label shell-helper --json",
			"herdarchy role rename worker-alpha worker-beta",
			"herdarchy role move lead-alpha --workspace w2",
			"herdr pane move w1:p2 --new-tab --no-focus",
			"rg 'herdr workspace rename' internal/",
			"grep 'herdr workspace rename' docs/commands.md",
			"git grep -F -e 'herdr workspace rename'",
			"git commit -m 'block herdr workspace rename'",
			"echo 'ok; herdr workspace rename w2 topic-branch'",
		} {
			code, doc := h.result("gate", "bash", "--command", cmd)
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("%q should be allowed in enforce mode: exit=%d doc=%v", cmd, code, doc)
			}
		}
		code, doc := h.result("gate", "bash", "--command", "herdarchy tab create --workspace w1 && herdr agent start w1:p9 -- claude")
		assertError(t, code, doc, ExitRefused, store.CodePolicyRefused)

		h.env["HERDARCHY_INTERNAL"] = "1"
		for _, tc := range cmds {
			code, doc := h.result("gate", "bash", "--command", tc.cmd)
			if code != ExitOK || doc["outcome"] != "ok" {
				t.Fatalf("internal %s should be allowed in enforce mode: exit=%d doc=%v", tc.name, code, doc)
			}
		}
	})

	for _, tc := range []struct {
		name string
		cfg  string
	}{
		{name: "default mode allows direct herdr commands", cfg: soloConfig},
		{name: "warn mode allows direct herdr commands", cfg: soloConfig + "\n[hierarchy]\nmode = \"warn\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
			h.config(tc.cfg)
			h.init("solo")
			for _, c := range cmds {
				code, doc := h.result("gate", "bash", "--command", c.cmd)
				if code != ExitOK || doc["outcome"] != "ok" {
					t.Fatalf("%s (%s) should be allowed: exit=%d doc=%v", c.name, tc.name, code, doc)
				}
			}
		})
	}
}
