package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// labConfig enrolls target "lab" on machine host-a.
const labConfig = `
[deployment]
local_target = "lab"

[targets.lab]
machine_id = "host-a"
`

// soloConfig enrolls target "solo" on the local machine.
const soloConfig = "[deployment]\nlocal_target = \"solo\"\n[targets.solo]\nmachine_id = \"local\"\n"

func (h *harness) storeRoot() string { return filepath.Join(h.stateHome, "herdarchy") }

// result runs args with --json and decodes the result document.
func (h *harness) result(args ...string) (int, map[string]any) {
	h.t.Helper()
	code := h.run(append(args, "--json")...)
	var doc map[string]any
	if err := json.Unmarshal(h.stdout.Bytes(), &doc); err != nil {
		h.t.Fatalf("%v: stdout is not one JSON document: %v\n%s", args, err, h.stdout.String())
	}
	if strings.Count(h.stdout.String(), "\n") != 1 {
		h.t.Fatalf("%v: stdout = %q, want one line", args, h.stdout.String())
	}
	return code, doc
}

// init prepares an initialized store fixture from the migrated test template.
func (h *harness) init(target string) string {
	h.t.Helper()
	values := map[string]string{
		"XDG_CONFIG_HOME": h.configHome,
		"XDG_STATE_HOME":  h.stateHome,
		"HOME":            "/nonexistent",
	}
	for key, value := range h.env {
		values[key] = value
	}
	d, f := loadDeployment(Env{
		Getenv: func(key string) string { return values[key] },
		Runner: h.runner,
		Now:    h.now,
	})
	if f != nil {
		h.t.Fatalf("load deployment for fixture: %s", f.message)
	}
	if target != d.local.Target {
		h.t.Fatalf("fixture target %q, want local target %q", target, d.local.Target)
	}
	id, err := storetest.InitWithTemplate(context.Background(), d.root, d.seed(), h.now())
	if err != nil {
		h.t.Fatalf("store fixture init: %v", err)
	}
	return id.StoreID
}

// initReal runs store init for target and returns the store ID.
func (h *harness) initReal(target string) string {
	h.t.Helper()
	code, doc := h.result("store", "init", "--target", target)
	if code != ExitOK || doc["outcome"] != "ok" {
		h.t.Fatalf("store init: exit %d, %v, stderr %q", code, doc, h.stderr.String())
	}
	return doc["data"].(map[string]any)["store_id"].(string)
}

// assertError checks a JSON error result with empty data.
func assertError(t *testing.T, code int, doc map[string]any, wantExit int, wantCode string) {
	t.Helper()
	errInfo, _ := doc["error"].(map[string]any)
	if code != wantExit || doc["outcome"] != "error" || errInfo == nil || errInfo["code"] != wantCode {
		t.Fatalf("exit %d, result %v; want exit %d and error %s", code, doc, wantExit, wantCode)
	}
	if data, ok := doc["data"].(map[string]any); !ok || len(data) != 0 {
		t.Fatalf("data = %v, want {}", doc["data"])
	}
	for _, key := range []string{"message", "scope", "next_action"} {
		if s, _ := errInfo[key].(string); s == "" {
			t.Fatalf("error %v has no %s", errInfo, key)
		}
	}
}

func decode(t *testing.T, text string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		t.Fatalf("bad expected JSON: %v\n%s", err, text)
	}
	return v
}

func TestStoreInit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(labConfig)
	id := h.initReal("lab")
	if again := h.initReal("lab"); again != id {
		t.Fatalf("second init returned %s, want %s", again, id)
	}
	code := h.run("store", "init", "--target", "lab")
	want := "store_id   " + id + "\nmachine_id host-a\n"
	if code != ExitOK || h.stdout.String() != want || h.stderr.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q; want %q", code, h.stdout.String(), h.stderr.String(), want)
	}
	fi, err := os.Stat(filepath.Join(h.storeRoot(), store.FileName))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("store file: %v, %v", fi, err)
	}
	if calls := h.commands(); len(calls) != 0 {
		t.Fatalf("ran %v, want nothing", calls)
	}
}

