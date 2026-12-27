package cli

import (
	"context"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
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
	h := newMailHarness(t)
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	role := store.RoleRecord{Role: "consumer", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-consumer", AgentKind: "codex"}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error { _, err := tx.AdoptRole(role); return err }); err != nil {
		t.Fatal(err)
	}
	responses := map[string][]byte{"agent list": []byte(`{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","agent_status":"working"},{"name":"consumer","agent":"codex","pane_id":"p-consumer","agent_status":"idle"}]}}`), "pane read": []byte(testCodexIdlePane)}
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
	got := h.rows(`SELECT state,due,due_after_sec FROM messages`)
	depCheckCLI(t, len(got) == 1 && got[0] == "waiting|NULL|1800" && !strings.Contains(strings.Join(h.commands(), "\n"), "agent prompt"), "waiting ask: %v", got)
	code = h.run(append([]string{"mail", "send"}, args...)...)
	depCheckCLI(t, code == ExitOK && strings.Contains(h.stdout.String(), "waiting for prerequisites"), "human send: %d %q", code, h.stdout.String())
	for _, bad := range [][]string{{"--to", "consumer", "--note", "--after", "task:x", "x"}, {"--to", "user", "--ask", "--after", "task:x", "x"}, {"--re", "missing", "--after", "task:x", "x"}} {
		code = h.run(append([]string{"mail", "send"}, bad...)...)
		depCheckCLI(t, code == ExitError && strings.Contains(h.stderr.String(), "--after"), "unsupported %v: %d %s", bad, code, h.stderr.String())
	}
}
func TestWorkerSpawnAfterAndRequireAsk(t *testing.T) {
	h := spawnLaunchHarness(t, spawnLaunchConfig+"\n[mail]\ntask_command = \"task-sync\"\n", new(bool))
	code, doc := spawnResult(h, "worker-example-gated", "--kind", "agy", "--task", "gated", "--ask", "work", "--task-id", "gated-task", "--after", "task:missing")
	depCheckCLI(t, code == ExitOK && doc["outcome"] == "ok" && !strings.Contains(strings.Join(h.commands(), "\n"), "task-sync working"), "waiting spawn: %d %v", code, doc)
	got := h.rows(`SELECT state,due,due_after_sec FROM messages`)
	depCheckCLI(t, len(got) == 1 && got[0] == "waiting|NULL|1800", "initial ask: %v", got)
	code, doc = spawnResult(h, "worker-example-noask", "--kind", "agy", "--task", "noask", "--after", "task:x")
	assertError(t, code, doc, ExitError, "invalid_invocation")
}
func TestAskWithSatisfiedPrerequisiteIsReportedOnce(t *testing.T) {
	const mail = "\n[mail]\ntask_command = \"task-sync\"\n"
	answer := []string{"decision", "record", "--key", "ready", "--head", "abcdef", "yes"}
	check := func(h *harness, code int) {
		t.Helper()
		got := strings.Count(strings.Join(h.commands(), "\n"), "task-sync working --task gated-task")
		depCheckCLI(t, code == ExitOK && got == 1, "exit %d, reported %d times, want once: %v", code, got, h.commands())
	}
	h := newDepWakeHarness(t)
	h.config(soloConfig + mail)
	h.run(answer...)
	check(h, h.run("mail", "send", "--to", "consumer", "--ask", "--due", "+30m", "--after", "decision:ready", "--task", "gated-task", "work"))
	h = spawnLaunchHarness(t, spawnLaunchConfig+mail, new(bool))
	h.run(answer...)
	code, _ := spawnResult(h, "worker-example-gated", "--kind", "agy", "--task", "gated", "--ask", "work", "--task-id", "gated-task", "--after", "decision:ready")
	check(h, code)
}
func TestUnblockingReplyDecisionAndEvidenceNudgesConsumer(t *testing.T) {
	h := newDepWakeHarness(t)
	h.config(soloConfig + "\n[mail]\ntask_command = \"task-sync\"\n")
	askID := h.send("p-consumer", "--to", "meta", "--ask", "--due", "+30m", "provide")["id"].(string)
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	code, taskAsk := h.result("mail", "send", "--to", "consumer", "--ask", "--due", "+30m", "--after", "ask:"+askID, "--task", "gated-task", "--json", "gated")
	depCheckCLI(t, code == ExitOK && taskAsk["data"].(map[string]any)["state"] == "waiting", "task ask: %d %v", code, taskAsk)
	depCheckCLI(t, !strings.Contains(strings.Join(h.commands(), "\n"), "task-sync working"), "waiting ask notified working")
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
	for _, args := range [][]string{{"mail", "reply", askID, "DONE"}, {"decision", "record", "--key", "ready", "--head", "abcdef", "yes"}, {"evidence", "run", "--role", "meta", "--head", "abcdef", "--", "true"}} {
		mark := strings.Count(strings.Join(h.commands(), "\n"), "herdr agent prompt p-consumer ")
		code := h.run(args...)
		depCheckCLI(t, code == ExitOK, "%v: %d %s", args[:2], code, h.stderr.String())
		got := strings.Count(strings.Join(h.commands(), "\n"), "herdr agent prompt p-consumer ")
		depCheckCLI(t, got > mark && (args[0] != "mail" || strings.Contains(strings.Join(h.commands(), "\n"), "task-sync working --task gated-task")), "%v did not nudge and notify consumer: %v", args[:2], h.commands())
	}
}
