package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

// Panes of mailAgents.
const (
	metaPane    = "w1:p1"
	workerPane  = "w1:p2"
	leadPane    = "w1:p3"
	unnamedPane = "w1:p4"
	userPane    = "w1:p5"
)

const mailAgents = `{"result":{"type":"agent_list","agents":[
 {"name":"meta","pane_id":"w1:p1","tab_id":"w1:t1","agent_status":"idle"},
 {"name":"w1","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"working"},
 {"name":"lead","pane_id":"w1:p3","tab_id":"w1:t3","agent_status":"idle"},
 {"name":null,"pane_id":"w1:p4","tab_id":"w1:t4","agent_status":"idle"},
 {"name":"user","pane_id":"w1:p5","tab_id":"w1:t5","agent_status":"idle"}]}}`

// newMailHarness returns a harness with an initialized store whose herdr
// lists mailAgents.
func newMailHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{
			Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: metaPane, TabID: "w1:t1", AgentKind: "claude",
		}); err != nil {
			return err
		}
		for _, role := range []store.RoleRecord{
			{Role: "w1", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: workerPane, TabID: "w1:t2", AgentKind: "claude"},
			{Role: "lead", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: leadPane, TabID: "w1:t3", AgentKind: "claude"},
		} {
			if _, err := tx.RegisterRole(role); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	h.answer(mailAgents, nil)
	return h
}

// send runs mail send from pane with args and --json, and returns the
// stored message.
func (h *harness) send(pane string, args ...string) map[string]any {
	h.t.Helper()
	h.env = map[string]string{"HERDR_PANE_ID": pane}
	defer func() { h.env = nil }()
	code, doc := h.result(append([]string{"mail", "send"}, args...)...)
	if code != ExitOK || doc["outcome"] != "ok" {
		h.t.Fatalf("mail send %v: exit %d, %v, stderr %q", args, code, doc, h.stderr.String())
	}
	return doc["data"].(map[string]any)
}

// closeRoles ends fixture roles that a test treats as untracked.
func (h *harness) closeRoles(roles ...string) {
	h.t.Helper()
	h.storeWrite(func(tx *store.Tx) error {
		for _, role := range roles {
			if _, err := tx.CollectRole(role, true, true); err != nil {
				return err
			}
		}
		return nil
	})
}

// bindRole makes role the active role of pane.
func (h *harness) bindRole(role, pane string) {
	h.t.Helper()
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{Role: role, ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: pane, AgentKind: "claude"})
		return err
	})
}

func (h *harness) rows(query string, args ...any) []string {
	h.t.Helper()
	return storetest.Rows(h.t, h.storeRoot(), query, args...)
}

func TestMailSendAsk(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	data := h.send(metaPane, "--to", "w1", "--ask", "--due", "+30m", "Build", "the", "thing.")
	id, _ := data["id"].(string)
	if _, err := uuid.Parse(id); err != nil {
		t.Fatalf("id %q is not a UUID", id)
	}
	want := decode(t, `{"id":"`+id+`","from":"meta","to":"w1","kind":"ask","re":null,"wakes":true,
		"due":"2030-01-01T09:30:00Z","state":"sent","sent_at":"2030-01-01T09:00:00Z"}`)
	if !reflect.DeepEqual(any(data), want) {
		t.Fatalf("data = %v, want %v", data, want)
	}
	got := h.rows(`SELECT sender, recipient, kind, body, wakes, due, state FROM messages`)
	if want := []string{"meta|w1|ask|Build the thing.|1|2030-01-01T09:30:00Z|sent"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stored %v, want %v", got, want)
	}
	if got := h.rows(`SELECT state, actor FROM message_events`); !reflect.DeepEqual(got, []string{"sent|mail send"}) {
		t.Fatalf("events %v", got)
	}
	if calls := h.commands(); !reflect.DeepEqual(calls, []string{"herdr agent list"}) {
		t.Fatalf("ran %v, want only herdr agent list", calls)
	}
}

func TestMailSendNoteFromStandardInput(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	h.env = map[string]string{"HERDR_PANE_ID": workerPane}
	h.stdin = "\nA note\nover two lines.\n\n"
	if code := h.run("mail", "send", "--to", "lead", "--note", "-"); code != ExitOK {
		t.Fatalf("exit %d, stderr %q", code, h.stderr.String())
	}
	if !strings.HasPrefix(h.stdout.String(), "sent note ") || !strings.HasSuffix(h.stdout.String(), " from w1 to lead\n") {
		t.Fatalf("stdout %q", h.stdout.String())
	}
	got := h.rows(`SELECT sender, recipient, kind, body, wakes, due FROM messages`)
	if want := []string{"w1|lead|note|A note\nover two lines.|0|NULL"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("stored %q, want %q", got, want)
	}
}

