package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
)

func sortWS(id, label, root, key string, linked bool) herdr.Workspace {
	w := herdr.Workspace{WorkspaceID: id, Label: label}
	if root != "" {
		w.Worktree = &herdr.WorkspaceWorktree{RepoRoot: root, RepoKey: key, IsLinkedWorktree: linked}
	}
	return w
}

func idsOf(ws []herdr.Workspace) []string { return workspaceIDs(ws) }

func TestPlanWorkspaceSort(t *testing.T) {
	ws := []herdr.Workspace{
		sortWS("z", "same", "", "", false), sortWS("upper", "Same", "", "", false), sortWS("orphan", "Aardvark", "/missing", "r", true),
		sortWS("child", "main child", "/repo", "r", true), sortWS("beta", "Beta", "", "", false),
		sortWS("meta", "Z meta", "/repo", "r", false), sortWS("alpha", " alpha ", "", "", false), sortWS("a", "same", "", "", false),
	}
	got := idsOf(planWorkspaceSort(ws, "meta"))
	want := []string{"meta", "child", "orphan", "alpha", "beta", "upper", "a", "z"}
	if !slices.Equal(got, want) {
		t.Fatalf("order %v, want %v", got, want)
	}
	preferred := []herdr.Workspace{sortWS("child", "child", "/repo", "r", true), sortWS("meta", "meta", "/repo", "r", false), sortWS("parent-z", "zeta", "/repo", "r", false), sortWS("parent-a", "Alpha", "/repo", "r", false)}
	if got := idsOf(planWorkspaceSort(preferred, "meta")); !slices.Equal(got, []string{"meta", "parent-a", "child", "parent-z"}) {
		t.Fatalf("non-meta parent order %v", got)
	}
}

func TestIsHomeWorkspace(t *testing.T) {
	for _, tc := range []struct {
		name string
		ws   herdr.Workspace
		want bool
	}{
		{name: "plain home", ws: herdr.Workspace{Label: "~"}, want: true},
		{name: "trimmed home", ws: herdr.Workspace{Label: " ~ "}, want: true},
		{name: "linked worktree", ws: sortWS("linked", "~", "/repo", "r", true)},
		{name: "other label", ws: herdr.Workspace{Label: "home"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := isHomeWorkspace(tc.ws); got != tc.want {
				t.Fatalf("isHomeWorkspace(%+v) = %t, want %t", tc.ws, got, tc.want)
			}
		})
	}
}

