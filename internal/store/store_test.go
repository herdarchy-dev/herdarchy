package store_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

const peerStore = "00000000-0000-4000-8000-000000000002"

func seed() store.Seed {
	return store.Seed{
		Target:    "local-research",
		MachineID: "mac",
		Routes:    []store.Route{{ID: "peer-a", MachineID: "remote-a", StoreID: peerStore, Kinds: []string{"reports"}}},
	}
}

func code(err error) string {
	var e *store.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func read(t *testing.T, root string) (store.Identity, error) {
	t.Helper()
	var id store.Identity
	err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
		var err error
		id, err = s.Enrollment(seed())
		return err
	})
	return id, err
}

// files lists the names in dir with their permission bits.
func files(t *testing.T, dir string) map[string]fs.FileMode {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]fs.FileMode{}
	for _, e := range entries {
		fi, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = fi.Mode().Perm()
	}
	return out
}

func TestSchemaVersionIsTheLastMigration(t *testing.T) {
	entries, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	last := regexp.MustCompile(`^(\d+)_`).FindStringSubmatch(names[len(names)-1])
	if v, _ := strconv.Atoi(last[1]); v != store.SchemaVersion {
		t.Fatalf("last migration %s, SchemaVersion %d", names[len(names)-1], store.SchemaVersion)
	}
}

func TestInitCreatesAnOwnerOnlyStore(t *testing.T) {
	t.Parallel()
	root := filepath.Join(storetest.Root(t), "nested")
	id := storetest.InitReal(t, root, seed())
	if _, err := uuid.Parse(id.StoreID); err != nil {
		t.Fatalf("store ID %q: %v", id.StoreID, err)
	}
	want := store.Identity{
		StoreID: id.StoreID, MachineID: "mac", Target: "local-research", TargetRevision: 1,
		Routes: []store.Route{{ID: "peer-a", MachineID: "remote-a", StoreID: peerStore, Kinds: []string{"reports"}}},
	}
	if !reflect.DeepEqual(id, want) {
		t.Fatalf("identity = %+v, want %+v", id, want)
	}
	for _, dir := range []string{root, filepath.Dir(root)} {
		fi, err := os.Stat(dir)
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v, %v; want mode 0700", dir, fi.Mode(), err)
		}
	}
	assertOnlyDatabase(t, root)
}

// assertOnlyDatabase checks that root holds the database and at most its
// WAL sidecars, all with mode 0600.
func assertOnlyDatabase(t *testing.T, root string) {
	t.Helper()
	got := files(t, root)
	if got[store.FileName] != 0o600 {
		t.Fatalf("root holds %v, want the database with mode 0600", got)
	}
	for name, mode := range got {
		switch name {
		case store.FileName, store.FileName + "-wal", store.FileName + "-shm":
			if mode != 0o600 {
				t.Errorf("%s has mode %04o, want 0600", name, mode)
			}
		default:
			t.Errorf("root also holds %s", name)
		}
	}
}

func TestInitSeedsRevisionOneAndWAL(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.InitReal(t, root, seed())
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: filepath.Join(root, store.FileName)}).EscapedPath()+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var mode string
	var target, route int
	err = db.QueryRow(`SELECT (SELECT journal_mode FROM pragma_journal_mode),
		(SELECT target_revision FROM enrollment), (SELECT enabled_revision FROM peer_routes)`).Scan(&mode, &target, &route)
	if err != nil || mode != "wal" || target != 1 || route != 1 {
		t.Fatalf("journal %q, target revision %d, route revision %d, %v; want wal, 1, 1", mode, target, route, err)
	}
}

