package spawntrust

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func requireNoErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func readJSON(t *testing.T, path string) map[string]json.RawMessage {
	data, err := os.ReadFile(path)
	var result map[string]json.RawMessage
	if err == nil {
		err = json.Unmarshal(data, &result)
	}
	requireNoErr(t, err)
	return result
}

func TestPrepareNormalizesAndContainsPaths(t *testing.T) {
	root := t.TempDir()
	home := root
	canonicalRoot, err := normalizePath(root, home)
	requireNoErr(t, err)
	alias := filepath.Join(home, "alias")
	requireNoErr(t, os.Symlink(root, alias))
	args, err := Prepare("codex", filepath.Join(alias, "new-leaf"), []string{"~/"}, []string{"--model", "example", "--", "prompt"}, home)
	requireNoErr(t, err)
	want := []string{"--model", "example", "-c", "projects." + `"` + filepath.Join(canonicalRoot, "new-leaf") + `"` + `.trust_level="trusted"`, "--", "prompt"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %#v, want %#v", args, want)
	}
	for _, outside := range []string{root + "2", root + string(filepath.Separator) + ".." + string(filepath.Separator) + filepath.Base(root) + "2"} {
		if got, err := Prepare("codex", outside, []string{root}, nil, home); err != nil || len(got) != 0 {
			t.Fatalf("outside path %q: args=%v err=%v", outside, got, err)
		}
	}
	if got, err := Prepare("agy", root, nil, nil, home); err != nil || len(got) != 0 {
		t.Fatalf("empty roots: args=%v err=%v", got, err)
	}
	if got, err := Prepare("agy", "", []string{root}, nil, home); err != nil || len(got) != 0 {
		t.Fatalf("empty cwd: args=%v err=%v", got, err)
	}
	if _, err := Prepare("agy", root+"2", []string{root}, nil, home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("outside-root launch changed Agy settings: %v", err)
	}
}

func TestPreparePersistsProjectTrustAndPermissions(t *testing.T) {
	home := t.TempDir()
	root := home
	canonicalRoot, err := normalizePath(root, home)
	requireNoErr(t, err)
	agyPath, claudePath := filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), filepath.Join(home, ".claude.json")
	_, err = Prepare("agy", root, []string{root}, nil, home)
	requireNoErr(t, err)
	requireNoErr(t, os.WriteFile(agyPath, []byte(`{"other":{"keep":1},"trustedWorkspaces":[]}`), 0o640))
	requireNoErr(t, os.Chmod(agyPath, 0o640))
	requireNoErr(t, os.WriteFile(claudePath, []byte(`{"other":1,"projects":{"other-project":{"keep":true}}}`), 0o640))
	requireNoErr(t, os.Chmod(claudePath, 0o640))
	for _, kind := range []string{"agy", "claude"} {
		_, err = Prepare(kind, root, []string{root}, nil, home)
		requireNoErr(t, err)
	}
	for _, path := range []string{agyPath, claudePath} {
		if info, err := os.Stat(path); err != nil || info == nil || info.Mode().Perm() != 0o640 {
			t.Fatalf("settings mode check failed: %v", err)
		}
	}
	agy, claude := readJSON(t, agyPath), readJSON(t, claudePath)
	var workspaces []string
	requireNoErr(t, json.Unmarshal(agy["trustedWorkspaces"], &workspaces))
	var projects map[string]map[string]json.RawMessage
	requireNoErr(t, json.Unmarshal(claude["projects"], &projects))
	if !reflect.DeepEqual(workspaces, []string{canonicalRoot}) || len(agy["other"]) == 0 || string(claude["other"]) != "1" || string(projects["other-project"]["keep"]) != "true" || string(projects[canonicalRoot]["hasTrustDialogAccepted"]) != "true" {
		t.Fatal("trust update did not preserve unrelated settings")
	}
}