func TestPlanWorkspaceSortPinsHomeWorkspace(t *testing.T) {
	tests := []struct {
		name       string
		workspaces []herdr.Workspace
		metaWS     string
		want       []string
	}{
		{
			name: "remote host without meta",
			workspaces: []herdr.Workspace{
				sortWS("b", "b", "", "", false), sortWS("home", "~", "/repo", "r", false),
				sortWS("home-child", "linked", "/repo", "r", true), sortWS("a", "a", "", "", false),
			},
			want: []string{"home", "home-child", "a", "b"},
		},
		{
			name: "meta inside home appears once",
			workspaces: []herdr.Workspace{
				sortWS("b", "b", "", "", false), sortWS("home", "~", "", "", false), sortWS("a", "a", "", "", false),
			},
			metaWS: "home",
			want:   []string{"home", "a", "b"},
		},
		{
			name: "meta elsewhere then home then remaining alphabetically",
			workspaces: []herdr.Workspace{
				sortWS("b", "b", "", "", false), sortWS("home", "~", "", "", false), sortWS("meta", "meta", "", "", false), sortWS("a", "a", "", "", false),
			},
			metaWS: "meta",
			want:   []string{"meta", "home", "a", "b"},
		},
		{
			name: "linked worktree labeled home remains under its parent",
			workspaces: []herdr.Workspace{
				sortWS("parent", "z-parent", "/repo", "r", false),
				sortWS("linked-home", "~", "/repo", "r", true),
				sortWS("a", "a", "", "", false),
			},
			want: []string{"a", "parent", "linked-home"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := idsOf(planWorkspaceSort(tc.workspaces, tc.metaWS)); !slices.Equal(got, tc.want) {
				t.Fatalf("order %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWorkspaceSortIdempotentDoesNotNeedSocket(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HERDR_SOCKET_PATH": filepath.Join(h.t.TempDir(), "missing.sock")}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" {
			return nil, nil
		}
		switch strings.Join(args, " ") {
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"a","label":"A"},{"workspace_id":"b","label":"B"}]}}`), nil
		case "agent list":
			return []byte(`{"result":{"agents":[]}}`), nil
		}
		return nil, nil
	}
	got, err := sortLocalWorkspaces(context.Background(), Env{Getenv: func(k string) string { return h.env[k] }, Runner: h.runner}, false)
	if err != nil || got.changed {
		t.Fatalf("sort = %+v, %v", got, err)
	}
}

func TestSortHerdrEndpointsPreservesFieldsAndWritesPrivateFile(t *testing.T) {
	state := t.TempDir()
	path := filepath.Join(state, "herdr", "client", "endpoints.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	input := []byte(`{"other":{"keep":true},"ssh":[{"label":"beta","id":"c","extra":1},{"label":"alpha","id":"z","extra":3},{"label":"Alpha","id":"a","extra":2},{"label":"alpha","id":"b","extra":4}]}`)
	if err := os.WriteFile(path, input, 0o644); err != nil {
		t.Fatal(err)
	}
	env := func(k string) string {
		if k == "XDG_STATE_HOME" {
			return state
		}
		return ""
	}
	changed, before, after, err := sortHerdrEndpoints(env, false)
	if err != nil || !changed || !reflect.DeepEqual(before, []string{"beta", "alpha", "Alpha", "alpha"}) || !reflect.DeepEqual(after, []string{"Alpha", "alpha", "alpha", "beta"}) {
		t.Fatalf("sort = %v %v %v %v", changed, before, after, err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err = json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err = json.Unmarshal(doc["ssh"], &entries); err != nil {
		t.Fatal(err)
	}
	var other map[string]any
	if err = json.Unmarshal(doc["other"], &other); err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 || entries[0]["extra"] != float64(2) || entries[1]["id"] != "b" || entries[2]["id"] != "z" || other["keep"] != true {
		t.Fatalf("fields not preserved: %s", b)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("mode=%v err=%v", info.Mode().Perm(), err)
	}
	changed, _, _, err = sortHerdrEndpoints(env, false)
	if err != nil || changed {
		t.Fatalf("repeat changed=%v err=%v", changed, err)
	}
	if _, _, _, err = sortHerdrEndpoints(func(string) string { return "" }, false); err != nil {
		t.Fatal(err)
	}
	missing := t.TempDir()
	if changed, _, _, err = sortHerdrEndpoints(func(k string) string {
		if k == "HOME" {
			return missing
		}
		return ""
	}, false); err != nil || changed {
		t.Fatalf("missing file changed=%v err=%v", changed, err)
	}
}

func TestWorkspaceSortEventAndRemoteDryRun(t *testing.T) {
	for _, tc := range []struct {
		name, input, pluginEvent string
		wantSort, wantError      bool
	}{
		{"created JSON", `{"type":"workspace.created"}`, "", true, false},
		{"renamed JSON", `{"type":"workspace.renamed"}`, "", true, false},
		{"closed JSON", `{"type":"workspace.closed"}`, "", true, false},
		{"empty env created", "", "workspace.created", true, false},
		{"empty env renamed", "", "workspace.renamed", true, false},
		{"empty env closed", "", "workspace.closed", true, false},
		{"whitespace env event", " \t\n", "workspace.created", true, false},
		{"unknown env event", "", "tab.created", false, false},
		{"empty env event", "", "", false, false},
		{"JSON takes precedence", `{"type":"tab.created"}`, "workspace.created", false, false},
		{"invalid JSON", `{`, "workspace.created", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.stdin = tc.input
			h.env = map[string]string{"HERDR_PLUGIN_EVENT": tc.pluginEvent}
			var lists int
			h.runner.Handle = func(name string, args []string) ([]byte, error) {
				if name == "herdr" {
					switch strings.Join(args, " ") {
					case "workspace list":
						lists++
						return []byte(`{"result":{"workspaces":[]}}`), nil
					case "agent list":
						return []byte(`{"result":{"agents":[]}}`), nil
					}
				}
				return nil, nil
			}
			code := h.run("workspace", "sort", "--herdr-event")
			if tc.wantError {
				if !strings.Contains(h.stderr.String(), "unexpected end of JSON input") {
					t.Fatalf("exit=%d stderr=%s", code, h.stderr.String())
				}
				return
			}
			if code != ExitOK {
				t.Fatalf("exit=%d stderr=%s", code, h.stderr.String())
			}
			want := 0
			if tc.wantSort {
				want = 1
			}
			if lists != want {
				t.Fatalf("workspace list calls=%d want %d", lists, want)
			}
		})
	}
	if got, err := workspaceSortEvent(nil, func(string) string { return "workspace.closed" }); err != nil || !got {
		t.Fatalf("nil stdin fallback = %t, %v", got, err)
	}
	if got, err := workspaceSortEvent(nil, nil); err != nil || got {
		t.Fatalf("nil stdin without environment = %t, %v", got, err)
	}
	if _, err := workspaceSortEvent(strings.NewReader("{"), func(string) string { return "workspace.created" }); err == nil {
		t.Fatal("invalid non-empty JSON did not return an error")
	}
	h := newHarness(t)
	h.config(soloConfig)
	h.env = map[string]string{"HERDR_SOCKET_PATH": filepath.Join(h.t.TempDir(), "missing.sock")}
	var ssh []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "ssh" {
			ssh = append([]string(nil), args...)
			return []byte(`{"outcome":"ok"}`), nil
		}
		if name != "herdr" {
			return nil, nil
		}
		switch strings.Join(args, " ") {
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"b","label":"Beta"},{"workspace_id":"a","label":"Alpha"}]}}`), nil
		case "agent list":
			return []byte(`{"result":{"agents":[]}}`), nil
		case "machine list --json":
			return []byte(`[ {"label":"demo","target":"demo@example.invalid","enabled":true} ]`), nil
		}
		return nil, nil
	}
	if code := h.run("workspace", "sort", "--dry-run", "--remotes", "--machines=false", "--json"); code != ExitOK {
		t.Fatalf("exit=%d stderr=%s", code, h.stderr.String())
	}
	var result Result
	if err := json.Unmarshal(h.stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	data := result.Data.(map[string]any)
	if data["changed"] != true || len(ssh) == 0 || !strings.Contains(strings.Join(ssh, " "), "workspace sort --local-only --machines=false --dry-run --json") || !slices.Contains(ssh, "ControlMaster=no") {
		t.Fatalf("result=%v ssh=%v", data, ssh)
	}
}

func TestSortWorkspacesQuietMissingSocket(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HERDR_SOCKET_PATH": filepath.Join(h.t.TempDir(), "missing.sock")}
	sortWorkspacesQuiet(context.Background(), Env{Getenv: func(k string) string { return h.env[k] }, Runner: h.runner}, true)
	if len(h.runner.Calls()) != 0 {
		t.Fatalf("commands=%v", h.commands())
	}
}

func TestWorkspaceSortDryRunLeavesEndpointFileUntouched(t *testing.T) {
	state := t.TempDir()
	path := filepath.Join(state, "herdr", "client", "endpoints.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	b := []byte(`{"ssh":[{"label":"Z","id":"z"},{"label":"A","id":"a"}]}`)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	changed, _, _, err := sortHerdrEndpoints(func(k string) string {
		if k == "XDG_STATE_HOME" {
			return state
		}
		return ""
	}, true)
	got, readErr := os.ReadFile(path)
	if err != nil || readErr != nil || !changed || !bytes.Equal(got, b) {
		t.Fatalf("dry-run changed=%v err=%v read=%v bytes=%q", changed, err, readErr, got)
	}
}
