package config

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	storeA = "00000000-0000-4000-8000-00000000000a"
	storeB = "00000000-0000-4000-8000-00000000000b"
)

// protectedDir returns an owner-only directory with symbolic links resolved.
func protectedDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

const validDeployment = `
[deployment]
local_target = "lab one"

[targets."lab one"]
machine_id = "mac"
state_root = "/srv/herdarchy/lab/"
expected_peer_routes = ["peer-b", "peer-a"]

[targets.other]
machine_id = "local"

[peer_routes.peer-a]
machine_id = "remote-a"
store_id = "` + storeA + `"
coverage = ["observations", "inventory"]

[peer_routes.peer-b]
machine_id = "remote-b"
store_id = "` + storeB + `"
coverage = ["reports"]

[peer_routes.unused]
machine_id = "remote-c"
store_id = "` + storeA + `"
coverage = ["reports"]
`

func TestLocalTarget(t *testing.T) {
	dir := protectedDir(t)
	writeFile(t, dir, PrivateFile, validDeployment)
	cfg, err := LoadProtected(dir)
	if err != nil {
		t.Fatalf("LoadProtected: %v", err)
	}
	got, err := cfg.LocalTarget()
	if err != nil {
		t.Fatalf("LocalTarget: %v", err)
	}
	want := Local{
		Target:    "lab one",
		MachineID: "mac",
		StateRoot: "/srv/herdarchy/lab",
		Routes: []Route{
			{ID: "peer-a", MachineID: "remote-a", StoreID: storeA, Coverage: []string{"inventory", "observations"}},
			{ID: "peer-b", MachineID: "remote-b", StoreID: storeB, Coverage: []string{"reports"}},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LocalTarget = %+v, want %+v", got, want)
	}
}

func TestLocalTargetWithoutPeersOrStateRoot(t *testing.T) {
	dir := protectedDir(t)
	writeFile(t, dir, PrivateFile, "[deployment]\nlocal_target = \"solo\"\n[targets.solo]\nmachine_id = \"local\"\n")
	cfg, err := LoadProtected(dir)
	if err != nil {
		t.Fatalf("LoadProtected: %v", err)
	}
	got, err := cfg.LocalTarget()
	if err != nil || !reflect.DeepEqual(got, Local{Target: "solo", MachineID: "local"}) {
		t.Fatalf("LocalTarget = %+v, %v", got, err)
	}
}

func TestNoDeployment(t *testing.T) {
	dir := protectedDir(t)
	if _, err := LoadProtected(dir); !errors.Is(err, ErrNoPrivateFile) || !strings.HasSuffix(err.Error(), "private.toml: no such file") {
		t.Fatalf("missing private.toml: %v, want ErrNoPrivateFile", err)
	}
	writeFile(t, dir, PrivateFile, "[patrol]\nleads = [\"lead-a\"]\n")
	cfg, err := LoadProtected(dir)
	if err != nil {
		t.Fatalf("LoadProtected: %v", err)
	}
	if _, err := cfg.LocalTarget(); !errors.Is(err, ErrNoDeployment) {
		t.Fatalf("LocalTarget = %v, want ErrNoDeployment", err)
	}
}

func TestDeploymentRejectsBadTables(t *testing.T) {
	route := func(name, machine, store, coverage string) string {
		return "[peer_routes." + name + "]\nmachine_id = \"" + machine + "\"\nstore_id = \"" + store + "\"\ncoverage = " + coverage + "\n"
	}
	target := func(routes string) string {
		return "[deployment]\nlocal_target = \"t\"\n[targets.t]\nmachine_id = \"mac\"\nexpected_peer_routes = " + routes + "\n"
	}
	cases := map[string]struct{ text, want string }{
		"no local target":      {"[deployment]\n[targets.t]\nmachine_id = \"mac\"\n", "deployment.local_target is required"},
		"undefined target":     {"[deployment]\nlocal_target = \"x\"\n[targets.t]\nmachine_id = \"mac\"\n", "names no entry of targets"},
		"no machine":           {"[targets.t]\nstate_root = \"/srv\"\n", "targets.t.machine_id is required"},
		"relative state root":  {"[targets.t]\nmachine_id = \"mac\"\nstate_root = \"srv\"\n", "targets.t.state_root must be an absolute path"},
		"undefined route":      {target(`["p"]`), "names no entry of peer_routes"},
		"duplicate route":      {target(`["p", "p"]`) + route("p", "r", storeA, `["reports"]`), "lists peer_routes.p twice"},
		"self route":           {target(`["p"]`) + route("p", "mac", storeA, `["reports"]`), "own machine"},
		"route no machine":     {route("p", "", storeA, `["reports"]`), "peer_routes.p.machine_id is required"},
		"non-canonical uuid":   {route("p", "r", strings.ToUpper(storeA), `["reports"]`), "peer_routes.p.store_id must be a canonical UUID"},
		"bad uuid":             {route("p", "r", "store-a", `["reports"]`), "canonical UUID"},
		"empty coverage":       {route("p", "r", storeA, `[]`), "peer_routes.p.coverage must not be empty"},
		"unknown coverage":     {route("p", "r", storeA, `["events"]`), "coverage accepts only"},
		"duplicate coverage":   {route("p", "r", storeA, `["reports", "reports"]`), "lists a kind twice"},
		"unknown key":          {"[targets.t]\nmachine_id = \"mac\"\nrevision = 2\n", "unknown keys: targets.t.revision"},
		"wrong type":           {"[targets.t]\nmachine_id = 7\n", "machine_id"},
		"empty target name":    {"[targets.\"\"]\nmachine_id = \"mac\"\n", "targets has an entry with an empty name"},
		"empty expected route": {target(`[""]`) + route(`""`, "r", storeA, `["reports"]`), "targets.t.expected_peer_routes lists an empty route ID"},
		"empty route ID":       {route(`""`, "r", storeA, `["reports"]`), "peer_routes has an entry with an empty route ID"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			dir := protectedDir(t)
			writeFile(t, dir, PrivateFile, tc.text)
			_, err := LoadProtected(dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
			var pe *ProtectionError
			if errors.As(err, &pe) || errors.Is(err, ErrNoDeployment) || errors.Is(err, ErrNoPrivateFile) {
				t.Fatalf("error = %v, want an invalid-config error", err)
			}
		})
	}
}

func TestDeploymentTablesOnlyInPrivateFile(t *testing.T) {
	for _, table := range []string{"[deployment]\nlocal_target = \"t\"\n", "[targets.t]\nmachine_id = \"mac\"\n", route0} {
		dir := protectedDir(t)
		writeFile(t, dir, PublicFile, table)
		if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), "accepted only in private.toml") {
			t.Errorf("%q: error = %v", table, err)
		}
	}
}