func TestMailSendDue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		due  string
		exit int
		want string
	}{
		{"+90m", ExitOK, "2030-01-01T10:30:00Z"},
		{"2030-01-01T20:00:00+09:00", ExitOK, "2030-01-01T11:00:00Z"},
		{"2030-01-01T09:00:01Z", ExitOK, "2030-01-01T09:00:01Z"},
		{"+4h", ExitOK, "2030-01-01T13:00:00Z"},
		{"+4h1m", ExitRefused, "mail_invalid_due"},
		{"2030-01-02T18:00:00+09:00", ExitRefused, "mail_invalid_due"},
		{"2030-01-01T10:00:00+09:00", ExitRefused, "mail_invalid_due"},
		{"+0s", ExitRefused, "mail_invalid_due"},
		{"+-5m", ExitRefused, "mail_invalid_due"},
	}
	for _, tc := range cases {
		t.Run(tc.due, func(t *testing.T) {
			t.Parallel()
			h := newMailHarness(t)
			h.env = map[string]string{"HERDR_PANE_ID": metaPane}
			code, doc := h.result("mail", "send", "--to", "w1", "--ask", "--due", tc.due, "x")
			if tc.exit != ExitOK {
				assertError(t, code, doc, tc.exit, tc.want)
				return
			}
			if due := doc["data"].(map[string]any)["due"]; code != ExitOK || due != tc.want {
				t.Fatalf("exit %d, due %v; want %s", code, due, tc.want)
			}
		})
	}
}

func TestMailSendRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		pane  string
		args  []string
		stdin string
		fail  error
		exit  int
		code  string
	}{
		"no pane":       {"", []string{"--to", "w1", "--note", "x"}, "", nil, ExitRefused, "mail_no_caller"},
		"unknown pane":  {"w9:p9", []string{"--to", "w1", "--note", "x"}, "", nil, ExitRefused, "mail_no_caller"},
		"unnamed agent": {unnamedPane, []string{"--to", "w1", "--note", "x"}, "", nil, ExitRefused, "mail_no_caller"},
		"reserved name": {userPane, []string{"--to", "w1", "--note", "x"}, "", nil, ExitRefused, "mail_no_caller"},
		"herdr fails":   {metaPane, []string{"--to", "w1", "--note", "x"}, "", errors.New("herdr: exit status 1"), ExitTempFail, "herdr_unavailable"},
		"to the user":   {metaPane, []string{"--to", "user", "--note", "x"}, "", nil, ExitRefused, "mail_invalid_role"},
		"bad recipient": {metaPane, []string{"--to", "w/1", "--note", "x"}, "", nil, ExitRefused, "mail_invalid_role"},
		"to self":       {metaPane, []string{"--to", "meta", "--note", "x"}, "", nil, ExitRefused, "mail_to_self"},
		"empty body":    {metaPane, []string{"--to", "w1", "--note", "-"}, " \n", nil, ExitRefused, "mail_empty_body"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newMailHarness(t)
			h.answer(mailAgents, tc.fail)
			if tc.pane != "" {
				h.env = map[string]string{"HERDR_PANE_ID": tc.pane}
			}
			h.stdin = tc.stdin
			code, doc := h.result(append([]string{"mail", "send"}, tc.args...)...)
			assertError(t, code, doc, tc.exit, tc.code)
			if got := h.rows(`SELECT count(*) FROM messages`); got[0] != "0" {
				t.Fatalf("a refused message was stored")
			}
		})
	}
}

func TestMailSendStoreFailures(t *testing.T) {
	t.Parallel()
	t.Run("no store", func(t *testing.T) {
		h := newHarness(t)
		h.config(soloConfig)
		h.answer(mailAgents, nil)
		h.env = map[string]string{"HERDR_PANE_ID": metaPane}
		code, doc := h.result("mail", "send", "--to", "w1", "--note", "x")
		assertError(t, code, doc, ExitError, "store_missing")
	})
	t.Run("locked store", func(t *testing.T) {
		h := newMailHarness(t)
		defer storetest.LockExclusive(t, h.storeRoot())()
		h.env = map[string]string{"HERDR_PANE_ID": metaPane}
		code, doc := h.result("mail", "send", "--to", "w1", "--note", "x")
		assertError(t, code, doc, ExitTempFail, "store_busy")
	})
}

