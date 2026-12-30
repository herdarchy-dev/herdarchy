package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/vcs"
	"github.com/spf13/cobra"
)

func newDepCmd(env Env) *cobra.Command {
	return newParent("dep", "Add, remove, check, inspect, and evaluate dependency edges", newDepAddCmd(env), newDepCheckCmd(env), newDepRmCmd(env), newDepListCmd(env), newDepEvalCmd(env))
}
func newDepAddCmd(env Env) *cobra.Command {
	var consumer, provider string
	var asJSON bool
	run := func(c *cobra.Command, _ []string) error {
		return done(runDepAdd(c.Context(), env, consumer, provider, asJSON))
	}
	cmd := &cobra.Command{Use: "add --consumer REF --provider REF", Short: "Add a dependency edge", Long: "Add a dependency edge. References use ask:ID, task:ID, decision:KEY, evidence:ID, evidence:KIND:TARGET, or pr:OWNER/REPO#N. Evaluate pending PR references with 'herdarchy dep eval'.", Args: cobra.NoArgs, RunE: run}
	cmd.Flags().StringVar(&consumer, "consumer", "", "dependency consumer reference")
	cmd.Flags().StringVar(&provider, "provider", "", "prerequisite provider reference")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}
func depFailure(env Env, command string, asJSON bool, f *failure) int {
	return report(env, asJSON, reply{command: command, outcome: OutcomeError, failure: f})
}
func runDepAdd(ctx context.Context, env Env, consumer, provider string, asJSON bool) int {
	c, err := store.ParseDepRef(consumer)
	p, providerErr := store.ParseDepRef(provider)
	if err == nil {
		err = providerErr
	}
	if err != nil {
		return depFailure(env, "dep add", asJSON, storeFailure(err))
	}
	d, f := loadDeployment(env)
	if f != nil {
		return depFailure(env, "dep add", asJSON, f)
	}
	createdBy := "operator"
	if role, f := callerRole(ctx, env); f == nil {
		createdBy = role
	}
	var edge store.DepEdge
	err = writeAndWake(ctx, env, d, env.Now(), wakeOpts{afterSlots: func(tx *store.Tx) error { return tx.RefreshDepEdge(&edge) }}, func(tx *store.Tx) error {
		edge, err = tx.AddDepEdge(store.DepEdge{Consumer: c, Provider: p, Condition: "complete", CreatedBy: createdBy})
		return err
	})
	if err != nil {
		return depFailure(env, "dep add", asJSON, storeFailure(err))
	}
	out := depEdgeJSON(edge)
	r := reply{command: "dep add", outcome: OutcomeOK, data: map[string]any{"edge": out}, human: func(w io.Writer) error { _, err := fmt.Fprintln(w, "added dependency", out["id"]); return err }}
	return report(env, asJSON, r)
}

type depCheckResult struct {
	Ref         string `json:"ref"`
	Status      string `json:"status"`
	Fingerprint string `json:"fingerprint"`
}

func newDepCheckCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "check REF",
		Short: "Check a reference's prerequisites and recorded snapshot",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runDepCheck(cmd.Context(), env, args[0], asJSON))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runDepCheck(ctx context.Context, env Env, ref string, asJSON bool) int {
	parsed, err := store.ParseDepRef(ref)
	if err != nil {
		return depFailure(env, "dep check", asJSON, storeFailure(err))
	}
	d, f := loadDeployment(env)
	if f != nil {
		return depFailure(env, "dep check", asJSON, f)
	}
	result := depCheckResult{Ref: parsed.String(), Status: "healthy"}
	err = store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var err error
		result.Fingerprint, err = s.TransitiveDepsFingerprint(parsed.String())
		if err != nil {
			return err
		}
		switch parsed.Kind {
		case "decision":
			rec, found, err := s.GetDecision(parsed.Value)
			if err != nil || !found {
				return err
			}
			return s.VerifyDepsSnapshot(rec.DepsFingerprint, "decision:"+rec.DecisionKey)
		case "evidence":
			rec, found, err := s.GetEvidence(parsed.Value)
			if err != nil || !found {
				return err
			}
			return s.VerifyEvidenceDeps(rec)
		default:
			return nil
		}
	})
	if err != nil {
		return depFailure(env, "dep check", asJSON, storeFailure(err))
	}
	r := reply{command: "dep check", outcome: OutcomeOK, data: result, human: func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "%s prerequisites healthy\n", result.Ref)
		return err
	}}
	return report(env, asJSON, r)
}

