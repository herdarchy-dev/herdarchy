package cli

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

const peerStore = "00000000-0000-4000-8000-000000000002"

// labConfig enrolls target "lab" on machine host-a, expecting reports from
// route-1 on host-b.
const labConfig = `
[deployment]
local_target = "lab"

[targets.lab]
machine_id = "host-a"
expected_peer_routes = ["route-1"]

[peer_routes.route-1]
machine_id = "host-b"
store_id = "` + peerStore + `"
coverage = ["reports"]
`

// soloConfig enrolls target "solo" with no expected peers.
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

// init runs store init for target and returns the store ID.
func (h *harness) init(target string) string {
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
	h := newHarness(t)
	h.config(labConfig)
	id := h.init("lab")
	if again := h.init("lab"); again != id {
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
	h := newHarness(t)
	root := filepath.Join(filepath.Dir(h.stateHome), "explicit", "root")
	h.config(soloConfig + "state_root = \"" + root + "\"\n")
	h.init("solo")
	if _, err := os.Stat(filepath.Join(root, store.FileName)); err != nil {
		t.Fatalf("store not in state_root: %v", err)
	}
	h.assertNoState()
}

func TestStoreInitRefusals(t *testing.T) {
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
		"empty route ID":  {strings.ReplaceAll(labConfig, "route-1", `""`), nil, []string{"--target", "lab"}, "config_invalid"},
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
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		t.Run(suffix, func(t *testing.T) {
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
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	journal := filepath.Join(h.storeRoot(), "state.sqlite3-journal")
	if err := os.WriteFile(journal, []byte("left by another program"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, doc := h.result("lead", "list")
	assertError(t, code, doc, ExitError, "store_unsafe_path")
	next := doc["error"].(map[string]any)["next_action"].(string)
	want := "Do not move or delete state.sqlite3-journal"
	command := "sqlite3 '" + filepath.Join(h.storeRoot(), "state.sqlite3") + "' 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL'"
	if !strings.HasPrefix(next, want) || !strings.Contains(next, command) || strings.Contains(next, "Move ") {
		t.Fatalf("next_action = %q, want %q and the command %q", next, want, command)
	}
	if got, err := os.ReadFile(journal); err != nil || string(got) != "left by another program" {
		t.Fatalf("lead list changed the journal: %v", err)
	}
}

// The full path of a store that another program took out of WAL mode and
// left with a hot journal: status refuses it, the next action as written
// rolls the journal back and puts the store back in WAL mode, and status
// then succeeds.
func TestStatusAfterTheNextActionForAStoreOutOfWAL(t *testing.T) {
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
				if err := os.Remove(filepath.Join(h.storeRoot(), "state.sqlite3"+suffix)); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.Chmod(tc.path(h), tc.mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { os.Chmod(h.storeRoot(), 0o700) })
			code, doc := h.result("lead", "list")
			assertError(t, code, doc, ExitError, "store_access_denied")
			if next := doc["error"].(map[string]any)["next_action"].(string); !strings.Contains(next, tc.want) {
				t.Fatalf("next_action = %q, want it to ask for %s", next, tc.want)
			}
		})
	}
}

func TestStoreInitRefusesAnotherEnrollment(t *testing.T) {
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
		}, []string{"lead", "list"}, "store_unenrolled"},
		"empty database": {func(h *harness) {
			if err := os.WriteFile(filepath.Join(h.storeRoot(), "state.sqlite3"), nil, 0o600); err != nil {
				h.t.Fatal(err)
			}
		}, []string{"worker", "list"}, "store_corrupt"},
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
	h := newHarness(t)
	h.config(labConfig)
	code, doc := h.result("status")
	assertError(t, code, doc, ExitError, "store_missing")
	const want = "Stop and report this to the user. Run 'herdarchy store init --target TARGET' for the local target only when the user confirms that this machine has no store yet."
	if next := doc["error"].(map[string]any)["next_action"]; next != want {
		t.Fatalf("next_action = %q, want %q", next, want)
	}
}

// role is the expected JSON of a role row without binding or observation.
func role(id, kind, parent, project, task string, extra string) string {
	quote := func(s string) string {
		if s == "" {
			return "null"
		}
		return `"` + s + `"`
	}
	return `{"id":"` + id + `","kind":"` + kind + `","parent_id":` + quote(parent) + `,"project_id":` + quote(project) +
		`,"task_id":` + quote(task) + `,"placement":{"machine_id":"host-a","target":"lab","target_revision":1},` +
		`"generation":1,"phase":"active","evidence_refs":[],"binding_state":"unverified","binding":null,` +
		`"observation_state":"absent","observed_at":null,"observation":null` + extra + `}`
}

const workerFields = `,"mode":"research","task_state":"open","execution_state":"unknown","report_state":"none","collection_state":"pending"`

