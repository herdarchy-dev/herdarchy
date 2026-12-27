package cli

import (
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestPrerequisitesGateDoneReviewAndApproval(t *testing.T) {
	h := newMailHarness(t)
	h.config(soloConfig + "\n[review]\ngitleaks = false\n")
	const head = "aaaa111122223333"
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		switch joined := strings.Join(args, " "); {
		case name == "herdr" && joined == "agent list":
			return []byte(mailAgents), nil
		case name == "git" && strings.Contains(joined, "rev-parse HEAD"):
			return []byte(head + "\n"), nil
		case name == "git" && strings.Contains(joined, "--git-common-dir"):
			return []byte("/repo/.git\n"), nil
		}
		return nil, nil
	}
	storetest.Exec(t, h.storeRoot(), `UPDATE roles SET worktree_path='/repo' WHERE role='w1'`)
	askID := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "--task", "T", "work")["id"].(string)
	h.showAsks(workerPane)
	h.env = map[string]string{"HERDR_PANE_ID": workerPane}
	ok := func(args ...string) {
		t.Helper()
		if code := h.run(args...); code != ExitOK {
			t.Fatalf("%v: exit %d, %s", args, code, h.stderr.String())
		}
	}
	refused := func(want string, args ...string) {
		t.Helper()
		code, doc := h.result(args...)
		assertError(t, code, doc, ExitRefused, want)
	}
	upstream := []string{"evidence", "run", "--role", "meta", "--", "build"}
	reply := []string{"mail", "reply", askID, "DONE"}
	evidence := []string{"evidence", "run", "--", "check"} // Without --task, the open ask names the prerequisites.
	gates := [][]string{{"review", "check"}, {"gate", "pre-push"}, {"decision", "check", "--key", "go"}}
	accept := func() {
		h.storeWrite(func(tx *store.Tx) error {
			_, err := tx.RecordReview(store.ReviewRecord{GitCommonDir: "/repo/.git", HeadSHA: head, Backend: "test", Verdict: store.VerdictAccept, CallerPane: workerPane})
			return err
		})
	}

	accept()
	ok("decision", "record", "--key", "go", "--head", head, "yes")
	for _, gate := range gates {
		ok(gate...) // No upstream edges.
	}
	for _, consumer := range []string{"task:T", "decision:go"} {
		ok("dep", "add", "--consumer", consumer, "--provider", "evidence:run:build")
	}
	ok(evidence...)
	for _, args := range append(gates, reply, []string{"decision", "ask", "--key", "go", "--supersede", "again", "Go?"}) {
		refused(store.CodeDepUnsatisfied, args...)
	}
	assertBlock(t, h.stopAgain(workerPane, "DONE").stdout, "is not satisfied. Record evidence again")

	ok(upstream...)
	refused(store.CodeDepStale, reply...) // The evidence is older than its prerequisite.
	ok(evidence...)
	accept()
	ok("decision", "record", "--key", "go", "--head", head, "yes")
	for _, gate := range gates {
		ok(gate...)
	}
	ok(upstream...)
	for _, args := range append(gates, reply) {
		refused(store.CodeDepStale, args...)
	}

	storetest.Exec(t, h.storeRoot(), `UPDATE dep_edges SET bound_fingerprint=NULL`) // As edges satisfied before schema 20.
	ok(evidence...)
	ok(reply...)
	storetest.Exec(t, h.storeRoot(), `ALTER TABLE dep_edges RENAME TO unread`)
	ok("gate", "bash", "--command", "ls") // An ordinary command reads no dependency.
}
