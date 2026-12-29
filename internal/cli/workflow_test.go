package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func workflowHarness(t *testing.T, flow string) (*harness, string) {
	t.Helper()
	h := newMailHarness(t)
	storetest.Exec(t, h.storeRoot(), "UPDATE roles SET workflow='"+flow+"' WHERE role='w1'")
	var ask store.Message
	h.storeWrite(func(tx *store.Tx) error {
		due := h.now().Add(time.Hour)
		var err error
		ask, err = tx.Send(store.Message{From: store.Meta, To: "w1", Kind: store.KindAsk, Body: "work", Due: &due}, "test")
		return err
	})
	h.env = map[string]string{"HERDR_PANE_ID": workerPane}
	return h, ask.ID
}

func TestWorkflowCLIOrderCompletionAndDefault(t *testing.T) {
	assertNext := func(doc map[string]any) {
		t.Helper()
		info := doc["error"].(map[string]any)
		if info["next_action"] != "herdarchy evidence run" {
			t.Fatalf("next action = %v", info["next_action"])
		}
	}
	h, ask := workflowHarness(t, store.WorkflowImplReviewPR)
	h.showAsks(workerPane)
	stop := h.stopAgain(workerPane, "DONE: finished")
	if stop.code != ExitOK || !strings.Contains(stop.stdout, "herdarchy evidence run") {
		t.Fatalf("premature DONE: %+v", stop)
	}
	code, doc := h.result("review")
	assertError(t, code, doc, ExitRefused, store.CodeWorkflowOrderRefused)
	assertNext(doc)
	code, doc = h.result("decision", "ask", "--key", "repo:pr-7:merge", "--operation", "merge", "--head", "head-one", "Merge PR 7?")
	assertError(t, code, doc, ExitRefused, store.CodeWorkflowIncomplete)
	assertNext(doc)
	for _, args := range [][]string{{"mail", "reply", ask, "finished"}, {"mail", "send", "--re", ask, "finished"}} {
		code, doc = h.result(args...)
		assertError(t, code, doc, ExitRefused, store.CodeWorkflowIncomplete)
		assertNext(doc)
	}
	if err := gate.CheckWorkflowBeforeReview(store.WorkflowView{Stage: "escalated"}); !isStoreCode(err, store.CodeWorkflowBoundExceeded) {
		t.Fatalf("bound refusal = %v", err)
	}
	plain, ask := workflowHarness(t, "")
	if code, doc = plain.result("mail", "reply", ask, "finished"); code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("empty workflow changed reply: exit=%d doc=%v", code, doc)
	}
}

func TestWorkflowBoundWakesParentOnce(t *testing.T) {
	h, _ := workflowHarness(t, store.WorkflowImplReview)
	h.showAsks(workerPane)
	storetest.Exec(t, h.storeRoot(), "UPDATE roles SET worktree_path='/repo', max_rework=1 WHERE role='w1'")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		joined := strings.Join(args, " ")
		switch {
		case name == "herdr" && joined == "agent list":
			return []byte(`{"result":{"agents":[]}}`), nil
		case name == "git" && strings.Contains(joined, "rev-parse HEAD"):
			return []byte("head-one\n"), nil
		case name == "git" && strings.Contains(joined, "--git-common-dir"):
			return []byte("/repo/.git\n"), nil
		case name == "git" && strings.Contains(joined, "--abbrev-ref HEAD"):
			return []byte("topic\n"), nil
		}
		return nil, nil
	}
	h.storeWrite(func(tx *store.Tx) error {
		if _, err := tx.RecordReview(store.ReviewRecord{GitCommonDir: "/repo/.git", Branch: "topic", HeadSHA: "head-one", Backend: "test", Verdict: store.VerdictReject}); err != nil {
			return err
		}
		return sendWorkflowEscalationInTx(tx, workflowContext{
			role: store.RoleRecord{Role: "w1"}, gitCommonDir: "/repo/.git", branch: "topic", headSHA: "head-one",
		})
	})
	for i := 0; i < 2; i++ {
		code, doc := h.result("review", "--cwd", "/repo")
		assertError(t, code, doc, ExitRefused, store.CodeWorkflowBoundExceeded)
	}
	if notes := h.rows(`SELECT wakes FROM messages WHERE sender='w1' AND recipient='meta' AND kind='note'`); len(notes) != 1 || notes[0] != "1" {
		t.Fatalf("parent escalation notes = %v", notes)
	}
}
