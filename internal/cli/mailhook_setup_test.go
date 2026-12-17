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

// storeMissingNext is the next action for store_missing.
const storeMissingNext = "Stop and report this to the user. Run 'herdarchy store init --target TARGET' for the local target only when the user confirms that this machine has no store yet."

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
	}
	for name, tc := range cases {
		for step := range fixtureOf {
			t.Run(name+" "+step, func(t *testing.T) {
				h := newHarness(t)
				tc.setup(h)
				h.answer(mailAgents, nil)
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
