package cli

import (
	"context"
	"fmt"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/spf13/cobra"
	"io"
)

func newDepCmd(env Env) *cobra.Command {
	return newParent("dep", "Add, remove, and inspect dependency edges", newDepAddCmd(env), newDepRmCmd(env), newDepListCmd(env))
}
func newDepAddCmd(env Env) *cobra.Command {
	var consumer, provider, condition string
	var asJSON bool
	run := func(c *cobra.Command, _ []string) error {
		return done(runDepAdd(c.Context(), env, consumer, provider, condition, asJSON))
	}
	cmd := &cobra.Command{Use: "add --consumer REF --provider REF [--condition NAME]", Short: "Add a dependency edge", Args: cobra.NoArgs, RunE: run}
	cmd.Flags().StringVar(&consumer, "consumer", "", "dependency consumer reference")
	cmd.Flags().StringVar(&provider, "provider", "", "prerequisite provider reference")
	cmd.Flags().StringVar(&condition, "condition", "complete", "provider condition that satisfies the dependency")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}
func depFailure(env Env, command string, asJSON bool, f *failure) int {
	return report(env, asJSON, reply{command: command, outcome: OutcomeError, failure: f})
}
func runDepAdd(ctx context.Context, env Env, consumer, provider, condition string, asJSON bool) int {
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
	var unblocked []string
	err = store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		edge, err = tx.AddDepEdge(store.DepEdge{Consumer: c, Provider: p, Condition: condition, CreatedBy: createdBy})
		unblocked = tx.UnblockedRecipients()
		return err
	})
	if err != nil {
		return depFailure(env, "dep add", asJSON, storeFailure(err))
	}
	nudgeUnblocked(ctx, env, d.root, d.seed(), unblocked)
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
	var unblocked []string
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var err error
		removed, err = tx.RemoveDepEdge(id)
		unblocked = tx.UnblockedRecipients()
		return err
	})
	if err != nil {
		return depFailure(env, "dep rm", asJSON, storeFailure(err))
	}
	if !removed {
		return depFailure(env, "dep rm", asJSON, &failure{code: store.CodeDepInvalid, scope: "dependency", exit: ExitRefused, message: fmt.Sprintf("dependency edge %q does not exist", id), next: "Run 'herdarchy dep list' to inspect edge IDs."})
	}
	nudgeUnblocked(ctx, env, d.root, d.seed(), unblocked)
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
	if _, err := store.ParseDepRef(consumer); consumer != "" && err != nil {
		return depFailure(env, "dep list", asJSON, storeFailure(err))
	}
	if _, err := store.ParseDepRef(provider); provider != "" && err != nil {
		return depFailure(env, "dep list", asJSON, storeFailure(err))
	}
	if state != "" && state != "pending" && state != "satisfied" && state != "failed" {
		return depFailure(env, "dep list", asJSON, &failure{code: store.CodeDepInvalid, scope: "dependency", exit: ExitRefused, message: fmt.Sprintf("invalid dependency state %q", state), next: "Filter by pending, satisfied, or failed."})
	}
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
