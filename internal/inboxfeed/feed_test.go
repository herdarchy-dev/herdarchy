package inboxfeed

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

var clock = time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

// feedDir returns a feed directory, not yet created, under a test directory
// whose path has no symbolic link.
func feedDir(t *testing.T) string {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(base, "inbox", "feeds")
}

func row(id, cause, title string) Row {
	return Row{MessageID: id, Cause: cause, Title: title, Detail: "detail of " + title}
}

type feedFile struct {
	Version   int     `json:"version"`
	Source    string  `json:"source"`
	WrittenAt int64   `json:"writtenAt"`
	Entries   []entry `json:"entries"`
}

// read reads the feed in dir and fails unless Inbox would take it: the
// checks of parseFeed in the Inbox plugin's hooks/feed.ts.
func read(t *testing.T, dir string) feedFile {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("feed is not a JSON object: %v", err)
	}
	if entries := string(raw["entries"]); !strings.HasPrefix(entries, "[") {
		t.Fatalf("entries = %s, want an array", entries)
	}
	var f feedFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if len(data) > maxBytes || f.Version != 1 || f.Source == "" || f.WrittenAt < 0 || len(f.Entries) > MaxRows {
		t.Fatalf("Inbox would ignore the feed: %d bytes, version %d, source %q, writtenAt %d, %d entries",
			len(data), f.Version, f.Source, f.WrittenAt, len(f.Entries))
	}
	keys := map[string]bool{}
	for _, e := range f.Entries {
		if e.Key == "" || units(e.Key) > maxKey || keys[e.Key] || !slices.Contains([]string{"queued", "working", "idle", "blocked", "done"}, e.State) ||
			e.Title == "" || e.At < 0 {
			t.Fatalf("Inbox would ignore the feed for entry %+v", e)
		}
		keys[e.Key] = true
	}
	return f
}

func keysOf(f feedFile) []string {
	var out []string
	for _, e := range f.Entries {
		out = append(out, e.Key)
	}
	return out
}

func TestWriteReplacesTheWholeFeed(t *testing.T) {
	dir := feedDir(t)
	if err := Write(dir, clock, []Row{row("m1", "gone", "w1 is gone"), row("m2", "silent", "w2 is silent")}, 0); err != nil {
		t.Fatalf("Write: %v", err)
	}
	f := read(t, dir)
	want := []entry{
		{Key: "mail/m1/gone", State: "blocked", Title: "w1 is gone", Detail: "detail of w1 is gone", At: clock.UnixMilli()},
		{Key: "mail/m2/silent", State: "blocked", Title: "w2 is silent", Detail: "detail of w2 is silent", At: clock.UnixMilli()},
	}
	if f.Source != Source || f.WrittenAt != clock.UnixMilli() || !slices.Equal(f.Entries, want) {
		t.Fatalf("feed = %+v, want source %q, writtenAt %d and entries %+v", f, Source, clock.UnixMilli(), want)
	}

	// The next pass leaves m1 out, so Inbox closes its row.
	later := clock.Add(2 * time.Minute)
	if err := Write(dir, later, []Row{row("m2", "silent", "w2 is silent")}, 0); err != nil {
		t.Fatal(err)
	}
	if got := keysOf(read(t, dir)); !slices.Equal(got, []string{"mail/m2/silent"}) {
		t.Fatalf("keys = %v, want only mail/m2/silent", got)
	}

	// No rows is an empty array, not null, and closes every row.
	if err := Write(dir, later, nil, 0); err != nil {
		t.Fatal(err)
	}
	if f := read(t, dir); len(f.Entries) != 0 {
		t.Fatalf("entries = %+v, want none", f.Entries)
	}

	for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, FileName): 0o600} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
			t.Fatalf("%s: mode %v, %v; want %04o", path, fi.Mode().Perm(), err, want)
		}
	}
	if items, err := os.ReadDir(dir); err != nil || len(items) != 1 {
		t.Fatalf("feed directory holds %v, %v; want only %s", items, err, FileName)
	}
}