func TestInitForTestCopiesMigratedTemplateAndSeeds(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	assertOnlyDatabase(t, root)
	if got := files(t, root); !reflect.DeepEqual(got, map[string]fs.FileMode{store.FileName: 0o600}) {
		t.Fatalf("fixture files = %v, want only the owner-only database and no sidecars", got)
	}
	if got := storetest.Rows(t, root, `SELECT
		(SELECT count(*) FROM store), (SELECT count(*) FROM targets),
		(SELECT count(*) FROM enrollment), (SELECT count(*) FROM peer_routes),
		(SELECT count(*) FROM peer_route_kinds)`); !reflect.DeepEqual(got, []string{"1|1|1|1|1"}) {
		t.Fatalf("seeded rows = %v, want one store, target, enrollment, route, and route kind", got)
	}
	if got := storetest.Rows(t, root, `SELECT version_id FROM goose_db_version WHERE is_applied = 1 ORDER BY version_id DESC LIMIT 1`); !reflect.DeepEqual(got, []string{strconv.FormatInt(store.SchemaVersion, 10)}) {
		t.Fatalf("schema version = %v, want current version %d", got, store.SchemaVersion)
	}
}

func TestInitRetry(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	first := storetest.InitReal(t, root, seed())
	again := storetest.InitReal(t, root, seed())
	if again.StoreID != first.StoreID {
		t.Fatalf("retry returned %s, want %s", again.StoreID, first.StoreID)
	}
	other := []func(*store.Seed){
		func(s *store.Seed) { s.MachineID = "other" },
		func(s *store.Seed) { s.Target = "other" },
		func(s *store.Seed) { s.Routes = nil },
		func(s *store.Seed) { s.Routes[0].Kinds = []string{"inventory", "reports"} },
		func(s *store.Seed) { s.Routes[0].StoreID = "00000000-0000-4000-8000-0000000000ff" },
	}
	for i, change := range other {
		s := seed()
		change(&s)
		_, err := store.Init(context.Background(), root, s, time.Now())
		if code(err) != store.CodeEnrollmentMismatch {
			t.Errorf("change %d: %v, want %s", i, err, store.CodeEnrollmentMismatch)
		}
	}
	storetest.Exec(t, root, `DELETE FROM enrollment`)
	if _, err := store.Init(context.Background(), root, seed(), time.Now()); code(err) != store.CodeUnenrolled {
		t.Fatalf("unenrolled store: %v, want %s", err, store.CodeUnenrolled)
	}
}

func TestConcurrentInitCreatesOneStore(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	ids := make([]string, 8)
	errs := make([]error, 8)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var id store.Identity
			id, errs[i] = store.Init(context.Background(), root, seed(), time.Now())
			ids[i] = id.StoreID
		}()
	}
	wg.Wait()
	first := ""
	for i := range ids {
		switch {
		case errs[i] == nil && ids[i] == "":
			t.Fatalf("Init %d returned no store ID", i)
		case errs[i] == nil && first == "":
			first = ids[i]
		case errs[i] == nil && ids[i] != first:
			t.Fatalf("Init returned %s and %s", first, ids[i])
		case errs[i] != nil && code(errs[i]) != store.CodeBusy:
			t.Fatalf("Init %d: %v", i, errs[i])
		}
	}
	if first == "" {
		t.Fatalf("no Init succeeded: %v", errs)
	}
	id, err := read(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if id.StoreID != first {
		t.Fatalf("store holds %s, Init returned %s", id.StoreID, first)
	}
	assertOnlyDatabase(t, root)
}

// staleWAL returns the write-ahead log of a store whose writer committed a
// transaction and stopped before any checkpoint.
func staleWAL(t *testing.T) []byte {
	t.Helper()
	root := storetest.Root(t)
	storetest.InitReal(t, root, seed())
	path := filepath.Join(root, store.FileName)
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`INSERT INTO targets (name, revision) VALUES ('stale', 2)`); err != nil {
		t.Fatal(err)
	}
	wal, err := os.ReadFile(path + "-wal")
	if err != nil || len(wal) == 0 {
		t.Fatalf("WAL of the open store: %d bytes, %v", len(wal), err)
	}
	return wal
}

