package store

import (
	"bytes"
	"encoding/binary"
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
	h, err := readHeader(path)
	if err != nil {
		return "", pathError(err)
	}
	if err := checkFormat(path, h); err != nil {
		return "", err
	}
	if err := refuseNonWAL(root, path, h); err != nil {
		return "", err
	}
	return path, nil
}

// checkFormat refuses a store file that is not a SQLite database in a file
// format that SQLite writes. It runs before the WAL check, because the next
// action of that check opens the store read-write: SQLite then deletes the
// -wal and the -journal beside an empty file, and the -journal beside a file
// that is not a database, and the store stays unreadable.
//
// store init publishes a store only once its schema is written, so an empty
// file is not a store. SQLite writes the whole 100-byte header, a page size
// that is a power of two from 512 to 65536, and whole pages. It writes header
// bytes 18 and 19 as 1 and 1 in rollback journal mode and 2 and 2 in WAL
// mode, and never other values.
func checkFormat(path string, h dbHeader) error {
	switch {
	case h.size == 0:
		return newError(CodeCorrupt, "%s is empty", path)
	case h.size < headerSize:
		return newError(CodeCorrupt, "%s is %d bytes, shorter than the %d-byte SQLite header", path, h.size, headerSize)
	case !h.isSQLite:
		return newError(CodeCorrupt, "%s is not a SQLite database: it does not begin with the SQLite header", path)
	case h.write != h.read || (h.write != 1 && h.write != 2):
		return newError(CodeCorrupt, "%s has file format version bytes %d and %d; SQLite writes 1 and 1 or 2 and 2", path, h.write, h.read)
	case h.pageSize == 0:
		return newError(CodeCorrupt, "%s has page size bytes %d and %d; SQLite writes a power of two from 512 to 32768, or 1 for 65536", path, h.pageSizeBytes[0], h.pageSizeBytes[1])
	case h.size%h.pageSize != 0:
		return newError(CodeCorrupt, "%s is %d bytes, not a whole number of its %d-byte pages", path, h.size, h.pageSize)
	}
	return nil
}

// sqliteMagic begins the header of every SQLite database file.
const sqliteMagic = "SQLite format 3\x00"

// refuseNonWAL refuses a store that is not in WAL mode. checkFormat has
// accepted its header h. The store runs in WAL mode and never writes a
// rollback journal, so a database header that says rollback journal mode, or
// a hot -journal beside the store, means that another program opened it in
// rollback journal mode.
//
// A hot journal holds the pages that undo an interrupted write. A read-only
// open cannot roll it back, and moving or deleting it would leave that write
// half done. A database header that says WAL mode cannot show that a journal
// is not hot, because switching a store into WAL mode writes those header
// bytes in a rollback journal transaction. So every refusal has one next
// action: one sqlite3 call that opens the store read-write and runs
// quick_check, then journal_mode=WAL. WAL mode can only be set after the
// rollback. SQLite rolls back a hot journal when a connection first uses the
// database, before that use, so the first statement rolls back the
// interrupted write and the switch to WAL mode then writes to the restored
// store. Setting WAL mode with the journal moved away would instead keep the
// half written store.
//
// The next action works only on a store that is whole once the journal is
// rolled back, so a store it would be given for is corrupt when it has fewer
// pages than its header counts. The one exception is a hot journal in
// rollback journal mode: SQLite commits page 1, which holds the page count,
// before the pages after it, so an interrupted commit can leave the count
// ahead of the file, and the rollback puts back page 1 and the size from
// before the write. A store in WAL mode with no hot journal gets no next
// action and is not checked: an interrupted checkpoint leaves the same state,
// and the WAL completes it.
func refuseNonWAL(root, path string, h dbHeader) error {
	journal := filepath.Base(path + "-journal")
	hot, err := hotJournal(path + "-journal")
	if err != nil {
		return pathError(err)
	}
	var e *Error
	switch {
	case h.write == 1 && hot:
		e = newError(CodeUnsafePath, "%s holds %s beside %s: another program took the store out of WAL mode and an interrupted write left it; a read-only open cannot roll it back", root, journal, filepath.Base(path))
	case h.write == 1:
		e = newError(CodeUnsafePath, "%s is in rollback journal mode (header bytes 18 and 19 are %d and %d): another program took the store out of WAL mode", path, h.write, h.read)
	case hot:
		e = newError(CodeUnsafePath, "%s holds %s beside %s: an interrupted write left it; a read-only open cannot roll it back", root, journal, filepath.Base(path))
	default:
		return nil
	}
	if !(h.write == 1 && hot) && h.pages != 0 && int64(h.pages) > h.size/h.pageSize {
		return newError(CodeCorrupt, "%s is %d bytes, shorter than the %d pages of %d bytes its header counts", path, h.size, h.pages, h.pageSize)
	}
	e.Next = fmt.Sprintf("Do not move or delete %s if it is there: SQLite needs it to undo an interrupted write. Run sqlite3 %s 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL': its read-write open rolls back any interrupted write, then the store goes back to WAL mode, and it prints ok and then wal. Then run the command again.", journal, shellQuote(path))
	return e
}

