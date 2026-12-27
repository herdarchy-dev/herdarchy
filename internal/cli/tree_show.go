package cli

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type TreeGraph struct {
	Roles    []TreeRole    `json:"roles"`
	Asks     []TreeAsk     `json:"asks"`
	DepEdges []TreeDepEdge `json:"dep_edges"`
}
type TreeRole struct {
	Role       string              `json:"role"`
	ParentRole string              `json:"parent_role,omitempty"`
	Tier       string              `json:"tier"`
	State      string              `json:"state"`
	LiveState  string              `json:"live_state,omitempty"`
	Workflow   *store.WorkflowView `json:"workflow,omitempty"`
	Blocks     int                 `json:"blocks"`
}
type TreeAsk struct {
	ID     string `json:"id"`
	From   string `json:"from"`
	To     string `json:"to"`
	State  string `json:"state"`
	TaskID string `json:"task_id,omitempty"`
	Blocks int    `json:"blocks"`
}
type TreeDepEdge struct {
	ID       string `json:"id"`
	Consumer string `json:"consumer"`
	Provider string `json:"provider"`
	Status   string `json:"status"`
	Blocks   int    `json:"blocks"`
}

func newTreeShowCmd(env Env) *cobra.Command {
	var format string
	var all, asJSON bool
	cmd := &cobra.Command{Use: "show", Short: "Show role, ask, and dependency state", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runTreeShow(cmd.Context(), env, format, all, asJSON))
		}}
	cmd.Flags().StringVar(&format, "format", "text", "output format: text, mermaid, or dot")
	cmd.Flags().BoolVar(&all, "all", false, "include collected and closed roles")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runTreeShow(ctx context.Context, env Env, format string, all, asJSON bool) int {
	r := reply{command: "tree show", outcome: OutcomeError}
	fail := func(f *failure) int { r.failure = f; return report(env, asJSON, r) }
	if (format == "mermaid" || format == "dot") && asJSON {
		return fail(&failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: "--json cannot be combined with --format mermaid or --format dot", next: "Choose --json or a diagram format."})
	}
	if format != "text" && format != "mermaid" && format != "dot" {
		return fail(&failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("unsupported tree format %q (valid formats: text, mermaid, dot)", format), next: "Pass --format text, --format mermaid, or --format dot."})
	}
	d, f := loadDeployment(env)
	if f != nil {
		return fail(f)
	}
	g, err := buildTreeGraph(ctx, env, d, all)
	if err != nil {
		return fail(storeFailure(err))
	}
	r.outcome, r.data = OutcomeOK, g
	switch format {
	case "mermaid":
		r.human = func(w io.Writer) error { return renderTreeMermaid(w, g) }
	case "dot":
		r.human = func(w io.Writer) error { return renderTreeDOT(w, g) }
	default:
		r.human = func(w io.Writer) error { return writeTreeGraph(w, g) }
	}
	return report(env, asJSON, r)
}

