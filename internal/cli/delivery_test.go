package cli

import (
	"strings"
	"testing"
)

// Text output escapes control characters in values from herdr, so a due token
// cannot add lines or send escape sequences to the terminal.
func TestPatrolTextEscapesControlCharacters(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config("[patrol]\nleads = [\"lead-a\"]\n")
	h.answer(`{"result":{"type":"agent_list","agents":[
 {"name":"lead-a","pane_id":"w1:p1\u001b[2J","tab_id":"w1:t1","agent_status":"idle",
  "tokens":{"due":"soon\nclosed\tforged\u001b]0;title\u0007"}}]}}`, nil)
	if code := h.run("patrol", "--local-only", "--dry-run"); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	out := h.stdout.String()
	for _, want := range []string{
		"invalid_due",
		"lead-a",
		`pane="w1:p1\x1b[2J"`,
		`due="soon\nclosed\tforged\x1b]0;title\a"`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, missing escaped %q", out, want)
		}
	}
	if strings.Count(out, "\n") != 1 {
		t.Fatalf("expected 1 line (no injected newlines), got %q", out)
	}
}
