package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const handoffPaneID = "w9:p99"

func newConsultHandoffHarness(t *testing.T, marked bool) *harness {
	return newConsultHandoffHarnessWithTrackedMarker(t, marked, false)
}

func newConsultHandoffHarnessWithTrackedMarker(t *testing.T, marked, trackedMarker bool) *harness {
	t.Helper()
	h := newMailHarness(t)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{
			Role: "worker-codex-active", ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: "w1:p88", TabID: "w1:t88", AgentKind: "codex",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "pane list":
			tokens := ""
			if marked {
				tokens = `,"tokens":{"herdarchy-consult":"1"}`
			}
			panes := `{"pane_id":"` + handoffPaneID + `"` + tokens + `}`
			if trackedMarker {
				panes += `,{"pane_id":"w1:p88","tokens":{"herdarchy-consult":"1"}}`
			}
			return []byte(`{"result":{"panes":[` + panes + `]}}`), nil
		case "agent list":
			return []byte(`{"result":{"agents":[
 {"name":"meta","agent":"codex","pane_id":"w1:p1","agent_status":"idle"},
 {"name":"` + consultAgentName(handoffPaneID) + `","agent":"codex","pane_id":"` + handoffPaneID + `","agent_status":"idle"},
 {"name":"worker-codex-active","agent":"codex","pane_id":"w1:p88","agent_status":"idle"}]}}`), nil
		case "pane read":
			if got := h.rows(`SELECT wakes FROM messages WHERE recipient = 'meta'`); len(got) == 1 && got[0] != "1" {
				t.Errorf("nudge started before waking handoff committed: %v", got)
			}
			return []byte(testCodexIdlePane), nil
		case "pane process-info":
			return []byte(consultShellReady), nil
		case "pane report-metadata":
			return []byte(`{"result":{"ok":true}}`), nil
		case "agent prompt":
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, nil
	}
	return h
}

func TestTabConsultHandoffAskToActiveRole(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, true)
	code, doc := h.result("tab", "consult", "handoff", "--to", "worker-codex-active", "--ask", "--due", "+30m", "Review", "the", "change", "--json")
	if code != ExitOK {
		t.Fatalf("exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
	}
	data := doc["data"].(map[string]any)
	if data["from"] != consultAgentName(handoffPaneID) || data["kind"] != "ask" || data["wakes"] != true || data["due"] != "2030-01-01T09:30:00Z" {
		t.Fatalf("handoff data = %v", data)
	}
	if got := h.rows(`SELECT sender, recipient, kind, body, wakes FROM messages`); strings.Join(got, "\n") != consultAgentName(handoffPaneID)+"|worker-codex-active|ask|Review the change|1" {
		t.Fatalf("stored handoff = %v", got)
	}
	if code, doc = h.result("tab", "consult", "handoff", "--to", "worker-codex-active", "--ask", "--due", "2030-01-01T10:00:00Z", "RFC deadline", "--json"); code != ExitOK || doc["data"].(map[string]any)["due"] != "2030-01-01T10:00:00Z" {
		t.Fatalf("RFC 3339 handoff due = %v, exit=%d", doc["data"], code)
	}
}