func TestInitRefusesLeftoverSidecars(t *testing.T) {
	t.Parallel()
	cases := map[string][]byte{
		"-wal":     staleWAL(t),
		"-shm":     []byte("left by a removed store"),
		"-journal": []byte("left by a removed store"),
	}
	for suffix, data := range cases {
		t.Run(suffix, func(t *testing.T) {
			root := storetest.Root(t)
			if err := os.MkdirAll(root, 0o700); err != nil {
				t.Fatal(err)
			}
			leftover := filepath.Join(root, store.FileName+suffix)
			if err := os.WriteFile(leftover, data, 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := store.Init(context.Background(), root, seed(), time.Now())
			var e *store.Error
			if !errors.As(err, &e) || e.Code != store.CodeUnsafePath || !strings.Contains(e.Next, store.FileName+suffix) {
				t.Fatalf("Init = %v, want %s with a next action naming %s", err, store.CodeUnsafePath, store.FileName+suffix)
			}
			if _, err := os.Lstat(filepath.Join(root, store.FileName)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("Init created a store next to the leftover: %v", err)
			}
			if got, err := os.ReadFile(leftover); err != nil || string(got) != string(data) {
				t.Fatalf("Init changed the leftover: %v", err)
			}
			if err := os.Remove(leftover); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Init(context.Background(), root, seed(), time.Now()); err != nil {
				t.Fatalf("Init after removing the leftover: %v", err)
			}
			assertOnlyDatabase(t, root)
		})
	}
}

func TestInitNamesEveryLeftover(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if err := os.WriteFile(filepath.Join(root, store.FileName+suffix), []byte("left by a removed store"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := store.Init(context.Background(), root, seed(), time.Now())
	var e *store.Error
	want := "Move state.sqlite3-wal, state.sqlite3-shm and state.sqlite3-journal out of the state root, or put back the state.sqlite3 they belong to,"
	if !errors.As(err, &e) {
		t.Fatalf("Init = %v, want a store error", err)
	}
	if !strings.HasPrefix(e.Next, want) || !strings.HasSuffix(e.Error(), "; they belong to a removed store") {
		t.Fatalf("Init = %v, next %q; want all three files named, with they belong", err, e.Next)
	}
}

func TestInitReplacesAnInterruptedInitialization(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{store.FileName + ".init", store.FileName + ".init-wal"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	storetest.InitReal(t, root, seed())
	assertOnlyDatabase(t, root)
}

func TestInitWaitsAtMostTheBusyTimeout(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = store.Init(context.Background(), root, seed(), time.Now())
	if code(err) != store.CodeBusy {
		t.Fatalf("Init = %v, want %s", err, store.CodeBusy)
	}
	if d := time.Since(start); d < store.BusyTimeout || d > 5*store.BusyTimeout {
		t.Fatalf("Init waited %v, want about %v", d, store.BusyTimeout)
	}
	if got := files(t, root); len(got) != 0 {
		t.Fatalf("root holds %v, want nothing", got)
	}
}

func TestInitRefusesUnsafeRoots(t *testing.T) {
	t.Parallel()
	t.Run("shared root", func(t *testing.T) {
		t.Parallel()
		root := storetest.Root(t)
		if err := os.Mkdir(root, 0o750); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Init(context.Background(), root, seed(), time.Now()); code(err) != store.CodeUnsafePath {
			t.Fatalf("Init = %v, want %s", err, store.CodeUnsafePath)
		}
	})
	t.Run("root behind a link", func(t *testing.T) {
		t.Parallel()
		real := storetest.Root(t)
		if err := os.Mkdir(real, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(filepath.Dir(real), "link")
		if err := os.Symlink(real, link); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Init(context.Background(), filepath.Join(link, "state"), seed(), time.Now()); code(err) != store.CodeUnsafePath {
			t.Fatalf("Init = %v, want %s", err, store.CodeUnsafePath)
		}
		if got := files(t, real); len(got) != 0 {
			t.Fatalf("created %v behind the link", got)
		}
	})
}

func TestReadRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		setup func(t *testing.T, root string)
		code  string
	}{
		"no root": {func(t *testing.T, root string) {}, store.CodeMissing},
		"no database": {func(t *testing.T, root string) {
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
		}, store.CodeMissing},
		"shared database": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			chmod(t, filepath.Join(root, store.FileName), 0o644)
		}, store.CodeUnsafePath},
		"shared root": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			chmod(t, root, 0o711)
		}, store.CodeUnsafePath},
		"linked sidecar": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			wal := filepath.Join(root, store.FileName+"-wal")
			if err := os.Remove(wal); err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(root, "elsewhere"), wal); err != nil {
				t.Fatal(err)
			}
		}, store.CodeUnsafePath},
		"linked database": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			path := filepath.Join(root, store.FileName)
			if err := os.Rename(path, path+".real"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path+".real", path); err != nil {
				t.Fatal(err)
			}
		}, store.CodeUnsafePath},
		"unreadable root": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			chmod(t, root, 0o000)
			t.Cleanup(func() { chmod(t, root, 0o700) })
		}, store.CodeAccessDenied},
		"unreadable database": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			chmod(t, filepath.Join(root, store.FileName), 0o000)
		}, store.CodeAccessDenied},
		"not a database": {func(t *testing.T, root string) {
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, store.FileName), []byte("this is not a database file, only text that fills the header page."), 0o600); err != nil {
				t.Fatal(err)
			}
		}, store.CodeCorrupt},
		"rollback journal": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			if err := os.WriteFile(filepath.Join(root, store.FileName+"-journal"), []byte("left by another program"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, store.CodeUnsafePath},
		"foreign database": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			storetest.Exec(t, root, `DROP TABLE goose_db_version`)
		}, store.CodeSchemaUnsupported},
		"newer schema": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			storetest.RecordNewerSchema(t, root)
		}, store.CodeSchemaTooNew},
		"no enrollment": {func(t *testing.T, root string) {
			storetest.Init(t, root, seed())
			storetest.Exec(t, root, `DELETE FROM enrollment`)
		}, store.CodeUnenrolled},
		"other enrollment": {func(t *testing.T, root string) {
			s := seed()
			s.MachineID = "other"
			storetest.Init(t, root, s)
		}, store.CodeEnrollmentMismatch},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := storetest.Root(t)
			tc.setup(t, root)
			before := snapshotDir(t, root)
			_, err := read(t, root)
			if code(err) != tc.code {
				t.Fatalf("Read = %v, want %s", err, tc.code)
			}
			if after := snapshotDir(t, root); !reflect.DeepEqual(before, after) {
				t.Fatalf("Read changed the state root: %v -> %v", before, after)
			}
		})
	}
}

