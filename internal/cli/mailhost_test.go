package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const (
	testCodexIdlePane = "\x1b[0m\x1b[48;2;30;30;30m        \x1b[0m\n" +
		"\x1b[0m\x1b[1m\x1b[48;2;30;30;30m›\x1b[0m \x1b[2mAsk Codex to do anything\x1b[0m\n" +
		"\x1b[0m\x1b[48;2;30;30;30m        \x1b[0m\n"
	testCodexTypedPane = "\x1b[0m\x1b[48;2;30;30;30m        \x1b[0m\n" +
		"\x1b[0m\x1b[1m\x1b[48;2;30;30;30m›\x1b[0m\x1b[48;2;30;30;30m draft in progress\x1b[0m\n" +
		"\x1b[0m\x1b[48;2;30;30;30m        \x1b[0m\n"
	testAgyIdlePane = "\x1b[0m\x1b[38;5;8m────────────────────────\x1b[0m\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m\n" +
		"\x1b[0m\x1b[38;5;8m────────────────────────\x1b[0m\n"
	testAgyTypedPane = "\x1b[0m\x1b[38;5;8m────────────────────────\x1b[0m\n" +
		"\x1b[0m\x1b[38;5;12m>\x1b[0m human draft\n" +
		"\x1b[0m\x1b[38;5;8m────────────────────────\x1b[0m\n"
)

func runHostHook(t *testing.T, r *replay, role, host, step string, input any) (int, string, string) {
	t.Helper()
	data, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	pane := ""
	if role != "" {
		pane = panes[role]
	}
	r.env = map[string]string{"HERDR_PANE_ID": pane}
	r.stdin = string(data)
	defer func() {
		r.env = nil
		r.stdin = ""
	}()
	code := r.run("mail", "hook", step, "--host", host)
	return code, r.stdout.String(), r.stderr.String()
}

func TestCodexHooksAndModelRequest(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("lead", "idle")
	askID := r.send(leadPane, "--to", "w1", "--ask", "--due", "+30m", "Build the Codex adapter.")["id"].(string)

	// SessionStart + UserPromptSubmit using turn_id.
	code, out, errOut := runHostHook(t, r, "w1", "codex", "start", map[string]any{
		"session_id": "codex-s1",
		"source":     "startup",
	})
	if code != ExitOK || out != "" || errOut != "" {
		t.Fatalf("codex start = (%d, %q, %q)", code, out, errOut)
	}
	code, out, errOut = runHostHook(t, r, "w1", "codex", "prompt", map[string]any{
		"session_id": "codex-s1",
		"turn_id":    "turn-1",
		"prompt":     "Herdarchy: new mail",
	})
	if code != ExitOK || errOut != "" {
		t.Fatalf("codex prompt = (%d, %q, %q)", code, out, errOut)
	}

	// First Stop blocks with the ask.
	code, out, errOut = runHostHook(t, r, "w1", "codex", "stop", map[string]any{
		"session_id":             "codex-s1",
		"turn_id":                "turn-1",
		"last_assistant_message": "Checking mail.",
	})
	if code != ExitOK || errOut != "" {
		t.Fatalf("codex stop 1 = (%d, %q, %q)", code, out, errOut)
	}
	var dec stopDecision
	if err := json.Unmarshal([]byte(out), &dec); err != nil {
		t.Fatalf("decode stop 1: %v (%q)", err, out)
	}
	if dec.Decision != "block" || !strings.Contains(dec.Reason, askID) {
		t.Fatalf("stop 1 decision = %+v, want block with %s", dec, askID)
	}

	// PostModelRequest completed is a no-op.
	code, _, errOut = runHostHook(t, r, "w1", "codex", "model-request", map[string]any{
		"session_id": "codex-s1",
		"turn_id":    "turn-1",
		"status":     "completed",
	})
	if code != ExitOK || errOut != "" {
		t.Fatalf("model-request completed = (%d, %q)", code, errOut)
	}

	// PostModelRequest failed sends at most ONE non-waking note per turn_id and keeps the turn running.
	for range 2 {
		code, _, errOut = runHostHook(t, r, "w1", "codex", "model-request", map[string]any{
			"session_id": "codex-s1",
			"turn_id":    "turn-1",
			"status":     "failed",
			"error":      "429 rate limited",
		})
		if code != ExitOK || errOut != "" {
			t.Fatalf("model-request failed = (%d, %q)", code, errOut)
		}
	}
	// Lead sees exactly one quiet note on start, and worker's turn is still running.
	code, leadOut, _ := runHostHook(t, r, "lead", "codex", "start", map[string]any{
		"session_id": "lead-s1",
		"source":     "startup",
	})
	if code != ExitOK || strings.Count(leadOut, "429 rate limited") != 1 {
		t.Fatalf("lead start out = %q, want exactly one model-request failure note", leadOut)
	}
	notes := r.rows(`SELECT wakes FROM messages WHERE sender = 'w1' AND recipient = 'lead' AND kind = 'note'`)
	if len(notes) != 1 || notes[0] != "0" {
		t.Fatalf("model-request note wakes = %v, want [0]", notes)
	}

	// Second Stop of turn-1 files DONE on the ask.
	code, out, errOut = runHostHook(t, r, "w1", "codex", "stop", map[string]any{
		"session_id":             "codex-s1",
		"turn_id":                "turn-1",
		"last_assistant_message": "DONE Built the Codex adapter.",
	})
	if code != ExitOK || out != "" || errOut != "" {
		t.Fatalf("codex stop 2 = (%d, %q, %q)", code, out, errOut)
	}
	states := r.rows(`SELECT state FROM messages WHERE message_id = ?`, askID)
	if len(states) != 1 || states[0] != "answered" {
		t.Fatalf("ask state = %v, want [answered]", states)
	}

	// Wait with --host codex is refused.
	code, _, errOut = runHostHook(t, r, "w1", "codex", "wait", map[string]any{"session_id": "codex-s1"})
	if code != ExitError || !strings.Contains(errOut, "only supported for --host claude") {
		t.Fatalf("wait --host codex = (%d, %q)", code, errOut)
	}

	// Unknown --host is refused.
	code, _, errOut = runHostHook(t, r, "w1", "bogus", "start", map[string]any{"session_id": "s"})
	if code != ExitError || !strings.Contains(errOut, "unknown --host") {
		t.Fatalf("unknown --host = (%d, %q)", code, errOut)
	}
}