func newDepRmCmd(env Env) *cobra.Command {
	var asJSON bool
	run := func(c *cobra.Command, args []string) error { return done(runDepRm(c.Context(), env, args[0], asJSON)) }
	cmd := &cobra.Command{Use: "rm EDGE_ID", Short: "Remove a dependency edge by ID", Args: cobra.ExactArgs(1), RunE: run}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}
func runDepRm(ctx context.Context, env Env, id string, asJSON bool) int {
	d, f := loadDeployment(env)
	if f != nil {
		return depFailure(env, "dep rm", asJSON, f)
	}
	var removed bool
	err := writeAndWake(ctx, env, d, env.Now(), wakeOpts{}, func(tx *store.Tx) error {
		var err error
		removed, err = tx.RemoveDepEdge(id)
		return err
	})
	if err != nil {
		return depFailure(env, "dep rm", asJSON, storeFailure(err))
	}
	if !removed {
		return depFailure(env, "dep rm", asJSON, &failure{code: store.CodeDepInvalid, scope: "dependency", exit: ExitRefused, message: fmt.Sprintf("dependency edge %q does not exist", id), next: "Run 'herdarchy dep list' to inspect edge IDs."})
	}
	r := reply{command: "dep rm", outcome: OutcomeOK, data: map[string]any{"edge_id": id, "removed": true}, human: func(w io.Writer) error { _, err := fmt.Fprintf(w, "removed dependency %s\n", id); return err }}
	return report(env, asJSON, r)
}
func newDepListCmd(env Env) *cobra.Command {
	var consumer, provider, state string
	var stale, asJSON bool
	run := func(c *cobra.Command, _ []string) error {
		return done(runDepList(c.Context(), env, consumer, provider, state, stale, asJSON))
	}
	cmd := &cobra.Command{Use: "list [--consumer REF] [--provider REF] [--state pending|satisfied|failed] [--stale]", Short: "List dependency edges with optional filters", Args: cobra.NoArgs, RunE: run}
	cmd.Flags().StringVar(&consumer, "consumer", "", "filter by consumer reference")
	cmd.Flags().StringVar(&provider, "provider", "", "filter by provider reference")
	cmd.Flags().StringVar(&state, "state", "", "filter by pending, satisfied, or failed state")
	cmd.Flags().BoolVar(&stale, "stale", false, "list satisfied edges whose provider outcome changed")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}
func runDepList(ctx context.Context, env Env, consumer, provider, state string, stale, asJSON bool) int {
	d, f := loadDeployment(env)
	if f != nil {
		return depFailure(env, "dep list", asJSON, f)
	}
	var edges []store.DepEdge
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		all, err := s.ListDepEdges()
		if err != nil {
			return err
		}
		for _, edge := range all {
			if stale {
				if edge.State != "satisfied" || edge.BoundFingerprint == "" {
					continue
				}
				satisfied, current, err := s.ProviderFingerprint(edge.Provider)
				if err != nil {
					return err
				}
				if satisfied && current == edge.BoundFingerprint {
					continue
				}
			}
			edges = append(edges, edge)
		}
		return nil
	}); err != nil {
		return depFailure(env, "dep list", asJSON, storeFailure(err))
	}
	rows := make([]map[string]any, 0, len(edges))
	for _, e := range edges {
		if (consumer == "" || e.Consumer.String() == consumer) && (provider == "" || e.Provider.String() == provider) && (state == "" || e.State == state) {
			rows = append(rows, depEdgeJSON(e))
		}
	}
	r := reply{command: "dep list", outcome: OutcomeOK, data: map[string]any{"edges": rows}, human: func(w io.Writer) error { _, err := fmt.Fprintln(w, rows); return err }}
	return report(env, asJSON, r)
}
func depEdgeJSON(e store.DepEdge) map[string]any {
	return map[string]any{"id": e.ID, "consumer": e.Consumer.String(), "provider": e.Provider.String(), "condition": e.Condition, "state": e.State, "created_by": e.CreatedBy}
}

