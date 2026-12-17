// Package inboxfeed writes the Inbox feed file of the findings of the
// Herdarchy mail sweep.
//
// Inbox reads each .json file in its feed directory as a whole snapshot of
// one source and matches rows by key: a key in the snapshot opens or updates
// a row, and a key left out closes it. So each pass writes the whole file,
// with one stable key per message and cause.
package inboxfeed

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"

	"github.com/herdarchy-dev/herdarchy/internal/safefs"
)

const (
	// FileName is the feed file in the feed directory.
	FileName = "herdarchy-mail.json"
	// Source names this feed in the file.
	Source = "herdarchy-mail"
	// MaxRows is the most rows Inbox takes from one feed file.
	MaxRows = 40
	// MaxFindings is the most rows of findings in one feed file. One of
	// the MaxRows is kept for a row about the sweep, so that a pass that
	// adds one shows the same findings.
	MaxFindings = MaxRows - 1
)

// Limits that Inbox enforces on one feed file. It ignores the whole file
// when the file is too big or a key too long, and it cuts a longer title or
// detail. Write cuts them itself, so that no cut falls inside a character.
// Text lengths count UTF-16 code units, as JavaScript does.
const (
	maxKey    = 100
	maxTitle  = 120
	maxDetail = 600
	maxBytes  = 256 * 1024
)

// MoreKey is the key of the row that stands for the findings that the feed
// does not show.
const MoreKey = "mail/more"

// moreTitle is the title of the row with MoreKey, with the number of
// findings that it stands for.
const moreTitle = "%d more mail findings are not shown"

// SweepID stands in the place of a message ID in the key of a row about
// the sweep itself, mail/sweep/<kind>. No message has it.
const SweepID = "sweep"

// sweepPrefix starts the key of every row about the sweep itself.
const sweepPrefix = "mail/" + SweepID + "/"

// blocked is the state of every row: each finding waits on someone. Inbox
// closes rows that are idle or done.
const blocked = "blocked"

// Row is one open finding about a message.
type Row struct {
	MessageID string
	Cause     string
	Title     string
	Detail    string
}

// Key returns the row's key: mail/<message-id>/<cause>.
func (r Row) Key() string { return "mail/" + r.MessageID + "/" + r.Cause }

// Dir returns the directory Inbox reads feeds from,
// $HOME/.local/state/inbox/feeds. Inbox does not follow XDG_STATE_HOME.
func Dir(getenv func(string) string) (string, error) {
	home := getenv("HOME")
	if !filepath.IsAbs(home) {
		return "", errors.New("set HOME to an absolute path")
	}
	return filepath.Join(home, ".local", "state", "inbox", "feeds"), nil
}

