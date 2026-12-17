// Package safefs checks that protected files and directories cannot be
// replaced or read by other users.
package safefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// UnsafeError reports a path that fails a protection check.
type UnsafeError struct {
	Path   string
	Reason string
}

func (e *UnsafeError) Error() string { return e.Path + ": " + e.Reason }

// NoSymlinks returns an error unless path is absolute and clean and none of
// its existing components is a symbolic link. A missing component ends the
// walk: the error wraps fs.ErrNotExist. Other Lstat errors, such as
// fs.ErrPermission, are returned wrapped.
func NoSymlinks(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return &UnsafeError{Path: path, Reason: "not an absolute clean path"}
	}
	current := string(filepath.Separator)
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		if part == "" {
			continue
		}
		current = filepath.Join(current, part)
		fi, err := os.Lstat(current)
		if err != nil {
			return err
		}
		if fi.Mode()&fs.ModeSymlink != 0 {
			return &UnsafeError{Path: current, Reason: "is a symbolic link"}
		}
	}
	return nil
}

// Owned returns an error unless fi, describing path, is owned by the
// effective user and has none of the forbidden permission bits. dir says
// whether fi must be a directory or a regular file.
func Owned(path string, fi fs.FileInfo, dir bool, forbidden fs.FileMode) error {
	switch {
	case dir && !fi.IsDir():
		return &UnsafeError{Path: path, Reason: "is not a directory"}
	case !dir && !fi.Mode().IsRegular():
		return &UnsafeError{Path: path, Reason: "is not a regular file"}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return &UnsafeError{Path: path, Reason: "has no owner information"}
	}
	if int(st.Uid) != os.Geteuid() {
		return &UnsafeError{Path: path, Reason: "is not owned by the current user"}
	}
	if bits := fi.Mode().Perm() & forbidden; bits != 0 {
		return &UnsafeError{Path: path, Reason: fmt.Sprintf("has mode %04o; remove %04o", fi.Mode().Perm(), bits)}
	}
	return nil
}

// PrivateDir creates dir, and any missing parent, with mode 0700 when it is
// missing. It returns an error unless dir is reached without a symbolic
// link, is a directory owned by the effective user and is closed to other
// users.
func PrivateDir(dir string) error {
	if err := NoSymlinks(dir); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := NoSymlinks(dir); err != nil {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	return Owned(dir, fi, true, 0o077)
}

// IsUnsafe reports whether err is an UnsafeError.
func IsUnsafe(err error) bool {
	var u *UnsafeError
	return errors.As(err, &u)
}

// WritePrivateFile writes data to path with mode 0600 through a synced
// temporary file in the same directory, then replaces path by rename.
func WritePrivateFile(path, pattern string, data []byte) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), pattern)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tmp.Close()
			os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(0o600); err != nil {
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
