package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	gatecore "github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/review"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func newDecisionCmd(env Env) *cobra.Command {
	return newParent("decision", "Register, record, and verify user decisions and HEAD-bound approvals",
		newDecisionAskCmd(env),
		newDecisionRecordCmd(env),
		newDecisionCheckCmd(env),
		newDecisionListCmd(env),
	)
}

func newDecisionAskCmd(env Env) *cobra.Command {
	var key, kind, repoRef, operation, headSHA, cwd, supersedeReason, messageID string
	var after []string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "ask --key KEY [--kind question|approval|ruling] [--operation OP] [--head SHA] [--supersede REASON] [--after REF...] PROMPT...",
		Short: "Register a question or approval ask (refuses duplicates and unverified merge asks)",
		Args:  cobra.MinimumNArgs(1),
		PreRunE: func(_ *cobra.Command, _ []string) error {
			for _, ref := range after {
				if strings.TrimSpace(ref) == "" {
					return errors.New("--after refs must not be empty")
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(key) == "" {
				return errors.New("--key must not be empty")
			}
			return done(runDecisionAsk(cmd.Context(), env, store.DecisionRecord{
				DecisionKey:     key,
				Kind:            kind,
				RepoRef:         repoRef,
				Operation:       operation,
				HeadSHA:         headSHA,
				Prompt:          strings.Join(args, " "),
				SupersedeReason: supersedeReason,
				MessageID:       messageID,
			}, after, cwd, asJSON))
		},
	}
	cmd.Flags().StringVar(&key, "key", "", "stable unique decision key (e.g. repo:pr-42:merge or topic:ca-policy)")
	cmd.Flags().StringVar(&kind, "kind", store.DecisionQuestion, "decision kind: question, approval, or ruling")
	cmd.Flags().StringVar(&repoRef, "repo", "", "repository or PR reference")
	cmd.Flags().StringVar(&operation, "operation", "", "operation gated by this decision (e.g. merge, deploy, apply)")
	cmd.Flags().StringVar(&headSHA, "head", "", "git HEAD SHA to bind this decision to")
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository directory to read HEAD SHA from if --head is omitted")
	cmd.Flags().StringVar(&supersedeReason, "supersede", "", "explicit reason to reopen an already-answered decision")
	cmd.Flags().StringVar(&messageID, "message-id", "", "optional herdarchy mail message ID linked to this ask")
	cmd.Flags().StringArrayVar(&after, "after", nil, "dependency reference that must be satisfied before this decision is asked (repeatable)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runDecisionAsk(ctx context.Context, env Env, in store.DecisionRecord, after []string, cwd string, asJSON bool) int {
	r := reply{command: "decision ask", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	if strings.TrimSpace(in.HeadSHA) == "" && (cwd != "" || strings.EqualFold(strings.TrimSpace(in.Operation), "merge")) {
		in.HeadSHA = resolveGitHead(ctx, env.Runner, cwd)
	}
	if strings.EqualFold(strings.TrimSpace(in.Operation), "merge") {
		wf, workflowEnabled, err := workflowFor(ctx, env, d, "", env.Getenv("HERDR_PANE_ID"), cwd, in.HeadSHA)
		if err != nil {
			r.failure = storeFailure(err)
			return report(env, asJSON, r)
		}
		if workflowEnabled {
			if in.HeadSHA == "" {
				in.HeadSHA = wf.headSHA
			}
			in.GitCommonDir = wf.gitCommonDir
			in.ReviewVerified = wf.reviewVerified
			if d.cfg.Review.RequireDifferentFamily && wf.reviewCheckErr != nil {
				r.failure = reviewGateFailure(wf.reviewCheckErr)
				return report(env, asJSON, r)
			}
			if err := gatecore.CheckWorkflowBeforeMergeAsk(wf.view); err != nil {
				r.failure = storeFailure(err)
				return report(env, asJSON, r)
			}
			if wf.reviewCheckErr != nil {
				r.failure = reviewGateFailure(wf.reviewCheckErr)
				return report(env, asJSON, r)
			}
		} else if in.HeadSHA != "" {
			commonDir, commonErr := review.ResolveGitCommonDir(ctx, env.Runner, cwd)
			if d.cfg.Review.RequireDifferentFamily && (commonErr != nil || commonDir == "") {
				r.failure = reviewGateFailure(gatecore.ReviewFamilyUnavailableError("cannot resolve the Git common directory"))
				return report(env, asJSON, r)
			}
			if commonErr == nil && commonDir != "" {
				in.GitCommonDir = commonDir
				_, carriedOver, err := gatecore.VerifyAcceptedReviewOrRangeDiff(ctx, env.Runner, d.root, d.seed(), commonDir, cwd, "", "", in.HeadSHA, env.Getenv("HERDR_PANE_ID"), d.cfg.Review.RequireDifferentFamily)
				if err != nil {
					r.failure = reviewGateFailure(err)
					return report(env, asJSON, r)
				} else if carriedOver || d.cfg.Review.RequireDifferentFamily {
					in.ReviewVerified = true
				}
			}
		}
	}
	var rec store.DecisionRecord
	actor := "operator"
	if len(after) > 0 {
		if role, f := callerRole(ctx, env); f == nil && role != "" {
			actor = role
		}
	}
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		for _, ref := range after {
			provider, err := store.ParseDepRef(ref)
			if err != nil {
				return err
			}
			if _, err := tx.AddDepEdge(store.DepEdge{
				Consumer:  store.DepRef{Kind: "decision", Value: in.DecisionKey},
				Provider:  provider,
				Condition: "complete",
				CreatedBy: actor,
			}); err != nil {
				return err
			}
		}
		var err error
		rec, err = tx.AskDecision(in)
		return err
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "decision %s (%s) OPEN head=%s\n", rec.DecisionKey, rec.Kind, shortSHA(rec.HeadSHA))
		return err
	}
	return report(env, asJSON, r)
}

func newDecisionRecordCmd(env Env) *cobra.Command {
	var key, kind, repoRef, operation, headSHA, cwd, prompt, messageID string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "record --key KEY [--head SHA] ANSWER...",
		Short: "Record the user's answer or approval bound to the exact HEAD SHA",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(key) == "" {
				return errors.New("--key must not be empty")
			}
			return done(runDecisionRecord(cmd.Context(), env, store.DecisionRecord{
				DecisionKey: key,
				Kind:        kind,
				RepoRef:     repoRef,
				Operation:   operation,
				HeadSHA:     headSHA,
				Prompt:      prompt,
				Answer:      strings.Join(args, " "),
				MessageID:   messageID,
			}, cwd, asJSON))
		},
	}
	cmd.Flags().StringVar(&key, "key", "", "stable unique decision key")
	cmd.Flags().StringVar(&kind, "kind", "", "decision kind: question, approval, or ruling")
	cmd.Flags().StringVar(&repoRef, "repo", "", "repository or PR reference")
	cmd.Flags().StringVar(&operation, "operation", "", "operation gated by this decision")
	cmd.Flags().StringVar(&headSHA, "head", "", "git HEAD SHA this approval is bound to")
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository directory to read HEAD SHA from if --head is omitted")
	cmd.Flags().StringVar(&prompt, "prompt", "", "original prompt if recording directly")
	cmd.Flags().StringVar(&messageID, "message-id", "", "optional herdarchy mail message ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runDecisionRecord(ctx context.Context, env Env, in store.DecisionRecord, cwd string, asJSON bool) int {
	r := reply{command: "decision record", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	if in.HeadSHA == "" && cwd != "" {
		in.HeadSHA = resolveGitHead(ctx, env.Runner, cwd)
	}
	var rec store.DecisionRecord
	err := writeAndWake(ctx, env, d, env.Now(), wakeOpts{}, func(tx *store.Tx) error {
		var werr error
		rec, werr = tx.RecordDecision(in)
		return werr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "decision %s ANSWERED head=%s answer=%q\n", rec.DecisionKey, shortSHA(rec.HeadSHA), rec.Answer)
		return err
	}
	return report(env, asJSON, r)
}

func newDecisionCheckCmd(env Env) *cobra.Command {
	var key, headSHA, cwd string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check --key KEY [--head SHA] [--cwd PATH]",
		Short: "Verify an approval exists and strictly matches current HEAD",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if strings.TrimSpace(key) == "" {
				return errors.New("--key must not be empty")
			}
			return done(runDecisionCheck(cmd.Context(), env, key, headSHA, cwd, asJSON))
		},
	}
	cmd.Flags().StringVar(&key, "key", "", "decision key to verify")
	cmd.Flags().StringVar(&headSHA, "head", "", "current git HEAD SHA (auto-detected from --cwd if omitted)")
	cmd.Flags().StringVar(&cwd, "cwd", "", "git repository directory to read HEAD SHA from if --head is omitted")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runDecisionCheck(ctx context.Context, env Env, key, headSHA, cwd string, asJSON bool) int {
	r := reply{command: "decision check", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	if strings.TrimSpace(headSHA) == "" {
		headSHA = resolveGitHead(ctx, env.Runner, cwd)
	}
	var rec store.DecisionRecord
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var rerr error
		rec, rerr = s.CheckApproval(key, headSHA)
		return rerr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, rec
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "approval %s OK head=%s answer=%q\n", rec.DecisionKey, shortSHA(rec.HeadSHA), rec.Answer)
		return err
	}
	return report(env, asJSON, r)
}