func TestReadersOfTheExampleStore(t *testing.T) {
	h := newHarness(t)
	h.config(labConfig)
	id := h.init("lab")
	storetest.Example(t, h.storeRoot(), "host-a", "lab", clock.Add(-12*time.Second))

	identity := `"store_id":"` + id + `","machine_id":"host-a","coverage":{"local":{"status":"available","kinds":["inventory","reports","observations"]},` +
		`"sources":{"route-1":{"store_id":"` + peerStore + `","machine_id":"host-b","kinds":["reports"],"status":"missing"}}}`
	status := identity
	worker := role(storetest.WorkerID, "worker", storetest.LeadID, "proj-1", storetest.TaskID, workerFields)
	lead := role(storetest.LeadID, "lead", storetest.MetaID, "proj-1", "", "")
	tree := `[` + strings.TrimSuffix(role(storetest.MetaID, "meta", "", "", "", ""), "}") + `,"children":[` +
		strings.TrimSuffix(lead, "}") + `,"children":[` + strings.TrimSuffix(worker, "}") + `,"children":[]}]}]}]`

	cases := []struct {
		args []string
		data string
	}{
		{[]string{"status"}, `{` + status + `}`},
		{[]string{"status", "--tree"}, `{` + status + `,"tree":` + tree + `}`},
		{[]string{"lead", "list"}, `{` + identity + `,"leads":[` + lead + `]}`},
		{[]string{"worker", "list"}, `{` + identity + `,"workers":[` + worker + `]}`},
		{[]string{"worker", "list", "--task", storetest.TaskID}, `{` + identity + `,"workers":[` + worker + `]}`},
		{[]string{"worker", "list", "--task", "00000000-0000-4000-8000-0000000000ff"}, `{` + identity + `,"workers":[]}`},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			code, doc := h.result(tc.args...)
			if code != ExitTempFail || doc["outcome"] != "partial" || doc["schema_version"] != 1.0 || doc["operation_id"] != nil {
				t.Fatalf("exit %d, result %v; want partial with exit 75", code, doc)
			}
			if want := strings.Join(tc.args[:min(2, len(tc.args))], " "); tc.args[0] == "status" && doc["command"] != "status" ||
				tc.args[0] != "status" && doc["command"] != want {
				t.Fatalf("command = %v", doc["command"])
			}
			errInfo := doc["error"].(map[string]any)
			if errInfo["code"] != "coverage_incomplete" || errInfo["scope"] != "coverage" || !strings.Contains(errInfo["message"].(string), "route-1 missing") {
				t.Fatalf("error = %v", errInfo)
			}
			if !reflect.DeepEqual(doc["data"], decode(t, tc.data)) {
				got, _ := json.Marshal(doc["data"])
				t.Fatalf("data =\n%s\nwant\n%s", got, tc.data)
			}
			if !strings.Contains(h.stderr.String(), "route-1 missing") {
				t.Fatalf("stderr = %q, want the coverage gap", h.stderr.String())
			}
		})
	}
	if calls := h.commands(); len(calls) != 0 {
		t.Fatalf("readers ran %v, want nothing", calls)
	}
}

func TestReadersOfAnEmptyStore(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	id := h.init("solo")
	identity := `"store_id":"` + id + `","machine_id":"local","coverage":{"local":{"status":"available","kinds":["inventory","reports","observations"]},"sources":{}}`
	status := identity
	cases := []struct {
		args    []string
		outcome string
		data    string
	}{
		{[]string{"status"}, "ok", `{` + status + `}`},
		{[]string{"status", "--tree"}, "empty", `{` + status + `,"tree":[]}`},
		{[]string{"lead", "list"}, "empty", `{` + identity + `,"leads":[]}`},
		{[]string{"worker", "list"}, "empty", `{` + identity + `,"workers":[]}`},
	}
	for _, tc := range cases {
		code, doc := h.result(tc.args...)
		if code != ExitOK || doc["outcome"] != tc.outcome || doc["error"] != nil {
			t.Fatalf("%v: exit %d, result %v; want %s with exit 0", tc.args, code, doc, tc.outcome)
		}
		if !reflect.DeepEqual(doc["data"], decode(t, tc.data)) {
			got, _ := json.Marshal(doc["data"])
			t.Fatalf("%v: data =\n%s\nwant\n%s", tc.args, got, tc.data)
		}
		if h.stderr.Len() != 0 {
			t.Fatalf("%v: stderr = %q", tc.args, h.stderr.String())
		}
	}
}

