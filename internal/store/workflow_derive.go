package store

import (
	"errors"
	"fmt"
	"strings"
)

const (
	WorkflowImplReview   = "impl-review"
	WorkflowImplReviewPR = "impl-review-pr"
	DefaultMaxRework     = 3
)

type WorkflowView struct {
	Template    string `json:"template"`
	Stage       string `json:"stage"`
	ReworkCount int    `json:"rework_count"`
	MaxRework   int    `json:"max_rework"`
	HeadSHA     string `json:"head_sha,omitempty"`
	NextAction  string `json:"next_action,omitempty"`
}

// DeriveRoleWorkflow calculates a role's stage from current HEAD records.
func (s *Snapshot) DeriveRoleWorkflow(role RoleRecord, common, branch, head string, carried bool) (WorkflowView, error) {
	v := WorkflowView{Template: role.Workflow, HeadSHA: strings.TrimSpace(head), MaxRework: role.MaxRework}
	if v.MaxRework == 0 {
		v.MaxRework = DefaultMaxRework
	}
	if role.Workflow == "" {
		return v, nil
	}
	common, branch = strings.TrimSpace(common), strings.TrimSpace(branch)
	var answered bool
	if err := s.tx.QueryRowContext(s.ctx, `SELECT (SELECT count(*) FROM reviews WHERE git_common_dir=? AND branch=? AND verdict='REJECT' AND created_at>=?), COALESCE((SELECT state='answered' FROM messages WHERE sender=? AND recipient=? AND kind='ask' AND re IS NULL AND sent_at>=? ORDER BY seq DESC LIMIT 1),0)`, common, branch, role.CreatedAt, role.ParentRole, role.Role, role.CreatedAt).Scan(&v.ReworkCount, &answered); err != nil {
		return v, err
	}
	if role.State != RoleActive || answered {
		v.Stage = "done"
	} else if v.MaxRework > 0 && v.ReworkCount >= v.MaxRework {
		v.Stage = "escalated"
	} else {
		verified, err := s.workflowHasEvidence(v.HeadSHA, "kind IN ('run','waiver') AND status IN ('pass','waived')")
		if err != nil {
			return v, err
		}
		reviewed := carried
		if !reviewed && common != "" && v.HeadSHA != "" {
			r, ok, err := s.LatestReviewForHead(common, v.HeadSHA)
			if err != nil {
				return v, err
			}
			if ok && r.Verdict == VerdictAccept {
				reviewed, err = workflowDepsValid(s.VerifyReviewDeps(r.DepsFingerprint, role.PaneID))
				if err != nil {
					return v, err
				}
			}
		}
		if !verified {
			v.Stage = "implement"
		} else if !reviewed {
			v.Stage = "verified"
		} else if role.Workflow == WorkflowImplReview {
			v.Stage = "reviewed"
		} else {
			green, err := s.workflowHasEvidence(v.HeadSHA, "kind='pr' AND status='pass'")
			if err != nil {
				return v, err
			}
			if !green {
				v.Stage = "reviewed"
			} else {
				approved, err := s.workflowHasMergeApproval(v.HeadSHA)
				if err != nil {
					return v, err
				}
				if approved {
					v.Stage = "merge_approval"
				} else {
					v.Stage = "pr_green"
				}
			}
		}
	}
	v.NextAction = map[string]string{"implement": "herdarchy evidence run", "verified": "herdarchy review", "reviewed": "herdarchy evidence pr", "pr_green": "herdarchy decision ask --operation merge", "merge_approval": "Report DONE", "escalated": "Wait for parent role direction"}[v.Stage]
	if v.Stage == "reviewed" && role.Workflow == WorkflowImplReview {
		v.NextAction = "Report DONE"
	}
	return v, nil
}

func (s *Snapshot) workflowHasEvidence(head, condition string) (bool, error) {
	if head == "" {
		return false, nil
	}
	rows, err := s.tx.QueryContext(s.ctx, `SELECT evidence_id,task_id,role,kind,target,head_sha,status,summary,output_hash,artifact_path,created_at,deps_fingerprint FROM evidence WHERE head_sha=? AND `+condition, head)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		ev, err := scanEvidence(rows)
		if err != nil {
			return false, err
		}
		if ok, err := workflowDepsValid(s.VerifyEvidenceDeps(ev)); err != nil || ok {
			return ok, err
		}
	}
	return false, rows.Err()
}

func (s *Snapshot) workflowHasMergeApproval(head string) (bool, error) {
	if head == "" {
		return false, nil
	}
	rows, err := s.tx.QueryContext(s.ctx, `SELECT decision_key,answer,deps_fingerprint FROM decisions WHERE lower(operation)='merge' AND head_sha=? AND status='answered' ORDER BY updated_at DESC,rowid DESC`, head)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var key, answer, fingerprint string
		if err := rows.Scan(&key, &answer, &fingerprint); err != nil {
			return false, err
		}
		if answer != "" && !isDeniedAnswer(answer) {
			ok, err := workflowDepsValid(s.VerifyDepsSnapshot(fingerprint, decisionRefs(key)...))
			if err != nil || ok {
				return ok, err
			}
		}
	}
	return false, rows.Err()
}

func workflowDepsValid(err error) (bool, error) {
	if err == nil {
		return true, nil
	}
	var e *Error
	if errors.As(err, &e) && (e.Code == CodeDepStale || e.Code == CodeDepUnsatisfied) {
		return false, nil
	}
	return false, err
}

func (t *Tx) SendWorkflowEscalationNote(role, parent, head string) (bool, error) {
	if head == "" {
		head = "unresolved"
	}
	body := fmt.Sprintf("Workflow for %s at HEAD %s reached its rework limit; parent direction is needed.", role, head)
	var exists bool
	if err := t.tx.QueryRowContext(t.ctx, `SELECT EXISTS(SELECT 1 FROM messages WHERE sender=? AND recipient=? AND kind='note' AND body=?)`, role, parent, body).Scan(&exists); err != nil {
		return false, err
	}
	if exists {
		return false, nil
	}
	_, err := t.Send(Message{From: role, To: parent, Kind: KindNote, Body: body, Wakes: true}, "workflow")
	return err == nil, err
}
