package cli

import (
	"errors"
	"strings"
	"testing"
)

func TestDepEvalPRLifecycleAndFailedSweep(t *testing.T) {
	for _, tc := range []struct {
		name, view, edge, ask string
		ghErr                 error
		code                  int
		observed              string
	}{
		{name: "open", view: `{"state":"OPEN","headRefOid":"head"}`, edge: "pending", ask: "waiting", code: ExitOK, observed: "1"},
		{name: "merged", view: `{"state":"CLOSED","mergedAt":"2030-01-01T08:00:00Z","mergeCommit":{"oid":"merge"},"headRefOid":"head"}`, edge: "satisfied", ask: "sent", code: ExitOK, observed: "1"},
		{name: "closed", view: `{"state":"CLOSED","mergedAt":null,"mergeCommit":null,"headRefOid":"head"}`, edge: "failed", ask: "waiting", code: ExitOK, observed: "1"},
		{name: "transient", ghErr: errors.New("temporary GitHub error"), edge: "pending", ask: "waiting", code: ExitTempFail, observed: "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newDepWakeHarness(t)
			for range 2 {
				if code, _ := h.result("mail", "send", "--to", "consumer", "--ask", "--due", "+30m", "--after", "pr:example/project#42", "work"); code != ExitOK {
					t.Fatalf("send waiting ask exit=%d: %s", code, h.stderr.String())
				}
			}
			prior := h.runner.Handle
			calls := 0
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if name == "gh" {
					calls++
					return []byte(tc.view), tc.ghErr
				}
				return prior(name, args)
			}
			code, doc := h.result("dep", "eval")
			if code != tc.code || calls != 1 {
				t.Fatalf("eval exit=%d calls=%d result=%v stderr=%s", code, calls, doc, h.stderr.String())
			}
			if strings.Contains(h.stdout.String(), "temporary GitHub error") != (tc.ghErr != nil) {
				t.Fatalf("warning mismatch: %v", doc)
			}
			got := h.rows(`SELECT e.state||'|'||m.state||'|'||coalesce(m.due,'') FROM dep_edges e JOIN messages m ON e.consumer_ref='ask:'||m.message_id ORDER BY e.edge_id`)
			if len(got) != 2 || !strings.HasPrefix(got[0], tc.edge+"|"+tc.ask+"|") || !strings.HasPrefix(got[1], tc.edge+"|"+tc.ask+"|") {
				t.Fatalf("edges and asks = %v", got)
			}
			if tc.name == "merged" && (!strings.Contains(got[0], "2030-01-01T09:30:00Z") || !strings.Contains(got[1], "2030-01-01T09:30:00Z")) {
				t.Fatalf("unblocked due times = %v", got)
			}
			if rows := h.rows(`SELECT observed FROM dep_observations`); len(rows) != 1 || rows[0] != tc.observed {
				t.Fatalf("observations = %v", rows)
			}
			if tc.name == "closed" {
				h.env["HOME"] = h.home()
				for range 2 {
					code, _ := h.result("mail", "sweep")
					if code != ExitOK || !strings.Contains(h.stdout.String(), "dep_failed") {
						t.Fatalf("dep_failed sweep exit=%d data=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
					}
				}
				if rows := h.rows(`SELECT sender||'|'||recipient||'|'||wakes FROM messages WHERE kind='note' ORDER BY seq`); len(rows) != 2 || rows[0] != "consumer|meta|1" || rows[1] != "consumer|meta|1" {
					t.Fatalf("failed dependency notes were not deduplicated waking notes: %v", rows)
				}
				if rows := h.rows(`SELECT state FROM messages WHERE kind='ask' ORDER BY seq`); len(rows) != 2 || rows[0] != "waiting" || rows[1] != "waiting" {
					t.Fatalf("failed prerequisite closed its consumer: %v", rows)
				}
			}
		})
	}
}
