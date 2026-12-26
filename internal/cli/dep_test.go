package cli

import (
	"context"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"strings"
	"testing"
	"time"
)

func depCheckCLI(t *testing.T, ok bool, format string, args ...any) {
	if !ok {
		t.Fatalf(format, args...)
	}
}
func TestDepCLIAddListRemoveAndCycle(t *testing.T) {
	h := newDepWakeHarness(t)
	code, add := h.result("dep", "add", "--consumer", "task:a", "--provider", "task:b", "--json")
	depCheckCLI(t, code == ExitOK, "add: %d %v", code, add)
	edge := add["data"].(map[string]any)["edge"].(map[string]any)
	depCheckCLI(t, edge["condition"] == "complete" && edge["created_by"] == "meta" && edge["state"] == "pending", "edge: %v", edge)
	code, list := h.result("dep", "list", "--consumer", "task:a", "--provider", "task:b", "--state", "pending", "--json")
	depCheckCLI(t, code == ExitOK && len(list["data"].(map[string]any)["edges"].([]any)) == 1, "list: %d %v", code, list)
	code, cycle := h.result("dep", "add", "--consumer", "task:b", "--provider", "task:a", "--json")
	assertError(t, code, cycle, ExitRefused, store.CodeDepCycle)
	code = h.run("dep", "rm", edge["id"].(string))
	depCheckCLI(t, code == ExitOK, "rm: %d %s", code, h.stderr.String())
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
	responses := map[string][]byte{"agent list": []byte(`{"result":{"agents":[{"name":"meta","agent":"codex","pane_id":"p-meta","agent_status":"working"},{"name":"consumer","agent":"codex","pane_id":"p-consumer","agent_status":"idle"}]}}`), "pane read": []byte(testCodexIdlePane)}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) > 1 {
			return responses[args[0]+" "+args[1]], nil
		}
		return nil, nil
	}
	return h
}
func TestMailSendAfterWaitsAndRejectsUnsupportedModes(t *testing.T) {
	h := newDepWakeHarness(t)
	args := []string{"--to", "consumer", "--ask", "--due", "+30m", "--after", "task:missing", "work"}
	code, doc := h.result(append([]string{"mail", "send"}, append(args, "--json")...)...)
	depCheckCLI(t, code == ExitOK && doc["data"].(map[string]any)["state"] == "waiting", "JSON send: %d %v", code, doc)
	depCheckCLI(t, !strings.Contains(strings.Join(h.commands(), "\n"), "agent prompt"), "waiting ask was nudged")
	got := h.rows(`SELECT state,due,due_after_sec FROM messages`)
	depCheckCLI(t, len(got) == 1 && got[0] == "waiting|NULL|1800", "ask: %v", got)
	code = h.run(append([]string{"mail", "send"}, args...)...)
	depCheckCLI(t, code == ExitOK && strings.Contains(h.stdout.String(), "waiting for prerequisites"), "human send: %d %q", code, h.stdout.String())
	for _, bad := range [][]string{{"--to", "consumer", "--note", "--after", "task:x", "x"}, {"--to", "user", "--ask", "--after", "task:x", "x"}, {"--to", "consumer", "--ask", "--due", "+1m", "--machine", "remote", "--after", "task:x", "x"}, {"--re", "missing", "--after", "task:x", "x"}} {
		code = h.run(append([]string{"mail", "send"}, bad...)...)
		depCheckCLI(t, code == ExitError && strings.Contains(h.stderr.String(), "--after"), "unsupported %v: %d %s", bad, code, h.stderr.String())
	}
}
func TestWorkerSpawnAfterAndRequireAsk(t *testing.T) {
	h := spawnLaunchHarness(t, spawnLaunchConfig, new(bool))
	code, doc := spawnResult(h, "worker-example-gated", "--kind", "agy", "--task", "gated", "--ask", "work", "--after", "task:missing")
	depCheckCLI(t, code == ExitOK && doc["outcome"] == "ok", "spawn: %d %v", code, doc)
	got := h.rows(`SELECT state,due,due_after_sec FROM messages`)
	depCheckCLI(t, len(got) == 1 && got[0] == "waiting|NULL|1800", "initial ask: %v", got)
	code, doc = spawnResult(h, "worker-example-noask", "--kind", "agy", "--task", "noask", "--after", "task:x")
	assertError(t, code, doc, ExitError, "invalid_invocation")
}
func TestDepAddAnsweredProviderAndRemoveLastEdgeNudges(t *testing.T) {
	h := newDepWakeHarness(t)
	var provider, waiting store.Message
	err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		var err error
		due := h.now().Add(time.Hour)
		provider, err = tx.Send(store.Message{From: "meta", To: "consumer", Kind: store.KindAsk, Body: "done?", Due: &due}, "test")
		if err != nil {
			return err
		}
		if _, err = tx.Reply("consumer", provider.ID, "DONE", "test"); err != nil {
			return err
		}
		waiting, err = tx.Send(store.Message{From: "meta", To: "consumer", Kind: store.KindAsk, Body: "wait", DueAfterSec: 1800, Prerequisites: []string{"task:missing"}}, "test")
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	code, doc := h.result("dep", "add", "--consumer", "ask:"+waiting.ID, "--provider", "ask:"+provider.ID, "--json")
	depCheckCLI(t, code == ExitOK && doc["data"].(map[string]any)["edge"].(map[string]any)["state"] == "satisfied", "answered provider edge: %d %v", code, doc)
	edge := h.rows(`SELECT edge_id FROM dep_edges WHERE consumer_ref=? AND provider_ref='task:missing'`, "ask:"+waiting.ID)[0]
	code = h.run("dep", "rm", edge)
	depCheckCLI(t, code == ExitOK, "rm last edge: %d %s", code, h.stderr.String())
	got := h.rows(`SELECT state,due FROM messages WHERE message_id=?`, waiting.ID)
	depCheckCLI(t, len(got) == 1 && strings.HasPrefix(got[0], "sent|"), "ask after rm: %v", got)
	depCheckCLI(t, strings.Contains(strings.Join(h.commands(), "\n"), "herdr agent prompt p-consumer "), "dep rm did not nudge consumer: %v", h.commands())
}
func TestUnblockingReplyDecisionAndEvidenceNudgesConsumer(t *testing.T) {
	h := newDepWakeHarness(t)
	askID := h.send("p-consumer", "--to", "meta", "--ask", "--due", "+30m", "provide")["id"].(string)
	h.env = map[string]string{"HERDR_PANE_ID": "p-meta"}
	err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AskDecision(store.DecisionRecord{DecisionKey: "ready", Kind: store.DecisionQuestion, Prompt: "ready?"}); err != nil {
			return err
		}
		for _, ref := range []string{"ask:" + askID, "decision:ready", "evidence:run:true"} {
			if _, err := tx.Send(store.Message{From: "meta", To: "consumer", Kind: store.KindAsk, Body: "wait", DueAfterSec: 1800, Prerequisites: []string{ref}}, "test"); err != nil {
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
		code := h.run(args...)
		depCheckCLI(t, code == ExitOK, "%v: %d %s", args[:2], code, h.stderr.String())
		got := strings.Count(strings.Join(h.commands(), "\n"), "herdr agent prompt p-consumer ")
		depCheckCLI(t, got > mark, "%v did not nudge consumer: %v", args[:2], h.commands())
	}
}
