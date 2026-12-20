package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestEvidenceExecTimeout(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	getenv := func(key string) string {
		switch key {
		case "HOME":
			return filepath.Dir(h.configHome)
		case "XDG_CONFIG_HOME":
			return h.configHome
		case "XDG_STATE_HOME":
			return h.stateHome
		default:
			return ""
		}
	}
	var stdout, stderr bytes.Buffer
	run := func(args ...string) (int, string) {
		t.Helper()
		stdout.Reset()
		stderr.Reset()
		code := Run(context.Background(), args, Env{
			Stdin:  strings.NewReader(""),
			Stdout: &stdout,
			Stderr: &stderr,
			Getenv: getenv,
			// A short runner limit proves the evidence deadline takes precedence
			// over the shared limit used by herdr-bound commands.
			Runner: command.Exec{Timeout: 30 * time.Millisecond},
			Now:    func() time.Time { return clock },
		})
		return code, stdout.String() + stderr.String()
	}

	code, output := run("evidence", "run", "--timeout", "200ms", "--role", "timeout-test", "--head", "deadbeef", "--json", "--", "sh", "-c", "sleep 0.06; printf ok")
	if code != ExitOK || !strings.Contains(output, `"status":"pass"`) {
		t.Fatalf("command exceeding the Runner limit should pass under --timeout: exit=%d output=%s", code, output)
	}

	code, output = run("evidence", "deploy", "--targets", "local", "--timeout", "200ms", "--role", "timeout-test", "--head", "deadbeef", "--json", "--", "sh", "-c", "sleep 0.06; printf ok")
	if code != ExitOK || !strings.Contains(output, `"status":"pass"`) {
		t.Fatalf("deployment command exceeding the Runner limit should pass under --timeout: exit=%d output=%s", code, output)
	}

	code, output = run("evidence", "run", "--timeout", "80ms", "--role", "timeout-test", "--head", "deadbeef", "--json", "--", "sh", "-c", "sleep 1")
	if code != ExitRefused || !strings.Contains(output, "timed out after 80ms") {
		t.Fatalf("expired evidence command should report its timeout: exit=%d output=%s", code, output)
	}
	code, output = run("evidence", "list", "--role", "timeout-test", "--json")
	if code != ExitOK {
		t.Fatalf("list evidence after timeout: exit=%d output=%s", code, output)
	}
	var listed struct {
		Data struct {
			Evidence []store.EvidenceRecord `json:"evidence"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(output), &listed); err != nil {
		t.Fatalf("decode evidence list: %v (%s)", err, output)
	}
	foundTimeout := false
	for _, ev := range listed.Data.Evidence {
		if ev.Kind == store.EvidenceRun && ev.Status == store.EvidenceFail && strings.Contains(ev.Summary, "timed out") && strings.Contains(ev.Summary, "80ms") {
			foundTimeout = true
		}
	}
	if !foundTimeout {
		t.Fatalf("expected failed evidence row with timeout detail, got %+v", listed.Data.Evidence)
	}

	for _, tc := range []struct {
		args []string
		name string
	}{
		{args: []string{"evidence", "run", "--timeout", "0", "--", "true"}, name: "run zero"},
		{args: []string{"evidence", "deploy", "--targets", "local", "--timeout", "-1s", "--", "true"}, name: "deploy negative"},
	} {
		code, output = run(tc.args...)
		if code != ExitError || !strings.Contains(output, "--timeout must be greater than 0") {
			t.Errorf("%s timeout should be rejected: exit=%d output=%s", tc.name, code, output)
		}
	}
	code, output = run("evidence", "run", "--help")
	if code != ExitOK || !strings.Contains(output, "default 30m0s") {
		t.Errorf("evidence run should document the 30-minute default: exit=%d output=%s", code, output)
	}
}

func TestEvidenceCLIRunPRRenderWaiverAndDecisionGates(t *testing.T) {
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{
		"HOME":          home,
		"HERDR_PANE_ID": "w1:p2",
	}
	h.config(soloConfig)
	h.init("solo")

	prGreen := false
	currentHead := "1111222233334444"
	commitUnix := "1893488400" // 2030-01-01T09:00:00Z

	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
			return []byte(`{"result":{"agents":[` +
				`{"name":"meta","agent":"claude","pane_id":"w1:p1","agent_status":"idle"},` +
				`{"name":"w-impl","agent":"codex","pane_id":"w1:p2","agent_status":"working"}` +
				`]}}`), nil
		}
		if name == "git" {
			if strings.Contains(strings.Join(args, " "), "rev-parse HEAD") {
				return []byte(currentHead + "\n"), nil
			}
			if strings.Contains(strings.Join(args, " "), "--format=%ct") {
				return []byte(commitUnix + "\n"), nil
			}
		}
		if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
			if !prGreen {
				return []byte(`{"number":24,"url":"https://github.com/o/r/pull/24","state":"OPEN","headRefOid":"` + currentHead + `","mergeStateStatus":"BLOCKED","statusCheckRollup":[{"__typename":"CheckRun","name":"CI/check","status":"COMPLETED","conclusion":"FAILURE"}]}`), nil
			}
			return []byte(`{"number":24,"url":"https://github.com/o/r/pull/24","state":"OPEN","headRefOid":"` + currentHead + `","mergeStateStatus":"CLEAN","statusCheckRollup":[{"__typename":"CheckRun","name":"CI/check","status":"COMPLETED","conclusion":"SUCCESS"}]}`), nil
		}
		if name == "pytest" {
			if len(args) > 0 && args[0] == "--fail" {
				return []byte("1 failed"), &command.ExitError{Name: "pytest", Code: 1, Stderr: "assertion failed"}
			}
			return []byte("5 passed\n"), nil
		}
		return nil, errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
	}

	// 1. evidence run: failing command is refused (exit 2) and records fail row.
	code := h.run("evidence", "run", "--task", "T-10", "--json", "--", "pytest", "--fail")
	var doc map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode fail result: %v (%s)", err, h.stdout.String())
	}
	assertError(t, code, doc, ExitRefused, store.CodeEvidenceMissing)

	// Passing command records pass evidence bound to currentHead.
	code = h.run("evidence", "run", "--task", "T-10", "--json", "--", "pytest")
	doc = nil
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		t.Fatalf("decode pass result: %v (%s)", err, h.stdout.String())
	}
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("evidence run pass failed: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
	}
	data := doc["data"].(map[string]any)
	if data["head_sha"] != currentHead || data["status"] != store.EvidencePass {
		t.Fatalf("unexpected evidence run data: %+v", data)
	}

	// 2. evidence pr: failing check refused (exit 2); green check passes.
	code, doc = h.result("evidence", "pr", "24", "--task", "T-10")
	assertError(t, code, doc, ExitRefused, store.CodeEvidenceMissing)

	// Merge decision ask without green PR evidence is refused.
	code, doc = h.result("decision", "ask", "--key", "pr-24:merge", "--kind", "approval", "--operation", "merge", "--head", currentHead, "Merge PR #24?")
	assertError(t, code, doc, ExitRefused, store.CodeEvidenceMissing)

	// Now PR turns green -> evidence pr passes -> still refused until ACCEPT review exists ->
	// record ACCEPT review -> decision ask succeeds -> decision record -> decision check.
	prGreen = true
	code, doc = h.result("evidence", "pr", "24", "--task", "T-10")
	if code != ExitOK {
		t.Fatalf("evidence pr green failed: exit=%d doc=%v", code, doc)
	}
	code, doc = h.result("decision", "ask", "--key", "pr-24:merge", "--kind", "approval", "--operation", "merge", "--head", currentHead, "Merge PR #24?")
	assertError(t, code, doc, ExitRefused, store.CodeReviewRequired)

	if err := store.Write(context.Background(), filepath.Join(h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RecordReview(store.ReviewRecord{
			GitCommonDir: "/repo/.git",
			Branch:       "feat/pr-24",
			HeadSHA:      currentHead,
			Backend:      "agy",
			Verdict:      store.VerdictAccept,
		})
		return err
	}); err != nil {
		t.Fatalf("seed review: %v", err)
	}

	code, doc = h.result("decision", "ask", "--key", "pr-24:merge", "--kind", "approval", "--operation", "merge", "--head", currentHead, "Merge PR #24?")
	if code != ExitOK {
		t.Fatalf("decision ask merge failed: exit=%d doc=%v", code, doc)
	}
	code, doc = h.result("decision", "record", "--key", "pr-24:merge", "--head", currentHead, "yes, merge it")
	if code != ExitOK {
		t.Fatalf("decision record failed: exit=%d doc=%v", code, doc)
	}

	// Asking same answered decision key again is refused with CodeDecisionDuplicate.
	code, doc = h.result("decision", "ask", "--key", "pr-24:merge", "--kind", "approval", "--operation", "merge", "--head", currentHead, "Merge PR #24 again?")
	assertError(t, code, doc, ExitRefused, store.CodeDecisionDuplicate)

	// decision check passes for exact HEAD, fails with approval_stale_head after 1 new commit,
	// and fails closed when --head is omitted and git rev-parse fails.
	code, doc = h.result("decision", "check", "--key", "pr-24:merge", "--head", currentHead)
	if code != ExitOK {
		t.Fatalf("decision check matching HEAD failed: exit=%d doc=%v", code, doc)
	}
	code, doc = h.result("decision", "check", "--key", "pr-24:merge", "--head", "9999888877776666")
	assertError(t, code, doc, ExitRefused, store.CodeApprovalStaleHead)

	savedHead := currentHead
	currentHead = ""
	code, doc = h.result("decision", "check", "--key", "pr-24:merge")
	assertError(t, code, doc, ExitRefused, store.CodeApprovalStaleHead)
	currentHead = savedHead

	// 3. evidence render: stale file older than commitUnix refused; fresh file passes.
	artPath := filepath.Join(home, "diagram.png")
	if err := os.WriteFile(artPath, []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	staleTime := time.Unix(1893488000, 0) // older than 1893488400
	if err := os.Chtimes(artPath, staleTime, staleTime); err != nil {
		t.Fatal(err)
	}
	code, doc = h.result("evidence", "render", artPath)
	assertError(t, code, doc, ExitRefused, store.CodeEvidenceMissing)

	freshTime := time.Unix(1893489000, 0) // newer than 1893488400
	if err := os.Chtimes(artPath, freshTime, freshTime); err != nil {
		t.Fatal(err)
	}
	code, doc = h.result("evidence", "render", artPath)
	if code != ExitOK {
		t.Fatalf("evidence render fresh failed: exit=%d doc=%v", code, doc)
	}

	// 4. evidence waiver surfaces a note to parent (meta) and records waived evidence.
	code, doc = h.result("evidence", "waiver", "--reason", "docs typo only", "--head", "abcdef000001")
	if code != ExitOK {
		t.Fatalf("evidence waiver failed: exit=%d doc=%v", code, doc)
	}
	var foundWaiverNote bool
	if err := store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
		msgs, err := s.SweepMessages()
		if err != nil {
			return err
		}
		for _, m := range msgs {
			if m.From == "w-impl" && m.To == store.Meta && strings.Contains(m.Body, "[evidence waiver]") {
				foundWaiverNote = true
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !foundWaiverNote {
		t.Fatalf("expected evidence waiver to surface a note to parent meta")
	}
}

func TestImplementationRoleDoneBlockedWithoutFreshEvidence(t *testing.T) {
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	wtDir := filepath.Join(home, "worktrees", "w-impl")
	if err := os.MkdirAll(wtDir, 0o700); err != nil {
		t.Fatal(err)
	}
	h.env = map[string]string{
		"HOME":          home,
		"HERDR_PANE_ID": "w1:p2",
	}
	h.config(soloConfig)
	h.init("solo")

	currentHead := "aaaa0000bbbb1111"
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
			return []byte(`{"result":{"agents":[` +
				`{"name":"meta","agent":"claude","pane_id":"w1:p1","agent_status":"idle"},` +
				`{"name":"w-impl","agent":"codex","pane_id":"w1:p2","agent_status":"working"}` +
				`]}}`), nil
		}
		if name == "git" && strings.Contains(strings.Join(args, " "), "rev-parse HEAD") {
			return []byte(currentHead + "\n"), nil
		}
		if name == "go" {
			return []byte("ok\n"), nil
		}
		return nil, errors.New("unexpected command: " + name)
	}

	// Register w-impl as an active implementation role with a worktree_path, and send it an ask from meta.
	seed := store.Seed{Target: "solo", MachineID: "local"}
	var askID string
	if err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
		if _, err := tx.RegisterRole(store.RoleRecord{
			Role:         "w-impl",
			ParentRole:   store.Meta,
			Tier:         store.TierWorker,
			Machine:      "local",
			PaneID:       "w1:p2",
			WorktreePath: wtDir,
			AgentKind:    "codex",
			State:        store.RoleActive,
		}); err != nil {
			return err
		}
		due := h.now().Add(30 * time.Minute)
		msg, err := tx.Send(store.Message{
			From:   store.Meta,
			To:     "w-impl",
			Kind:   store.KindAsk,
			TaskID: "T-42",
			Body:   "Implement fix and verify",
			Due:    &due,
			Wakes:  true,
		}, store.Meta)
		if err != nil {
			return err
		}
		askID = msg.ID
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Direct `mail reply <askID> "fixed"` (even without literal DONE) and
	//    `mail send --re <askID> "DONE fixed"` are BOTH refused with exit 2 (evidence_missing)
	//    and persist a done_evidence_gate enforcer_event!
	code, doc := h.result("mail", "reply", askID, "fixed without running tests")
	assertError(t, code, doc, ExitRefused, store.CodeEvidenceMissing)

	code, doc = h.result("mail", "send", "--re", askID, "DONE trying send bypass")
	assertError(t, code, doc, ExitRefused, store.CodeEvidenceMissing)

	// Verify done_evidence_gate enforcer_event was persisted despite tx rollback.
	var foundGateEvent bool
	if err := store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
		evs, err := s.RecentEnforcerEvents(10)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			if ev.Enforcer == "done_evidence_gate" && ev.Role == "w-impl" && ev.Decision == "block" {
				foundGateEvent = true
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !foundGateEvent {
		t.Fatalf("expected persisted done_evidence_gate enforcer_event after mail reply/send refusal")
	}

	// Unresolved git HEAD for an implementation worktree must fail closed even when older evidence exists.
	code = h.run("evidence", "run", "--task", "T-42", "--head", "oldhead000000", "--json", "--", "go", "test", "./...")
	if code != ExitOK {
		t.Fatalf("seed old head evidence failed: exit=%d", code)
	}
	savedHead := currentHead
	currentHead = ""
	code, doc = h.result("mail", "reply", askID, "DONE with broken git head")
	assertError(t, code, doc, ExitRefused, store.CodeEvidenceMissing)
	currentHead = savedHead

	// 2. Stop hook path: prompt hook starts turn, first Stop delivers the ask,
	//    then agent tries Stop with "DONE" without evidence -> blocked!
	h.stdin = `{"session_id":"s1","prompt_id":"p1","prompt":"start work"}`
	if code := h.run("mail", "hook", "prompt", "--host", "codex"); code != ExitOK {
		t.Fatalf("prompt hook exit=%d stderr=%s", code, h.stderr.String())
	}
	// First stop delivers the ask to w-impl and sets rt.Ask = askID.
	h.stdin = `{"session_id":"s1","prompt_id":"p1","last_assistant_message":"ready"}`
	if code := h.run("mail", "hook", "stop", "--host", "codex"); code != ExitOK {
		t.Fatalf("deliver stop hook exit=%d stderr=%s", code, h.stderr.String())
	}
	// Second stop attempts DONE without evidence -> blocked by evidence gate!
	h.stdin = `{"session_id":"s1","prompt_id":"p1","last_assistant_message":"DONE implemented fix"}`
	if code := h.run("mail", "hook", "stop", "--host", "codex"); code != ExitOK {
		t.Fatalf("stop hook exit=%d stderr=%s", code, h.stderr.String())
	}
	var stopOut map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &stopOut); err != nil {
		t.Fatalf("decode stop output: %v (%s)", err, h.stdout.String())
	}
	if stopOut["decision"] != "block" || !strings.Contains(stopOut["reason"].(string), "DONE refused") {
		t.Fatalf("expected stop hook to block unverified DONE, got %+v", stopOut)
	}

	// 3. Record evidence for an OLD head -> still blocked when HEAD moves forward!
	code = h.run("evidence", "run", "--task", "T-42", "--head", "oldhead000000", "--json", "--", "go", "test", "./...")
	if code != ExitOK {
		t.Fatalf("evidence run old head failed: exit=%d stderr=%s", code, h.stderr.String())
	}
	h.stdin = `{"session_id":"s1","prompt_id":"p1","last_assistant_message":"DONE with stale evidence"}`
	if code := h.run("mail", "hook", "stop", "--host", "codex"); code != ExitOK {
		t.Fatalf("stop hook stale evidence exit=%d stderr=%s", code, h.stderr.String())
	}
	stopOut = nil
	if err := json.Unmarshal(h.stdout.Bytes(), &stopOut); err != nil {
		t.Fatalf("decode stale stop output: %v (%s)", err, h.stdout.String())
	}
	if stopOut["decision"] != "block" || !strings.Contains(stopOut["reason"].(string), "DONE refused") {
		t.Fatalf("expected stale HEAD evidence to still block DONE, got %+v", stopOut)
	}

	// 4. Record fresh evidence for currentHead -> now Stop hook DONE succeeds and answers the ask!
	code = h.run("evidence", "run", "--task", "T-42", "--head", currentHead, "--json", "--", "go", "test", "./...")
	if code != ExitOK {
		t.Fatalf("evidence run failed: exit=%d stderr=%s", code, h.stderr.String())
	}
	h.stdin = `{"session_id":"s1","prompt_id":"p1","last_assistant_message":"DONE implemented and verified"}`
	if code := h.run("mail", "hook", "stop", "--host", "codex"); code != ExitOK {
		t.Fatalf("stop hook after evidence exit=%d stderr=%s", code, h.stderr.String())
	}
	if strings.TrimSpace(h.stdout.String()) != "" {
		var afterOut map[string]any
		if err := json.Unmarshal(h.stdout.Bytes(), &afterOut); err == nil && afterOut["decision"] == "block" {
			t.Fatalf("expected stop hook to allow DONE after fresh evidence, got %+v", afterOut)
		}
	}
	if err := store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error {
		m, err := s.Message(askID)
		if err != nil {
			return err
		}
		if m.State != store.StateAnswered {
			t.Fatalf("expected ask to be answered after verified DONE, got state=%s", m.State)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestEvidencePRNeverStartedChecksRequireSubstitute(t *testing.T) {
	tests := []struct {
		name            string
		configured      string
		substituteState string
		checkState      string
		annotation      string
		wantPass        bool
		wantText        string
		wantAPICalls    int
	}{
		{
			name:            "never started with successful substitute",
			configured:      "signoff/local",
			substituteState: "SUCCESS",
			checkState:      "FAILURE",
			annotation:      "The job was not started because a runner was unavailable",
			wantPass:        true,
			wantText:        "not run: CI/check; substitute status signoff/local=SUCCESS",
			wantAPICalls:    1,
		},
		{
			name:         "never started with configured substitute missing",
			configured:   "signoff/local",
			checkState:   "FAILURE",
			annotation:   "The job was not started because a runner was unavailable",
			wantText:     "not run: CI/check; substitute status signoff/local=MISSING",
			wantAPICalls: 1,
		},
		{
			name:            "never started with pending substitute",
			configured:      "signoff/local",
			substituteState: "PENDING",
			checkState:      "FAILURE",
			annotation:      "The job was not started because a runner was unavailable",
			wantText:        "not run: CI/check; substitute status signoff/local=PENDING",
			wantAPICalls:    1,
		},
		{
			name:         "skipped but explicitly never started",
			configured:   "signoff/local",
			checkState:   "SKIPPED",
			annotation:   "The job was not started because a runner was unavailable",
			wantText:     "not run: CI/check; substitute status signoff/local=MISSING",
			wantAPICalls: 1,
		},
		{
			name:         "skipped without never-started annotation",
			checkState:   "SKIPPED",
			wantPass:     true,
			wantAPICalls: 1,
		},
		{
			name:            "never started without configured substitute",
			substituteState: "SUCCESS",
			checkState:      "FAILURE",
			annotation:      "The job was not started because a runner was unavailable",
			wantText:        "not run: CI/check; substitute status is not configured",
			wantAPICalls:    1,
		},
		{
			name:            "real failure",
			configured:      "signoff/local",
			substituteState: "SUCCESS",
			checkState:      "FAILURE",
			annotation:      "A test step failed",
			wantText:        "CI/check=FAILURE",
			wantAPICalls:    1,
		},
		{
			name:         "all green",
			checkState:   "SUCCESS",
			wantPass:     true,
			wantAPICalls: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			cfg := soloConfig
			if tc.configured != "" {
				cfg += "\n[evidence]\npr_substitute_status = \"" + tc.configured + "\"\n"
			}
			h.config(cfg)
			h.init("solo")

			check := "{\"__typename\":\"CheckRun\",\"name\":\"CI/check\",\"detailsUrl\":\"https://github.com/o/r/actions/runs/100/job/200\",\"status\":\"COMPLETED\",\"conclusion\":\"" + tc.checkState + "\"}"
			checks := []string{check}
			if tc.substituteState != "" {
				checks = append(checks, "{\"__typename\":\"StatusContext\",\"context\":\"signoff/local\",\"state\":\""+tc.substituteState+"\"}")
			}
			prJSON := "{\"number\":24,\"url\":\"https://github.com/o/r/pull/24\",\"state\":\"OPEN\",\"headRefOid\":\"1111222233334444\",\"mergeStateStatus\":\"CLEAN\",\"statusCheckRollup\":[" + strings.Join(checks, ",") + "]}"

			apiCalls := 0
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if name == "gh" && len(args) >= 2 && args[0] == "pr" && args[1] == "view" {
					return []byte(prJSON), nil
				}
				if name == "gh" && len(args) >= 2 && args[0] == "api" {
					apiCalls++
					if args[len(args)-1] != "repos/o/r/check-runs/200/annotations" {
						return nil, errors.New("unexpected annotation endpoint")
					}
					var response [][]ghCheckAnnotation
					if tc.annotation != "" {
						response = append(response, []ghCheckAnnotation{{Message: tc.annotation}})
					}
					raw, err := json.Marshal(response)
					return raw, err
				}
				return nil, errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
			}

			code, doc := h.result("evidence", "pr", "24")
			if tc.wantPass {
				if code != ExitOK || doc["outcome"] != string(OutcomeOK) {
					t.Fatalf("evidence pr should pass: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
				}
			} else if code != ExitRefused || doc["outcome"] != string(OutcomeError) {
				t.Fatalf("evidence pr should fail: exit=%d doc=%v stderr=%s", code, doc, h.stderr.String())
			}
			if !strings.Contains(h.stdout.String(), tc.wantText) {
				t.Fatalf("output = %s, want it to contain %q", h.stdout.String(), tc.wantText)
			}
			if apiCalls != tc.wantAPICalls {
				t.Fatalf("annotation API calls = %d, want %d", apiCalls, tc.wantAPICalls)
			}
		})
	}
}
