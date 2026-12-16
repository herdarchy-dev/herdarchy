package store

import (
	"errors"
	"fmt"
	"io"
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
	if err := refuseNonWAL(root, path); err != nil {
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

// sqliteMagic begins the header of every SQLite database file.
const sqliteMagic = "SQLite format 3\x00"

// refuseNonWAL refuses a store that is not in WAL mode. The store runs in WAL
// mode and never writes a rollback journal, so a database header that says
// rollback journal mode, or a non-empty -journal beside the store, means that
// another program opened it in rollback journal mode.
//
// SQLite treats a non-empty journal as hot: it holds the pages that undo an
// interrupted write. A read-only open cannot roll it back, and moving or
// deleting it would leave that write half done. A database header that says
// WAL mode cannot show that a journal is not hot, because switching a store
// into WAL mode writes those header bytes in a rollback journal transaction.
// So every refusal has one next action: one sqlite3 call that opens the store
// read-write and runs quick_check, then journal_mode=WAL. WAL mode can only
// be set after the rollback. SQLite rolls back a hot journal when a
// connection first uses the database, before that use, so the first
// statement rolls back the interrupted write and the switch to WAL mode then
// writes to the restored store. Setting WAL mode with the journal moved away
// would instead keep the half written store.
//
// An empty journal is not hot: SQLite ignores it, and so does this check.
func refuseNonWAL(root, path string) error {
	journal := filepath.Base(path + "-journal")
	fi, err := os.Lstat(path + "-journal")
	hot := err == nil && fi.Size() > 0
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return pathError(err)
	}
	isSQLite, write, read, err := header(path)
	if err != nil {
		return pathError(err)
	}
	var e *Error
	switch {
	case isSQLite && (write > 2 || read > 2 || write == 0 || read == 0):
		return newError(CodeCorrupt, "%s has file format version bytes %d and %d; SQLite writes 1 or 2", path, write, read)
	case isSQLite && (write != 2 || read != 2) && hot:
		e = newError(CodeUnsafePath, "%s holds %s beside %s: another program took the store out of WAL mode and an interrupted write left it; a read-only open cannot roll it back", root, journal, filepath.Base(path))
	case isSQLite && (write != 2 || read != 2):
		e = newError(CodeUnsafePath, "%s is in rollback journal mode (header bytes 18 and 19 are %d and %d): another program took the store out of WAL mode", path, write, read)
	case hot:
		e = newError(CodeUnsafePath, "%s holds %s beside %s: an interrupted write left it; a read-only open cannot roll it back", root, journal, filepath.Base(path))
	default:
		return nil
	}
	e.Next = fmt.Sprintf("Do not move or delete %s if it is there: SQLite needs it to undo an interrupted write. Run sqlite3 %s 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL': its read-write open rolls back any interrupted write, then the store goes back to WAL mode, and it prints ok and then wal. Then run the command again.", journal, shellQuote(path))
	return e
}

// header reads the SQLite header of the database at path: whether it begins
// with the SQLite magic string, and bytes 18 and 19, the file format write
// and read versions, which are 2 in WAL mode and 1 in rollback journal mode.
// A file too short to hold them is not reported as SQLite.
func header(path string) (isSQLite bool, write, read byte, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, 0, 0, err
	}
	defer f.Close()
	var b [20]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return false, 0, 0, nil
		}
		return false, 0, 0, err
	}
	return string(b[:16]) == sqliteMagic, b[18], b[19], nil
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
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