// Inbox closes a feed row whose time is six hours old, so a finding that
// holds longer must carry the time of the pass, not its first time.
func TestWriteStampsEveryRowWithThePass(t *testing.T) {
	dir := feedDir(t)
	rows := []Row{row("m1", "gone", "w1 is gone")}
	for _, now := range []time.Time{clock, clock.Add(7 * time.Hour)} {
		if err := Write(dir, now, rows, 0); err != nil {
			t.Fatal(err)
		}
		f := read(t, dir)
		if f.WrittenAt != now.UnixMilli() || f.Entries[0].At != now.UnixMilli() {
			t.Fatalf("at %s: writtenAt %d, row at %d; want both %d", now, f.WrittenAt, f.Entries[0].At, now.UnixMilli())
		}
	}
}

func TestWriteFoldsRowsOverTheLimit(t *testing.T) {
	for _, n := range []int{MaxFindings, MaxFindings + 1, MaxFindings + 5} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := feedDir(t)
			var rows []Row
			for i := range n {
				rows = append(rows, row(fmt.Sprintf("m%02d", i), "silent", fmt.Sprintf("w%02d is silent", i)))
			}
			if err := Write(dir, clock, rows, 0); err != nil {
				t.Fatal(err)
			}
			f := read(t, dir)
			if len(f.Entries) != min(n, MaxFindings) {
				t.Fatalf("%d entries, want %d", len(f.Entries), min(n, MaxFindings))
			}
			if n == MaxFindings {
				if last := f.Entries[MaxFindings-1].Key; last != rows[MaxFindings-1].Key() {
					t.Fatalf("last key = %q, want %q", last, rows[MaxFindings-1].Key())
				}
				return
			}
			for i, e := range f.Entries[:MaxFindings-1] {
				if e.Key != rows[i].Key() {
					t.Fatalf("entry %d = %q, want %q: rows keep their order", i, e.Key, rows[i].Key())
				}
			}
			more := f.Entries[MaxFindings-1]
			wantTitle := fmt.Sprintf("%d more mail findings are not shown", n-MaxFindings+1)
			if more.Key != MoreKey || more.State != "blocked" || more.Title != wantTitle {
				t.Fatalf("last entry = %+v, want key %q and title %q", more, MoreKey, wantTitle)
			}
		})
	}
}

// A row about the sweep goes first and takes the place of no finding: the
// feed shows the same rows of findings with it as without it, within the
// rows Inbox takes.
func TestWriteKeepsARowForTheSweep(t *testing.T) {
	sweep := Row{MessageID: SweepID, Cause: "herdr_unavailable", Title: "The mail sweep cannot read herdr"}
	for _, n := range []int{MaxFindings - 1, MaxFindings, MaxFindings + 1, MaxRows + 5} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			var rows []Row
			for i := range n {
				rows = append(rows, row(fmt.Sprintf("m%02d", i), "gone", fmt.Sprintf("w%02d is gone", i)))
			}
			without, with := feedDir(t), feedDir(t)
			if err := Write(without, clock, rows, 0); err != nil {
				t.Fatal(err)
			}
			if err := Write(with, clock, append(rows[:n:n], sweep), 0); err != nil {
				t.Fatal(err)
			}
			plain, swept := read(t, without).Entries, read(t, with).Entries
			if len(swept) > MaxRows || swept[0].Key != sweep.Key() {
				t.Fatalf("%d entries starting with %q, want at most %d, the row about the sweep first", len(swept), swept[0].Key, MaxRows)
			}
			if !slices.Equal(swept[1:], plain) {
				t.Fatalf("with a row about the sweep the feed shows %d other rows, want the %d it shows without", len(swept)-1, len(plain))
			}
		})
	}
	second := Row{MessageID: SweepID, Cause: "failed", Title: "The mail sweep fails"}
	if err := Write(feedDir(t), clock, []Row{sweep, row("m1", "gone", "w1 is gone"), second}, 0); err == nil {
		t.Fatal("Write took a second row about the sweep")
	}
}