func TestAntigravityHooksLifecycleAndTranscript(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("lead", "idle")
	askID := r.send(leadPane, "--to", "w1", "--ask", "--due", "+30m", "Implement Agy hooks.")["id"].(string)
	r.send(leadPane, "--to", "w1", "--note", "Heads up before start.")

	// SessionStart returns strict protojson injectSteps.
	code, out, errOut := runHostHook(t, r, "w1", "agy", "start", map[string]any{
		"conversationId": "conv-1",
		"hookEventName":  "SessionStart",
	})
	if code != ExitOK || errOut != "" {
		t.Fatalf("agy start = (%d, %q, %q)", code, out, errOut)
	}
	var inject agyInjectOutput
	if err := json.Unmarshal([]byte(out), &inject); err != nil {
		t.Fatalf("decode agy start: %v (%q)", err, out)
	}
	if len(inject.InjectSteps) != 1 || inject.InjectSteps[0].SystemMessage == nil ||
		!strings.Contains(inject.InjectSteps[0].SystemMessage.SystemMessage, "Heads up before start.") {
		t.Fatalf("agy start inject = %+v", inject)
	}

	// PreInvocation with invocationNum > 0 is a fast no-op returning {}.
	code, out, errOut = runHostHook(t, r, "w1", "agy", "prompt", map[string]any{
		"conversationId":  "conv-1",
		"invocationNum":   2,
		"initialNumSteps": 5,
		"hookEventName":   "PreInvocation",
	})
	if code != ExitOK || strings.TrimSpace(out) != "{}" || errOut != "" {
		t.Fatalf("agy prompt inv=2 = (%d, %q, %q)", code, out, errOut)
	}

	// PreInvocation with invocationNum == 0 starts the turn and returns {}.
	code, out, errOut = runHostHook(t, r, "w1", "agy", "prompt", map[string]any{
		"conversationId":  "conv-1",
		"invocationNum":   0,
		"initialNumSteps": 10,
		"lastUserInput":   "Herdarchy: new mail",
		"hookEventName":   "PreInvocation",
	})
	if code != ExitOK || strings.TrimSpace(out) != "{}" || errOut != "" {
		t.Fatalf("agy prompt inv=0 = (%d, %q, %q)", code, out, errOut)
	}

	// First Stop blocks with decision: "continue" (NOT "block"!).
	code, out, errOut = runHostHook(t, r, "w1", "agy", "stop", map[string]any{
		"conversationId":     "conv-1",
		"executionNum":       0,
		"terminationReason":  "NO_TOOL_CALL",
		"continuationActive": false,
		"hookEventName":      "Stop",
	})
	if code != ExitOK || errOut != "" {
		t.Fatalf("agy stop 1 = (%d, %q, %q)", code, out, errOut)
	}
	var stopDec stopDecision
	if err := json.Unmarshal([]byte(out), &stopDec); err != nil {
		t.Fatalf("decode agy stop 1: %v (%q)", err, out)
	}
	if stopDec.Decision != "continue" || !strings.Contains(stopDec.Reason, askID) {
		t.Fatalf("agy stop 1 = %+v, want continue with %s", stopDec, askID)
	}

	// Write transcript.jsonl with truncated_fields + transcript_full.jsonl with the full DONE answer.
	dir := t.TempDir()
	compact := filepath.Join(dir, "transcript.jsonl")
	full := filepath.Join(dir, "transcript_full.jsonl")
	if err := os.WriteFile(compact, []byte(
		`{"type":"USER_INPUT","content":"mail"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"truncated...","truncated_fields":["content"]}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(
		`{"type":"USER_INPUT","content":"mail"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"DONE Implemented full Antigravity adapter."}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}

	// Second Stop (continuationActive: true) reads transcript_full.jsonl, files DONE, and returns decision: "allow".
	code, out, errOut = runHostHook(t, r, "w1", "agy", "stop", map[string]any{
		"conversationId":     "conv-1",
		"executionNum":       1,
		"terminationReason":  "NO_TOOL_CALL",
		"continuationActive": true,
		"transcriptPath":     compact,
		"hookEventName":      "Stop",
	})
	if code != ExitOK || errOut != "" {
		t.Fatalf("agy stop 2 = (%d, %q, %q)", code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &stopDec); err != nil || stopDec.Decision != "allow" {
		t.Fatalf("agy stop 2 = %q, want decision allow", out)
	}
	states := r.rows(`SELECT state FROM messages WHERE message_id = ?`, askID)
	if len(states) != 1 || states[0] != "answered" {
		t.Fatalf("ask state = %v, want [answered]", states)
	}

	// Stop with ERROR routes to stopFailureHook and returns decision: "allow".
	code, out, errOut = runHostHook(t, r, "w1", "agy", "stop", map[string]any{
		"conversationId":    "conv-1",
		"terminationReason": "ERROR",
		"error":             "upstream 503",
	})
	if code != ExitOK || errOut != "" || !strings.Contains(out, `"decision":"allow"`) {
		t.Fatalf("agy stop ERROR = (%d, %q, %q)", code, out, errOut)
	}

	// Stop with USER_CANCELED routes to interruptHook and returns decision: "allow".
	code, out, errOut = runHostHook(t, r, "w1", "agy", "stop", map[string]any{
		"conversationId":    "conv-1",
		"terminationReason": "USER_CANCELED",
	})
	if code != ExitOK || errOut != "" || !strings.Contains(out, `"decision":"allow"`) {
		t.Fatalf("agy stop USER_CANCELED = (%d, %q, %q)", code, out, errOut)
	}

	// Outside herdr pane (errNoHook), Agy hooks still emit valid JSON and exit 0.
	code, out, errOut = runHostHook(t, r, "", "agy", "stop", map[string]any{"conversationId": "c"})
	if code != ExitOK || strings.TrimSpace(out) != `{"decision":"allow"}` || errOut != "" {
		t.Fatalf("agy no-hook stop = (%d, %q, %q)", code, out, errOut)
	}
}

func TestAntigravityCutoffTurnRequeuesAndTranscriptResets(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("lead", "idle")
	askID := r.send(leadPane, "--to", "w1", "--ask", "--due", "+30m", "Task A.")["id"].(string)

	// Start turn and show askID on Stop #1.
	runHostHook(t, r, "w1", "agy", "start", map[string]any{"conversationId": "conv-cut"})
	runHostHook(t, r, "w1", "agy", "prompt", map[string]any{
		"conversationId": "conv-cut", "invocationNum": 0, "initialNumSteps": 1, "lastUserInput": "Herdarchy: new mail",
	})
	code, out, _ := runHostHook(t, r, "w1", "agy", "stop", map[string]any{
		"conversationId": "conv-cut", "terminationReason": "NO_TOOL_CALL", "continuationActive": false,
	})
	if code != ExitOK || !strings.Contains(out, askID) {
		t.Fatalf("stop 1 = (%d, %q)", code, out)
	}

	// Simulate cut-off turn: a brand-new turn (continuationActive: false) ends with DONE in transcript.
	// It must NOT answer askID; instead releaseHeld requeues askID and shows it to the fresh turn.
	dir := t.TempDir()
	tr := filepath.Join(dir, "transcript.jsonl")
	if err := os.WriteFile(tr, []byte(
		`{"type":"PLANNER_RESPONSE","content":"DONE unrelated chat"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ = runHostHook(t, r, "w1", "agy", "stop", map[string]any{
		"conversationId":     "conv-cut",
		"terminationReason":  "NO_TOOL_CALL",
		"continuationActive": false,
		"transcriptPath":     tr,
	})
	if code != ExitOK {
		t.Fatalf("cut-off fresh stop exited %d", code)
	}
	states := r.rows(`SELECT state FROM messages WHERE message_id = ?`, askID)
	if len(states) != 1 || states[0] == "answered" {
		t.Fatalf("askID must not be answered by unrelated turn, state = %v", states)
	}
	var dec stopDecision
	if err := json.Unmarshal([]byte(out), &dec); err != nil || dec.Decision != "continue" || !strings.Contains(dec.Reason, askID) {
		t.Fatalf("expected requeued askID to be re-shown, got %q", out)
	}

	// Transcript reset check: Turn 1 DONE followed by Turn 2 USER_INPUT with no PLANNER_RESPONSE -> "".
	tr2 := filepath.Join(dir, "transcript2.jsonl")
	if err := os.WriteFile(tr2, []byte(
		`{"type":"USER_INPUT","content":"turn 1"}`+"\n"+
			`{"type":"PLANNER_RESPONSE","content":"DONE from turn 1"}`+"\n"+
			`{"type":"USER_INPUT","content":"turn 2"}`+"\n",
	), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := lastAgyAssistantMessage(tr2); got != "" {
		t.Fatalf("lastAgyAssistantMessage across USER_INPUT = %q, want empty", got)
	}
}

func TestAntigravityMetaStopCheck4(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("meta", "idle")
	r.set("lead", "idle")

	// Open an ask to user so Meta has a pre-existing open user ask.
	uAsk := r.send(metaPane, "--to", "user", "--ask", "Ship release?")["id"].(string)
	// Also send a waking ask from lead to meta.
	lAsk := r.send(leadPane, "--to", "meta", "--ask", "--due", "+30m", "Status update?")["id"].(string)

	runHostHook(t, r, "meta", "agy", "start", map[string]any{"conversationId": "m-conv"})
	// Nudged turn starts with "Herdarchy: new mail" (not a human prompt).
	runHostHook(t, r, "meta", "agy", "prompt", map[string]any{
		"conversationId": "m-conv", "invocationNum": 0, "initialNumSteps": 1, "lastUserInput": "Herdarchy: new mail",
	})
	// Stop #1 delivers lead's waking ask and continues.
	code, out, _ := runHostHook(t, r, "meta", "agy", "stop", map[string]any{
		"conversationId": "m-conv", "terminationReason": "NO_TOOL_CALL", "continuationActive": false,
	})
	if code != ExitOK || !strings.Contains(out, lAsk) {
		t.Fatalf("meta stop 1 = (%d, %q)", code, out)
	}
	// Continuation PreInvocation may carry stale/non-empty lastUserInput; must NOT set UserSpoke!
	runHostHook(t, r, "meta", "agy", "prompt", map[string]any{
		"conversationId": "m-conv", "invocationNum": 0, "initialNumSteps": 4, "lastUserInput": "prior human text",
	})
	// Stop #2 must allow stop (no spurious Meta Stop check 4 block!).
	code, out, _ = runHostHook(t, r, "meta", "agy", "stop", map[string]any{
		"conversationId": "m-conv", "terminationReason": "NO_TOOL_CALL", "continuationActive": true,
	})
	if code != ExitOK || strings.TrimSpace(out) != `{"decision":"allow"}` {
		t.Fatalf("meta continuation stop 2 = (%d, %q), want allow", code, out)
	}

	// Now a real human turn speaks to Meta while uAsk is still open -> Stop blocks once with continue.
	runHostHook(t, r, "meta", "agy", "prompt", map[string]any{
		"conversationId": "m-conv", "invocationNum": 0, "initialNumSteps": 10, "lastUserInput": "Yes, ship it!",
	})
	code, out, _ = runHostHook(t, r, "meta", "agy", "stop", map[string]any{
		"conversationId": "m-conv", "terminationReason": "NO_TOOL_CALL", "continuationActive": false,
	})
	var dec stopDecision
	if code != ExitOK || json.Unmarshal([]byte(out), &dec) != nil ||
		dec.Decision != "continue" || !strings.Contains(dec.Reason, uAsk) {
		t.Fatalf("meta user-spoke stop = (%d, %q), want continue mentioning %s", code, out, uAsk)
	}
}

func TestCodexModelRequestDedupScopedBySession(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	r.set("lead", "idle")
	r.send(leadPane, "--to", "w1", "--ask", "--due", "+30m", "Work.")

	for _, sess := range []string{"codex-s1", "codex-s2"} {
		code, _, errOut := runHostHook(t, r, "w1", "codex", "model-request", map[string]any{
			"session_id": sess, "turn_id": "turn-1", "status": "failed", "error": "timeout",
		})
		if code != ExitOK || errOut != "" {
			t.Fatalf("model-request %s = (%d, %q)", sess, code, errOut)
		}
	}
	notes := r.rows(`SELECT message_id FROM messages WHERE sender = 'w1' AND recipient = 'lead' AND kind = 'note'`)
	if len(notes) != 2 {
		t.Fatalf("notes across two sessions with same turn_id = %d, want 2", len(notes))
	}
}

func TestGuardedNudgeOnSendAndSweep(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 18, 2, 0, 0, 0, time.UTC)

	type paneInfo struct {
		name, cli, paneID, status, raw string
	}
	panes := []paneInfo{
		{"meta", "claude", "p-meta", "idle", ""},
		{"w-claude", "claude", "p-claude", "idle", testCodexIdlePane},
		{"w-codex-empty", "codex", "p-codex-empty", "idle", testCodexIdlePane},
		{"w-codex-working", "codex", "p-codex-working", "working", testCodexIdlePane},
		{"w-codex-typed", "codex", "p-codex-typed", "done", testCodexTypedPane},
		{"w-codex-blocked", "codex", "p-codex-blocked", "blocked", testCodexIdlePane},
		{"w-agy-empty", "agy", "p-agy-empty", "done", testAgyIdlePane},
		{"w-agy-typed", "agy", "p-agy-typed", "idle", testAgyTypedPane},
		{"user", "codex", "p-user", "idle", testCodexIdlePane},
	}

	var mu sync.Mutex
	var prompts []string
	var reads []string

	runner := &commandtest.Fake{Handle: func(_ string, args []string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case len(args) >= 2 && args[0] == "agent" && args[1] == "list":
			type aJSON struct {
				Name   string `json:"name"`
				Agent  string `json:"agent"`
				PaneID string `json:"pane_id"`
				Status string `json:"agent_status"`
			}
			list := make([]aJSON, 0, len(panes))
			for _, p := range panes {
				list = append(list, aJSON{Name: p.name, Agent: p.cli, PaneID: p.paneID, Status: p.status})
			}
			data, _ := json.Marshal(map[string]any{"result": map[string]any{"agents": list}})
			return data, nil
		case len(args) >= 2 && args[0] == "pane" && args[1] == "read":
			pid := args[len(args)-1]
			reads = append(reads, pid)
			for _, p := range panes {
				if p.paneID == pid {
					return []byte(p.raw), nil
				}
			}
			return nil, os.ErrNotExist
		case len(args) >= 4 && args[0] == "agent" && args[1] == "prompt":
			prompts = append(prompts, args[2]+":"+args[3])
			return []byte(`{"result":{"ok":true}}`), nil
		default:
			return nil, os.ErrInvalid
		}
	}}

	makeEnv := func(paneID string) (Env, *bytes.Buffer, *bytes.Buffer) {
		var out, errOut bytes.Buffer
		return Env{
			Stdout: &out,
			Stderr: &errOut,
			Stdin:  strings.NewReader(""),
			Runner: runner,
			Now:    func() time.Time { return now },
			Getenv: func(k string) string {
				switch k {
				case "HOME":
					return home
				case "HERDR_PANE_ID":
					return paneID
				default:
					return ""
				}
			},
		}, &out, &errOut
	}

	cfgDir := filepath.Join(home, ".config", "herdarchy")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "private.toml"),
		[]byte("[deployment]\nlocal_target = \"mac\"\n[targets.mac]\nmachine_id = \"local\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env, _, errOut := makeEnv("p-meta")
	if code := Run(context.Background(), []string{"store", "init", "--target", "mac"}, env); code != ExitOK {
		t.Fatalf("store init: %d %s", code, errOut.String())
	}
	if err := store.Write(context.Background(), filepath.Join(home, ".local", "state", "herdarchy"), store.Seed{Target: "mac", MachineID: "local"}, now, func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "p-meta", AgentKind: "claude"}); err != nil {
			return err
		}
		for _, w := range []struct{ name, pane, kind string }{
			{"w-claude", "p-claude", "claude"},
			{"w-codex-empty", "p-codex-empty", "codex"},
			{"w-codex-working", "p-codex-working", "codex"},
			{"w-codex-typed", "p-codex-typed", "codex"},
			{"w-codex-blocked", "p-codex-blocked", "codex"},
			{"w-agy-empty", "p-agy-empty", "agy"},
			{"w-agy-typed", "p-agy-typed", "agy"},
		} {
			if _, err := tx.AdoptRole(store.RoleRecord{Role: w.name, ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: w.pane, AgentKind: w.kind}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Send asks to every worker.
	for _, target := range []string{
		"w-claude", "w-codex-empty", "w-codex-working", "w-codex-typed",
		"w-codex-blocked", "w-agy-empty", "w-agy-typed",
	} {
		env, _, errOut = makeEnv("p-meta")
		code := Run(context.Background(), []string{"mail", "send", "--to", target, "--ask", "--due", "+30m", "Do task."}, env)
		if code != ExitOK {
			t.Fatalf("mail send to %s: %d %s", target, code, errOut.String())
		}
	}

	// Also send an open ask to user; a pane named "user" must NEVER be nudged.
	env, _, errOut = makeEnv("p-meta")
	if code := Run(context.Background(), []string{"mail", "send", "--to", "user", "--ask", "Need approval?"}, env); code != ExitOK {
		t.Fatalf("mail send to user: %d %s", code, errOut.String())
	}

	// Only empty, non-working Codex and Agy panes should be nudged; Claude and reserved "user" are NEVER pane-read!
	wantPrompts := []string{
		"p-codex-empty:" + nudgeText,
		"p-agy-empty:" + nudgeText,
	}
	if strings.Join(prompts, ",") != strings.Join(wantPrompts, ",") {
		t.Fatalf("prompts after send = %v, want %v", prompts, wantPrompts)
	}
	for _, rd := range reads {
		if rd == "p-claude" || rd == "p-codex-blocked" || rd == "p-user" {
			t.Fatalf("pane read must not be called for %s (reads=%v)", rd, reads)
		}
	}

	// Reset and run mail sweep: still nudges only empty, non-working Codex & Agy panes, never Claude, reserved "user", or typed/blocked panes.
	prompts, reads = nil, nil
	env, _, errOut = makeEnv("")
	if code := Run(context.Background(), []string{"mail", "sweep"}, env); code != ExitOK {
		t.Fatalf("mail sweep: %d %s", code, errOut.String())
	}
	wantSweep := []string{
		"p-agy-empty:" + nudgeText,
		"p-codex-empty:" + nudgeText,
	}
	if strings.Join(prompts, ",") != strings.Join(wantSweep, ",") {
		t.Fatalf("prompts after sweep = %v, want %v", prompts, wantSweep)
	}
	for _, rd := range reads {
		// The sweep reads waiting Codex panes for the hook failure; the
		// prompts above show that it still never nudges the blocked one.
		if rd == "p-claude" || rd == "p-user" {
			t.Fatalf("sweep pane read must not be called for %s (reads=%v)", rd, reads)
		}
	}
}
