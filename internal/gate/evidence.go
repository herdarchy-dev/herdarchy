// Package gate contains deterministic prerequisite checks shared by CLI gates
// and hooks.
package gate

import (
	"fmt"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// CheckDoneEvidenceInTx refuses completion of the open ask while a prerequisite
// is unsatisfied or changed, and enforces the real-target evidence gate for
// tracked implementation roles: the evidence must have seen the same prerequisites.
func CheckDoneEvidenceInTx(tx *store.Tx, role string, ask *store.Message, isImpl bool, headSHA string) error {
	refs, err := tx.DepRefs(ask)
	if err != nil {
		return err
	}
	if _, err := tx.TransitiveDepsFingerprint(refs...); err != nil {
		return err
	}
	if !isImpl {
		return nil
	}
	headSHA = strings.TrimSpace(headSHA)
	if headSHA == "" {
		return &store.Error{
			Code: store.CodeEvidenceMissing,
			Err:  fmt.Errorf("DONE refused for %s: could not resolve git HEAD for implementation worktree", role),
		}
	}
	ok, ev, err := tx.HasFreshEvidence(role, ask.TaskID, headSHA)
	if err != nil || ok && len(refs) == 0 {
		return err
	}
	if ok {
		return tx.VerifyDepsSnapshot(ev.DepsFingerprint, refs...)
	}
	return &store.Error{
		Code: store.CodeEvidenceMissing,
		Err:  fmt.Errorf("DONE refused for %s: no fresh passing or waived evidence recorded for HEAD %s", role, shortSHA(headSHA)),
	}
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