// Prepend puts a row about the sweep first and keeps the rows of findings
// that the feed shows, the row that counts the rest included: the feed is
// the one that Write makes of the row and the same findings.
func TestPrependKeepsTheRowsShownAndTheirCount(t *testing.T) {
	sweep := func(kind string) Row { return row(SweepID, kind, "the sweep "+kind) }
	for _, n := range []int{0, 10, MaxFindings - 1, MaxFindings, MaxFindings + 1, MaxRows + 5} {
		for _, first := range [][]Row{nil, {sweep("herdr_unavailable")}} {
			t.Run(fmt.Sprintf("%d findings, %d rows about the sweep", n, len(first)), func(t *testing.T) {
				var rows []Row
				for i := range n {
					rows = append(rows, row(fmt.Sprintf("m%02d", i), "gone", fmt.Sprintf("w%02d is gone", i)))
				}
				dir, want := feedDir(t), feedDir(t)
				if err := Write(dir, clock, append(slices.Clone(first), rows...), 0); err != nil {
					t.Fatal(err)
				}
				later := clock.Add(time.Minute)
				for _, kind := range []string{"failed", "failed", "other"} {
					if err := Prepend(dir, later, sweep(kind), Current(dir)); err != nil {
						t.Fatal(err)
					}
					if err := Write(want, later, append([]Row{sweep(kind)}, rows...), 0); err != nil {
						t.Fatal(err)
					}
					if got, w := read(t, dir), read(t, want); !reflect.DeepEqual(got, w) {
						t.Fatalf("after Prepend of %s:\n%+v\nwant what Write makes of the same rows:\n%+v", kind, got, w)
					}
				}
			})
		}
	}
}

// A feed that is missing, or that Write did not make, gets the row alone.
func TestPrependOnAFeedItCannotRead(t *testing.T) {
	var full strings.Builder
	full.WriteString(`{"version":1,"source":"herdarchy-mail","writtenAt":0,"entries":[`)
	for i := range MaxFindings + 1 {
		if i > 0 {
			full.WriteString(",")
		}
		fmt.Fprintf(&full, `{"key":"mail/m%02d/gone","state":"blocked","title":"x","detail":"","at":0}`, i)
	}
	full.WriteString("]}")
	for name, content := range map[string]string{
		"missing":           "",
		"not JSON":          "{",
		"another feed":      `{"version":1,"source":"other","writtenAt":0,"entries":[]}`,
		"a foreign key":     `{"version":1,"source":"herdarchy-mail","writtenAt":0,"entries":[{"key":"other","state":"blocked","title":"x","detail":"","at":0}]}`,
		"too many findings": full.String(),
	} {
		t.Run(name, func(t *testing.T) {
			dir := feedDir(t)
			if content != "" {
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, FileName), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r := row(SweepID, "failed", "the sweep fails")
			if err := Prepend(dir, clock, r, Current(dir)); err != nil {
				t.Fatal(err)
			}
			if keys := keysOf(read(t, dir)); !slices.Equal(keys, []string{r.Key()}) {
				t.Fatalf("keys %q, want the row alone", keys)
			}
		})
	}
}

// Prepend leaves a feed that another pass wrote after the pass that
// prepends saw it.
func TestPrependLeavesAFeedWrittenSinceItWasSeen(t *testing.T) {
	failed := row(SweepID, "failed", "the sweep fails")
	t.Run("written", func(t *testing.T) {
		dir := feedDir(t)
		if err := Write(dir, clock, []Row{row("m1", "gone", "w1 is gone")}, 0); err != nil {
			t.Fatal(err)
		}
		seen := Current(dir)
		if err := Write(dir, clock.Add(time.Minute), []Row{row("m2", "gone", "w2 is gone")}, 0); err != nil {
			t.Fatal(err)
		}
		newer := Current(dir)
		if err := Prepend(dir, clock.Add(2*time.Minute), failed, seen); err != nil {
			t.Fatal(err)
		}
		if got := Current(dir); string(got) != string(newer) {
			t.Fatalf("feed %s, want the newer feed %s", got, newer)
		}
	})
	t.Run("created", func(t *testing.T) {
		dir := feedDir(t)
		seen := Current(dir)
		if err := Write(dir, clock, []Row{row("m1", "gone", "w1 is gone")}, 0); err != nil {
			t.Fatal(err)
		}
		if err := Prepend(dir, clock.Add(time.Minute), failed, seen); err != nil {
			t.Fatal(err)
		}
		if keys := keysOf(read(t, dir)); !slices.Equal(keys, []string{"mail/m1/gone"}) {
			t.Fatalf("keys %q, want the feed created since", keys)
		}
	})
}

