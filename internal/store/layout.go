package store

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/safefs"
)

// ownerOnly are the permission bits no store path may have.
const ownerOnly fs.FileMode = 0o077

// sidecars are the files SQLite keeps next to the database.
var sidecars = []string{"-wal", "-shm", "-journal"}

// checkLayout returns the database path in root after checking that root and
// the database files are owner-only and reached without a symbolic link.
func checkLayout(root string) (string, error) {
	if err := checkRoot(root); err != nil {
		return "", err
	}
	path := filepath.Join(root, FileName)
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", newError(CodeMissing, "no store at %s", path)
	}
	if err != nil {
		return "", pathError(err)
	}
	if err := checkFile(path, fi); err != nil {
		return "", err
	}
	if err := checkSidecars(path); err != nil {
		return "", err
	}
	if err := refuseJournal(root, path); err != nil {
		return "", err
	}
	// store init publishes a store only once its schema is written, so an
	// empty file is not a store. Opening it would let SQLite delete a -wal
	// beside it.
	if fi.Size() == 0 {
		return "", newError(CodeCorrupt, "%s is empty", path)
	}
	return path, nil
}

// refuseJournal refuses a store with a rollback journal beside it. The store
// runs in WAL mode and never writes one, so the file was left by a removed
// store or another program, and a read-only open cannot roll it back.
func refuseJournal(root, path string) error {
	journal := filepath.Base(path + "-journal")
	_, err := os.Lstat(path + "-journal")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return pathError(err)
	}
	e := newError(CodeUnsafePath, "%s holds %s beside %s; the store never writes a rollback journal, so it belongs to a removed store or another program", root, journal, filepath.Base(path))
	e.Next = fmt.Sprintf("Move %s out of the state root, then run the command again.", journal)
	return e
}

// checkRoot checks that root exists, is owner-only with full access for the
// owner, and has no symbolic link on its path.
func checkRoot(root string) error {
	if err := safefs.NoSymlinks(root); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return newError(CodeMissing, "no state root at %s", root)
		}
		return pathError(err)
	}
	fi, err := os.Lstat(root)
	if err == nil {
		err = safefs.Owned(root, fi, true, ownerOnly)
	}
	if err != nil {
		return pathError(err)
	}
	// The root's mode is fixed at 0700: a reader also needs to create the
	// -wal and -shm files when they are missing.
	if perm := fi.Mode().Perm(); perm != 0o700 {
		e := newError(CodeAccessDenied, "%s has mode %04o; the state root needs mode 0700", root, perm)
		e.Next = "Give the state root mode 0700."
		return e
	}
	return nil
}

// checkFile checks that the store file at path is owner-only with mode
// 0600.
func checkFile(path string, fi fs.FileInfo) error {
	if err := safefs.Owned(path, fi, false, ownerOnly); err != nil {
		return pathError(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		e := newError(CodeAccessDenied, "%s has mode %04o; store files need mode 0600", path, perm)
		e.Next = "Give the store files mode 0600."
		return e
	}
	return nil
}

func checkSidecars(path string) error {
	for _, suffix := range sidecars {
		fi, err := os.Lstat(path + suffix)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return pathError(err)
		}
		if err := checkFile(path+suffix, fi); err != nil {
			return err
		}
	}
	return nil
}

// refuseLeftovers refuses to create a store at path while SQLite files of a
// removed store remain next to it: SQLite would apply a leftover journal to
// the new database.
func refuseLeftovers(root, path string) error {
	var found []string
	for _, suffix := range sidecars {
		_, err := os.Lstat(path + suffix)
		switch {
		case err == nil:
			found = append(found, filepath.Base(path+suffix))
		case !errors.Is(err, fs.ErrNotExist):
			return pathError(err)
		}
	}
	if len(found) == 0 {
		return nil
	}
	names, belong := found[0], "it belongs"
	if n := len(found); n > 1 {
		names, belong = strings.Join(found[:n-1], ", ")+" and "+found[n-1], "they belong"
	}
	e := newError(CodeUnsafePath, "%s holds %s without %s; %s to a removed store", root, names, filepath.Base(path), belong)
	e.Next = fmt.Sprintf("Move %s out of the state root, or put back the %s %s to, then run 'herdarchy store init' again.", names, filepath.Base(path), belong)
	return e
}

// pathError codes a failed path check: access_denied for an OS refusal,
// unsafe_path otherwise.
func pathError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrPermission) {
		return &Error{Code: CodeAccessDenied, Err: err}
	}
	return &Error{Code: CodeUnsafePath, Err: err}
}
