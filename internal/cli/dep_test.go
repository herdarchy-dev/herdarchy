package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestDepCLIAddListRemoveAndCycle(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	code, add := h.result("dep", "add", "--consumer", "task:a", "--provider", "task:b", "--json")
	if code != ExitOK {
		t.Fatalf("add: %d %v", code, add)
	}
	edge := add["data"].(map[string]any)["edge"].(map[string]any)
	if edge["condition"] != "complete" || edge["created_by"] != "operator" || edge["state"] != "pending" {
		t.Fatalf("edge: %v", edge)
	}
	code, list := h.result("dep", "list", "--consumer", "task:a", "--provider", "task:b", "--state", "pending", "--json")
	if code != ExitOK || len(list["data"].(map[string]any)["edges"].([]any)) != 1 {
		t.Fatalf("list: %d %v", code, list)
	}
	code, cycle := h.result("dep", "add", "--consumer", "task:b", "--provider", "task:a", "--json")
	assertError(t, code, cycle, ExitRefused, store.CodeDepCycle)
	if code = h.run("dep", "rm", edge["id"].(string)); code != ExitOK {
		t.Fatalf("rm: %d %s", code, h.stderr.String())
	}
	code, missing := h.result("dep", "rm", "missing", "--json")
	assertError(t, code, missing, ExitRefused, store.CodeDepInvalid)
}

func newDepWakeHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.env = map[string]string{"HERDR_PANE_ID": "p-meta"}
	role := store.RoleRecord{Role: "consumer", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-consumer", AgentKind: "codex"}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.AdoptRole(role)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) > 1 && args[0]+" "+args[1] == "agent list" {
			return []byte(`{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"p-meta","agent_status":"working"},{"name":"consumer","agent":"codex","pane_id":"p-consumer","agent_status":"idle"}]}}`), nil
		}
		if name == "herdr" && len(args) > 1 && args[0]+" "+args[1] == "pane read" {
			return []byte(testCodexIdlePane), nil
		}
		return nil, nil
	}
	return h
}

func TestMailSendAfterWaitsAndRejectsUnsupportedModes(t *testing.T) {
	h := newDepWakeHarness(t)
	args := []string{"--to", "consumer", "--ask", "--due", "+30m", "--after", "task:missing", "work"}
	code, doc := h.result(append([]string{"mail", "send"}, append(args, "--json")...)...)
	if code != ExitOK || doc["data"].(map[string]any)["state"] != "waiting" {
		t.Fatalf("JSON send: %d %v", code, doc)
	}
	if strings.Contains(strings.Join(h.commands(), "\n"), "agent prompt") {
		t.Fatal("waiting ask was nudged")
	}
	if got := h.rows(`SELECT state,due,due_after_sec FROM messages`); len(got) != 1 || got[0] != "waiting|NULL|1800" {
		t.Fatalf("ask: %v", got)
	}
	if code = h.run(append([]string{"mail", "send"}, args...)...); code != ExitOK || !strings.Contains(h.stdout.String(), "waiting for prerequisites") {
		t.Fatalf("human send: %d %q", code, h.stdout.String())
	}
	for _, bad := range [][]string{{"--to", "consumer", "--note", "--after", "task:x", "x"}, {"--to", "user", "--ask", "--after", "task:x", "x"}, {"--to", "consumer", "--ask", "--due", "+1m", "--machine", "remote", "--after", "task:x", "x"}} {
		if code = h.run(append([]string{"mail", "send"}, bad...)...); code != ExitError || !strings.Contains(h.stderr.String(), "--after") {
			t.Errorf("unsupported %v: %d %s", bad, code, h.stderr.String())
		}
	}
}

func TestWorkerSpawnAfterAndRequireAsk(t *testing.T) {
	fail := false
	h := spawnLaunchHarness(t, spawnLaunchConfig, &fail)
	code, doc := spawnResult(h, "worker-example-gated", "--kind", "agy", "--task", "gated", "--ask", "work", "--after", "task:missing")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("spawn: %d %v", code, doc)
	}
	if got := h.rows(`SELECT state,due,due_after_sec FROM messages`); len(got) != 1 || got[0] != "waiting|NULL|1800" {
		t.Fatalf("initial ask: %v", got)
	}
	code, doc = spawnResult(h, "worker-example-noask", "--kind", "agy", "--task", "noask", "--after", "task:x")
	assertError(t, code, doc, ExitError, "invalid_invocation")
}

func TestUnblockingReplyDecisionAndEvidenceNudgesConsumer(t *testing.T) {
	h := newDepWakeHarness(t)
	seed := store.Seed{Target: "solo", MachineID: "local"}
	var askID string
	err := store.Write(context.Background(), h.storeRoot(), seed, h.now(), func(tx *store.Tx) error {
		due := h.now().Add(time.Hour)
		m, err := tx.Send(store.Message{From: "consumer", To: "meta", Kind: store.KindAsk, Due: &due, Body: "provide"}, "test")
		if err != nil {
			return err
		}
		askID = m.ID
		if _, err = tx.Deliver("meta", "test"); err != nil {
			return err
		}
		if _, err = tx.AskDecision(store.DecisionRecord{DecisionKey: "ready", Kind: store.DecisionQuestion, Prompt: "ready?"}); err != nil {
			return err
		}
		for _, ref := range []string{"ask:" + askID, "decision:ready", "evidence:run:true"} {
			if _, err = tx.Send(store.Message{From: "meta", To: "consumer", Kind: store.KindAsk, Body: "wait", DueAfterSec: 1800, Prerequisites: []string{ref}}, "test"); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"mail", "reply", askID, "DONE"},
		{"decision", "record", "--key", "ready", "--head", "abcdef", "yes"},
		{"evidence", "run", "--role", "meta", "--head", "abcdef", "--", "true"},
	} {
		mark := strings.Count(strings.Join(h.commands(), "\n"), "herdr agent prompt p-consumer ")
		if code := h.run(args...); code != ExitOK {
			t.Fatalf("%v: %d %s", args[:2], code, h.stderr.String())
		}
		if got := strings.Count(strings.Join(h.commands(), "\n"), "herdr agent prompt p-consumer "); got <= mark {
			t.Fatalf("%v did not nudge consumer: %v", args[:2], h.commands())
		}
	}
}