// Write and Prepend replace the feed only while they hold the lock on its
// directory, which a pass that holds it keeps until it is done.
func TestWriteAndPrependWaitForTheLock(t *testing.T) {
	for name, put := range map[string]func(dir string) error{
		"Write": func(dir string) error {
			return Write(dir, clock.Add(time.Minute), []Row{row("m2", "gone", "w2 is gone")}, 0)
		},
		"Prepend": func(dir string) error {
			return Prepend(dir, clock.Add(time.Minute), row(SweepID, "failed", "the sweep fails"), Current(dir))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := feedDir(t)
			if err := Write(dir, clock, []Row{row("m1", "gone", "w1 is gone")}, 0); err != nil {
				t.Fatal(err)
			}
			unlock, err := lock(dir)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- put(dir) }()
			select {
			case err := <-done:
				unlock()
				t.Fatalf("%s replaced the feed while the lock was held: %v", name, err)
			case <-time.After(200 * time.Millisecond):
			}
			if f := read(t, dir); f.WrittenAt != clock.UnixMilli() {
				t.Fatalf("feed written at %d while the lock was held", f.WrittenAt)
			}
			unlock()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if f := read(t, dir); f.WrittenAt != clock.Add(time.Minute).UnixMilli() {
				t.Fatalf("feed written at %d after the lock was released", f.WrittenAt)
			}
		})
	}
}

// Prepend takes only a row about the sweep, and leaves the feed as it was
// when it refuses one.
func TestPrependRefusesARowNotAboutTheSweep(t *testing.T) {
	dir := feedDir(t)
	if err := Write(dir, clock, []Row{row("m1", "gone", "w1 is gone")}, 0); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Row{row("m2", "gone", "w2 is gone"), row(SweepID, "a/b", "slash"), row(SweepID, "failed", " ")} {
		if err := Prepend(dir, clock.Add(time.Minute), r, Current(dir)); err == nil {
			t.Fatalf("Prepend(%+v) wrote the feed", r)
		}
	}
	if f := read(t, dir); f.WrittenAt != clock.UnixMilli() || !slices.Equal(keysOf(f), []string{"mail/m1/gone"}) {
		t.Fatalf("feed %+v, want it as Write left it", f)
	}
}

func TestWriteCutsLongText(t *testing.T) {
	dir := feedDir(t)
	// Each 😀 is two UTF-16 code units, so a cut can fall inside one.
	long := strings.Repeat("😀", 400)
	if err := Write(dir, clock, []Row{{MessageID: "m1", Cause: "silent", Title: "a" + long, Detail: long}}, 0); err != nil {
		t.Fatal(err)
	}
	e := read(t, dir).Entries[0]
	for name, c := range map[string]struct {
		got   string
		limit int
	}{"title": {e.Title, maxTitle}, "detail": {e.Detail, maxDetail}} {
		if units(c.got) > c.limit || !utf8.ValidString(c.got) || !strings.HasSuffix(c.got, "😀…") {
			t.Fatalf("%s has %d UTF-16 units (limit %d), valid %v: %q", name, units(c.got), c.limit, utf8.ValidString(c.got), c.got)
		}
	}
}

