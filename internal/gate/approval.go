package gate

import (
	"errors"
	"fmt"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// CheckOperationApproval verifies a keyed approval or the newest approval for
// an operation. requireAsk applies the additional keyed merge-ask invariants.
func CheckOperationApproval(s *store.Snapshot, key, suppliedKey, operation, headSHA string, requireAsk bool) (store.DecisionRecord, error) {
	key = strings.TrimSpace(key)
	if requireAsk && strings.TrimSpace(suppliedKey) != "" && strings.TrimSpace(suppliedKey) != key {
		return store.DecisionRecord{}, &store.Error{Code: store.CodeApprovalRequired,
			Err: fmt.Errorf("no approval for this PR: expected decision key %q, supplied key %q does not match", key, strings.TrimSpace(suppliedKey))}
	}
	if key == "" && !requireAsk {
		return s.CheckApprovalByOperation(operation, headSHA)
	}
	rec, err := s.CheckApproval(key, headSHA)
	if err != nil {
		var se *store.Error
		if requireAsk && errors.As(err, &se) && se.Code == store.CodeApprovalRequired {
			return store.DecisionRecord{}, &store.Error{Code: store.CodeApprovalRequired,
				Err: fmt.Errorf("no approval for this PR: no recorded approval for decision key %q", key)}
		}
		return store.DecisionRecord{}, err
	}
	if rec.Kind != store.DecisionApproval || !strings.EqualFold(strings.TrimSpace(rec.Operation), operation) {
		return store.DecisionRecord{}, &store.Error{Code: store.CodeApprovalRequired,
			Err: fmt.Errorf("approval key %q (kind=%s, operation=%q) does not authorize operation %q", key, rec.Kind, rec.Operation, operation)}
	}
	if requireAsk && strings.TrimSpace(rec.Prompt) == "" {
		return store.DecisionRecord{}, &store.Error{Code: store.CodeApprovalRequired,
			Err: fmt.Errorf("merge decision %q is missing its approval ask", key)}
	}
	return rec, nil
}