func TestReadersShowStoredBindingsAndObservations(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	root := h.storeRoot()
	storetest.Example(t, root, "local", "solo", clock)
	storetest.Exec(t, root,
		`INSERT INTO evidence (evidence_id, scope, locator, digest) VALUES ('ev-2', 's', 'l', 'd'), ('ev-1', 's', 'l', 'd')`,
		`INSERT INTO role_evidence (role_id, evidence_id) VALUES ('`+storetest.WorkerID+`', 'ev-2'), ('`+storetest.WorkerID+`', 'ev-1')`,
		`INSERT INTO bindings (binding_id, role_id, epoch, current, machine_id, server_instance, pane_id, agent_session_id,
			execution_identity, grant_digest, proof_ref, verified_at)
			VALUES ('b-1', '`+storetest.WorkerID+`', 1, 1, 'local', 'srv-1', 'w1:p2', 'session-1', 'exec-1', 'digest-1', 'ev-1', '2029-12-31T23:00:00Z'),
			       ('b-2', '`+storetest.LeadID+`', 1, 1, 'local', 'srv-1', 'w1:p1', 'session-2', 'exec-2', 'digest-2', NULL, NULL)`,
		`INSERT INTO observations (binding_id, execution_state, complete, observed_at) VALUES ('b-1', 'running', 1, '2029-12-31T23:30:00Z'),
			('b-2', 'unknown', 0, '2029-12-31T23:40:00Z')`,
		`UPDATE workers SET execution_state = 'running'`,
	)
	_, doc := h.result("worker", "list")
	w := doc["data"].(map[string]any)["workers"].([]any)[0].(map[string]any)
	want := decode(t, `{"binding_state":"verified","binding":{"server_instance":"srv-1","pane_id":"w1:p2","agent_session_id":"session-1","proof_ref":"ev-1","verified_at":"2029-12-31T23:00:00Z"},
		"observation_state":"complete","observed_at":"2029-12-31T23:30:00Z","observation":{"execution_state":"running"},
		"evidence_refs":["ev-1","ev-2"],"execution_state":"running"}`).(map[string]any)
	for k, v := range want {
		if !reflect.DeepEqual(w[k], v) {
			t.Errorf("worker %s = %v, want %v", k, w[k], v)
		}
	}
	_, doc = h.result("lead", "list")
	l := doc["data"].(map[string]any)["leads"].([]any)[0].(map[string]any)
	if l["binding_state"] != "unverified" || l["binding"] != nil || l["observation_state"] != "incomplete" ||
		!reflect.DeepEqual(l["observation"], map[string]any{"execution_state": "unknown"}) {
		t.Errorf("lead = %v", l)
	}
	if code, doc := h.result("status"); code != ExitOK || doc["outcome"] != "ok" {
		t.Fatalf("status: exit %d, %v", code, doc)
	}
}

func TestReadersCoverage(t *testing.T) {
	cases := []struct {
		status  string
		exit    int
		outcome string
	}{
		{"available", ExitOK, "ok"},
		{"unusable", ExitTempFail, "partial"},
		{"incompatible", ExitError, "partial"},
	}
	for _, tc := range cases {
		t.Run(tc.status, func(t *testing.T) {
			h := newHarness(t)
			h.config(labConfig)
			h.init("lab")
			storetest.Exec(t, h.storeRoot(), `INSERT INTO peer_route_status (route_id, status, sampled_at) VALUES ('route-1', '`+tc.status+`', '2029-12-31T00:00:00Z')`)
			code, doc := h.result("status")
			source := doc["data"].(map[string]any)["coverage"].(map[string]any)["sources"].(map[string]any)["route-1"].(map[string]any)
			if code != tc.exit || doc["outcome"] != tc.outcome || source["status"] != tc.status {
				t.Fatalf("exit %d, result %v; want %s with exit %d", code, doc, tc.outcome, tc.exit)
			}
		})
	}
}

func TestReaderRefusals(t *testing.T) {
	readers := [][]string{{"status"}, {"status", "--tree"}, {"lead", "list"}, {"worker", "list"}}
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
		"other routes": {func(h *harness) {
			h.config(labConfig)
			h.init("lab")
			h.config(strings.Replace(labConfig, `coverage = ["reports"]`, `coverage = ["reports", "inventory"]`, 1))
		}, ExitError, "store_enrollment_mismatch"},
		"unenrolled": {func(h *harness) {
			h.config(labConfig)
			h.init("lab")
			storetest.Exec(h.t, h.storeRoot(), `DELETE FROM enrollment`)
		}, ExitError, "store_unenrolled"},
		"newer schema": {func(h *harness) {
			h.config(labConfig)
			h.init("lab")
			storetest.Exec(h.t, h.storeRoot(), `INSERT INTO goose_db_version (version_id, is_applied) VALUES (2, 1)`)
		}, ExitError, "schema_unsupported"},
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
			h := newHarness(t)
			tc.setup(h)
			for _, args := range readers {
				code, doc := h.result(args...)
				assertError(t, code, doc, tc.exit, tc.code)
			}
		})
	}
}