func TestWriteRefusesBadRowsAndKeepsTheFeed(t *testing.T) {
	dir := feedDir(t)
	if err := Write(dir, clock, []Row{row("m1", "gone", "w1 is gone")}, 0); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]Row{
		"empty title":     {{MessageID: "m1", Cause: "gone", Title: " "}},
		"empty id":        {{Cause: "gone", Title: "t"}},
		"empty cause":     {{MessageID: "m1", Title: "t"}},
		"slash in id":     {{MessageID: "m1/x", Cause: "gone", Title: "t"}},
		"slash in cause":  {{MessageID: "m1", Cause: "gone/x", Title: "t"}},
		"long key":        {{MessageID: strings.Repeat("m", 100), Cause: "gone", Title: "t"}},
		"key twice":       {row("m1", "gone", "a"), row("m1", "gone", "b")},
		"bad row, second": {row("m2", "gone", "a"), {MessageID: "m3", Cause: "gone"}},
	}
	for name, rows := range cases {
		t.Run(name, func(t *testing.T) {
			if err := Write(dir, clock.Add(time.Minute), rows, 0); err == nil {
				t.Fatal("Write succeeded")
			}
			after, err := os.ReadFile(filepath.Join(dir, FileName))
			if err != nil || string(after) != string(before) {
				t.Fatalf("the feed changed: %v\nbefore %s\nafter  %s", err, before, after)
			}
		})
	}
}

func TestWriteRefusesAnUnsafeDirectory(t *testing.T) {
	t.Run("open to others", func(t *testing.T) {
		dir := feedDir(t)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := Write(dir, clock, nil, 0); err == nil {
			t.Fatal("Write succeeded in a mode 0755 directory")
		}
		if _, err := os.Stat(filepath.Join(dir, FileName)); !os.IsNotExist(err) {
			t.Fatalf("feed file: %v, want none", err)
		}
	})
	t.Run("through a symbolic link", func(t *testing.T) {
		base := feedDir(t)
		target := filepath.Join(filepath.Dir(base), "target")
		if err := os.MkdirAll(target, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, base); err != nil {
			t.Fatal(err)
		}
		if err := Write(base, clock, nil, 0); err == nil {
			t.Fatal("Write succeeded through a symbolic link")
		}
		if _, err := os.Stat(filepath.Join(target, FileName)); !os.IsNotExist(err) {
			t.Fatalf("feed file: %v, want none", err)
		}
	})
}

func TestReadReturnsTheRowsWritten(t *testing.T) {
	dir := feedDir(t)
	if rows, hidden, err := Read(dir); err != nil || rows != nil || hidden != 0 {
		t.Fatalf("Read of no feed = %v, %d, %v; want no rows", rows, hidden, err)
	}
	want := []Row{row("m1", "gone", "w1 is gone"), row("m2", "silent", "w2 is idle")}
	if err := Write(dir, clock, want, 0); err != nil {
		t.Fatal(err)
	}
	if rows, hidden, err := Read(dir); err != nil || !slices.Equal(rows, want) || hidden != 0 {
		t.Fatalf("Read = %v, %d, %v; want %v and none hidden", rows, hidden, err, want)
	}
	// The row that counts the rows not shown is not a row of a message:
	// Read returns how many it stands for.
	var many []Row
	for i := range MaxRows + 2 {
		many = append(many, row(fmt.Sprintf("m%d", i), "silent", "title"))
	}
	if err := Write(dir, clock, many, 0); err != nil {
		t.Fatal(err)
	}
	if rows, hidden, err := Read(dir); err != nil || !slices.Equal(rows, many[:MaxFindings-1]) || hidden != 4 {
		t.Fatalf("Read of a folded feed = %d rows, %d hidden, %v; want the %d shown and 4 hidden", len(rows), hidden, err, MaxFindings-1)
	}
	// Findings that a pass could not show again stay counted.
	if err := Write(dir, clock, want, 3); err != nil {
		t.Fatal(err)
	}
	if rows, hidden, err := Read(dir); err != nil || !slices.Equal(rows, want) || hidden != 3 {
		t.Fatalf("Read of a feed that hides 3 = %v, %d, %v; want %v and 3 hidden", rows, hidden, err, want)
	}
}

