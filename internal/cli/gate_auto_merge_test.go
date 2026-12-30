package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestGateAutoMergeEligibility(t *testing.T) {
	tests := []struct {
		name, repo                                    string
		files                                         []string
		adds, dels, limit                             int
		prEvidence, runEvidence, requireRun, metadata bool
		wantAllow                                     bool
		wantReason                                    string
	}{
		{name: "all checks pass", repo: "Example-Org/Example-Repo", files: []string{"app.txt"}, adds: 2, limit: 400, prEvidence: true, runEvidence: true, requireRun: true, metadata: true, wantAllow: true},
		{name: "docs do not need run", repo: "example-org/example-repo", files: []string{"docs/guide.md"}, adds: 2, limit: 400, prEvidence: true, requireRun: true, metadata: true, wantAllow: true},
		{name: "repo is not listed", repo: "other/repo", files: []string{"app.txt"}, adds: 2, limit: 400, prEvidence: true, runEvidence: true, requireRun: true, metadata: true, wantReason: "not listed"},
		{name: "denied path", repo: "example-org/example-repo", files: []string{"secrets/key"}, adds: 2, limit: 400, prEvidence: true, runEvidence: true, requireRun: true, metadata: true, wantReason: "deny_paths"},
		{name: "changed line limit", repo: "example-org/example-repo", files: []string{"app.txt"}, adds: 2, limit: 1, prEvidence: true, runEvidence: true, requireRun: true, metadata: true, wantReason: "exceed"},
		{name: "missing PR evidence", repo: "example-org/example-repo", files: []string{"app.txt"}, adds: 2, limit: 400, runEvidence: true, requireRun: true, metadata: true, wantReason: "PR evidence"},
		{name: "missing run evidence", repo: "example-org/example-repo", files: []string{"app.txt"}, adds: 2, limit: 400, prEvidence: true, requireRun: true, metadata: true, wantReason: "run evidence"},
		{name: "disabled run requirement", repo: "example-org/example-repo", files: []string{"app.txt"}, adds: 2, limit: 400, prEvidence: true, metadata: true, wantAllow: true},
		{name: "metadata unavailable", repo: "example-org/example-repo", files: []string{"app.txt"}, adds: 2, limit: 400, prEvidence: true, runEvidence: true, requireRun: true, wantReason: "metadata is unavailable"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fx := newMergeGateFixture(t)
			fx.h.config(soloConfig + fmt.Sprintf("\n[gate.auto_merge]\nrepos = [%q]\ndeny_paths = [%q]\nmax_changed_lines = %d\nrequire_live_evidence_for_code = %t\n", tc.repo, "secrets/**", tc.limit, tc.requireRun))
			fx.addReview(t, "feature/pr-head", fx.base, fx.head)
			if tc.metadata {
				fx.setAutoPR(tc.files, tc.adds, tc.dels)
			} else {
				fx.ghErr = errors.New("gh unavailable")
			}
			if tc.prEvidence {
				addAutoMergeEvidence(t, fx, store.EvidencePR, "https://github.com/example-org/example-repo/pull/7")
			}
			if tc.runEvidence {
				addAutoMergeEvidence(t, fx, store.EvidenceRun, "make check")
			}
			code, doc := fx.runGate()
			if tc.wantAllow {
				if code != ExitOK || doc["outcome"] != "ok" {
					t.Fatalf("expected auto-merge allowance, got exit=%d doc=%v", code, doc)
				}
				rows := fx.h.rows("SELECT detail FROM enforcer_events WHERE enforcer='auto_merge'")
				if len(rows) != 1 || !strings.Contains(rows[0], "example-org/example-repo") || !strings.Contains(rows[0], fx.head) || !strings.Contains(rows[0], "lines=2") || !strings.Contains(rows[0], "conditions=") {
					t.Fatalf("auto-merge audit = %v", rows)
				}
				return
			}
			assertError(t, code, doc, ExitRefused, store.CodeApprovalRequired)
			if !strings.Contains(doc["error"].(map[string]any)["message"].(string), tc.wantReason) {
				t.Fatalf("refusal = %v, want reason %q", doc["error"], tc.wantReason)
			}
		})
	}
}

func (f *mergeGateFixture) setAutoPR(paths []string, additions, deletions int) {
	files := make([]map[string]string, len(paths))
	for i, name := range paths {
		files[i] = map[string]string{"path": name}
	}
	f.ghJSON, _ = json.Marshal(map[string]any{
		"headRefName": "feature/pr-head", "headRefOid": f.head,
		"url":       "https://github.com/example-org/example-repo/pull/7",
		"additions": additions, "deletions": deletions, "changedFiles": len(paths), "files": files,
	})
	f.ghErr = nil
}

func addAutoMergeEvidence(t *testing.T, f *mergeGateFixture, kind, target string) {
	t.Helper()
	if err := store.Write(context.Background(), filepath.Join(f.h.stateHome, "herdarchy"), store.Seed{Target: "solo", MachineID: "local"}, f.h.now(), func(tx *store.Tx) error {
		_, err := tx.RecordEvidence(store.EvidenceRecord{Role: store.Meta, Kind: kind, Target: target, HeadSHA: f.head, Status: store.EvidencePass, Summary: "passed"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