func newDecisionListCmd(env Env) *cobra.Command {
	var status string
	var limit int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list [--status open|answered|superseded]",
		Short: "List stored decisions and approvals",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runDecisionList(cmd.Context(), env, status, limit, asJSON))
		},
	}
	cmd.Flags().StringVar(&status, "status", "", "filter by status: open, answered, or superseded")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum rows to return")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runDecisionList(ctx context.Context, env Env, status string, limit int, asJSON bool) int {
	r := reply{command: "decision list", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var list []store.DecisionRecord
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var rerr error
		list, rerr = s.ListDecisions(status, limit)
		return rerr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if list == nil {
		list = []store.DecisionRecord{}
	}
	r.outcome = OutcomeOK
	r.data = map[string]any{"decisions": list}
	r.human = func(w io.Writer) error {
		if len(list) == 0 {
			_, err := fmt.Fprintln(w, "no decisions recorded")
			return err
		}
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		if _, err := fmt.Fprintln(tw, "UPDATED\tSTATUS\tKIND\tKEY\tHEAD\tANSWER"); err != nil {
			return err
		}
		for _, rec := range list {
			if _, err := fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
				rec.UpdatedAt.UTC().Format(patrol.DueLayout), rec.Status, rec.Kind, rec.DecisionKey, shortSHA(rec.HeadSHA), rec.Answer); err != nil {
				return err
			}
		}
		return tw.Flush()
	}
	return report(env, asJSON, r)
}