// Findings that a pass cannot show, since it has only their count, are
// counted in the row that counts the rest, with those that it folds.
func TestWriteCountsTheHiddenFindings(t *testing.T) {
	for _, c := range []struct{ rows, hidden, shown, more int }{
		{0, 0, 0, 0},
		{3, 2, 3, 2},
		{MaxFindings - 1, 2, MaxFindings - 1, 2},
		{MaxFindings, 2, MaxFindings - 1, 3},
		{MaxFindings + 1, 2, MaxFindings - 1, 4},
	} {
		t.Run(fmt.Sprintf("%d rows, %d hidden", c.rows, c.hidden), func(t *testing.T) {
			dir := feedDir(t)
			rows := []Row{{MessageID: SweepID, Cause: "herdr_unavailable", Title: "The mail sweep cannot read herdr"}}
			for i := range c.rows {
				rows = append(rows, row(fmt.Sprintf("m%02d", i), "gone", fmt.Sprintf("w%02d is gone", i)))
			}
			if err := Write(dir, clock, rows, c.hidden); err != nil {
				t.Fatal(err)
			}
			entries := read(t, dir).Entries
			wantLen := 1 + c.shown
			if c.more > 0 {
				wantLen++
			}
			if len(entries) != wantLen || len(entries) > MaxRows {
				t.Fatalf("%d entries, want %d", len(entries), wantLen)
			}
			for i, e := range entries[:1+c.shown] {
				if e.Key != rows[i].Key() {
					t.Fatalf("entry %d = %q, want %q", i, e.Key, rows[i].Key())
				}
			}
			if c.more > 0 {
				last, title := entries[len(entries)-1], fmt.Sprintf("%d more mail findings are not shown", c.more)
				if last.Key != MoreKey || last.Title != title {
					t.Fatalf("last entry = %+v, want key %q and title %q", last, MoreKey, title)
				}
			}
		})
	}
	if err := Write(feedDir(t), clock, nil, -1); err == nil {
		t.Fatal("Write with -1 hidden: no error")
	}
}

func TestReadRefusesAnotherFile(t *testing.T) {
	for name, doc := range map[string]string{
		"not JSON":       `{`,
		"another source": `{"version":1,"source":"herdr-meta-patrol","writtenAt":1,"entries":[]}`,
		"another key":    `{"version":1,"source":"herdarchy-mail","writtenAt":1,"entries":[{"key":"patrol/x","state":"blocked","title":"t","detail":"","at":1}]}`,
		"another count":  `{"version":1,"source":"herdarchy-mail","writtenAt":1,"entries":[{"key":"mail/more","state":"blocked","title":"some more","detail":"","at":1}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := feedDir(t)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, FileName), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
			if rows, _, err := Read(dir); err == nil {
				t.Fatalf("Read = %v, want an error", rows)
			}
		})
	}
	dir := feedDir(t)
	other := filepath.Join(filepath.Dir(dir), "other.json")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(other, []byte(`{"version":1,"source":"herdarchy-mail","writtenAt":1,"entries":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, FileName)); err != nil {
		t.Fatal(err)
	}
	if rows, _, err := Read(dir); err == nil {
		t.Fatalf("Read through a symbolic link = %v, want an error", rows)
	}
}

func TestDir(t *testing.T) {
	env := func(vars map[string]string) func(string) string { return func(k string) string { return vars[k] } }
	got, err := Dir(env(map[string]string{"HOME": "/home/u", "XDG_STATE_HOME": "/xdg"}))
	if err != nil || got != "/home/u/.local/state/inbox/feeds" {
		t.Fatalf("Dir = %q, %v; want /home/u/.local/state/inbox/feeds", got, err)
	}
	for _, home := range []string{"", "home/u"} {
		if got, err := Dir(env(map[string]string{"HOME": home})); err == nil {
			t.Fatalf("Dir with HOME %q = %q, want an error", home, got)
		}
	}
}
