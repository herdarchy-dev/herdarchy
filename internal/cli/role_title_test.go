package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

type roleTitleJSON struct {
	Role  string `json:"role"`
	Title string `json:"title"`
	AskID string `json:"ask_id"`
}

func seedRoleTitleStore(t *testing.T, h *harness, pane string) string {
	t.Helper()
	root := h.storeRoot()
	storetest.Init(t, root, store.Seed{Target: "solo", MachineID: "machine"})
	storetest.Exec(t, root,
		`INSERT INTO roles (role, parent_role, tier, machine, pane_id, state, created_at, updated_at)
		 VALUES ('meta', NULL, 'meta', 'local', '', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO roles (role, parent_role, tier, machine, pane_id, state, created_at, updated_at)
		 VALUES ('worker', 'meta', 'worker', 'local', '`+pane+`', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	)
	return filepath.Join(root, store.FileName)
}

func TestRoleTitleUsesOldestOpenAskAndTruncates(t *testing.T) {
	h := newHarness(t)
	path := seedRoleTitleStore(t, h, "pane-1")
	long := strings.Repeat("a", 50)
	storetest.Exec(t, h.storeRoot(),
		`INSERT INTO messages (message_id, sender, recipient, kind, body, wakes, due, state, sent_at)
		 VALUES ('oldest', 'meta', 'worker', 'ask', '  ' || char(10) || '  `+long+` more text', 1, '2026-01-02T00:00:00Z', 'delivered', '2026-01-01T00:00:00Z')`,
		`INSERT INTO messages (message_id, sender, recipient, kind, body, wakes, due, state, sent_at)
		 VALUES ('newer', 'meta', 'worker', 'ask', 'newer ask', 1, '2026-01-02T00:00:00Z', 'sent', '2026-01-01T00:00:01Z')`,
	)
	h.env = map[string]string{"HERDR_PANE_ID": "pane-1"}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if code := h.run("role", "title"); code != ExitOK {
		t.Fatalf("exit = %d, stderr %q", code, h.stderr.String())
	}
	want := "worker: " + strings.Repeat("a", 39) + "…\n"
	if got := h.stdout.String(); got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if code := h.run("role", "title", "--json"); code != ExitOK {
		t.Fatalf("json exit = %d, stderr %q", code, h.stderr.String())
	}
	var got roleTitleJSON
	if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
		t.Fatalf("decode JSON %q: %v", h.stdout.String(), err)
	}
	if got != (roleTitleJSON{Role: "worker", Title: strings.TrimSuffix(want, "\n"), AskID: "oldest"}) {
		t.Fatalf("JSON = %#v", got)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatal("store file changed after role title query")
	}
}

func TestRoleTitleWithoutOpenAskIsRoleName(t *testing.T) {
	h := newHarness(t)
	seedRoleTitleStore(t, h, "pane-1")
	h.env = map[string]string{"HERDR_PANE_ID": "pane-1"}
	if code := h.run("role", "title"); code != ExitOK || h.stdout.String() != "worker\n" {
		t.Fatalf("exit = %d, stdout %q, stderr %q", code, h.stdout.String(), h.stderr.String())
	}
}

func TestRoleTitleEmptyForUnknownPaneMissingStoreAndNewerSchema(t *testing.T) {
	t.Run("empty pane", func(t *testing.T) {
		h := newHarness(t)
		seedRoleTitleStore(t, h, "pane-1")
		h.env = map[string]string{"HERDR_PANE_ID": ""}
		assertRoleTitleEmpty(t, h)
	})
	t.Run("unknown pane", func(t *testing.T) {
		h := newHarness(t)
		seedRoleTitleStore(t, h, "pane-1")
		h.env = map[string]string{"HERDR_PANE_ID": "unknown"}
		assertRoleTitleEmpty(t, h)
	})
	t.Run("missing store", func(t *testing.T) {
		h := newHarness(t)
		h.env = map[string]string{"HERDR_PANE_ID": "pane-1"}
		assertRoleTitleEmpty(t, h)
	})
	t.Run("newer schema", func(t *testing.T) {
		h := newHarness(t)
		seedRoleTitleStore(t, h, "pane-1")
		storetest.RecordNewerSchema(t, h.storeRoot())
		h.env = map[string]string{"HERDR_PANE_ID": "pane-1"}
		assertRoleTitleEmpty(t, h)
	})
}

func assertRoleTitleEmpty(t *testing.T, h *harness) {
	t.Helper()
	if code := h.run("role", "title"); code != ExitOK || h.stdout.Len() != 0 {
		t.Fatalf("exit = %d, stdout %q, stderr %q", code, h.stdout.String(), h.stderr.String())
	}
	if code := h.run("role", "title", "--json"); code != ExitOK || h.stdout.Len() != 0 {
		t.Fatalf("json exit = %d, stdout %q, stderr %q", code, h.stdout.String(), h.stderr.String())
	}
}
