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
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestWorkerSpawnPolicyInjectionAndRefusal(t *testing.T) {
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
	code, doc = h.result("worker", "spawn", "w-good", "--kind", "claude")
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
	code = h.run("worker", "spawn", "w-override", "--kind", "claude", "--allow-policy-override", "--json", "--", "--model", "claude-sonnet-4-6")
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
		return err
	}); err != nil {
		t.Fatal(err)
	}

	code, doc = h.result("gate", "bash", "--command", "gh pr merge 25 --squash --match-head-commit "+currentHead)
	assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)

	code, _ = h.result("decision", "record", "--key", "pr-25:merge", "--operation", "merge", "--head", currentHead, "approved")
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

func TestCaptureSweepBlocksHandoffCommitUntilDisposedAndRunsOnCompact(t *testing.T) {
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{
		"HOME":          home,
		"HERDR_PANE_ID": "w1:p1",
	}
	h.config(soloConfig)
	h.init("solo")

	transcript := filepath.Join(home, "session.jsonl")
	if err := os.WriteFile(transcript, []byte(
		`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"Normal discussion line."}]}}`+"\n"+
			`{"type":"tool_result","tool_use_id":"t1","payload":{"tool":"read_file","raw":"TODO: noise inside tool result should be skipped"}}`+"\n"+
			`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"TODO: follow up on launchd plist verification later.\nOPEN QUESTION: should patrol notify on weekends?"}]}}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	h.answer(`{"result":{"agents":[`+
		`{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"working"},`+
		`{"name":"","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"idle"}`+
		`]}}`, nil)

	// 1. SessionStart with source=compact triggers best-effort capture sweep on transcript_path!
	h.stdin = `{"session_id":"s1","source":"compact","transcript_path":"` + transcript + `"}`
	if code := h.run("mail", "hook", "start", "--host", "claude"); code != ExitOK {
		t.Fatalf("compact start hook exit=%d stderr=%s", code, h.stderr.String())
	}

	code, doc := h.result("capture", "list", "--role", store.Meta)
	if code != ExitOK {
		t.Fatalf("capture list exit=%d", code)
	}
	cands := doc["data"].(map[string]any)["candidates"].([]any)
	if len(cands) != 2 {
		t.Fatalf("expected 2 capture candidates from compact sweep, got %+v", cands)
	}
	candID1 := cands[0].(map[string]any)["candidate_id"].(string)
	candID2 := cands[1].(map[string]any)["candidate_id"].(string)

	// 2. Prepare + stage handoff for meta -> commit is REFUSED (capture_unresolved) while candidates are open!
	code, doc = h.result("handoff", "prepare", "--role", store.Meta, "--target-kind", "codex", "--transcript", transcript)
	if code != ExitOK {
		t.Fatalf("handoff prepare exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	handoffID := doc["data"].(map[string]any)["handoff_id"].(string)

	// 2b. A second handoff prepare with a brand new transcript must be refused BEFORE mutating capture_candidates!
	transcript2 := filepath.Join(home, "session2.jsonl")
	if err := os.WriteFile(transcript2, []byte(`{"type":"assistant","text":"TODO: session 2 commitment"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, doc = h.result("handoff", "prepare", "--role", store.Meta, "--target-kind", "codex", "--transcript", transcript2)
	assertError(t, code, doc, ExitRefused, store.CodeHandoffInvalid)

	code, doc = h.result("capture", "list", "--role", store.Meta)
	if len(doc["data"].(map[string]any)["candidates"].([]any)) != 2 {
		t.Fatalf("refused handoff prepare must not mutate capture_candidates, got %+v", doc)
	}

	// 2c. Unreadable --transcript returns invalid_invocation (not store_corrupt).
	code, doc = h.result("capture", "sweep", "--role", store.Meta, "--transcript", filepath.Join(home, "missing.jsonl"))
	assertError(t, code, doc, ExitError, "invalid_invocation")

	code, doc = h.result("handoff", "stage", "--id", handoffID, "--pane", "w1:p2")
	if code != ExitOK {
		t.Fatalf("handoff stage exit=%d doc=%v", code, doc)
	}

	code, doc = h.result("handoff", "commit", "--id", handoffID)
	assertError(t, code, doc, ExitRefused, store.CodeCaptureUnresolved)

	// 3. Dispose one candidate via `capture link` and the other via `capture dismiss` -> handoff commit now SUCCEEDS!
	code, doc = h.result("capture", "link", candID1, "--to", "task-launchd")
	if code != ExitOK {
		t.Fatalf("capture link exit=%d doc=%v", code, doc)
	}
	code, doc = h.result("capture", "dismiss", candID2, "--reason", "not needed")
	if code != ExitOK {
		t.Fatalf("capture dismiss exit=%d doc=%v", code, doc)
	}

	code, doc = h.result("handoff", "commit", "--id", handoffID)
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("handoff commit after capture disposal failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}

	// 4. Sweeping a second session transcript for the same role does NOT collide with session 1 spans!
	code, doc = h.result("capture", "sweep", "--role", store.Meta, "--transcript", transcript2)
	if code != ExitOK {
		t.Fatalf("session 2 capture sweep failed: exit=%d doc=%v", code, doc)
	}
	if int(doc["data"].(map[string]any)["open_count"].(float64)) != 1 {
		t.Fatalf("expected 1 new open candidate from session 2 (no cross-session span collision), got %+v", doc)
	}
}

func TestCaptureExtractorEmptySummaryAndTimeoutFallback(t *testing.T) {
	t.Run("empty summary item is skipped without aborting valid items", func(t *testing.T) {
		h := newHarness(t)
		home := filepath.Dir(h.configHome)
		h.env = map[string]string{"HOME": home}
		h.config(soloConfig + "\n[capture]\ncommand = '''printf '{\"candidates\":[{\"source_span\":\"s1\",\"summary\":\"\"},{\"source_span\":\"s2\",\"summary\":\"valid item\"}]}' '''\n")
		h.init("solo")

		transcript := filepath.Join(home, "t.jsonl")
		if err := os.WriteFile(transcript, []byte("hello\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, doc := h.result("capture", "sweep", "--role", store.Meta, "--transcript", transcript)
		if code != ExitOK {
			t.Fatalf("capture sweep with custom extractor failed: exit=%d doc=%v", code, doc)
		}
		if int(doc["data"].(map[string]any)["open_count"].(float64)) != 1 {
			t.Fatalf("expected 1 valid candidate persisted, got %+v", doc)
		}
	})

	t.Run("extractor timeout falls back to deterministic extraction with live write ctx", func(t *testing.T) {
		h := newHarness(t)
		home := filepath.Dir(h.configHome)
		h.env = map[string]string{"HOME": home}
		h.config(soloConfig + "\n[capture]\ncommand = \"sleep 5; true\"\n")
		h.init("solo")

		transcript := filepath.Join(home, "slow.jsonl")
		if err := os.WriteFile(transcript, []byte(`{"text":"TODO: fallback must persist"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		defer cancel()
		h.ctx = ctx
		code, doc := h.result("capture", "sweep", "--role", store.Meta, "--transcript", transcript)
		if code != ExitOK {
			t.Fatalf("fallback after extractor timeout failed: exit=%d doc=%v", code, doc)
		}
		if int(doc["data"].(map[string]any)["open_count"].(float64)) != 1 {
			t.Fatalf("expected 1 fallback candidate persisted, got %+v", doc)
		}
	})
}

func TestGateBashHostAdapters(t *testing.T) {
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
