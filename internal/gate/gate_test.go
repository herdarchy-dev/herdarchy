package gate

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

var gateSeed = store.Seed{Target: "test", MachineID: "test"}

func TestCheckDoneEvidenceInTx(t *testing.T) {
	root := storetest.Root(t)
	storetest.Init(t, root, gateSeed)
	now := time.Now()
	ask := &store.Message{TaskID: "task"}
	if err := store.Write(context.Background(), root, gateSeed, now, func(tx *store.Tx) error {
		if err := CheckDoneEvidenceInTx(tx, "worker", ask, false, ""); err != nil {
			return err
		}
		err := CheckDoneEvidenceInTx(tx, "worker", ask, true, "")
		var se *store.Error
		if !errors.As(err, &se) || se.Code != store.CodeEvidenceMissing {
			return fmt.Errorf("unresolved implementation HEAD: got %v", err)
		}
		err = CheckDoneEvidenceInTx(tx, "worker", ask, true, "missing")
		if !errors.As(err, &se) || se.Code != store.CodeEvidenceMissing {
			return fmt.Errorf("missing evidence: got %v", err)
		}
		_, err = tx.RecordEvidence(store.EvidenceRecord{Role: "worker", TaskID: "task", Kind: store.EvidenceRun, HeadSHA: "head", Status: store.EvidencePass})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Write(context.Background(), root, gateSeed, now.Add(time.Second), func(tx *store.Tx) error {
		return CheckDoneEvidenceInTx(tx, "worker", ask, true, "head")
	}); err != nil {
		t.Fatal(err)
	}
}

type gateRunner struct{ changed bool }

func (r gateRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name != "git" {
		return nil, fmt.Errorf("unexpected command %q", name)
	}
	a := strings.Join(args, " ")
	switch {
	case strings.Contains(a, "rev-parse --abbrev-ref HEAD"):
		return []byte("feature"), nil
	case strings.Contains(a, "rev-parse --verify --quiet main"):
		return []byte("target-base"), nil
	case strings.Contains(a, "merge-base main new-head"):
		return []byte("target-base"), nil
	case strings.Contains(a, "rev-list --merges --count"):
		return []byte("0"), nil
	case strings.Contains(a, "rev-list --count"):
		return []byte("1"), nil
	case strings.Contains(a, "range-diff"):
		if r.changed {
			return []byte("1: abcdef0 ! 1: 1234567 subject\n"), nil
		}
		return []byte("1: abcdef0 = 1: 1234567 subject\n"), nil
	default:
		return nil, fmt.Errorf("unexpected git args %q", a)
	}
}

func reviewStore(t *testing.T, rec store.ReviewRecord) string {
	t.Helper()
	root := storetest.Root(t)
	storetest.Init(t, root, gateSeed)
	if err := store.Write(context.Background(), root, gateSeed, time.Now(), func(tx *store.Tx) error {
		_, err := tx.RecordReview(rec)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestVerifyAcceptedReviewOrRangeDiff(t *testing.T) {
	base := store.ReviewRecord{GitCommonDir: "/repo/.git", Branch: "feature", Backend: "test", BaseSHA: "target-base", HeadSHA: "new-head", Verdict: store.VerdictAccept}
	t.Run("exact accept and target base", func(t *testing.T) {
		root := reviewStore(t, base)
		if _, carried, err := VerifyAcceptedReviewOrRangeDiff(context.Background(), gateRunner{}, root, gateSeed, "/repo/.git", "/repo", "feature", "main", "new-head", "", false); err != nil || carried {
			t.Fatalf("exact review: carried=%v err=%v", carried, err)
		}
	})
	for _, tc := range []struct {
		name, head, verdict, base string
		changed, wantCarry        bool
	}{
		{"reject", "new-head", store.VerdictReject, "target-base", false, false},
		{"wrong exact base", "new-head", store.VerdictAccept, "other-base", false, false},
		{"unchanged rebase", "old-head", store.VerdictAccept, "old-base", false, true},
		{"changed rebase", "old-head", store.VerdictAccept, "old-base", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := base
			rec.HeadSHA, rec.BaseSHA, rec.Verdict = tc.head, tc.base, tc.verdict
			root := reviewStore(t, rec)
			_, carried, err := VerifyAcceptedReviewOrRangeDiff(context.Background(), gateRunner{changed: tc.changed}, root, gateSeed, "/repo/.git", "/repo", "feature", "main", "new-head", "", false)
			if tc.wantCarry {
				if err != nil || !carried {
					t.Fatalf("expected carry-over, carried=%v err=%v", carried, err)
				}
				return
			}
			var re *ReviewError
			if !errors.As(err, &re) {
				t.Fatalf("expected review refusal, got %v", err)
			}
		})
	}
}

type storedFamilyRunner struct {
	trailers string
	repo     string
	noBase   bool
	calls    *[]string
}

func (r storedFamilyRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	joined := strings.Join(args, " ")
	if r.calls != nil {
		*r.calls = append(*r.calls, joined)
	}
	if name != "git" {
		return nil, fmt.Errorf("unexpected command %q", name)
	}
	switch {
	case strings.Contains(joined, "merge-base main new-head"), strings.Contains(joined, "merge-base target-base new-head"):
		if r.noBase {
			return nil, errors.New("no merge base")
		}
		return []byte("target-base\n"), nil
	case strings.Contains(joined, "rev-parse --show-toplevel"):
		return []byte(r.repo + "\n"), nil
	case strings.Contains(joined, "rev-list --merges --count"):
		return []byte("0\n"), nil
	case strings.Contains(joined, "rev-list --count old-base..old-head"), strings.Contains(joined, "rev-list --count target-base..new-head"):
		return []byte("1\n"), nil
	case strings.Contains(joined, "range-diff"):
		return []byte("1: abcdef0 = 1: 1234567 subject\n"), nil
	case strings.Contains(joined, " log "):
		return []byte(r.trailers), nil
	default:
		return nil, fmt.Errorf("unexpected git args %q", joined)
	}
}

func TestVerifyStoredReviewFamily(t *testing.T) {
	base := store.ReviewRecord{GitCommonDir: "/repo/.git", Branch: "feature", Backend: "codex", BaseSHA: "target-base", HeadSHA: "new-head", Verdict: store.VerdictAccept}
	for _, tc := range []struct {
		name, backend, trailers, code string
		noBase, carry                 bool
	}{
		{"same family", "codex", "Writer <noreply@openai.com>", "review_same_family", false, false},
		{"unknown implementer", "codex", "", "review_family_unknown", false, false},
		{"unknown reviewer", "mystery", "Writer <noreply@anthropic.com>", "review_family_unknown", false, false},
		{"unavailable merge base", "codex", "Writer <noreply@openai.com>", "review_family_unavailable", true, false},
		{"carry-over same family", "codex", "Writer <noreply@openai.com>", "review_same_family", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := base
			rec.Backend = tc.backend
			if tc.carry {
				rec.BaseSHA, rec.HeadSHA = "old-base", "old-head"
			}
			root := reviewStore(t, rec)
			repo := t.TempDir()
			_, carried, err := VerifyAcceptedReviewOrRangeDiff(context.Background(), storedFamilyRunner{trailers: tc.trailers, repo: repo, noBase: tc.noBase}, root, gateSeed, "/repo/.git", repo, "feature", "main", "new-head", "", true)
			var re *ReviewError
			if !errors.As(err, &re) || re.Code != tc.code {
				t.Fatalf("error = %v, want %s", err, tc.code)
			}
			if tc.carry && carried {
				t.Fatal("refused carry-over reported as accepted")
			}
		})
	}
	t.Run("different family carry-over", func(t *testing.T) {
		rec := base
		rec.BaseSHA, rec.HeadSHA = "old-base", "old-head"
		root := reviewStore(t, rec)
		repo := t.TempDir()
		_, carried, err := VerifyAcceptedReviewOrRangeDiff(context.Background(), storedFamilyRunner{trailers: "Writer <noreply@anthropic.com>", repo: repo}, root, gateSeed, "/repo/.git", repo, "feature", "main", "new-head", "", true)
		if err != nil || !carried {
			t.Fatalf("different-family carry-over: carried=%v err=%v", carried, err)
		}
	})
	t.Run("current HEAD families include later contributors", func(t *testing.T) {
		root := reviewStore(t, base)
		repo := t.TempDir()
		_, _, err := VerifyAcceptedReviewOrRangeDiff(context.Background(), storedFamilyRunner{trailers: "Writer <noreply@anthropic.com>\x1fSecond <noreply@openai.com>", repo: repo}, root, gateSeed, "/repo/.git", repo, "feature", "main", "new-head", "", true)
		var re *ReviewError
		if !errors.As(err, &re) || re.Code != "review_same_family" {
			t.Fatalf("second current-HEAD family was ignored: %v", err)
		}
	})
	t.Run("setting off runs no family Git commands", func(t *testing.T) {
		root := reviewStore(t, base)
		var calls []string
		repo := t.TempDir()
		if _, _, err := VerifyAcceptedReviewOrRangeDiff(context.Background(), storedFamilyRunner{trailers: "Writer <noreply@openai.com>", repo: repo, calls: &calls}, root, gateSeed, "/repo/.git", repo, "feature", "main", "new-head", "", false); err != nil {
			t.Fatal(err)
		}
		if len(calls) != 1 || !strings.Contains(calls[0], "merge-base main new-head") {
			t.Fatalf("Git commands with setting off = %v", calls)
		}
	})
}

func TestCheckOperationApproval(t *testing.T) {
	root := storetest.Root(t)
	storetest.Init(t, root, gateSeed)
	if err := store.Write(context.Background(), root, gateSeed, time.Now(), func(tx *store.Tx) error {
		_, err := tx.RecordDecision(store.DecisionRecord{DecisionKey: "deploy", Kind: store.DecisionApproval, Operation: "deploy", HeadSHA: "head", Prompt: "deploy?", Answer: "yes"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Read(context.Background(), root, func(s *store.Snapshot) error {
		if _, err := CheckOperationApproval(s, "deploy", "", "deploy", "head", false); err != nil {
			return err
		}
		if _, err := CheckOperationApproval(s, "", "", "deploy", "head", false); err != nil {
			return err
		}
		_, err := CheckOperationApproval(s, "deploy", "other", "deploy", "head", true)
		var se *store.Error
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			return fmt.Errorf("mismatched supplied key: got %v", err)
		}
		_, err = CheckOperationApproval(s, "deploy", "", "apply", "head", false)
		if !errors.As(err, &se) || se.Code != store.CodeApprovalRequired {
			return fmt.Errorf("mismatched operation: got %v", err)
		}
		_, err = CheckOperationApproval(s, "deploy", "", "deploy", "other-head", false)
		if !errors.As(err, &se) || se.Code != store.CodeApprovalStaleHead {
			return fmt.Errorf("stale approval HEAD: got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