const route0 = "[peer_routes.p]\nmachine_id = \"r\"\nstore_id = \"" + storeA + "\"\ncoverage = [\"reports\"]\n"

func TestLoadProtectedRefusesUnprotectedFiles(t *testing.T) {
	cases := map[string]func(t *testing.T, dir string) string{
		"group-readable file": func(t *testing.T, dir string) string {
			chmod(t, filepath.Join(dir, PrivateFile), 0o640)
			return dir
		},
		"group-writable directory": func(t *testing.T, dir string) string {
			chmod(t, dir, 0o770)
			return dir
		},
		"file is a link": func(t *testing.T, dir string) string {
			other := protectedDir(t)
			if err := os.Rename(filepath.Join(dir, PrivateFile), filepath.Join(other, PrivateFile)); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(other, PrivateFile), filepath.Join(dir, PrivateFile)); err != nil {
				t.Fatal(err)
			}
			return dir
		},
		"directory behind a link": func(t *testing.T, dir string) string {
			link := filepath.Join(protectedDir(t), "config")
			if err := os.Symlink(dir, link); err != nil {
				t.Fatal(err)
			}
			return link
		},
		"unreadable file": func(t *testing.T, dir string) string {
			chmod(t, filepath.Join(dir, PrivateFile), 0o200)
			return dir
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := protectedDir(t)
			writeFile(t, dir, PrivateFile, validDeployment)
			_, err := LoadProtected(setup(t, dir))
			var pe *ProtectionError
			if !errors.As(err, &pe) {
				t.Fatalf("error = %v, want a ProtectionError", err)
			}
		})
	}
}

func TestLoadKeepsAcceptingUnprotectedFiles(t *testing.T) {
	dir := protectedDir(t)
	writeFile(t, dir, PrivateFile, "[patrol]\nleads = [\"lead-a\"]\n")
	chmod(t, filepath.Join(dir, PrivateFile), 0o644)
	if _, err := Load(dir); err != nil {
		t.Fatalf("Load: %v", err)
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}