func TestTabConsultHandoffNoteUsesUnnamedLauncherIdentityAndNudges(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, true)
	delete(h.env, "HERDR_PANE_ID")
	if code := h.run("tab", "consult", "--pane", handoffPaneID, "--kind", "codex", "--launcher", "/bin/echo", "--blank"); code != ExitOK {
		t.Fatalf("launch unnamed consultation pane: exit=%d stderr=%q", code, h.stderr.String())
	}
	h.env["HERDR_PANE_ID"] = handoffPaneID
	code, doc := h.result("tab", "consult", "handoff", "--to", "meta", "--note", "Please review", "--json")
	if code != ExitOK {
		t.Fatalf("exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
	}
	data := doc["data"].(map[string]any)
	if data["from"] != consultAgentName(handoffPaneID) || data["wakes"] != true {
		t.Fatalf("unnamed launcher handoff = %v", data)
	}
	if got := h.rows(`SELECT sender, recipient, kind, body, wakes FROM messages`); strings.Join(got, "\n") != consultAgentName(handoffPaneID)+"|meta|note|Please review|1" {
		t.Fatalf("stored handoff = %v", got)
	}
	if got := h.rows(`SELECT count(*) FROM roles WHERE role = ?`, consultAgentName(handoffPaneID)); got[0] != "0" {
		t.Fatalf("consult sender was tracked as a role: %v", got)
	}
	var readMeta, promptMeta bool
	for _, call := range h.runner.Calls() {
		if call.Name != "herdr" || len(call.Args) < 3 {
			continue
		}
		if call.Args[0] == "pane" && call.Args[1] == "read" && call.Args[len(call.Args)-1] == "w1:p1" {
			readMeta = true
		}
		if call.Args[0] == "agent" && call.Args[1] == "prompt" && strings.Contains(strings.Join(call.Args, " "), "Herdarchy: new mail is waiting") {
			promptMeta = true
		}
	}
	if !readMeta || !promptMeta {
		t.Fatalf("meta was not nudged after handoff: read=%v prompt=%v calls=%v", readMeta, promptMeta, h.commands())
	}
}

func TestTabConsultHandoffAfterHoldsAskUntilPrerequisitesAreSatisfied(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, true)
	h.config(soloConfig + "\n[mail]\ntask_command = \"task-sync\"\n")
	reports := func() int {
		return strings.Count(strings.Join(h.commands(), "\n"), "task-sync working --task gated-task")
	}
	check := func(when, want string, wakes int) {
		t.Helper()
		if got := h.rows(`SELECT state, due, due_after_sec FROM messages`); len(got) != 1 || got[0] != want {
			t.Fatalf("%s: ask = %v, want %s", when, got, want)
		}
		if got := promptedPanes(h); len(got) != wakes || reports() != wakes {
			t.Fatalf("%s: nudges %v and %d task reports, want %d of each", when, got, reports(), wakes)
		}
	}
	decide := func(key string) {
		t.Helper()
		h.env["HERDR_PANE_ID"] = metaPane
		if code := h.run("decision", "record", "--key", key, "--head", "abcdef", "yes"); code != ExitOK {
			t.Fatalf("record %s: exit=%d stderr=%q", key, code, h.stderr.String())
		}
	}
	args := []string{"tab", "consult", "handoff", "--to", "worker-codex-active", "--ask", "--due", "+2h", "--task", "gated-task",
		"--after", "decision:first", "--after", "decision:second", "Start the next stage"}
	if code := h.run(args...); code != ExitOK || !strings.Contains(h.stdout.String(), ", waiting for prerequisites") {
		t.Fatalf("exit=%d stdout=%q stderr=%q", code, h.stdout.String(), h.stderr.String())
	}
	check("filed", "waiting|NULL|7200", 0)
	if got := h.rows(`SELECT provider_ref, state FROM dep_edges ORDER BY provider_ref`); strings.Join(got, ",") != "decision:first|pending,decision:second|pending" {
		t.Fatalf("edges = %v", got)
	}
	decide("first")
	check("one satisfied", "waiting|NULL|7200", 0)
	decide("second")
	check("all satisfied", "sent|2030-01-01T11:00:00Z|7200", 1)

	// An ask whose prerequisites already hold is sent, reported and nudged once.
	h.env["HERDR_PANE_ID"] = handoffPaneID
	code, doc := h.result(append(args, "--json")...)
	if data, _ := doc["data"].(map[string]any); code != ExitOK || data["state"] != "sent" || data["due"] != "2030-01-01T11:00:00Z" {
		t.Fatalf("satisfied handoff: exit=%d doc=%v", code, doc)
	}
	if got := promptedPanes(h); len(got) != 2 || reports() != 2 {
		t.Fatalf("satisfied handoff: nudges %v and %d task reports, want 2 of each", got, reports())
	}
}

