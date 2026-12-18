// Package inboxfeed writes the Inbox feed file of the findings of the
// Herdarchy mail sweep.
//
// Inbox reads each .json file in its feed directory as a whole snapshot of
// one source and matches rows by key: a key in the snapshot opens or updates
// a row, and a key left out closes it. So each pass writes the whole file,
// with one stable key per message and cause, and lets Inbox apply its own
// row cap, text clipping, liveness and rejection checks.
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
	"unicode"
	"unicode/utf16"

	"github.com/herdarchy-dev/herdarchy/internal/safefs"
)

const (
	// FileName is the feed file in the feed directory.
	FileName = "herdarchy-mail.json"
	// Source names this feed in the file.
	Source = "herdarchy-mail"
	// DisplayName is the human-readable name Inbox shows for this feed.
	DisplayName = "Herdarchy mail"
	// TargetAsks tells Inbox to show open entries as tasks in Asks.
	TargetAsks = "asks"
	// SweepID stands in the place of a message ID in the key of a row about
	// the sweep itself, mail/sweep/<kind>. No message has it.
	SweepID = "sweep"
)

const (
	sweepPrefix = "mail/" + SweepID + "/"
	openState   = "working"
)

// Options configures feed-level metadata declared to Inbox.
type Options struct {
	// Source overrides the feed's "source" field when non-empty.
	Source string
	// DisplayName overrides the feed's "displayName" field when non-empty.
	DisplayName string
	// StaleAfter, when positive, writes staleAfterMs into the feed so Inbox
	// reports the writer stopped if the feed stops updating.
	StaleAfter time.Duration
}

// EffectiveSource returns opts.Source when set, or the default Source.
func (opts Options) EffectiveSource() string {
	if opts.Source != "" {
		return opts.Source
	}
	return Source
}

// EffectiveDisplayName returns opts.DisplayName when set, or the default DisplayName.
func (opts Options) EffectiveDisplayName() string {
	if opts.DisplayName != "" {
		return opts.DisplayName
	}
	return DisplayName
}

// Row is one open finding about a message (or about the sweep itself).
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
	Version      int     `json:"version"`
	Source       string  `json:"source"`
	DisplayName  string  `json:"displayName,omitempty"`
	Target       string  `json:"target,omitempty"`
	NoExpiry     bool    `json:"noExpiry,omitempty"`
	StaleAfterMs int64   `json:"staleAfterMs,omitempty"`
	WrittenAt    int64   `json:"writtenAt"`
	Entries      []entry `json:"entries"`
}

func checkFeedTime(now time.Time) (int64, error) {
	at := now.UnixMilli()
	if at < 0 {
		return 0, fmt.Errorf("the feed time %s is before 1970", now)
	}
	return at, nil
}

// ValidateOptions checks that opts holds valid feed metadata.
func ValidateOptions(opts Options) error {
	_, err := checkOptions(opts)
	return err
}

func checkOptions(opts Options) (int64, error) {
	if opts.Source != "" {
		if strings.ContainsAny(opts.Source, "/\\") {
			return 0, fmt.Errorf("feed source %q must not contain path separators", opts.Source)
		}
		for _, r := range opts.Source {
			if unicode.IsSpace(r) || unicode.IsControl(r) {
				return 0, fmt.Errorf("feed source %q must not contain whitespace or control characters", opts.Source)
			}
		}
	}
	if opts.DisplayName != "" {
		if strings.TrimSpace(opts.DisplayName) == "" {
			return 0, errors.New("feed display name must not be blank")
		}
		for _, r := range opts.DisplayName {
			if unicode.IsControl(r) {
				return 0, fmt.Errorf("feed display name %q must not contain control characters", opts.DisplayName)
			}
		}
		if len(utf16.Encode([]rune(opts.DisplayName))) > 80 {
			return 0, errors.New("feed display name must be at most 80 UTF-16 code units")
		}
	}
	if opts.StaleAfter < 0 {
		return 0, fmt.Errorf("stale-after duration %s must not be negative", opts.StaleAfter)
	}
	if opts.StaleAfter == 0 {
		return 0, nil
	}
	ms := opts.StaleAfter.Milliseconds()
	if ms <= 0 {
		ms = 1
	}
	return ms, nil
}

