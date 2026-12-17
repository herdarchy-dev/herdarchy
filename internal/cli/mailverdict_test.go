package cli

import (
	"reflect"
	"strings"
	"testing"
)

// A turn that was shown an ask and ends without a verdict a second time,
// after the block that asked for one, sets the ask aside. Its last message
// goes to the asker in a note that wakes it, in any language: the asker
// must not depend on the agent writing DONE, BLOCKED or QUESTION. The first
// end without a verdict, which the block follows, wakes nobody. At a Stop
// that cannot block, the first end sends the ask back to unread mail
// instead, and the end that sets it aside wakes the asker.
func TestAnEndWithoutAVerdictWakesTheAsker(t *testing.T) {
	cases := map[string]struct {
		limit string
		// woken: the waiter wakes a new turn for the ask between the
		// two ends.
		woken bool
	}{
		"blocked for a verdict":       {"", false},
		"at a Stop that cannot block": {"1", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			fastWait(t)
			h := newMailHarness(t)
			h.hookEnv = map[string]string{"CLAUDE_CODE_STOP_HOOK_BLOCK_CAP": tc.limit}
			h.start(metaPane)
			a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "the task")
			h.showAsks(workerPane)
			first := h.stopAgain(workerPane, "完了しました")
			if tc.woken {
				assertBlock(t, first.stdout, "")
				if !h.waitWakes() {
					t.Fatal("the waiter did not wake a new turn for the ask")
				}
				h.prompt(workerPane)
				assertBlock(t, h.stopAgain(workerPane, "Woken.").stdout, filedOnAsk(a, "meta"))
			} else {
				assertBlock(t, first.stdout, "without a verdict")
			}
			if r := h.stopAgain(workerPane, "完了しました"); r != (hookResult{}) {
				t.Fatalf("the end that sets the ask aside: %+v, want nothing", r)
			}
			if got := h.stateOf(a); got != "delivered" {
				t.Fatalf("the ask is %s, want it set aside", got)
			}
			got := h.rows(`SELECT recipient, kind, wakes, re, body FROM messages WHERE sender = 'w1' ORDER BY seq`)
			id := a["id"].(string)
			want := []string{"meta|note|0|" + id + "|完了しました", "meta|note|1|" + id + "|完了しました"}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("notes %q, want %q", got, want)
			}
			r := h.hook(metaPane, "wait", fixture(t, "stop", nil), "--for", "1s")
			if r.code != ExitRefused || !strings.Contains(r.stderr, "new mail for meta") {
				t.Fatalf("meta's waiter: %+v, want a wake for the note", r)
			}
		})
	}
}