func TestMailSendBadArguments(t *testing.T) {
	t.Parallel()
	cases := [][]string{
		{"--to", "w1", "x"},
		{"--to", "w1", "--ask", "--note", "--due", "+1h", "x"},
		{"--to", "w1", "--ask", "x"},
		{"--to", "w1", "--note", "--due", "+1h", "x"},
		{"--to", "w1", "--ask", "--due", "tomorrow", "x"},
		{"--to", "w1", "--note"},
		{"--note", "x"},
		{"--to", "", "--note", "x"},
		{"--re", "x", "--to", "w1", "y"},
		{"--re", "x", "--note", "y"},
		{"--re", "x", "--ask", "--due", "+1h", "y"},
		{"--re", "x", "--due", "+1h", "y"},
		{"--re", "", "y"},
		{"--re", "x"},
	}
	for _, args := range cases {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.env = map[string]string{"HERDR_PANE_ID": metaPane}
			code, doc := h.result(append([]string{"mail", "send"}, args...)...)
			assertError(t, code, doc, ExitError, "invalid_invocation")
			h.assertNoSideEffects()
		})
	}
}

// send --re answers an open ask to the caller, and closes an open reply to
// it with a note; it refuses anything else.
func TestMailSendRe(t *testing.T) {
	fastWait(t)
	h := newMailHarness(t)
	a := h.send(metaPane, "--to", "w1", "--ask", "--due", "+1h", "build the parser")
	h.showAsks(workerPane)
	h.stopAgain(workerPane, "BLOCKED: no access to the repository.")
	q := h.rows(`SELECT message_id FROM messages WHERE sender = 'w1' AND kind = 'ask'`)[0]

	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	if code := h.run("mail", "send", "--re", q, "Access", "granted."); code != ExitOK {
		t.Fatalf("exit %d, stderr %q", code, h.stderr.String())
	}
	h.env = nil
	got := h.rows(`SELECT sender, recipient, kind, wakes, coalesce(due, '-'), re, body FROM messages WHERE sender = 'meta' AND kind = 'reply'`)
	if want := []string{"meta|w1|reply|1|-|" + q + "|Access granted."}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the reply %q, want %q", got, want)
	}
	reply := h.rows(`SELECT message_id FROM messages WHERE sender = 'meta' AND kind = 'reply'`)[0]
	if want := "sent reply " + reply + " from meta to w1, which answers ask " + q + "\n"; h.stdout.String() != want {
		t.Fatalf("stdout %q, want %q", h.stdout.String(), want)
	}
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, q); got[0] != "answered" {
		t.Fatalf("the ask is %s, want answered", got[0])
	}

	// The worker is woken for the reply, is shown its ask again and
	// answers it: the reply to meta is due 15 minutes later.
	if r := h.hook(workerPane, "wait", fixture(t, "stop", nil)); r.code != ExitRefused {
		t.Fatalf("wait: %+v", r)
	}
	h.prompt(workerPane)
	assertBlock(t, h.stopAgain(workerPane, "OK.").stdout, filedOnAsk(a, "meta"))
	h.stopAgain(workerPane, "DONE: the parser is built.")
	done := h.rows(`SELECT message_id, due FROM messages WHERE sender = 'w1' AND kind = 'reply'`)
	if len(done) != 1 || !strings.HasSuffix(done[0], "|2030-01-01T09:15:00Z") {
		t.Fatalf("the reply to meta %q, want one due 09:15", done)
	}
	r := strings.Split(done[0], "|")[0]

	closed := h.send(metaPane, "--re", r, "Merged.")
	if closed["kind"] != "note" || closed["to"] != "w1" || closed["wakes"] != false || closed["re"] != r || closed["due"] != nil {
		t.Fatalf("closing the reply sent %v, want a quiet note to w1", closed)
	}
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, r); got[0] != "closed" {
		t.Fatalf("the reply is %s, want closed", got[0])
	}

	refusals := map[string]struct{ pane, id string }{
		"a closed reply":       {metaPane, r},
		"an answered ask":      {metaPane, q},
		"a note":               {workerPane, closed["id"].(string)},
		"mail to another role": {leadPane, a["id"].(string)},
		"no such message":      {metaPane, "missing"},
	}
	for name, tc := range refusals {
		t.Run(name, func(t *testing.T) {
			before := h.rows(`SELECT count(*) FROM message_events`)
			h.env = map[string]string{"HERDR_PANE_ID": tc.pane}
			code, doc := h.result("mail", "send", "--re", tc.id, "x")
			h.env = nil
			assertError(t, code, doc, ExitRefused, "mail_invalid_re")
			if got := h.rows(`SELECT count(*) FROM message_events`); !reflect.DeepEqual(got, before) {
				t.Fatalf("a refused send changed the store")
			}
		})
	}
}