func TestTreeRefusesAParentCycle(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	storetest.Exec(t, h.storeRoot(), `INSERT INTO roles (role_id, kind, parent_id, machine_id, generation, revision, phase)
		VALUES ('a', 'lead', 'b', 'local', 1, 1, 'active'), ('b', 'lead', 'a', 'local', 1, 1, 'active'), ('c', 'lead', 'remote', 'local', 1, 1, 'active')`)
	code, doc := h.result("status", "--tree")
	assertError(t, code, doc, ExitError, "store_corrupt")
	storetest.Exec(t, h.storeRoot(), `UPDATE roles SET parent_id = NULL WHERE role_id = 'a'`)
	code, doc = h.result("status", "--tree")
	tree := doc["data"].(map[string]any)["tree"].([]any)
	if code != ExitOK || len(tree) != 2 || tree[0].(map[string]any)["id"] != "a" || tree[1].(map[string]any)["id"] != "c" ||
		tree[1].(map[string]any)["parent_id"] != "remote" {
		t.Fatalf("exit %d, tree %v; want roots a and c, c keeping its absent parent", code, tree)
	}
}

func TestReaderBusyIsTemporary(t *testing.T) {
	h := newHarness(t)
	h.config(labConfig)
	h.init("lab")
	unlock := storetest.LockExclusive(t, h.storeRoot())
	defer unlock()
	code, doc := h.result("lead", "list")
	assertError(t, code, doc, ExitTempFail, "store_busy")
}

func TestReadersCreateNoState(t *testing.T) {
	h := newHarness(t)
	h.config(labConfig)
	for _, args := range [][]string{{"status"}, {"lead", "list"}, {"worker", "list"}} {
		h.result(args...)
	}
	h.assertNoState()
}

func TestWorkerListRejectsABadTask(t *testing.T) {
	h := newHarness(t)
	h.config(labConfig)
	for _, task := range []string{"task-1", "00000000-0000-4000-8000-00000000000A", ""} {
		code, doc := h.result("worker", "list", "--task", task)
		assertError(t, code, doc, ExitError, "invalid_invocation")
	}
	h.assertNoState()
}

func TestReadersText(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	id := h.init("solo")
	storetest.Example(t, h.storeRoot(), "local", "solo", clock.Add(-90*time.Second))
	cases := []struct {
		args []string
		want []string
	}{
		{[]string{"status", "--tree"}, []string{"store     " + id, "coverage  local available",
			"tree\n  meta " + storetest.MetaID + " active\n    lead " + storetest.LeadID + " active project proj-1\n      worker " + storetest.WorkerID}},
		{[]string{"lead", "list"}, []string{"ID", "PARENT", storetest.LeadID, "proj-1", "unverified", "absent"}},
		{[]string{"worker", "list"}, []string{"TASK STATE", storetest.TaskID, "research", "pending"}},
	}
	for _, tc := range cases {
		if code := h.run(tc.args...); code != ExitOK {
			t.Fatalf("%v: exit %d, stderr %q", tc.args, code, h.stderr.String())
		}
		for _, w := range tc.want {
			if !strings.Contains(h.stdout.String(), w) {
				t.Errorf("%v: stdout lacks %q:\n%s", tc.args, w, h.stdout.String())
			}
		}
	}
	h2 := newHarness(t)
	h2.config(soloConfig)
	h2.init("solo")
	if code := h2.run("worker", "list"); code != ExitOK || h2.stdout.String() != "No workers.\n" {
		t.Fatalf("empty worker list: exit %d, %q", code, h2.stdout.String())
	}
	if code := h2.run("lead", "list"); code != ExitOK || h2.stdout.String() != "No leads.\n" {
		t.Fatalf("empty lead list: exit %d, %q", code, h2.stdout.String())
	}
}

func TestReaderErrorText(t *testing.T) {
	h := newHarness(t)
	h.config(labConfig)
	code := h.run("status")
	if code != ExitError || h.stdout.Len() != 0 || !strings.Contains(h.stderr.String(), "herdarchy status: no state root") ||
		!strings.Contains(h.stderr.String(), "store init --target") {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, h.stdout.String(), h.stderr.String())
	}
}

func TestReaderOutputFailureFails(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.out = failingWriter{}
	for _, args := range [][]string{{"status"}, {"lead", "list", "--json"}, {"worker", "list"}, {"store", "init", "--target", "solo"}} {
		if code := h.run(args...); code != ExitError || !strings.Contains(h.stderr.String(), "output closed") {
			t.Fatalf("%v: exit %d, stderr %q", args, code, h.stderr.String())
		}
	}
}