func validateRow(r Row) (string, error) {
	key := r.Key()
	switch {
	case r.MessageID == "" || r.Cause == "" ||
		strings.Contains(r.MessageID, "/") || strings.Contains(r.Cause, "/"):
		return "", fmt.Errorf(
			"feed row %q: the message id and the cause must be non-empty and hold no slash", key)
	case strings.TrimSpace(r.Title) == "":
		return "", fmt.Errorf("feed row %q: the title is empty", key)
	}
	return key, nil
}

func rowEntry(r Row, key string, at int64) entry {
	return entry{
		Key:    key,
		State:  openState,
		Title:  r.Title,
		Detail: r.Detail,
		At:     at,
	}
}

func marshalDoc(at, staleAfterMs int64, opts Options, entries []entry) ([]byte, error) {
	return json.Marshal(document{
		Version:      1,
		Source:       opts.EffectiveSource(),
		DisplayName:  opts.EffectiveDisplayName(),
		Target:       TargetAsks,
		NoExpiry:     true,
		StaleAfterMs: staleAfterMs,
		WrittenAt:    at,
		Entries:      entries,
	})
}

// Marshal validates opts and rows and serializes them into a version-1 Inbox
// feed JSON document without writing to disk.
func Marshal(now time.Time, opts Options, rows []Row) ([]byte, error) {
	at, err := checkFeedTime(now)
	if err != nil {
		return nil, err
	}
	staleMs, err := checkOptions(opts)
	if err != nil {
		return nil, err
	}
	entries := []entry{}
	keys := map[string]bool{}
	var found []entry
	for _, r := range rows {
		key, err := validateRow(r)
		if err != nil {
			return nil, err
		}
		switch {
		case keys[key]:
			return nil, fmt.Errorf("feed row %q: the key is listed twice", key)
		case r.MessageID == SweepID && len(entries) > 0:
			return nil, fmt.Errorf("feed row %q: the feed has another row about the sweep", key)
		}
		keys[key] = true
		e := rowEntry(r, key, at)
		if r.MessageID == SweepID {
			entries = append(entries, e)
		} else {
			found = append(found, e)
		}
	}
	entries = append(entries, found...)
	return marshalDoc(at, staleMs, opts, entries)
}