// A refused mail send or hook never opens a store of an older schema
// read-write: closing it so would remove the -wal and -shm files that a
// reader left.
func TestARefusedWriteLeavesAnOlderStore(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	storetest.Exec(t, h.storeRoot(), fmt.Sprintf(`DELETE FROM goose_db_version WHERE version_id = %d`, store.SchemaVersion))
	code, doc := h.result("status")
	assertError(t, code, doc, ExitError, "schema_unsupported")
	sidecars := func() []string {
		var got []string
		for _, ext := range []string{"-wal", "-shm"} {
			if _, err := os.Stat(filepath.Join(h.storeRoot(), store.FileName+ext)); err == nil {
				got = append(got, ext)
			}
		}
		return got
	}
	if got := sidecars(); len(got) != 2 {
		t.Fatalf("after the reader: %v, want -wal and -shm", got)
	}
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	code, doc = h.result("mail", "send", "--to", "w1", "--note", "x")
	assertError(t, code, doc, ExitError, "schema_unsupported")
	if r := h.start(workerPane); r.code != ExitError || !strings.Contains(r.stderr, "schema version") {
		t.Fatalf("start hook: %+v, want a store fault", r)
	}
	if got := sidecars(); len(got) != 2 {
		t.Fatalf("after the refused writes: %v, want -wal and -shm left", got)
	}
}

// A store of an older schema, such as one made by a build without mail, is
// not migrated, and the next action leaves the store as it is.
func TestAnOlderStoreIsReplacedNotMigrated(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	storetest.Exec(t, h.storeRoot(), fmt.Sprintf(`DELETE FROM goose_db_version WHERE version_id = %d`, store.SchemaVersion))
	code, doc := h.result("status")
	assertError(t, code, doc, ExitError, "schema_unsupported")
	next := doc["error"].(map[string]any)["next_action"].(string)
	if want := "Stop and report this to the user. Do not move the store files or run store init."; next != want {
		t.Fatalf("next_action = %q, want %q", next, want)
	}
}

func TestMailClose(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	first := h.send(metaPane, "--to", "w1", "--ask", "--due", "+30m", "Write the docs")["id"].(string)
	second := h.send(metaPane, "--to", "w1", "--ask", "--due", "+30m", "Then the tests")["id"].(string)

	// The recipient cannot close an ask: it answers it.
	h.env = map[string]string{"HERDR_PANE_ID": workerPane}
	code, doc := h.result("mail", "close", second, "parked")
	assertError(t, code, doc, ExitRefused, "mail_cannot_close")
	if next := doc["error"].(map[string]any)["next_action"]; next != "Answer it with 'herdarchy mail send --re "+second+" BODY'." {
		t.Fatalf("next_action = %q", next)
	}

	// Its sender withdraws it, with a note that wakes the recipient.
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	defer func() { h.env = nil }()
	if code := h.run("mail", "close", first, "Not", "needed."); code != ExitOK {
		t.Fatalf("exit %d, stderr %q", code, h.stderr.String())
	}
	notes := h.rows(`SELECT message_id FROM messages WHERE kind = 'note'`)
	if want := "closed " + first + "; sent note " + notes[0] + " from meta to w1\n"; h.stdout.String() != want {
		t.Fatalf("stdout %q, want %q", h.stdout.String(), want)
	}
	got := h.rows(`SELECT message_id, state FROM messages WHERE kind = 'ask' ORDER BY seq`)
	if want := []string{first + "|closed", second + "|sent"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("asks %q, want %q", got, want)
	}
	if got := h.rows(`SELECT body, wakes, re FROM messages WHERE kind = 'note'`); !reflect.DeepEqual(got, []string{"Not needed.|1|" + first}) {
		t.Fatalf("note %q", got)
	}
}