func TestStoreInitUsesTheTargetStateRoot(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	root := filepath.Join(filepath.Dir(h.stateHome), "explicit", "root")
	h.config(soloConfig + "state_root = \"" + root + "\"\n")
	h.initReal("solo")
	if _, err := os.Stat(filepath.Join(root, store.FileName)); err != nil {
		t.Fatalf("store not in state_root: %v", err)
	}
	h.assertNoState()
}

func TestStoreInitRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		config string
		setup  func(h *harness)
		args   []string
		code   string
	}{
		"target mismatch": {labConfig, nil, []string{"--target", "other"}, "config_target_mismatch"},
		"no config":       {"", nil, []string{"--target", "lab"}, "config_missing"},
		"no deployment":   {"[patrol]\nleads = [\"lead-a\"]\n", nil, []string{"--target", "lab"}, "config_missing"},
		"invalid config":  {labConfig + "[targets.extra]\n", nil, []string{"--target", "lab"}, "config_invalid"},
		"unprotected config": {labConfig, func(h *harness) {
			if err := os.Chmod(filepath.Join(h.configHome, "herdarchy", "private.toml"), 0o644); err != nil {
				h.t.Fatal(err)
			}
		}, []string{"--target", "lab"}, "config_unprotected"},
		"empty target":   {labConfig, nil, []string{"--target", ""}, "invalid_invocation"},
		"missing target": {labConfig, nil, nil, "invalid_invocation"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			if tc.config != "" {
				h.config(tc.config)
			}
			if tc.setup != nil {
				tc.setup(h)
			}
			code, doc := h.result(append([]string{"store", "init"}, tc.args...)...)
			assertError(t, code, doc, ExitError, tc.code)
			if doc["command"] != "store init" {
				t.Fatalf("command = %v", doc["command"])
			}
			h.assertNoState()
		})
	}
}

func TestStoreInitRefusesLeftoverSidecars(t *testing.T) {
	t.Parallel()
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		t.Run(suffix, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.config(soloConfig)
			if err := os.MkdirAll(h.storeRoot(), 0o700); err != nil {
				t.Fatal(err)
			}
			name := "state.sqlite3" + suffix
			if err := os.WriteFile(filepath.Join(h.storeRoot(), name), []byte("left by a removed store"), 0o600); err != nil {
				t.Fatal(err)
			}
			code, doc := h.result("store", "init", "--target", "solo")
			assertError(t, code, doc, ExitError, "store_unsafe_path")
			next := doc["error"].(map[string]any)["next_action"].(string)
			if !strings.Contains(next, name) || !strings.Contains(next, "it belongs to") || !strings.Contains(next, "store init") {
				t.Fatalf("next_action = %q, want it to name %s, say it belongs to a removed store and name store init", next, name)
			}
			if _, err := os.Lstat(filepath.Join(h.storeRoot(), "state.sqlite3")); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("store init created a store next to %s: %v", name, err)
			}
		})
	}
}

