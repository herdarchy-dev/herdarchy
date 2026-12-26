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
	Tier  string `json:"tier"`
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

func TestRoleTitleIgnoresOpenAskPreview(t *testing.T) {
	t.Parallel()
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
	want := "worker\n"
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
	if got != (roleTitleJSON{Role: "worker", Tier: "worker", Title: "worker"}) {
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

func TestRoleTitleJSONIncludesEachTierAndPlainOutputStaysTitleOnly(t *testing.T) {
	h := newHarness(t)
	root := h.storeRoot()
	storetest.Init(t, root, store.Seed{Target: "solo", MachineID: "machine"})
	storetest.Exec(t, root,
		`INSERT INTO roles (role, parent_role, tier, machine, pane_id, state, created_at, updated_at)
		 VALUES ('meta', NULL, 'meta', 'local', 'pane-meta', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO roles (role, parent_role, tier, machine, pane_id, state, created_at, updated_at)
		 VALUES ('lead', 'meta', 'lead', 'local', 'pane-lead', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO roles (role, parent_role, tier, machine, pane_id, state, created_at, updated_at)
		 VALUES ('worker', 'meta', 'worker', 'local', 'pane-worker', 'active', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
	)
	for _, tt := range []struct {
		role string
		tier string
		pane string
	}{
		{role: "meta", tier: "meta", pane: "pane-meta"},
		{role: "lead", tier: "lead", pane: "pane-lead"},
		{role: "worker", tier: "worker", pane: "pane-worker"},
	} {
		t.Run(tt.tier, func(t *testing.T) {
			h.env = map[string]string{"HERDR_PANE_ID": tt.pane}
			if code := h.run("role", "title", "--json"); code != ExitOK {
				t.Fatalf("json exit = %d, stderr %q", code, h.stderr.String())
			}
			var got roleTitleJSON
			if err := json.Unmarshal(h.stdout.Bytes(), &got); err != nil {
				t.Fatalf("decode JSON %q: %v", h.stdout.String(), err)
			}
			if got != (roleTitleJSON{Role: tt.role, Tier: tt.tier, Title: tt.role}) {
				t.Fatalf("JSON = %#v, want role/tier/title %q/%q/%q", got, tt.role, tt.tier, tt.role)
			}
			if code := h.run("role", "title"); code != ExitOK || h.stdout.String() != tt.role+"\n" {
				t.Fatalf("plain exit = %d, stdout %q, stderr %q", code, h.stdout.String(), h.stderr.String())
			}
		})
	}

	h.env = map[string]string{"HERDR_PANE_ID": "pane-unregistered"}
	assertRoleTitleEmpty(t, h)
}

func TestRoleTitleWithoutOpenAskIsRoleName(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seedRoleTitleStore(t, h, "pane-1")
	h.env = map[string]string{"HERDR_PANE_ID": "pane-1"}
	if code := h.run("role", "title"); code != ExitOK || h.stdout.String() != "worker\n" {
		t.Fatalf("exit = %d, stdout %q, stderr %q", code, h.stdout.String(), h.stderr.String())
	}
	storetest.Exec(t, h.storeRoot(), `UPDATE roles SET state='collected' WHERE role='worker'`)
	assertRoleTitleEmpty(t, h)
}

func TestRoleTitleEmptyForUnknownPaneMissingStoreAndNewerSchema(t *testing.T) {
	t.Parallel()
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
