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
)

var clock = time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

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
	Version      int     `json:"version"`
	Source       string  `json:"source"`
	DisplayName  string  `json:"displayName"`
	Target       string  `json:"target"`
	NoExpiry     bool    `json:"noExpiry"`
	StaleAfterMs int64   `json:"staleAfterMs"`
	WrittenAt    int64   `json:"writtenAt"`
	Entries      []entry `json:"entries"`
}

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
	if len(raw["entries"]) == 0 || raw["entries"][0] != '[' {
		t.Fatalf("entries = %s, want an array", string(raw["entries"]))
	}
	var f feedFile
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatal(err)
	}
	if f.Version != 1 || f.Source != Source || f.DisplayName != DisplayName ||
		f.Target != TargetAsks || !f.NoExpiry || f.WrittenAt < 0 {
		t.Fatalf("unexpected feed metadata: %+v", f)
	}
	keys := map[string]bool{}
	for _, e := range f.Entries {
		if e.Key == "" || keys[e.Key] ||
			!slices.Contains([]string{"queued", "working", "idle", "blocked", "done"}, e.State) ||
			e.Title == "" || e.At < 0 {
			t.Fatalf("Inbox would reject entry %+v", e)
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
	opts := Options{StaleAfter: 4 * time.Minute}
	if err := Write(dir, clock, opts, []Row{row("m1", "gone", "w1 is gone"), row("m2", "silent", "w2 is silent")}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	f := read(t, dir)
	want := []entry{
		{Key: "mail/m1/gone", State: openState, Title: "w1 is gone", Detail: "detail of w1 is gone", At: clock.UnixMilli()},
		{Key: "mail/m2/silent", State: openState, Title: "w2 is silent", Detail: "detail of w2 is silent", At: clock.UnixMilli()},
	}
	if f.StaleAfterMs != 240_000 || f.WrittenAt != clock.UnixMilli() || !slices.Equal(f.Entries, want) {
		t.Fatalf("feed = %+v, want staleAfterMs 240000, writtenAt %d and entries %+v", f, clock.UnixMilli(), want)
	}

	later := clock.Add(2 * time.Minute)
	if err := Write(dir, later, Options{}, []Row{row("m2", "silent", "w2 is silent")}); err != nil {
		t.Fatal(err)
	}
	f = read(t, dir)
	if f.StaleAfterMs != 0 || !slices.Equal(keysOf(f), []string{"mail/m2/silent"}) {
		t.Fatalf("feed = %+v, want staleAfterMs 0 and only mail/m2/silent", f)
	}

	// No rows writes an empty array, not null.
	if err := Write(dir, later, Options{}, nil); err != nil {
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

func TestWriteKeepsAllRowsAndPutsSweepFirst(t *testing.T) {
	dir := feedDir(t)
	sweep := Row{MessageID: SweepID, Cause: "herdr_unavailable", Title: "The mail sweep cannot read herdr"}
	var rows []Row
	for i := range 50 {
		rows = append(rows, row(fmt.Sprintf("m%02d", i), "gone", fmt.Sprintf("w%02d is gone", i)))
	}
	if err := Write(dir, clock, Options{}, append(rows[:50:50], sweep)); err != nil {
		t.Fatal(err)
	}
	f := read(t, dir)
	if len(f.Entries) != 51 || f.Entries[0].Key != sweep.Key() {
		t.Fatalf("got %d entries starting with %q, want 51 with sweep row first", len(f.Entries), f.Entries[0].Key)
	}
	for i, e := range f.Entries[1:] {
		if e.Key != rows[i].Key() {
			t.Fatalf("entry %d = %q, want %q", i+1, e.Key, rows[i].Key())
		}
	}
	second := Row{MessageID: SweepID, Cause: "failed", Title: "The mail sweep fails"}
	if err := Write(feedDir(t), clock, Options{}, []Row{sweep, row("m1", "gone", "w1 is gone"), second}); err == nil {
		t.Fatal("Write took a second row about the sweep")
	}
}

func TestPrependKeepsAllFindingsAndPreservesStaleAfter(t *testing.T) {
	sweep := func(kind string) Row { return row(SweepID, kind, "the sweep "+kind) }
	for _, n := range []int{0, 10, 45} {
		for _, first := range [][]Row{nil, {sweep("herdr_unavailable")}} {
			t.Run(fmt.Sprintf("%d findings, %d sweep rows", n, len(first)), func(t *testing.T) {
				var rows []Row
				for i := range n {
					rows = append(rows, row(fmt.Sprintf("m%02d", i), "gone", fmt.Sprintf("w%02d is gone", i)))
				}
				dir := feedDir(t)
				opts := Options{StaleAfter: 4 * time.Minute}
				if err := Write(dir, clock, opts, append(slices.Clone(first), rows...)); err != nil {
					t.Fatal(err)
				}
				later := clock.Add(time.Minute)
				// Prepend with empty opts preserves existing StaleAfterMs.
				if err := Prepend(dir, later, Options{}, sweep("failed"), Current(dir)); err != nil {
					t.Fatal(err)
				}
				got := read(t, dir)
				if got.StaleAfterMs != 240_000 {
					t.Fatalf("StaleAfterMs = %d, want 240000 preserved", got.StaleAfterMs)
				}
				wantKeys := []string{sweep("failed").Key()}
				for _, r := range rows {
					wantKeys = append(wantKeys, r.Key())
				}
				if !slices.Equal(keysOf(got), wantKeys) {
					t.Fatalf("keys = %q, want %q", keysOf(got), wantKeys)
				}
				// Existing finding timestamps stay intact; sweep row gets later.
				if got.Entries[0].At != later.UnixMilli() {
					t.Fatalf("sweep at = %d, want %d", got.Entries[0].At, later.UnixMilli())
				}
				if n > 0 && got.Entries[1].At != clock.UnixMilli() {
					t.Fatalf("finding at = %d, want %d", got.Entries[1].At, clock.UnixMilli())
				}
			})
		}
	}
}

func TestPrependOnAFeedItCannotRead(t *testing.T) {
	for name, content := range map[string]string{
		"missing":       "",
		"not JSON":      "{",
		"another feed":  `{"version":1,"source":"other","writtenAt":0,"entries":[]}`,
		"a foreign key": `{"version":1,"source":"herdarchy-mail","writtenAt":0,"entries":[{"key":"other","state":"working","title":"x","detail":"","at":0}]}`,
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
			if err := Prepend(dir, clock, Options{}, r, Current(dir)); err != nil {
				t.Fatal(err)
			}
			if keys := keysOf(read(t, dir)); !slices.Equal(keys, []string{r.Key()}) {
				t.Fatalf("keys %q, want the row alone", keys)
			}
		})
	}
}

func TestCustomSourceAndDisplayName(t *testing.T) {
	dir := feedDir(t)
	opts := Options{
		Source:      "herdarchy-mail-gpu1",
		DisplayName: "Herdarchy (gpu1)",
		StaleAfter:  4 * time.Minute,
	}
	if err := Write(dir, clock, opts, []Row{row("m1", "gone", "w1 is gone")}); err != nil {
		t.Fatal(err)
	}
	var doc document
	if err := json.Unmarshal(Current(dir), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.Source != "herdarchy-mail-gpu1" || doc.DisplayName != "Herdarchy (gpu1)" || doc.StaleAfterMs != 240000 {
		t.Fatalf("doc = %+v", doc)
	}
	rows, err := ReadSource(dir, "herdarchy-mail-gpu1")
	if err != nil || len(rows) != 1 || rows[0].MessageID != "m1" {
		t.Fatalf("ReadSource = (%+v, %v)", rows, err)
	}
	if _, err := Read(dir); err == nil {
		t.Fatal("Read with default source should reject custom source feed")
	}
	for _, bad := range []Options{
		{Source: "bad/slash"},
		{Source: "bad space"},
		{DisplayName: "   "},
		{DisplayName: "bad\nline"},
		{DisplayName: strings.Repeat("a", 81)},
	} {
		if err := ValidateOptions(bad); err == nil {
			t.Errorf("ValidateOptions(%+v) = nil, want error", bad)
		}
	}
}

func TestPrependLeavesAFeedWrittenSinceItWasSeen(t *testing.T) {
	failed := row(SweepID, "failed", "the sweep fails")
	t.Run("written", func(t *testing.T) {
		dir := feedDir(t)
		if err := Write(dir, clock, Options{}, []Row{row("m1", "gone", "w1 is gone")}); err != nil {
			t.Fatal(err)
		}
		seen := Current(dir)
		if err := Write(dir, clock.Add(time.Minute), Options{}, []Row{row("m2", "gone", "w2 is gone")}); err != nil {
			t.Fatal(err)
		}
		newer := Current(dir)
		if err := Prepend(dir, clock.Add(2*time.Minute), Options{}, failed, seen); err != nil {
			t.Fatal(err)
		}
		if got := Current(dir); string(got) != string(newer) {
			t.Fatalf("feed %s, want the newer feed %s", got, newer)
		}
	})
	t.Run("created", func(t *testing.T) {
		dir := feedDir(t)
		seen := Current(dir)
		if err := Write(dir, clock, Options{}, []Row{row("m1", "gone", "w1 is gone")}); err != nil {
			t.Fatal(err)
		}
		if err := Prepend(dir, clock.Add(time.Minute), Options{}, failed, seen); err != nil {
			t.Fatal(err)
		}
		if keys := keysOf(read(t, dir)); !slices.Equal(keys, []string{"mail/m1/gone"}) {
			t.Fatalf("keys %q, want the feed created since", keys)
		}
	})
}

func TestWriteAndPrependWaitForTheLock(t *testing.T) {
	for name, put := range map[string]func(dir string) error{
		"Write": func(dir string) error {
			return Write(dir, clock.Add(time.Minute), Options{}, []Row{row("m2", "gone", "w2 is gone")})
		},
		"Prepend": func(dir string) error {
			return Prepend(dir, clock.Add(time.Minute), Options{}, row(SweepID, "failed", "the sweep fails"), Current(dir))
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := feedDir(t)
			if err := Write(dir, clock, Options{}, []Row{row("m1", "gone", "w1 is gone")}); err != nil {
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

func TestPrependRefusesARowNotAboutTheSweep(t *testing.T) {
	dir := feedDir(t)
	if err := Write(dir, clock, Options{}, []Row{row("m1", "gone", "w1 is gone")}); err != nil {
		t.Fatal(err)
	}
	for _, r := range []Row{row("m2", "gone", "w2 is gone"), row(SweepID, "a/b", "slash"), row(SweepID, "failed", " ")} {
		if err := Prepend(dir, clock.Add(time.Minute), Options{}, r, Current(dir)); err == nil {
			t.Fatalf("Prepend(%+v) wrote the feed", r)
		}
	}
	if f := read(t, dir); f.WrittenAt != clock.UnixMilli() || !slices.Equal(keysOf(f), []string{"mail/m1/gone"}) {
		t.Fatalf("feed %+v, want it as Write left it", f)
	}
}

func TestWriteRefusesBadRowsAndNegativeStaleAfter(t *testing.T) {
	dir := feedDir(t)
	if err := Write(dir, clock, Options{}, []Row{row("m1", "gone", "w1 is gone")}); err != nil {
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
		"key twice":       {row("m1", "gone", "a"), row("m1", "gone", "b")},
		"bad row, second": {row("m2", "gone", "a"), {MessageID: "m3", Cause: "gone"}},
	}
	for name, rows := range cases {
		t.Run(name, func(t *testing.T) {
			if err := Write(dir, clock.Add(time.Minute), Options{}, rows); err == nil {
				t.Fatal("Write succeeded")
			}
			after, err := os.ReadFile(filepath.Join(dir, FileName))
			if err != nil || string(after) != string(before) {
				t.Fatalf("the feed changed: %v\nbefore %s\nafter  %s", err, before, after)
			}
		})
	}
	if err := Write(dir, clock.Add(time.Minute), Options{StaleAfter: -time.Second}, nil); err == nil {
		t.Fatal("Write succeeded with negative StaleAfter")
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
		if err := Write(dir, clock, Options{}, nil); err == nil {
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
		if err := Write(base, clock, Options{}, nil); err == nil {
			t.Fatal("Write succeeded through a symbolic link")
		}
		if _, err := os.Stat(filepath.Join(target, FileName)); !os.IsNotExist(err) {
			t.Fatalf("feed file: %v, want none", err)
		}
	})
}

func TestReadReturnsTheRowsWritten(t *testing.T) {
	dir := feedDir(t)
	if rows, err := Read(dir); err != nil || rows != nil {
		t.Fatalf("Read of no feed = %v, %v; want no rows", rows, err)
	}
	want := []Row{row("m1", "gone", "w1 is gone"), row("m2", "silent", "w2 is idle")}
	if err := Write(dir, clock, Options{}, want); err != nil {
		t.Fatal(err)
	}
	if rows, err := Read(dir); err != nil || !reflect.DeepEqual(rows, want) {
		t.Fatalf("Read = %v, %v; want %v", rows, err, want)
	}
	// Many rows (>40) are all written and read back without truncation.
	var many []Row
	for i := range 45 {
		many = append(many, row(fmt.Sprintf("m%d", i), "silent", "title"))
	}
	if err := Write(dir, clock, Options{}, append([]Row{row(SweepID, "failed", "sweep failed")}, many...)); err != nil {
		t.Fatal(err)
	}
	if rows, err := Read(dir); err != nil || !reflect.DeepEqual(rows, many) {
		t.Fatalf("Read of 45 rows = %d rows, %v; want 45", len(rows), err)
	}
}

func TestReadRefusesAnotherFile(t *testing.T) {
	for name, doc := range map[string]string{
		"not JSON":       `{`,
		"another source": `{"version":1,"source":"herdr-meta-patrol","writtenAt":1,"entries":[]}`,
		"another key":    `{"version":1,"source":"herdarchy-mail","writtenAt":1,"entries":[{"key":"patrol/x","state":"working","title":"t","detail":"","at":1}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := feedDir(t)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, FileName), []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
			if rows, err := Read(dir); err == nil {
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
	if rows, err := Read(dir); err == nil {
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

func TestWriteSnapshotValidatesAndWritesAtomically(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "feeds")
	valid := []byte(`{"version":1,"source":"herdarchy-mail-gpu1","displayName":"Herdarchy (gpu1)","target":"asks","writtenAt":1,"entries":[]}`)
	if err := WriteSnapshot(dir, "herdarchy-mail-gpu1", valid); err != nil {
		t.Fatalf("WriteSnapshot: %v", err)
	}
	p := filepath.Join(dir, "herdarchy-mail-gpu1.json")
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o, want 0600", info.Mode().Perm())
	}
	for _, tc := range []struct {
		name, src string
		data      []byte
	}{
		{"wrong source", "herdarchy-mail-gpu2", valid},
		{"path traversal", "../evil", valid},
		{"missing entries", "herdarchy-mail-gpu1", []byte(`{"version":1,"source":"herdarchy-mail-gpu1"}`)},
		{"empty", "herdarchy-mail-gpu1", []byte("   ")},
	} {
		if err := WriteSnapshot(dir, tc.src, tc.data); err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
	}
}
