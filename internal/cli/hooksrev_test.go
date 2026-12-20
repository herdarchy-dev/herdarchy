package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var hooksRevPrefix = fmt.Sprintf("%s=%d ", hooksRevEnv, hooksRevision)

// Every hook command in all three hooks files passes hooksRevision.
func TestHooksFilesCarryHooksRevision(t *testing.T) {
	for _, name := range []string{"hooks/hooks.json", "hooks/codex-hooks.json", "hooks.json"} {
		data, err := os.ReadFile(filepath.Join(pluginDir, name))
		if err != nil {
			t.Fatal(err)
		}
		all := strings.Count(string(data), `"command": "`)
		ok := strings.Count(string(data), `"command": "`+hooksRevPrefix+"herdarchy ")
		if all == 0 || ok != all {
			t.Errorf("%s: %d of %d hook commands start with %q", name, ok, all, hooksRevPrefix)
		}
	}
}

// A hook with an older hooks revision, or none, marks its session once and
// adds one line of context, and still does its normal work.
func TestOldHooksRevisionMarksTheSessionOnce(t *testing.T) {
	for _, rev := range []string{"", "0", "junk"} {
		h := newMailHarness(t)
		h.hookEnv = map[string]string{hooksRevEnv: rev}
		if r := h.start(workerPane); r.code != ExitOK || r.stdout != staleHooksNotice {
			t.Fatalf("rev %q start: %+v", rev, r)
		}
		if r := h.prompt(workerPane); r.code != ExitOK || r.stdout != "" {
			t.Fatalf("rev %q prompt: %+v, want no second notice", rev, r)
		}
		if got := h.turn("w1"); got != session+"|busy" {
			t.Fatalf("rev %q turn %q, want the prompt hook's normal work", rev, got)
		}
	}
}
