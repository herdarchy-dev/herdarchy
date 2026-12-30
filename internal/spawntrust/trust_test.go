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

func TestPrepareNormalizesAndContainsPaths(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "trusted")
	requireNoErr(t, os.Mkdir(root, 0o700))
	canonicalRoot, err := filepath.EvalSymlinks(root)
	requireNoErr(t, err)
	alias := filepath.Join(home, "alias")
	requireNoErr(t, os.Symlink(root, alias))
	target := filepath.Join(alias, "new-leaf")
	args, err := Prepare("codex", target, []string{"~/trusted"}, []string{"--model", "example", "--", "prompt"})
	requireNoErr(t, err)
	want := []string{"--model", "example", "-c", "projects.\"" + filepath.Join(canonicalRoot, "new-leaf") + "\".trust_level=\"trusted\"", "--", "prompt"}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("args = %#v, want %#v", args, want)
	}

	sibling := filepath.Join(home, "trusted2")
	for _, outside := range []string{sibling, filepath.Join(root, "..", "trusted2")} {
		got, err := Prepare("codex", outside, []string{root}, nil)
		if err != nil || len(got) != 0 {
			t.Fatalf("outside path %q: args=%v err=%v", outside, got, err)
		}
	}

	if got, err := Prepare("agy", "", nil, nil); err != nil || len(got) != 0 {
		t.Fatalf("empty roots: args=%v err=%v", got, err)
	}
	if _, err := Prepare("agy", sibling, []string{root}, nil); err != nil {
		t.Fatalf("outside-root prepare: %v", err)
	}
	if _, err := os.Stat(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json")); !os.IsNotExist(err) {
		t.Fatalf("outside-root launch changed Agy settings: %v", err)
	}
}
func TestPreparePersistsProjectTrustAndPermissions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "workspace")
	requireNoErr(t, os.Mkdir(root, 0o700))
	canonicalRoot, err := filepath.EvalSymlinks(root)
	requireNoErr(t, err)
	agyDir := filepath.Join(home, ".gemini", "antigravity-cli")
	requireNoErr(t, os.MkdirAll(agyDir, 0o700))
	agyPath, claudePath := filepath.Join(agyDir, "settings.json"), filepath.Join(home, ".claude.json")
	requireNoErr(t, os.WriteFile(agyPath, []byte(`{"other":{"keep":1},"trustedWorkspaces":[]}`), 0o600))
	requireNoErr(t, os.Chmod(agyPath, 0o640))
	requireNoErr(t, os.WriteFile(claudePath, []byte(`{"other":1,"projects":{"other-project":{"keep":true}}}`), 0o600))
	requireNoErr(t, os.Chmod(claudePath, 0o640))
	_, err = Prepare("agy", root, []string{root}, nil)
	requireNoErr(t, err)
	_, err = Prepare("claude", root, []string{root}, nil)
	requireNoErr(t, err)
	info, err := os.Stat(filepath.Join(agyDir, "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("Agy settings mode = %v", info.Mode().Perm())
	}
	info, err = os.Stat(claudePath)
	requireNoErr(t, err)
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("Claude settings mode = %v", info.Mode().Perm())
	}
	var agy, claude map[string]json.RawMessage
	read := func(path string, dst any) {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, dst); err != nil {
			t.Fatalf("parse %s: %v", filepath.Base(path), err)
		}
	}
	read(filepath.Join(agyDir, "settings.json"), &agy)
	read(filepath.Join(home, ".claude.json"), &claude)
	var workspaces []string
	_ = json.Unmarshal(agy["trustedWorkspaces"], &workspaces)
	var other struct {
		Keep int `json:"keep"`
	}
	_ = json.Unmarshal(agy["other"], &other)
	if !reflect.DeepEqual(workspaces, []string{canonicalRoot}) || other.Keep != 1 {
		t.Fatalf("Agy settings were not preserved: %s", agy["trustedWorkspaces"])
	}
	var projects map[string]map[string]json.RawMessage
	_ = json.Unmarshal(claude["projects"], &projects)
	if string(claude["other"]) != "1" || string(projects["other-project"]["keep"]) != "true" || string(projects[canonicalRoot]["hasTrustDialogAccepted"]) != "true" {
		t.Fatalf("Claude settings were not preserved: %s", claude["projects"])
	}
}