type depEvalSummary struct {
	Checked  int      `json:"checked"`
	Updated  int      `json:"updated"`
	Warnings []string `json:"warnings,omitempty"`
}

func depEvalPartial(warnings []string) *failure {
	return &failure{code: "dep_eval_partial", scope: "dependency", exit: ExitTempFail, message: strings.Join(warnings, "; "), next: "Retry when GitHub CLI can read the pending pull requests."}
}

// evaluatePendingPRs records the state of every PR that a pending edge waits
// on. It returns the roles to wake for the writes that committed, also when a
// later one fails.
func evaluatePendingPRs(ctx context.Context, env Env, d deployment, actor string) (depEvalSummary, map[string]bool, error) {
	var edges []store.DepEdge
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var err error
		edges, err = s.ListDepEdges()
		return err
	}); err != nil {
		return depEvalSummary{}, nil, err
	}
	refs := map[string]bool{}
	for _, e := range edges {
		if e.State == "pending" && e.Provider.Kind == "pr" {
			refs[e.Provider.String()] = true
		}
	}
	ordered := make([]string, 0, len(refs))
	for ref := range refs {
		ordered = append(ordered, ref)
	}
	sort.Strings(ordered)
	result := depEvalSummary{Checked: len(ordered)}
	wake := map[string]bool{}
	for _, ref := range ordered {
		p, _ := store.ParseDepRef(ref)
		repo, number, _ := strings.Cut(p.Value, "#")
		raw, err := vcs.PRView(ctx, env.Runner, "", number, repo, "state,mergedAt,mergeCommit,headRefOid")
		state, observed, fingerprint, detail := "pending", false, "", ""
		var view struct {
			State, HeadRefOID string
			MergeCommit       struct{ OID string }
		}
		if err == nil {
			err = json.Unmarshal(raw, &view)
		}
		if err != nil {
			detail = err.Error()
			result.Warnings = append(result.Warnings, ref+": "+err.Error())
		} else {
			observed, fingerprint = true, view.HeadRefOID
			if view.MergeCommit.OID != "" {
				fingerprint = view.MergeCommit.OID
			}
			detail = "state=" + view.State
			switch {
			case strings.EqualFold(view.State, "MERGED"):
				state = "satisfied"
			case strings.EqualFold(view.State, "CLOSED"):
				state = "failed"
			case strings.EqualFold(view.State, "OPEN"):
			default:
				observed = false
				result.Warnings = append(result.Warnings, ref+": unexpected PR state "+view.State)
			}
		}
		if err := writeAndWake(ctx, env, d, env.Now(), wakeOpts{batch: wake, deferSlots: true}, func(tx *store.Tx) error {
			n, err := tx.ObserveDepProvider(ref, state, observed, fingerprint, detail, actor)
			result.Updated += n
			return err
		}); err != nil {
			return result, wake, err
		}
	}
	return result, wake, nil
}

func newDepEvalCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "eval", Short: "Evaluate pending external pull request dependencies", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error { return done(runDepEval(cmd.Context(), env, asJSON)) }}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runDepEval(ctx context.Context, env Env, asJSON bool) int {
	d, f := loadDeployment(env)
	if f != nil {
		return depFailure(env, "dep eval", asJSON, f)
	}
	result, wake, err := evaluatePendingPRs(ctx, env, d, "dep eval")
	if err == nil {
		err = writeAndWake(ctx, env, d, env.Now(), wakeOpts{batch: wake}, func(*store.Tx) error { return nil })
	}
	nudgeRoles(ctx, env, d, nil, wake)
	if err != nil {
		return depFailure(env, "dep eval", asJSON, storeFailure(err))
	}
	flushOutboundRelays(ctx, env, d, nil)
	r := reply{command: "dep eval", outcome: OutcomeOK, data: result, human: func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "checked %d PR reference(s); updated %d edge(s)\n", result.Checked, result.Updated)
		return err
	}}
	if len(result.Warnings) > 0 {
		r.outcome = OutcomePartial
		r.failure = depEvalPartial(result.Warnings)
	}
	return report(env, asJSON, r)
}