// hotJournal reports whether the journal at path is one that SQLite treats as
// hot and rolls back: it exists and its first byte is not zero. SQLite ignores
// an empty journal and one whose header is zeroed, and leaves both in place,
// so a reader ignores them too.
func hotJournal(path string) (bool, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer f.Close()
	var b [1]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		if errors.Is(err, io.EOF) {
			return false, nil
		}
		return false, err
	}
	return b[0] != 0, nil
}

// headerSize is the size of the SQLite database header.
const headerSize = 100

// dbHeader is what the layout checks read of a database file: its size and
// the fields of its header.
type dbHeader struct {
	size int64
	// isSQLite reports whether the file begins with the SQLite magic string.
	isSQLite bool
	// pageSizeBytes are header bytes 16 and 17, and pageSize the page size
	// they give, or 0 when they give none that SQLite writes.
	pageSizeBytes [2]byte
	pageSize      int64
	// write and read are bytes 18 and 19, the file format write and read
	// versions: 2 in WAL mode and 1 in rollback journal mode.
	write, read byte
	// pages is the page count in bytes 28 to 31, or 0 when SQLite would not
	// use it: when it is 0 or the change counter in bytes 24 to 27 differs
	// from the version-valid-for number in bytes 92 to 95.
	pages uint32
}

// readHeader reads the size and the header of the database at path, with one
// open. The header fields of a file shorter than the header are zero.
func readHeader(path string) (dbHeader, error) {
	f, err := os.Open(path)
	if err != nil {
		return dbHeader{}, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return dbHeader{}, err
	}
	h := dbHeader{size: fi.Size()}
	var b [headerSize]byte
	if _, err := io.ReadFull(f, b[:]); err != nil {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return h, nil
		}
		return dbHeader{}, err
	}
	h.isSQLite = string(b[:16]) == sqliteMagic
	h.pageSizeBytes = [2]byte{b[16], b[17]}
	switch n := int64(binary.BigEndian.Uint16(b[16:18])); {
	case n == 1:
		h.pageSize = 65536
	case n >= 512 && n <= 32768 && n&(n-1) == 0:
		h.pageSize = n
	}
	h.write, h.read = b[18], b[19]
	if bytes.Equal(b[24:28], b[92:96]) {
		h.pages = binary.BigEndian.Uint32(b[28:32])
	}
	return h, nil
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

// PrivateDir returns the directory name in root, created with mode 0700 when
// missing, after checking that root and the directory are owner-only and
// reached without a symbolic link. name is one path element.
func PrivateDir(root, name string) (string, error) {
	if err := checkRoot(root); err != nil {
		return "", err
	}
	if name == "" || name != filepath.Base(name) || name == "." || name == ".." {
		return "", newError(CodeUnsafePath, "%q is not one path element", name)
	}
	dir := filepath.Join(root, name)
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", pathError(err)
	}
	fi, err := os.Lstat(dir)
	if err == nil {
		err = safefs.Owned(dir, fi, true, ownerOnly)
	}
	if err != nil {
		return "", pathError(err)
	}
	return dir, nil
}