type entry struct {
	Key    string `json:"key"`
	State  string `json:"state"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
	At     int64  `json:"at"`
}

type document struct {
	Version   int     `json:"version"`
	Source    string  `json:"source"`
	WrittenAt int64   `json:"writtenAt"`
	Entries   []entry `json:"entries"`
}

// Write replaces the feed file in dir with rows, as the snapshot of a pass
// at now. It creates dir with mode 0700 when it is missing and refuses a
// directory that is reached through a symbolic link, is not the user's own
// or is open to other users. The file gets mode 0600 and is replaced by a
// rename, so Inbox reads either the old snapshot or the new one.
//
// Every row is stamped with now: Inbox closes a row whose time is six hours
// old, so a finding that holds that long must not keep its first time.
// A row about the sweep, with SweepID for its message id, goes first; a
// feed has at most one. The rows of findings keep their order. hidden
// counts the findings that rows leave out and that the feed does not show.
// When there are more than MaxFindings rows of findings, or hidden is not
// 0, the rows from MaxFindings-1 on are folded into one row with key
// MoreKey that says how many are not shown, hidden included. Text over
// Inbox's limits is cut short.
//
// Every row is blocked: each finding waits on someone.
//
// It returns an error, and leaves the old file as it was, when a row has an
// empty title, a message id or cause that is empty or
// holds a slash, or a key that another row has, when a second row is
// about the sweep, or when hidden is below 0.
func Write(dir string, now time.Time, rows []Row, hidden int) error {
	at := now.UnixMilli()
	switch {
	case at < 0:
		return fmt.Errorf("the feed time %s is before 1970", now)
	case hidden < 0:
		return fmt.Errorf("the feed cannot hide %d findings", hidden)
	}
	doc := document{Version: 1, Source: Source, WrittenAt: at, Entries: []entry{}}
	keys := map[string]bool{}
	var found []entry
	for _, r := range rows {
		key := r.Key()
		switch {
		case r.MessageID == "" || r.Cause == "" || strings.Contains(r.MessageID, "/") || strings.Contains(r.Cause, "/"):
			return fmt.Errorf("feed row %q: the message id and the cause must be non-empty and hold no slash", key)
		case units(key) > maxKey:
			return fmt.Errorf("feed row %q: the key is over %d characters", key, maxKey)
		case keys[key]:
			return fmt.Errorf("feed row %q: the key is listed twice", key)
		case strings.TrimSpace(r.Title) == "":
			return fmt.Errorf("feed row %q: the title is empty", key)
		case r.MessageID == SweepID && len(doc.Entries) > 0:
			return fmt.Errorf("feed row %q: the feed has another row about the sweep", key)
		}
		keys[key] = true
		e := entry{Key: key, State: blocked, Title: clip(r.Title, maxTitle), Detail: clip(r.Detail, maxDetail), At: at}
		if r.MessageID == SweepID {
			doc.Entries = append(doc.Entries, e)
		} else {
			found = append(found, e)
		}
	}
	if n := len(found); n > MaxFindings || hidden > 0 {
		shown := min(n, MaxFindings-1)
		more := hidden + n - shown
		found = append(found[:shown], entry{
			Key:    MoreKey,
			State:  blocked,
			Title:  fmt.Sprintf(moreTitle, more),
			Detail: fmt.Sprintf("Inbox takes at most %d rows from one feed, one of them kept for a row about the sweep. The %d others appear here as the rows above close.", MaxRows, more),
			At:     at,
		})
	}
	doc.Entries = append(doc.Entries, found...)
	data, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if len(data) > maxBytes {
		return fmt.Errorf("the feed is %d bytes; Inbox reads at most %d", len(data), maxBytes)
	}
	if err := safefs.PrivateDir(dir); err != nil {
		return err
	}
	unlock, err := lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	return replace(dir, data)
}

// Read returns the rows of the feed file in dir, in their order, without the
// row that counts the rows not shown and without the rows about the sweep
// itself, and the number of findings that the row that counts them stands
// for. A missing file has no rows. A file reached through a symbolic link,
// or one that is not a feed that Write made, is an error.
func Read(dir string) ([]Row, int, error) {
	entries, err := load(dir)
	if err != nil {
		return nil, 0, err
	}
	var rows []Row
	hidden := 0
	for _, e := range entries {
		if e.Key == MoreKey {
			if _, err := fmt.Sscanf(e.Title, moreTitle, &hidden); err != nil || hidden < 1 {
				return nil, 0, fmt.Errorf("the feed %s counts the rows not shown in %q",
					filepath.Join(dir, FileName), e.Title)
			}
			continue
		}
		if strings.HasPrefix(e.Key, sweepPrefix) {
			continue
		}
		parts := strings.Split(e.Key, "/")
		rows = append(rows, Row{MessageID: parts[1], Cause: parts[2], Title: e.Title, Detail: e.Detail})
	}
	return rows, hidden, nil
}

// Prepend rewrites the feed in dir as the snapshot of a pass at now that
// found nothing new: row, which is about the sweep, first, then the rows of
// findings that the feed shows, the row that counts the rest included. It
// drops an earlier row about the sweep. Write keeps a place for that row,
// so no finding is folded. A feed that cannot be read gets row alone. Every
// row is stamped with now.
//
// seen is the feed as Current returned it when the pass began. When the
// feed is no longer that, another pass wrote it since, and Prepend leaves
// it as it is. Write and Prepend hold a lock on dir while they replace the
// feed, so no pass writes the feed between this check and the rename.
func Prepend(dir string, now time.Time, row Row, seen []byte) error {
	at := now.UnixMilli()
	key := row.Key()
	switch {
	case at < 0:
		return fmt.Errorf("the feed time %s is before 1970", now)
	case row.MessageID != SweepID || row.Cause == "" || strings.Contains(row.Cause, "/"):
		return fmt.Errorf("feed row %q: Prepend takes a row about the sweep with a cause that holds no slash", key)
	case units(key) > maxKey:
		return fmt.Errorf("feed row %q: the key is over %d characters", key, maxKey)
	case strings.TrimSpace(row.Title) == "":
		return fmt.Errorf("feed row %q: the title is empty", key)
	}
	if err := safefs.PrivateDir(dir); err != nil {
		return err
	}
	unlock, err := lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	data, _ := raw(dir)
	if !bytes.Equal(data, seen) {
		return nil
	}
	entries := []entry{{Key: key, State: blocked, Title: clip(row.Title, maxTitle), Detail: clip(row.Detail, maxDetail), At: at}}
	old, _ := parse(filepath.Join(dir, FileName), data)
	for _, e := range old {
		if !strings.HasPrefix(e.Key, sweepPrefix) {
			e.At = at
			entries = append(entries, e)
		}
	}
	data, err = json.Marshal(document{Version: 1, Source: Source, WrittenAt: at, Entries: entries})
	if err != nil {
		return err
	}
	if len(data) > maxBytes {
		return fmt.Errorf("the feed is %d bytes; Inbox reads at most %d", len(data), maxBytes)
	}
	return replace(dir, data)
}

// Current returns the feed file in dir as it is now, for Prepend; nil when
// it is missing or cannot be read.
func Current(dir string) []byte {
	data, _ := raw(dir)
	return data
}

// lock takes an exclusive lock on dir and returns the function that
// releases it. A pass that failed on the store holds no store lock, so this
// lock is what keeps it from writing the feed while a pass that holds the
// store lock replaces it. The lock is on the directory, so it needs no file
// of its own, and it ends with the process.
func lock(dir string) (func(), error) {
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(d.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		d.Close()
		return nil, fmt.Errorf("lock the feed directory %s: %w", dir, err)
	}
	return func() { d.Close() }, nil
}

// load returns the entries of the feed file in dir. A missing file has
// none. A file reached through a symbolic link, or one that is not a feed
// that Write made, is an error.
func load(dir string) ([]entry, error) {
	data, err := raw(dir)
	if err != nil {
		return nil, err
	}
	return parse(filepath.Join(dir, FileName), data)
}

// raw returns the bytes of the feed file in dir: nil for a missing file,
// and an error for one reached through a symbolic link.
func raw(dir string) ([]byte, error) {
	path := filepath.Join(dir, FileName)
	if err := safefs.NoSymlinks(path); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// parse returns the entries of the feed at path with the bytes data. No
// bytes have no entries. Bytes that are not a feed that Write made are an
// error.
func parse(path string, data []byte) ([]entry, error) {
	if data == nil {
		return nil, nil
	}
	var doc document
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("the feed %s: %w", path, err)
	}
	if doc.Version != 1 || doc.Source != Source {
		return nil, fmt.Errorf("the feed %s is version %d of %q, not version 1 of %q", path, doc.Version, doc.Source, Source)
	}
	found := 0
	for _, e := range doc.Entries {
		if strings.HasPrefix(e.Key, sweepPrefix) {
			continue
		}
		if parts := strings.Split(e.Key, "/"); e.Key != MoreKey &&
			(len(parts) != 3 || parts[0] != "mail" || parts[1] == "" || parts[2] == "") {
			return nil, fmt.Errorf("the feed %s has the key %q, not mail/<message-id>/<cause>", path, e.Key)
		}
		found++
	}
	if found > MaxFindings {
		return nil, fmt.Errorf("the feed %s has %d rows of findings, over %d", path, found, MaxFindings)
	}
	return doc.Entries, nil
}

// replace writes data to a new mode 0600 file in dir and renames it to
// FileName.
func replace(dir string, data []byte) (err error) {
	tmp, err := os.CreateTemp(dir, "."+FileName+".*.tmp")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	if err = tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err = tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, FileName))
}

// units returns the length of s in UTF-16 code units.
func units(s string) int {
	n := 0
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// clip cuts s to at most limit UTF-16 code units, ending it with "…" when it
// cuts, and never inside a character.
func clip(s string, limit int) string {
	if units(s) <= limit {
		return s
	}
	n := 0
	for i, r := range s {
		w := utf16.RuneLen(r)
		if n+w > limit-1 {
			return s[:i] + "…"
		}
		n += w
	}
	return s
}
