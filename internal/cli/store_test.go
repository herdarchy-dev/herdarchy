package cli

import (
	"fmt"
	"os"
	"strconv"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

func TestStoreMigrateDropsLegacyTablesAndPreservesStore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.initReal("solo")

	// Recreate the version-16 schema state, including rows in each obsolete table.
	const (
		captureTable = "capture_" + "candidates"
		routeKinds   = "peer_route_" + "kinds"
		routes       = "peer_" + "routes"
	)
	storetest.Exec(t, h.storeRoot(), storetest.UndoV20,
		`DELETE FROM goose_db_version WHERE version_id >= 17`,
		`DROP TABLE policy_override_events`,
		`DROP TABLE policy_overrides`,
		`DROP TABLE IF EXISTS dep_edges`,
		`DROP TABLE IF EXISTS dep_observations`,
		fmt.Sprintf(`CREATE TABLE %s (
			candidate_id TEXT NOT NULL PRIMARY KEY CHECK (candidate_id <> ''),
			role TEXT NOT NULL CHECK (role <> ''),
			source_span TEXT NOT NULL DEFAULT '',
			summary TEXT NOT NULL CHECK (summary <> ''),
			status TEXT NOT NULL CHECK (status IN ('open', 'linked', 'dismissed')),
			disposition_reason TEXT NOT NULL DEFAULT '',
			linked_id TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		) STRICT`, captureTable),
		fmt.Sprintf(`CREATE INDEX %s_role_open ON %s (role, status) WHERE status = 'open'`, captureTable, captureTable),
		fmt.Sprintf(`CREATE UNIQUE INDEX %s_dedup ON %s (role, source_span) WHERE source_span <> ''`, captureTable, captureTable),
		fmt.Sprintf(`INSERT INTO %s (candidate_id, role, summary, status, created_at, updated_at)
			VALUES ('legacy-capture', 'meta', 'legacy row', 'open', '2026-12-26T00:00:00Z', '2026-12-26T00:00:00Z')`, captureTable),
		fmt.Sprintf(`CREATE TABLE %s (
			route_id TEXT PRIMARY KEY CHECK (route_id <> ''),
			source_store_id TEXT NOT NULL,
			source_machine_id TEXT NOT NULL CHECK (source_machine_id <> ''),
			enabled_revision INTEGER NOT NULL CHECK (enabled_revision >= 1)
		) STRICT`, routes),
		fmt.Sprintf(`CREATE TABLE %s (
			route_id TEXT NOT NULL REFERENCES %s (route_id),
			kind TEXT NOT NULL CHECK (kind IN ('inventory', 'reports', 'observations')),
			PRIMARY KEY (route_id, kind)
		) STRICT`, routeKinds, routes),
		fmt.Sprintf(`INSERT INTO %s VALUES ('legacy-route', 'legacy-store', 'remote', 1)`, routes),
		fmt.Sprintf(`INSERT INTO %s VALUES ('legacy-route', 'reports')`, routeKinds),
	)
	remainingBefore := storetest.Rows(t, h.storeRoot(), `SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if len(remainingBefore) != 1 {
		t.Fatalf("remaining table count before migration = %v", remainingBefore)
	}

	code, doc := h.result("store", "migrate")
	if code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("store migrate: exit %d, result %v, stderr %q", code, doc, h.stderr.String())
	}
	data, _ := doc["data"].(map[string]any)
	if data["from_version"] != float64(16) || data["to_version"] != float64(store.SchemaVersion) || data["already_up_to_date"] != false {
		t.Fatalf("migration result = %v, want v16 to v%d", data, store.SchemaVersion)
	}
	backupPath, ok := data["backup_path"].(string)
	if !ok {
		t.Fatalf("backup_path = %v, want a path", data["backup_path"])
	}
	if info, err := os.Stat(backupPath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup = %v, %v; want owner-only backup", info, err)
	}

	for _, table := range []string{captureTable, routeKinds, routes} {
		if got := storetest.Rows(t, h.storeRoot(), `SELECT count(*) FROM sqlite_schema WHERE type='table' AND name=?`, table); len(got) != 1 || got[0] != "0" {
			t.Errorf("table %q remains after migration: %v", table, got)
		}
	}
	if got := storetest.Rows(t, h.storeRoot(), `SELECT count(*) FROM sqlite_schema WHERE type='index' AND tbl_name IN (?, ?, ?)`, captureTable, routeKinds, routes); len(got) != 1 || got[0] != "0" {
		t.Fatalf("indexes on removed tables remain: %v", got)
	}
	before, err := strconv.Atoi(remainingBefore[0])
	if err != nil {
		t.Fatal(err)
	}
	remainingAfter := storetest.Rows(t, h.storeRoot(), `SELECT count(*) FROM sqlite_schema WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if len(remainingAfter) != 1 || remainingAfter[0] != fmt.Sprint(before-3+4) {
		t.Fatalf("remaining table count = %v, want %d", remainingAfter, before-3+4)
	}
	if got := storetest.Rows(t, h.storeRoot(), `SELECT (SELECT count(*) FROM store), (SELECT count(*) FROM targets), (SELECT count(*) FROM enrollment)`); len(got) != 1 || got[0] != "1|1|1" {
		t.Fatalf("remaining store rows = %v, want store, target and enrollment preserved", got)
	}
	if got := storetest.Rows(t, h.storeRoot(), `SELECT version_id FROM goose_db_version WHERE is_applied = 1 ORDER BY version_id DESC LIMIT 1`); len(got) != 1 || got[0] != fmt.Sprint(store.SchemaVersion) {
		t.Fatalf("schema version after migration = %v, want %d", got, store.SchemaVersion)
	}
}
