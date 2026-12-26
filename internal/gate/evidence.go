// Package gate contains deterministic prerequisite checks shared by CLI gates
// and hooks.
package gate

import (
	"fmt"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// CheckDoneEvidenceInTx enforces the real-target evidence gate for tracked
// implementation roles reporting completion on an open ask.
func CheckDoneEvidenceInTx(tx *store.Tx, role, taskID string, isImpl bool, headSHA string) error {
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
	ok, _, err := tx.HasFreshEvidence(role, taskID, headSHA)
	if err != nil {
		return err
	}
	if ok {
		return nil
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