// Write replaces the feed file in dir with rows, as the snapshot of a pass
// at now. It creates dir with mode 0700 when missing and refuses a symlink,
// non-owner, or group/world-accessible directory. The file gets mode 0600
// and is replaced by rename. A row about the sweep (MessageID == SweepID)
// goes first; at most one sweep row is allowed. All finding rows keep their
// order without truncation.
func Write(dir string, now time.Time, opts Options, rows []Row) error {
	data, err := Marshal(now, opts, rows)
	if err != nil {
		return err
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

// Read returns the finding rows of the feed file in dir for the default Source,
// in their order, without rows about the sweep itself.
func Read(dir string) ([]Row, error) {
	return ReadSource(dir, Source)
}

// ReadSource returns the finding rows of the feed file in dir expecting source
// (or the default Source when source is empty). A missing file has no rows.
// A file reached through a symbolic link, or one that is not a feed that Write
// made for source, is an error.
func ReadSource(dir, source string) ([]Row, error) {
	if source == "" {
		source = Source
	}
	doc, err := load(dir, source)
	if err != nil || doc == nil {
		return nil, err
	}
	var rows []Row
	for _, e := range doc.Entries {
		if strings.HasPrefix(e.Key, sweepPrefix) {
			continue
		}
		parts := strings.Split(e.Key, "/")
		rows = append(rows, Row{MessageID: parts[1], Cause: parts[2], Title: e.Title, Detail: e.Detail})
	}
	return rows, nil
}

// Prepend rewrites the feed in dir as the snapshot of a pass at now that
// found nothing new: row (about the sweep) first, followed by the existing
// finding rows (dropping any earlier sweep row). A feed that cannot be read
// gets row alone. When the feed on disk no longer matches seen, another pass
// wrote it since and Prepend leaves it unchanged.
func Prepend(dir string, now time.Time, opts Options, row Row, seen []byte) error {
	at, err := checkFeedTime(now)
	if err != nil {
		return err
	}
	staleMs, err := checkOptions(opts)
	if err != nil {
		return err
	}
	if row.MessageID != SweepID || row.Cause == "" || strings.Contains(row.Cause, "/") {
		return fmt.Errorf(
			"feed row %q: Prepend takes a row about the sweep with a cause that holds no slash",
			row.Key())
	}
	key, err := validateRow(row)
	if err != nil {
		return err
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
	entries := []entry{rowEntry(row, key, at)}
	if old, err := parse(filepath.Join(dir, FileName), data, opts.EffectiveSource()); err == nil && old != nil {
		if staleMs == 0 {
			staleMs = old.StaleAfterMs
		}
		for _, e := range old.Entries {
			if !strings.HasPrefix(e.Key, sweepPrefix) {
				entries = append(entries, e)
			}
		}
	}
	data, err = marshalDoc(at, staleMs, opts, entries)
	if err != nil {
		return err
	}
	return replace(dir, data)
}

// Current returns the feed file in dir as it is now, for Prepend; nil when
// it is missing or cannot be read.
func Current(dir string) []byte {
	data, _ := raw(dir)
	return data
}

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

func load(dir, source string) (*document, error) {
	data, err := raw(dir)
	if err != nil {
		return nil, err
	}
	return parse(filepath.Join(dir, FileName), data, source)
}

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

func parse(path string, data []byte, source string) (*document, error) {
	if data == nil {
		return nil, nil
	}
	var doc document
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("the feed %s: %w", path, err)
	}
	if doc.Version != 1 || doc.Source != source {
		return nil, fmt.Errorf("the feed %s is version %d of %q, not version 1 of %q",
			path, doc.Version, doc.Source, source)
	}
	for _, e := range doc.Entries {
		if strings.HasPrefix(e.Key, sweepPrefix) {
			continue
		}
		parts := strings.Split(e.Key, "/")
		if len(parts) != 3 || parts[0] != "mail" || parts[1] == "" || parts[2] == "" {
			return nil, fmt.Errorf("the feed %s has the key %q, not mail/<message-id>/<cause>", path, e.Key)
		}
	}
	return &doc, nil
}

func replace(dir string, data []byte) error {
	return safefs.WritePrivateFile(filepath.Join(dir, FileName), "."+FileName+".*.tmp", data)
}

// WriteSnapshot validates a pre-serialized version-1 Inbox feed JSON snapshot
// for source and writes it atomically to <dir>/<source>.json with mode 0600.
func WriteSnapshot(dir, source string, data []byte) error {
	if source == "" || source == "." || source == ".." || strings.Contains(source, "..") {
		return fmt.Errorf("invalid feed source %q", source)
	}
	if _, err := checkOptions(Options{Source: source}); err != nil {
		return err
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return errors.New("feed snapshot is empty")
	}
	fileName := source + ".json"
	path := filepath.Join(dir, fileName)
	doc, err := parse(path, trimmed, source)
	if err != nil {
		return err
	}
	if doc == nil || doc.Entries == nil {
		return fmt.Errorf("the feed %s has no entries array", path)
	}
	if err := safefs.PrivateDir(dir); err != nil {
		return err
	}
	unlock, err := lock(dir)
	if err != nil {
		return err
	}
	defer unlock()
	payload := append(bytes.Clone(trimmed), '\n')
	return safefs.WritePrivateFile(path, "."+fileName+".*.tmp", payload)
}