// A rollback journal beside the store is not an access problem, and the next
// action must not move it away: SQLite needs it to undo an interrupted write.
func TestReaderAsksToRollBackAJournal(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	journal := filepath.Join(h.storeRoot(), "state.sqlite3-journal")
	if err := os.WriteFile(journal, []byte("left by another program"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, doc := h.result("status")
	assertError(t, code, doc, ExitError, "store_unsafe_path")
	next := doc["error"].(map[string]any)["next_action"].(string)
	want := "Do not move or delete state.sqlite3-journal"
	command := "sqlite3 '" + filepath.Join(h.storeRoot(), "state.sqlite3") + "' 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL'"
	if !strings.HasPrefix(next, want) || !strings.Contains(next, command) || strings.Contains(next, "Move ") {
		t.Fatalf("next_action = %q, want %q and the command %q", next, want, command)
	}
	if got, err := os.ReadFile(journal); err != nil || string(got) != "left by another program" {
		t.Fatalf("status changed the journal: %v", err)
	}
}

// The full path of a store that another program took out of WAL mode and
// left with a hot journal: status refuses it, the next action as written
// rolls the journal back and puts the store back in WAL mode, and status
// then succeeds.
func TestStatusAfterTheNextActionForAStoreOutOfWAL(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	path := filepath.Join(h.storeRoot(), "state.sqlite3")
	storetest.CrashInRollbackMode(t, h.storeRoot())

	code, doc := h.result("status")
	assertError(t, code, doc, ExitError, "store_unsafe_path")
	next := doc["error"].(map[string]any)["next_action"].(string)
	command := "sqlite3 '" + path + "' 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL'"
	if !strings.Contains(next, command) {
		t.Fatalf("next_action = %q, want the command %q", next, command)
	}

	if out := storetest.SQLite3(t, command); strings.Join(out, " ") != "ok wal" {
		t.Fatalf("the next action printed %q, want ok and wal", out)
	}
	header := make([]byte, 20)
	if f, err := os.Open(path); err != nil {
		t.Fatal(err)
	} else {
		_, err = f.ReadAt(header, 0)
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
	}
	if header[18] != 2 || header[19] != 2 {
		t.Fatalf("header bytes 18-19 = %v after the next action, want 2 2", header[18:20])
	}
	if code, doc := h.result("status"); code != ExitOK || doc["outcome"] == "error" {
		t.Fatalf("status after the next action: exit %d, %v", code, doc)
	}
}

func TestOwnerAccessNextAction(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		path func(h *harness) string
		mode os.FileMode
		want string
	}{
		"root 0500":     {func(h *harness) string { return h.storeRoot() }, 0o500, "mode 0700"},
		"database 0400": {func(h *harness) string { return filepath.Join(h.storeRoot(), "state.sqlite3") }, 0o400, "mode 0600"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.config(soloConfig)
			h.init("solo")
			for _, suffix := range []string{"-wal", "-shm"} {
				if err := os.Remove(filepath.Join(h.storeRoot(), "state.sqlite3"+suffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(tc.path(h), tc.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(h.storeRoot(), 0o700) })
			code, doc := h.result("status")
			assertError(t, code, doc, ExitError, "store_access_denied")
			if next := doc["error"].(map[string]any)["next_action"].(string); !strings.Contains(next, tc.want) {
				t.Fatalf("next_action = %q, want it to ask for %s", next, tc.want)
			}
		})
	}
}

func TestStoreInitRefusesAnotherEnrollment(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(labConfig)
	h.init("lab")
	h.config(strings.Replace(labConfig, `machine_id = "host-a"`, `machine_id = "host-c"`, 1))
	code, doc := h.result("store", "init", "--target", "lab")
	assertError(t, code, doc, ExitError, "store_enrollment_mismatch")
}

// A store that is not this machine's, or that cannot be read, is for the user
// to look at: the next action says to stop and report, and never to change
// private.toml or the state root.
func TestStoreErrorsAskToStopAndReport(t *testing.T) {
	t.Parallel()
	const stop = "Stop and report this to the user. Do not change private.toml or the state root."
	cases := map[string]struct {
		setup func(h *harness)
		args  []string
		code  string
	}{
		"init over another enrollment": {func(h *harness) {
			h.config(strings.Replace(labConfig, `machine_id = "host-a"`, `machine_id = "host-c"`, 1))
		}, []string{"store", "init", "--target", "lab"}, "store_enrollment_mismatch"},
		"read with another enrollment": {func(h *harness) {
			h.config(strings.Replace(labConfig, `machine_id = "host-a"`, `machine_id = "host-c"`, 1))
		}, []string{"status"}, "store_enrollment_mismatch"},
		"unenrolled": {func(h *harness) {
			storetest.Exec(h.t, h.storeRoot(), `DELETE FROM enrollment`)
		}, []string{"status"}, "store_unenrolled"},
		"empty database": {func(h *harness) {
			if err := os.WriteFile(filepath.Join(h.storeRoot(), "state.sqlite3"), nil, 0o600); err != nil {
				h.t.Fatal(err)
			}
		}, []string{"status"}, "store_corrupt"},
		"empty database beside a journal": {func(h *harness) {
			path := filepath.Join(h.storeRoot(), "state.sqlite3")
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				h.t.Fatal(err)
			}
			if err := os.WriteFile(path+"-journal", []byte("left by another program"), 0o600); err != nil {
				h.t.Fatal(err)
			}
		}, []string{"status"}, "store_corrupt"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.config(labConfig)
			h.init("lab")
			tc.setup(h)
			code, doc := h.result(tc.args...)
			assertError(t, code, doc, ExitError, tc.code)
			if next := doc["error"].(map[string]any)["next_action"]; next != stop {
				t.Fatalf("next_action = %q, want %q", next, stop)
			}
		})
	}
}

