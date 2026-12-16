package store

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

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
	if err := safefs.Owned(path, fi, false, ownerOnly); err != nil {
		return "", pathError(err)
	}
	if err := checkSidecars(path); err != nil {
		return "", err
	}
	return path, nil
}

// checkRoot checks that root exists, is owner-only and has no symbolic link
// on its path.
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
	return pathError(err)
}

func checkSidecars(path string) error {
	for _, suffix := range sidecars {
		fi, err := os.Lstat(path + suffix)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err == nil {
			err = safefs.Owned(path+suffix, fi, false, ownerOnly)
		}
		if err != nil {
			return pathError(err)
		}
	}
	return nil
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
