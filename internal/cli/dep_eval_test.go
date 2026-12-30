package cli

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestDepEvalPRLifecycleAndFailedSweep(t *testing.T) {
	for _, tc := range []struct {
		name, view, edge, ask, observed string
		ghErr                           error
		code                            int
	}{{"open", `{"state":"OPEN","headRefOid":"head"}`, "pending", "waiting", "1", nil, ExitOK}, {"merged", `{"state":"MERGED","mergedAt":"2030-01-01T08:00:00Z","mergeCommit":{"oid":"merge"},"headRefOid":"head"}`, "satisfied", "sent", "1", nil, ExitOK}, {"closed", `{"state":"CLOSED","mergedAt":null,"mergeCommit":null,"headRefOid":"head"}`, "failed", "waiting", "1", nil, ExitOK}, {"transient", "", "pending", "waiting", "0", errors.New("temporary GitHub error"), ExitTempFail}} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDepWakeHarness(t)
			h.send(metaPane, "--to", "consumer", "--ask", "--due", "+30m", "--after", "pr:example/project#42", "work")
			h.send(metaPane, "--to", "consumer", "--ask", "--due", "+30m", "--after", "pr:example/project#42", "work")
			prior, calls := h.runner.Handle, 0
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if name != "gh" {
					return prior(name, args)
				}
				calls++
				return []byte(tc.view), tc.ghErr
			}
			code, doc := h.result("dep", "eval")
			depCheckCLI(t, code == tc.code && calls == 1, "eval: %d calls=%d result=%v stderr=%s", code, calls, doc, h.stderr.String())
			depCheckCLI(t, strings.Contains(h.stdout.String(), "temporary GitHub error") == (tc.ghErr != nil), "warning: %v", doc)
			got := h.rows(`SELECT e.state||'|'||m.state||'|'||coalesce(m.due,'') FROM dep_edges e JOIN messages m ON e.consumer_ref='ask:'||m.message_id ORDER BY e.edge_id`)
			depCheckCLI(t, len(got) == 2 && strings.HasPrefix(got[0], tc.edge+"|"+tc.ask+"|") && strings.HasPrefix(got[1], tc.edge+"|"+tc.ask+"|"), "edges/asks: %v", got)
			depCheckCLI(t, tc.ask != "sent" || strings.Contains(got[0], "2030-01-01T09:30:00Z"), "due: %v", got)
			depCheckCLI(t, strings.Join(h.rows(`SELECT observed FROM dep_observations`), "") == tc.observed, "observations: %v", h.rows(`SELECT observed FROM dep_observations`))
			if tc.name == "closed" {
				h.env, h.at = map[string]string{"HOME": h.home()}, h.now().Add(16*time.Minute)
				h.storeWrite(func(tx *store.Tx) error {
					return tx.SetTurn("consumer", store.RoleTurn{Session: "session", Turn: store.TurnIdle})
				})
				h.result("mail", "sweep")
				code, _ = h.result("mail", "sweep")
				depCheckCLI(t, code == ExitOK && strings.Contains(h.stdout.String(), "dep_failed") && !strings.Contains(h.stdout.String(), `"cause":"silent"`), "sweep: %d %s", code, h.stdout.String())
				stateNotes := h.rows(`SELECT state||'|'||(SELECT group_concat(sender||'|'||recipient||'|'||wakes) FROM messages n WHERE n.kind='note' AND n.re=a.message_id) FROM messages a WHERE kind='ask' ORDER BY seq`)
				depCheckCLI(t, strings.Join(stateNotes, ",") == "waiting|consumer|meta|1,waiting|consumer|meta|1", "failed dependency states/notes: %v", stateNotes)
			}
		})
	}
}

func TestDepEvalPromotesSlotWaitersInGlobalFIFOOrder(t *testing.T) {
	h := newDepWakeHarness(t)
	h.storeWrite(func(tx *store.Tx) error {
		if _, err := tx.SetPolicyOverride(store.OverrideMaxConcurrentPrefix+"codex", "2", h.now().Add(time.Hour), "limit queue", "test"); err != nil {
			return err
		}
		for _, ref := range []string{"pr:z-example/project#1", "pr:a-example/project#1"} {
			_, err := tx.Send(store.Message{From: store.Meta, To: "consumer", Kind: store.KindAsk, Body: "work", DueAfterSec: 60, Prerequisites: []string{"slot:codex", ref}}, "test")
			if err != nil {
				return err
			}
		}
		return nil
	})
	prior := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "gh" {
			return []byte(`{"state":"MERGED","mergeCommit":{"oid":"merge"},"headRefOid":"head"}`), nil
		}
		return prior(name, args)
	}
	if code := h.run("dep", "eval"); code != ExitOK {
		t.Fatalf("dep eval: %d %s", code, h.stderr.String())
	}
	rows := h.rows(`SELECT state FROM messages WHERE kind='ask' ORDER BY seq`)
	depCheckCLI(t, slices.Equal(rows, []string{"sent", "waiting"}), "PR observations did not preserve global slot FIFO: %v", rows)
}