// A missing store may be the first setup of the machine, or a store that a
// changed HOME, XDG_STATE_HOME or state_root hides. store init would then
// put a new, empty store in front of it, so the next action asks the user
// first.
func TestStoreMissingAsksBeforeInit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(labConfig)
	code, doc := h.result("status")
	assertError(t, code, doc, ExitError, "store_missing")
	const want = "Stop and report this to the user. Run 'herdarchy store init --target TARGET' for the local target only when the user confirms that this machine has no store yet."
	if next := doc["error"].(map[string]any)["next_action"]; next != want {
		t.Fatalf("next_action = %q, want %q", next, want)
	}
}

func TestStatusOfALabStore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(labConfig)
	id := h.init("lab")

	data := `{"store_id":"` + id + `","machine_id":"host-a","coverage":{"local":{"status":"available"}}}`
	code, doc := h.result("status")
	if code != ExitOK || doc["outcome"] != "ok" || doc["error"] != nil || doc["schema_version"] != 1.0 || doc["operation_id"] != nil {
		t.Fatalf("exit %d, result %v; want ok with exit 0", code, doc)
	}
	if doc["command"] != "status" {
		t.Fatalf("command = %v", doc["command"])
	}
	if !reflect.DeepEqual(doc["data"], decode(t, data)) {
		got, _ := json.Marshal(doc["data"])
		t.Fatalf("data =\n%s\nwant\n%s", got, data)
	}
	if h.stderr.Len() != 0 {
		t.Fatalf("stderr = %q, want empty", h.stderr.String())
	}
	if calls := h.commands(); len(calls) != 0 {
		t.Fatalf("status ran %v, want nothing", calls)
	}
}

func TestStatusOfASoloStore(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	id := h.init("solo")
	data := `{"store_id":"` + id + `","machine_id":"local","coverage":{"local":{"status":"available"}}}`
	code, doc := h.result("status")
	if code != ExitOK || doc["outcome"] != "ok" || doc["error"] != nil {
		t.Fatalf("exit %d, result %v; want ok with exit 0", code, doc)
	}
	if !reflect.DeepEqual(doc["data"], decode(t, data)) {
		got, _ := json.Marshal(doc["data"])
		t.Fatalf("data =\n%s\nwant\n%s", got, data)
	}
	if h.stderr.Len() != 0 {
		t.Fatalf("stderr = %q", h.stderr.String())
	}
}

func TestStatusRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		setup func(h *harness)
		exit  int
		code  string
	}{
		"no config": {func(h *harness) {}, ExitError, "config_missing"},
		"no store":  {func(h *harness) { h.config(labConfig) }, ExitError, "store_missing"},
		"other machine": {func(h *harness) {
			h.config(labConfig)
			h.init("lab")
			h.config(strings.Replace(labConfig, `machine_id = "host-a"`, `machine_id = "host-c"`, 1))
		}, ExitError, "store_enrollment_mismatch"},
		"unenrolled": {func(h *harness) {
			h.config(labConfig)
			h.init("lab")
			storetest.Exec(h.t, h.storeRoot(), `DELETE FROM enrollment`)
		}, ExitError, "store_unenrolled"},
		"newer schema": {func(h *harness) {
			h.config(labConfig)
			h.init("lab")
			storetest.RecordNewerSchema(h.t, h.storeRoot())
		}, ExitError, "schema_too_new"},
		"unsafe root": {func(h *harness) {
			h.config(labConfig)
			h.init("lab")
			if err := os.Chmod(h.storeRoot(), 0o755); err != nil {
				h.t.Fatal(err)
			}
		}, ExitError, "store_unsafe_path"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			tc.setup(h)
			code, doc := h.result("status")
			assertError(t, code, doc, tc.exit, tc.code)
		})
	}
}

func TestStatusBusyIsTemporary(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(labConfig)
	h.init("lab")
	unlock := storetest.LockExclusive(t, h.storeRoot())
	defer unlock()
	code, doc := h.result("status")
	assertError(t, code, doc, ExitTempFail, "store_busy")
}

func TestStatusCreatesNoState(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(labConfig)
	h.result("status")
	h.assertNoState()
}