func buildTreeGraph(ctx context.Context, env Env, d deployment, all bool) (TreeGraph, error) {
	g := TreeGraph{Roles: []TreeRole{}, Asks: []TreeAsk{}, DepEdges: []TreeDepEdge{}}
	var roles []store.RoleRecord
	var edges []store.DepEdge
	msgs := map[string]store.Message{}
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		roles, err = s.Roles()
		if err != nil {
			return err
		}
		edges, err = s.ListDepEdges()
		if err != nil {
			return err
		}
		for _, role := range roles {
			open, err := s.OpenAsksForRole(role.Role)
			if err != nil {
				return err
			}
			for _, m := range open {
				msgs[m.ID] = m
			}
		}
		for i := range edges {
			e := &edges[i]
			for _, ref := range []store.DepRef{e.Consumer, e.Provider} {
				if ref.Kind == "ask" {
					m, err := s.Message(ref.Value)
					if err != nil {
						return err
					}
					if m != nil {
						msgs[m.ID] = *m
					}
				}
			}
			if e.State == "pending" {
				e.State = "waiting"
			} else if e.State == "satisfied" && e.BoundFingerprint != "" {
				ok, fp, err := s.ProviderFingerprint(e.Provider)
				if err != nil {
					return err
				}
				if !ok || fp != e.BoundFingerprint {
					e.State = "stale"
				}
			}
		}
		return nil
	})
	if err != nil {
		return g, err
	}

	byName, selected := map[string]bool{}, map[string]bool{}
	for _, r := range roles {
		byName[r.Role] = true
		selected[r.Role] = r.State == store.RoleActive || all
	}
	for _, e := range edges {
		if e.State == "satisfied" {
			continue
		}
		for _, ref := range []store.DepRef{e.Consumer, e.Provider} {
			for _, m := range msgs {
				if (ref.Kind == "ask" && m.ID == ref.Value) || (ref.Kind == "task" && m.TaskID == ref.Value) {
					if byName[m.To] {
						selected[m.To] = true
					}
					if byName[m.From] {
						selected[m.From] = true
					}
				}
			}
		}
	}
	livePane, liveName := map[string]string{}, map[string]string{}
	if agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx); err == nil {
		for _, a := range agents {
			livePane[a.PaneID], liveName[a.Name] = a.Status, a.Status
		}
	}

	adj := map[string][]string{}
	for _, e := range edges {
		c, p := e.Consumer.String(), e.Provider.String()
		if e.State != "satisfied" {
			adj[p] = append(adj[p], c)
		}
		g.DepEdges = append(g.DepEdges, TreeDepEdge{ID: e.ID, Consumer: c, Provider: p, Status: e.State})
	}
	blockedBy := func(source string) map[string]bool {
		found, seen := map[string]bool{}, map[string]bool{source: true}
		var walk func(string)
		walk = func(node string) {
			for _, next := range adj[node] {
				if seen[next] {
					continue
				}
				seen[next] = true
				found[next] = true
				walk(next)
			}
		}
		walk(source)
		return found
	}
	for i := range g.DepEdges {
		g.DepEdges[i].Blocks = len(blockedBy(g.DepEdges[i].Provider))
	}
	sort.Slice(roles, func(i, j int) bool { return roles[i].Role < roles[j].Role })
	for _, r := range roles {
		if !selected[r.Role] {
			continue
		}
		row := TreeRole{Role: r.Role, ParentRole: r.ParentRole, Tier: r.Tier, State: r.State, LiveState: livePane[r.PaneID]}
		if row.LiveState == "" {
			row.LiveState = liveName[r.Role]
		}
		blocked := map[string]bool{}
		for _, m := range msgs {
			if m.To != r.Role {
				continue
			}
			for n := range blockedBy("ask:" + m.ID) {
				blocked[n] = true
			}
			if m.TaskID != "" {
				for n := range blockedBy("task:" + m.TaskID) {
					blocked[n] = true
				}
			}
		}
		row.Blocks = len(blocked)
		if r.Workflow != "" {
			w, ok, err := workflowFor(ctx, env, d, r.Role, "", r.WorktreePath, "")
			if err != nil {
				return g, err
			}
			if ok {
				row.Workflow = &w.view
			}
		}
		g.Roles = append(g.Roles, row)
	}
	for _, m := range msgs {
		if !selected[m.To] || (m.State != store.StateWaiting && m.State != store.StateSent && m.State != store.StateDelivered) {
			continue
		}
		a := TreeAsk{ID: m.ID, From: m.From, To: m.To, State: m.State, TaskID: m.TaskID, Blocks: len(blockedBy("ask:" + m.ID))}
		g.Asks = append(g.Asks, a)
	}
	sort.Slice(g.Asks, func(i, j int) bool { return g.Asks[i].ID < g.Asks[j].ID })
	return g, nil
}

func writeTreeGraph(w io.Writer, g TreeGraph) error {
	var b strings.Builder
	writeLine := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	writeLine("Roles:")
	for _, r := range g.Roles {
		line := fmt.Sprintf("%s (%s, %s", r.Role, r.Tier, r.State)
		if r.ParentRole != "" {
			line += ", parent=" + r.ParentRole
		}
		if r.LiveState != "" {
			line += ", live=" + r.LiveState
		}
		if r.Workflow != nil {
			line += fmt.Sprintf(", workflow=%s rework=%d/%d", r.Workflow.Stage, r.Workflow.ReworkCount, r.Workflow.MaxRework)
		}
		writeLine("%s, blocks=%d)", line, r.Blocks)
	}
	writeLine("Waiting/open asks:")
	for _, a := range g.Asks {
		writeLine("  %s from=%s to=%s state=%s blocks=%d", a.ID, a.From, a.To, a.State, a.Blocks)
	}
	writeLine("Dependency edges:")
	for _, e := range g.DepEdges {
		writeLine("  %s -> %s status=%s blocks=%d", e.Consumer, e.Provider, e.Status, e.Blocks)
	}
	_, err := io.WriteString(w, b.String())
	return err
}