// headerVersions returns bytes 18 and 19 of the store's database header.
func headerVersions(t *testing.T, root string) [2]byte {
	t.Helper()
	f, err := os.Open(filepath.Join(root, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var b [2]byte
	if _, err := f.ReadAt(b[:], 18); err != nil {
		t.Fatal(err)
	}
	return b
}

// nextCommand returns the sqlite3 command line in a next action.
func nextCommand(t *testing.T, next string) string {
	t.Helper()
	i := strings.Index(next, "sqlite3 '")
	j := strings.Index(next, "'PRAGMA journal_mode=WAL'")
	if i < 0 || j < i {
		t.Fatalf("next action %q has no sqlite3 command", next)
	}
	return next[i : j+len("'PRAGMA journal_mode=WAL'")]
}

// A reader refuses a store that is not in WAL mode, keeps a hot journal, and
// reads the store once the one sqlite3 call of the next action has rolled the
// journal back and put the store back in WAL mode.
func TestReadRefusesAStoreOutOfWALUntilRestored(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		leave func(t *testing.T, root string) []byte
		want  string
	}{
		"hot journal in rollback mode": {storetest.CrashInRollbackMode, "took the store out of WAL mode and an interrupted write left it"},
		"rollback mode":                {func(t *testing.T, root string) []byte { storetest.LeaveWAL(t, root); return nil }, "is in rollback journal mode"},
		"journal beside a WAL store": {func(t *testing.T, root string) []byte {
			journal := []byte("left by another program")
			if err := os.WriteFile(filepath.Join(root, store.FileName+"-journal"), journal, 0o600); err != nil {
				t.Fatal(err)
			}
			return journal
		}, "an interrupted write left it"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := storetest.Root(t)
			storetest.Init(t, root, seed())
			journal := tc.leave(t, root)
			path := filepath.Join(root, store.FileName)
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}

			_, err = read(t, root)
			var e *store.Error
			if !errors.As(err, &e) || e.Code != store.CodeUnsafePath || !strings.Contains(e.Error(), tc.want) ||
				!strings.HasPrefix(e.Next, "Do not move or delete state.sqlite3-journal if it is there") {
				t.Fatalf("Read = %v, want %s with %q and a next action to keep the journal", err, store.CodeUnsafePath, tc.want)
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
				t.Fatalf("Read changed the database: %v", err)
			}
			if journal != nil {
				if got, err := os.ReadFile(path + "-journal"); err != nil || !bytes.Equal(got, journal) {
					t.Fatalf("Read changed the journal: %v", err)
				}
			}

			// The next action, as written.
			out := storetest.SQLite3(t, nextCommand(t, e.Next))
			if strings.Join(out, " ") != "ok wal" {
				t.Fatalf("the next action printed %q, want ok and wal", out)
			}
			if got := headerVersions(t, root); got != [2]byte{2, 2} {
				t.Fatalf("header bytes 18-19 = %v after the next action, want 2 2", got)
			}
			for _, suffix := range []string{"-journal", "-wal", "-shm"} {
				if _, err := os.Lstat(path + suffix); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("%s is still there after the next action: %v", suffix, err)
				}
			}
			if _, err := read(t, root); err != nil {
				t.Fatalf("Read after the next action: %v", err)
			}
			db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=ro")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var n int
			if err := db.QueryRow(`SELECT count(*) FROM targets WHERE name LIKE 'hot-%'`).Scan(&n); err != nil || n != 0 {
				t.Fatalf("rows of the interrupted write: %d, %v; want 0", n, err)
			}
		})
	}
}

