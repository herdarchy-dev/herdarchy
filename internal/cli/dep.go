package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/vcs"
	"github.com/spf13/cobra"
)

func newDepCmd(env Env) *cobra.Command {
	return newParent("dep", "Add, remove, inspect, and evaluate dependency edges", newDepAddCmd(env), newDepRmCmd(env), newDepListCmd(env), newDepEvalCmd(env))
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
	if role, _, _, err := callerName(ctx, env); err == nil && store.ValidRole(role) == nil {
		createdBy = role
	}
	var edge store.DepEdge
	var unblockedAsks []store.Message
	err = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		edge, err = tx.AddDepEdge(store.DepEdge{Consumer: c, Provider: p, Condition: "complete", CreatedBy: createdBy})
		unblockedAsks = tx.UnblockedAsks()
		return err
	})
	if err != nil {
		return depFailure(env, "dep add", asJSON, storeFailure(err))
	}
	nudgeUnblocked(ctx, env, d.root, d.seed(), d.taskCommand, unblockedAsks)
	out := depEdgeJSON(edge)
	r := reply{command: "dep add", outcome: OutcomeOK, data: map[string]any{"edge": out}, human: func(w io.Writer) error { _, err := fmt.Fprintln(w, "added dependency", out["id"]); return err }}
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
	var unblockedAsks []store.Message
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var err error
		removed, err = tx.RemoveDepEdge(id)
		unblockedAsks = tx.UnblockedAsks()
		return err
	})
	if err != nil {
		return depFailure(env, "dep rm", asJSON, storeFailure(err))
	}
	if !removed {
		return depFailure(env, "dep rm", asJSON, &failure{code: store.CodeDepInvalid, scope: "dependency", exit: ExitRefused, message: fmt.Sprintf("dependency edge %q does not exist", id), next: "Run 'herdarchy dep list' to inspect edge IDs."})
	}
	nudgeUnblocked(ctx, env, d.root, d.seed(), d.taskCommand, unblockedAsks)
	r := reply{command: "dep rm", outcome: OutcomeOK, data: map[string]any{"edge_id": id, "removed": true}, human: func(w io.Writer) error { _, err := fmt.Fprintf(w, "removed dependency %s\n", id); return err }}
	return report(env, asJSON, r)
}
func newDepListCmd(env Env) *cobra.Command {
	var consumer, provider, state string
	var asJSON bool
	run := func(c *cobra.Command, _ []string) error {
		return done(runDepList(c.Context(), env, consumer, provider, state, asJSON))
	}
	cmd := &cobra.Command{Use: "list [--consumer REF] [--provider REF] [--state pending|satisfied|failed]", Short: "List dependency edges with optional filters", Args: cobra.NoArgs, RunE: run}
	cmd.Flags().StringVar(&consumer, "consumer", "", "filter by consumer reference")
	cmd.Flags().StringVar(&provider, "provider", "", "filter by provider reference")
	cmd.Flags().StringVar(&state, "state", "", "filter by pending, satisfied, or failed state")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}
func runDepList(ctx context.Context, env Env, consumer, provider, state string, asJSON bool) int {
	d, f := loadDeployment(env)
	if f != nil {
		return depFailure(env, "dep list", asJSON, f)
	}
	var edges []store.DepEdge
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error { var err error; edges, err = s.ListDepEdges(); return err }); err != nil {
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

func evaluatePendingPRs(ctx context.Context, env Env, d deployment, actor string) (depEvalSummary, []store.Message, error) {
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
	var unblocked []store.Message
	for _, ref := range ordered {
		p, _ := store.ParseDepRef(ref)
		repo, number, _ := strings.Cut(p.Value, "#")
		raw, err := vcs.PRView(ctx, env.Runner, "", number, repo, "state,mergedAt,mergeCommit,headRefOid")
		state, observed, fingerprint, detail := "pending", false, "", ""
		var view struct {
			State       string `json:"state"`
			MergedAt    string `json:"mergedAt"`
			HeadRefOID  string `json:"headRefOid"`
			MergeCommit *struct {
				OID string `json:"oid"`
			} `json:"mergeCommit"`
		}
		if err == nil {
			err = json.Unmarshal(raw, &view)
		}
		if err != nil {
			detail = err.Error()
			result.Warnings = append(result.Warnings, ref+": "+err.Error())
		} else {
			observed, fingerprint = true, view.HeadRefOID
			if view.MergeCommit != nil && view.MergeCommit.OID != "" {
				fingerprint = view.MergeCommit.OID
			}
			detail = "state=" + view.State + " mergedAt=" + view.MergedAt
			switch {
			case strings.EqualFold(view.State, "MERGED"), strings.EqualFold(view.State, "CLOSED") && (view.MergedAt != "" || view.MergeCommit != nil && view.MergeCommit.OID != ""):
				state = "satisfied"
			case strings.EqualFold(view.State, "CLOSED"):
				state = "failed"
			case strings.EqualFold(view.State, "OPEN"):
			default:
				observed = false
				result.Warnings = append(result.Warnings, ref+": unexpected PR state "+view.State)
			}
		}
		if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
			n, err := tx.ObserveDepProvider(ref, state, observed, fingerprint, detail, actor)
			result.Updated += n
			unblocked = append(unblocked, tx.UnblockedAsks()...)
			return err
		}); err != nil {
			return result, unblocked, err
		}
	}
	return result, unblocked, nil
}

func newDepEvalCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "eval", Short: "Evaluate pending external pull request dependencies", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return done(runDepEval(cmd.Context(), env, asJSON)) }}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runDepEval(ctx context.Context, env Env, asJSON bool) int {
	d, f := loadDeployment(env)
	if f != nil {
		return depFailure(env, "dep eval", asJSON, f)
	}
	result, unblocked, err := evaluatePendingPRs(ctx, env, d, "dep eval")
	if err != nil {
		return depFailure(env, "dep eval", asJSON, storeFailure(err))
	}
	notifyUnblockedTasks(ctx, env, d.taskCommand, unblocked)
	flushUnblockedRelays(ctx, env, d.root, unblocked)
	if agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx); err == nil {
		nudgeWaiting(ctx, env, d.root, d.seed(), agents, nil)
	}
	r := reply{command: "dep eval", outcome: OutcomeOK, data: result,
		human: func(w io.Writer) error {
			_, err := fmt.Fprintf(w, "checked %d PR reference(s); updated %d edge(s)\n", result.Checked, result.Updated)
			return err
		}}
	if len(result.Warnings) > 0 {
		r.outcome = OutcomePartial
		r.failure = &failure{code: "dep_eval_partial", scope: "dependency", exit: ExitTempFail,
			message: strings.Join(result.Warnings, "; "),
			next:    "Retry 'herdarchy dep eval' after GitHub CLI can read the pending pull requests."}
	}
	return report(env, asJSON, r)
}