func TestTabConsultHandoffReadsFileAndStdinBodies(t *testing.T) {
	t.Parallel()
	t.Run("file", func(t *testing.T) {
		t.Parallel()
		h := newConsultHandoffHarness(t, true)
		path := filepath.Join(t.TempDir(), "handoff.txt")
		if err := os.WriteFile(path, []byte("From a file\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		code, doc := h.result("tab", "consult", "handoff", "--to", "meta", "--note", "--file", path, "--json")
		if code != ExitOK || doc["data"].(map[string]any)["wakes"] != true {
			t.Fatalf("exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
		}
		if got := h.rows(`SELECT body FROM messages`); len(got) != 1 || got[0] != "From a file" {
			t.Fatalf("file body = %v", got)
		}
	})
	t.Run("stdin", func(t *testing.T) {
		t.Parallel()
		h := newConsultHandoffHarness(t, true)
		h.stdin = "From standard input\n"
		if code := h.run("tab", "consult", "handoff", "--to", "meta", "--note", "-"); code != ExitOK {
			t.Fatalf("exit=%d stderr=%q", code, h.stderr.String())
		}
		if got := h.rows(`SELECT body FROM messages`); len(got) != 1 || got[0] != "From standard input" {
			t.Fatalf("stdin body = %v", got)
		}
	})
}

func TestTabConsultHandoffRefusals(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		marked bool
		pane   bool
		args   []string
		stdin  string
		code   string
		exit   int
	}{
		{name: "missing pane", marked: true, args: []string{"--to", "meta", "--note", "x"}, code: store.CodePolicyRefused, exit: ExitRefused},
		{name: "unmarked pane", marked: false, pane: true, args: []string{"--to", "meta", "--note", "x"}, code: store.CodePolicyRefused, exit: ExitRefused},
		{name: "unknown recipient", marked: true, pane: true, args: []string{"--to", "worker-missing", "--note", "x"}, code: store.CodePolicyRefused, exit: ExitRefused},
		{name: "inactive recipient", marked: true, pane: true, args: []string{"--to", "w1", "--note", "x"}, code: store.CodePolicyRefused, exit: ExitRefused},
		{name: "invalid due", marked: true, pane: true, args: []string{"--to", "meta", "--ask", "--due", "+0s", "x"}, code: store.CodeMailDue, exit: ExitRefused},
		{name: "after with note", marked: true, pane: true, args: []string{"--to", "meta", "--note", "--after", "task:a", "x"}, exit: ExitError},
		{name: "empty after", marked: true, pane: true, args: []string{"--to", "meta", "--ask", "--due", "+30m", "--after", "", "x"}, exit: ExitError},
		{name: "blank after", marked: true, pane: true, args: []string{"--to", "meta", "--ask", "--due", "+30m", "--after", "task:a", "--after", " ", "x"}, exit: ExitError},
		{name: "invalid after", marked: true, pane: true, args: []string{"--to", "meta", "--ask", "--due", "+30m", "--after", "task:a", "--after", "not-a-ref", "x"}, code: store.CodeDepInvalid, exit: ExitRefused},
		{name: "after due too far", marked: true, pane: true, args: []string{"--to", "meta", "--ask", "--due", "+5h", "--after", "task:a", "x"}, code: store.CodeDepInvalid, exit: ExitRefused},
		{name: "ask and note", marked: true, pane: true, args: []string{"--to", "meta", "--ask", "--due", "+30m", "--note", "x"}, exit: ExitError},
		{name: "file and inline body", marked: true, pane: true, args: []string{"--to", "meta", "--note", "--file", "unused.txt", "x"}, exit: ExitError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newConsultHandoffHarness(t, tc.marked)
			h.closeRoles("w1")
			if !tc.pane {
				delete(h.env, "HERDR_PANE_ID")
			}
			h.stdin = tc.stdin
			code, doc := h.result(append([]string{"tab", "consult", "handoff"}, tc.args...)...)
			if code != tc.exit {
				t.Fatalf("exit=%d, want %d; doc=%v stderr=%q", code, tc.exit, doc, h.stderr.String())
			}
			if tc.code != "" && doc["error"].(map[string]any)["code"] != tc.code {
				t.Fatalf("error = %v, want %s", doc["error"], tc.code)
			}
			if got := h.rows(`SELECT count(*) FROM messages`); got[0] != "0" {
				t.Fatalf("refusal wrote a message: %v", got)
			}
		})
	}
}