// SQLite writes header bytes 18 and 19 only as 1 and 1 or 2 and 2; other
// values are not a store that the next action could put back in WAL mode.
// With bytes 1 and 2, SQLite opens the store in WAL mode and leaves the header
// as it is, so the next action would not change it.
func TestReadRefusesUnknownFormatVersions(t *testing.T) {
	t.Parallel()
	for _, v := range [][2]byte{{3, 3}, {0, 2}, {1, 2}, {2, 1}} {
		t.Run(fmt.Sprintf("%d %d", v[0], v[1]), func(t *testing.T) {
			root := storetest.Root(t)
			storetest.Init(t, root, seed())
			f, err := os.OpenFile(filepath.Join(root, store.FileName), os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = f.WriteAt(v[:], 18)
			f.Close()
			if err != nil {
				t.Fatal(err)
			}
			_, err = read(t, root)
			var e *store.Error
			want := fmt.Sprintf("file format version bytes %d and %d", v[0], v[1])
			if !errors.As(err, &e) || e.Code != store.CodeCorrupt || !strings.Contains(e.Error(), want) {
				t.Fatalf("Read = %v, want %s naming the version bytes", err, store.CodeCorrupt)
			}
		})
	}
}

// SQLite rolls back a journal only when its first byte is not zero. A journal
// whose header is zeroed is not hot: SQLite leaves it in place and ignores it,
// and so does a reader.
func TestReadIgnoresAZeroedJournal(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	journal := filepath.Join(root, store.FileName+"-journal")
	zeroed := make([]byte, 512)
	if err := os.WriteFile(journal, zeroed, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(t, root); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got, err := os.ReadFile(journal); err != nil || !bytes.Equal(got, zeroed) {
		t.Fatalf("Read changed the zeroed journal: %v", err)
	}
}

// A journal beside a store file that is empty, is not a SQLite database, or
// is a store cut short or with a page size SQLite does not write, does not
// make the store one to put back in WAL mode: opening it read-write would let
// SQLite delete the -wal and the -journal, and would not make the store
// readable. The store is corrupt, and a reader leaves every file as it was.
func TestReadRefusesAJournalBesideAFileThatIsNotAStore(t *testing.T) {
	t.Parallel()
	whole := storeFile(t)
	pageSize := int(binary.BigEndian.Uint16(whole[16:18]))
	if len(whole) < 2*pageSize {
		t.Fatalf("the store file is %d bytes, want at least two %d-byte pages", len(whole), pageSize)
	}
	badPageSize := bytes.Clone(whole)
	binary.BigEndian.PutUint16(badPageSize[16:18], 1000)
	cases := map[string][]byte{
		"empty file":             nil,
		"not a database":         bytes.Repeat([]byte("not a database "), 300),
		"cut inside the header":  whole[:60],
		"cut at a page boundary": whole[:pageSize],
		"cut inside a page":      whole[:pageSize+100],
		"page size 1000":         badPageSize,
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			root := storetest.Root(t)
			if err := os.Mkdir(root, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, store.FileName)
			files := map[string][]byte{
				path:              content,
				path + "-wal":     staleWAL(t),
				path + "-journal": []byte("left by another program"),
			}
			for p, b := range files {
				if err := os.WriteFile(p, b, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			_, err := read(t, root)
			var e *store.Error
			if !errors.As(err, &e) || e.Code != store.CodeCorrupt || e.Next != "" {
				t.Fatalf("Read = %v, want %s without a next action of its own", err, store.CodeCorrupt)
			}
			for p, b := range files {
				if got, err := os.ReadFile(p); err != nil || !bytes.Equal(got, b) {
					t.Fatalf("Read changed %s: %v", filepath.Base(p), err)
				}
			}
			if _, err := os.Lstat(path + "-shm"); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("Read created a -shm: %v", err)
			}
		})
	}
}

// storeFile returns the database file of a new store.
func storeFile(t *testing.T) []byte {
	t.Helper()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	b, err := os.ReadFile(filepath.Join(root, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A store in rollback journal mode with no journal must be whole as it is:
// one with fewer pages than its header counts is corrupt, and gets no next
// action.
func TestReadRefusesARollbackModeStoreCutShort(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	storetest.LeaveWAL(t, root)
	path := filepath.Join(root, store.FileName)
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cut := b[:binary.BigEndian.Uint16(b[16:18])]
	if err := os.WriteFile(path, cut, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = read(t, root)
	var e *store.Error
	if !errors.As(err, &e) || e.Code != store.CodeCorrupt || e.Next != "" || !strings.Contains(e.Error(), "its header counts") {
		t.Fatalf("Read = %v, want %s naming the page count, without a next action of its own", err, store.CodeCorrupt)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, cut) {
		t.Fatalf("Read changed the database: %v", err)
	}
}

// SQLite commits page 1 before the pages after it, so a commit interrupted in
// rollback journal mode can leave the page count in the header ahead of the
// file. The hot journal holds page 1 as it was, so the store still gets the
// next action, and the next action restores it.
func TestReadGivesTheNextActionWhenACommitLeftThePageCountAhead(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	storetest.CrashInRollbackMode(t, root)
	path := filepath.Join(root, store.FileName)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	var h [100]byte
	_, err = f.ReadAt(h[:], 0)
	if err == nil {
		fi, _ := f.Stat()
		pages := uint32(fi.Size()/int64(binary.BigEndian.Uint16(h[16:18]))) + 10
		binary.BigEndian.PutUint32(h[28:32], pages)
		copy(h[92:96], h[24:28])
		_, err = f.WriteAt(h[24:96], 24)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		t.Fatal(err)
	}

	_, err = read(t, root)
	var e *store.Error
	if !errors.As(err, &e) || e.Code != store.CodeUnsafePath || !strings.HasPrefix(e.Next, "Do not move or delete state.sqlite3-journal") {
		t.Fatalf("Read = %v, want %s with the next action", err, store.CodeUnsafePath)
	}
	if out := storetest.SQLite3(t, nextCommand(t, e.Next)); strings.Join(out, " ") != "ok wal" {
		t.Fatalf("the next action printed %q, want ok and wal", out)
	}
	if _, err := read(t, root); err != nil {
		t.Fatalf("Read after the next action: %v", err)
	}
}

// An empty journal is not hot; SQLite ignores it, and so does a reader.
func TestReadIgnoresAnEmptyJournal(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	journal := filepath.Join(root, store.FileName+"-journal")
	if err := os.WriteFile(journal, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := read(t, root); err != nil {
		t.Fatalf("Read: %v", err)
	}
	if fi, err := os.Stat(journal); err != nil || fi.Size() != 0 {
		t.Fatalf("Read changed the empty journal: %v", err)
	}
}

// SQLite deletes the -wal when it opens an empty database, so a reader refuses
// an empty database before opening it.
func TestReadRefusesAnEmptyDatabase(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, store.FileName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	wal := staleWAL(t)
	if err := os.WriteFile(path+"-wal", wal, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := read(t, root)
	if code(err) != store.CodeCorrupt {
		t.Fatalf("Read = %v, want %s", err, store.CodeCorrupt)
	}
	if got, err := os.ReadFile(path + "-wal"); err != nil || !bytes.Equal(got, wal) {
		t.Fatalf("Read changed the -wal beside the empty database: %v", err)
	}
	if fi, err := os.Stat(path); err != nil || fi.Size() != 0 {
		t.Fatalf("Read changed the empty database: %v", err)
	}
	if _, err := os.Lstat(path + "-shm"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Read created a -shm: %v", err)
	}
}

func TestReadIsBoundedWhenTheStoreIsLocked(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	defer storetest.LockExclusive(t, root)()
	start := time.Now()
	_, err := read(t, root)
	if code(err) != store.CodeBusy {
		t.Fatalf("Read = %v, want %s", err, store.CodeBusy)
	}
	if d := time.Since(start); d > 5*store.BusyTimeout {
		t.Fatalf("Read waited %v", d)
	}
}

func TestReadLeavesTheStoreUnchanged(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	data, err := os.ReadFile(filepath.Join(root, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := read(t, root); err != nil {
		t.Fatalf("Read: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(root, store.FileName))
	if err != nil || string(after) != string(data) {
		t.Fatalf("the database changed: %v", err)
	}
	for name, mode := range files(t, root) {
		if mode != 0o600 {
			t.Errorf("%s has mode %04o, want 0600", name, mode)
		}
	}
}

func TestSchemaRejectsValuesOutsideTheSets(t *testing.T) {
	t.Parallel()
	root := storetest.Root(t)
	storetest.Init(t, root, seed())
	bad := []string{
		`INSERT INTO peer_route_kinds (route_id, kind) VALUES ('peer-a', 'events')`,
	}
	for _, s := range bad {
		if err := storetest.TryExec(root, s); err == nil {
			t.Errorf("accepted: %s", s)
		}
	}
}

func chmod(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
}

// snapshotDir returns the names in dir with the size and modification time
// of each file other than SQLite's shared-memory and WAL sidecars, which a
// read-only connection opens, or nil when dir cannot be listed.
func snapshotDir(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	out := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if name == store.FileName+"-wal" || name == store.FileName+"-shm" {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		out[name] = strconv.FormatInt(fi.Size(), 10) + " " + fi.ModTime().String()
	}
	return out
}