func TestStatusText(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	id := h.init("solo")
	if code := h.run("status"); code != ExitOK {
		t.Fatalf("exit %d, stderr %q", code, h.stderr.String())
	}
	for _, w := range []string{"store     " + id, "machine   local", "coverage  local available"} {
		if !strings.Contains(h.stdout.String(), w) {
			t.Errorf("stdout lacks %q:\n%s", w, h.stdout.String())
		}
	}
}

func TestStatusEnforcersReportsDisallowedTierEngines(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.answer("", errors.New("herdr unavailable"))
	h.config(soloConfig)
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "p-meta", AgentKind: "codex"}); err != nil {
			return err
		}
		_, err := tx.AdoptRole(store.RoleRecord{Role: "lead-demo", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "p-lead", AgentKind: "codex"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	code, doc := h.result("status", "--enforcers")
	if code != ExitOK {
		t.Fatalf("status --enforcers exit=%d stderr=%s", code, h.stderr.String())
	}
	data := doc["data"].(map[string]any)
	issues := data["enforcer_issues"].([]any)
	found := map[string]bool{}
	for _, raw := range issues {
		issue := raw.(map[string]any)
		if issue["kind"] == "disallowed_engine" {
			found[issue["subject"].(string)] = true
		}
	}
	if !found[store.Meta] || !found["lead-demo"] {
		t.Fatalf("status --enforcers omitted tier engine issues: %+v", issues)
	}
	if code := h.run("status", "--enforcers"); code != ExitOK || !strings.Contains(h.stdout.String(), "disallowed_engine") {
		t.Fatalf("status --enforcers text exit=%d output=%s", code, h.stdout.String())
	}
}

func TestStatusEnforcersChecksLiveTierEngines(t *testing.T) {
	t.Parallel()
	offline := errors.New("herdr unavailable")
	// Adopting only the lead leaves its parent meta as an unbound placeholder.
	for name, tc := range map[string]struct {
		metaPane, kind, agents string
		err                    error
		want                   []string
	}{
		"allowed live engine":        {agents: `,{"name":"lead-demo","agent":"agy","pane_id":"p-lead"}`},
		"disallowed live engine":     {agents: `,{"name":"lead-demo","agent":"codex","pane_id":"p-lead"}`, want: []string{"lead-demo"}},
		"live engine without a name": {agents: `,{"name":null,"agent":"codex","pane_id":"p-lead"}`, want: []string{"lead-demo"}},
		"gone meta and lead":         {metaPane: "p-meta", kind: "codex"},
		"offline, allowed record":    {kind: "agy", err: offline},
		"offline, disallowed record": {kind: "codex", err: offline, want: []string{"lead-demo"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.config(soloConfig)
			h.init("solo")
			h.answer(`{"result":{"type":"agent_list","agents":[{"name":null,"agent":"codex","pane_id":"p-other"}`+tc.agents+`]}}`, tc.err)
			if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
				if tc.metaPane != "" {
					if _, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, PaneID: tc.metaPane, AgentKind: tc.kind}); err != nil {
						return err
					}
				}
				_, err := tx.AdoptRole(store.RoleRecord{Role: "lead-demo", ParentRole: store.Meta, Tier: store.TierLead, PaneID: "p-lead", AgentKind: tc.kind})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			_, doc := h.result("status", "--enforcers")
			var got []string
			for _, raw := range doc["data"].(map[string]any)["enforcer_issues"].([]any) {
				if issue := raw.(map[string]any); issue["kind"] == "disallowed_engine" {
					got = append(got, issue["subject"].(string))
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("disallowed_engine subjects = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestStatusErrorText(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(labConfig)
	code := h.run("status")
	if code != ExitError || h.stdout.Len() != 0 || !strings.Contains(h.stderr.String(), "herdarchy status: no state root") ||
		!strings.Contains(h.stderr.String(), "store init --target") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, h.stdout.String(), h.stderr.String())
	}
}

func TestOutputFailureFails(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.out = failingWriter{}
	for _, args := range [][]string{{"status"}, {"status", "--json"}, {"store", "init", "--target", "solo"}} {
		if code := h.run(args...); code != ExitError || !strings.Contains(h.stderr.String(), "output closed") {
			t.Fatalf("%v: exit %d, stderr %q", args, code, h.stderr.String())
		}
	}
}
