package safefs

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// tempDir returns a test directory with symbolic links resolved, since the
// system temporary directory can sit behind one.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestNoSymlinks(t *testing.T) {
	dir := tempDir(t)
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}

	if err := NoSymlinks(filepath.Join(real)); err != nil {
		t.Errorf("real path: %v", err)
	}
	if err := NoSymlinks(filepath.Join(link, "state")); !IsUnsafe(err) {
		t.Errorf("path through a link: %v, want unsafe", err)
	}
	if err := NoSymlinks(filepath.Join(real, "missing", "state")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing component: %v, want not exist", err)
	}
	for _, p := range []string{"relative/path", dir + "/./real", dir + "/real/"} {
		if err := NoSymlinks(p); !IsUnsafe(err) {
			t.Errorf("%q: %v, want unsafe", p, err)
		}
	}
}

func TestOwned(t *testing.T) {
	dir := tempDir(t)
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	check := func(path string, isDir bool, forbidden fs.FileMode) error {
		fi, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		return Owned(path, fi, isDir, forbidden)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := check(dir, true, 0o077); err != nil {
		t.Errorf("owner-only dir: %v", err)
	}
	if err := check(file, false, 0o077); err != nil {
		t.Errorf("owner-only file: %v", err)
	}
	if err := check(file, true, 0o077); !IsUnsafe(err) {
		t.Errorf("file as dir: %v, want unsafe", err)
	}
	if err := check(dir, false, 0o077); !IsUnsafe(err) {
		t.Errorf("dir as file: %v, want unsafe", err)
	}
	if err := os.Chmod(file, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := check(file, false, 0o077); !IsUnsafe(err) {
		t.Errorf("group-readable file: %v, want unsafe", err)
	}
	if err := check(file, false, 0o022); err != nil {
		t.Errorf("group-readable file with only writes forbidden: %v", err)
	}
}

func TestWritePrivateFile(t *testing.T) {
	dir := tempDir(t)
	path := filepath.Join(dir, "state.json")
	if err := WritePrivateFile(path, ".state.*", []byte("first\n")); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("mode = %04o, want 0600", perm)
	}
	if err := WritePrivateFile(path, ".state.*", []byte("second\n")); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "second\n" {
		t.Fatalf("content = %q, want %q", got, "second\n")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		t.Fatalf("leftover files in %s: %v", dir, entries)
	}
}
