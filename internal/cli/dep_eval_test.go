package cli

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestDepEvalPRLifecycleAndFailedSweep(t *testing.T) {
	for _, tc := range []struct {
		name, view, edge, ask string
		ghErr                 error
		code                  int
		observed              string
	}{{"open", `{"state":"OPEN","headRefOid":"head"}`, "pending", "waiting", nil, ExitOK, "1"}, {"merged", `{"state":"MERGED","mergedAt":"2030-01-01T08:00:00Z","mergeCommit":{"oid":"merge"},"headRefOid":"head"}`, "satisfied", "sent", nil, ExitOK, "1"}, {"closed", `{"state":"CLOSED","mergedAt":null,"mergeCommit":null,"headRefOid":"head"}`, "failed", "waiting", nil, ExitOK, "1"}, {"transient", "", "pending", "waiting", errors.New("temporary GitHub error"), ExitTempFail, "0"}} {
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
			if tc.name == "merged" {
				depCheckCLI(t, strings.Contains(got[0], "2030-01-01T09:30:00Z") && strings.Contains(got[1], "2030-01-01T09:30:00Z"), "due: %v", got)
			}
			depCheckCLI(t, strings.Join(h.rows(`SELECT observed FROM dep_observations`), "") == tc.observed, "observations: %v", h.rows(`SELECT observed FROM dep_observations`))
			if tc.name == "closed" {
				h.env, h.at = map[string]string{"HOME": h.home()}, h.now().Add(16*time.Minute)
				h.storeWrite(func(tx *store.Tx) error {
					return tx.SetTurn("consumer", store.RoleTurn{Session: "session", Turn: store.TurnIdle})
				})
				for range 2 {
					code, _ = h.result("mail", "sweep")
					depCheckCLI(t, code == ExitOK && strings.Contains(h.stdout.String(), "dep_failed") && !strings.Contains(h.stdout.String(), `"cause":"silent"`), "sweep: %d %s", code, h.stdout.String())
				}
				notes := h.rows(`SELECT sender||'|'||recipient||'|'||wakes FROM messages WHERE kind='note' ORDER BY seq`)
				depCheckCLI(t, strings.Join(notes, ",") == "consumer|meta|1,consumer|meta|1", "failed dependency notes: %v", notes)
				asks := h.rows(`SELECT state FROM messages WHERE kind='ask' ORDER BY seq`)
				depCheckCLI(t, strings.Join(asks, ",") == "waiting,waiting", "failed consumer states: %v", asks)
			}
		})
	}
}
