package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// brokenSetup is a Herdarchy setup that the hooks report: private.toml
// names a local target, so the machine is set up for mail.
type brokenSetup struct {
	setup func(h *harness)
	pane  string
	// message is the line after "herdarchy mail hook STEP: ", with ROOT
	// for the state root; next is the next action.
	message, next string
}

// Next actions of the faults.
const (
	storeMissingNext = "Stop and report this to the user. Run 'herdarchy store init --target TARGET' for the local target only when the user confirms that this machine has no store yet."
	invalidRoleNext  = "Use a role name of 1 to 64 letters, digits, '.', '_' or '-' other than user and patrol; the caller's role is the active role bound to its pane."
)

// badNamePane holds an agent whose name is not a role name.
const badNamePane = "w1:p6"

// setupAgents lists the role w1 in workerPane, an agent named user in
// userPane and one with a space in its name in badNamePane.
const setupAgents = `{"result":{"type":"agent_list","agents":[
 {"name":"w1","pane_id":"w1:p2","tab_id":"w1:t2","agent_status":"working"},
 {"name":"user","pane_id":"w1:p5","tab_id":"w1:t5","agent_status":"idle"},
 {"name":"bad name","pane_id":"w1:p6","tab_id":"w1:t6","agent_status":"idle"}]}}`

// removeStore removes the store files and leaves the state root.
func removeStore(h *harness) {
	h.t.Helper()
	for _, name := range []string{"state.sqlite3", "state.sqlite3-wal", "state.sqlite3-shm"} {
		if err := os.Remove(filepath.Join(h.storeRoot(), name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			h.t.Fatal(err)
		}
	}
}

// A hook of a broken setup fails with exit 1, so that the user sees it: one
// line on standard error and the next action. It creates no state root.
func TestHooksOfABrokenSetupFail(t *testing.T) {
	cases := map[string]brokenSetup{
		"no state root": {func(h *harness) { h.config(soloConfig) }, workerPane,
			"no state root at ROOT", storeMissingNext},
		"no store": {func(h *harness) { h.config(soloConfig); h.init("solo"); removeStore(h) }, workerPane,
			"no store at ROOT/state.sqlite3", storeMissingNext},
		"reserved name": {func(h *harness) { h.config(soloConfig); h.init("solo") }, userPane,
			`"user" is a reserved name`, invalidRoleNext},
		"bad name": {func(h *harness) { h.config(soloConfig); h.init("solo") }, badNamePane,
			`"bad name" is not a role name: use 1 to 64 letters, digits, '.', '_' or '-', starting with a letter or digit`, invalidRoleNext},
	}
	for name, tc := range cases {
		for step := range fixtureOf {
			t.Run(name+" "+step, func(t *testing.T) {
				h := newHarness(t)
				tc.setup(h)
				h.answer(setupAgents, nil)
				_, rootErr := os.Stat(h.storeRoot())
				var extra []string
				if step == "wait" {
					extra = []string{"--for", "1ms"}
				}
				r := h.hook(tc.pane, step, fixture(t, fixtureOf[step], nil), extra...)
				want := hookResult{code: ExitError, stderr: "herdarchy mail hook " + step + ": " +
					strings.Replace(tc.message, "ROOT", h.storeRoot(), 1) + "\n" + tc.next + "\n"}
				if r != want {
					t.Fatalf("got %+v\nwant %+v", r, want)
				}
				if _, err := os.Stat(h.storeRoot()); errors.Is(rootErr, os.ErrNotExist) && !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("the hook created the state root %s (err %v)", h.storeRoot(), err)
				}
			})
		}
	}
}

// A machine that keeps patrol's Leads in private.toml and has no
// [deployment] table does not use mail, so its hooks do nothing, whatever
// the name of the agent.
func TestHooksOfAPatrolOnlyMachineDoNothing(t *testing.T) {
	for step := range fixtureOf {
		t.Run(step, func(t *testing.T) {
			h := newHarness(t)
			h.config("[patrol]\nleads = [\"w1\"]\n")
			h.answer(setupAgents, nil)
			var extra []string
			if step == "wait" {
				extra = []string{"--for", "1ms"}
			}
			for _, pane := range []string{workerPane, userPane, badNamePane} {
				if r := h.hook(pane, step, fixture(t, fixtureOf[step], nil), extra...); r != (hookResult{}) {
					t.Fatalf("pane %s: got %+v, want a silent exit 0", pane, r)
				}
			}
		})
	}
}
