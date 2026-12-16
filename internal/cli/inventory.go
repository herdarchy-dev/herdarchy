package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// The readers below show the stored inventory of the local store. They read
// one snapshot and nothing else: no herdr call, no network and no change to
// the store. SQLite creates the -wal and -shm files of the WAL database when
// they are missing.

const readersNote = `It reads one consistent snapshot of the local store and nothing else: no
herdr call, no network access and no change to the store. When they are
missing, SQLite creates the store's -wal and -shm files. Stored
observations and bindings are shown with their recorded state and time.`

// snapshot is what one read of the store returns.
type snapshot struct {
	id      store.Identity
	status  map[string]string
	roles   []store.Role
	summary store.Summary
	readAt  time.Time
}

// readInventory opens the local store and reads its enrollment, route
// status, roles and, when withSummary is set, its summary.
func readInventory(ctx context.Context, env Env, withSummary bool) (snapshot, *failure) {
	d, f := loadDeployment(env)
	if f != nil {
		return snapshot{}, f
	}
	snap := snapshot{readAt: env.Now()}
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var err error
		if snap.id, err = s.Enrollment(d.seed()); err != nil {
			return err
		}
		if snap.status, err = s.RouteStatus(); err != nil {
			return err
		}
		if snap.roles, err = s.Roles(); err != nil {
			return err
		}
		if withSummary {
			snap.summary, err = s.Summary()
		}
		return err
	})
	if err != nil {
		return snapshot{}, storeFailure(err)
	}
	return snap, nil
}

// identity holds the fields every reader's data starts with.
type identity struct {
	StoreID   string       `json:"store_id"`
	MachineID string       `json:"machine_id"`
	Coverage  coverageJSON `json:"coverage"`
}

type coverageJSON struct {
	Local   localCoverage             `json:"local"`
	Sources map[string]sourceCoverage `json:"sources"`
}

type localCoverage struct {
	Status string   `json:"status"`
	Kinds  []string `json:"kinds"`
}

type sourceCoverage struct {
	StoreID   string   `json:"store_id"`
	MachineID string   `json:"machine_id"`
	Kinds     []string `json:"kinds"`
	Status    string   `json:"status"`
}

// identity returns the identity and coverage of the snapshot and, when a
// peer route has no usable evidence, the coverage failure.
func (s snapshot) identity() (identity, *failure) {
	out := identity{
		StoreID:   s.id.StoreID,
		MachineID: s.id.MachineID,
		Coverage: coverageJSON{
			Local:   localCoverage{Status: "available", Kinds: store.Kinds},
			Sources: map[string]sourceCoverage{},
		},
	}
	var gaps []string
	incompatible := false
	for _, r := range s.id.Routes {
		status, ok := s.status[r.ID]
		if !ok {
			status = "missing"
		}
		out.Coverage.Sources[r.ID] = sourceCoverage{StoreID: r.StoreID, MachineID: r.MachineID, Kinds: r.Kinds, Status: status}
		if status != "available" {
			gaps = append(gaps, r.ID+" "+status)
			incompatible = incompatible || status == "incompatible"
		}
	}
	if len(gaps) == 0 {
		return out, nil
	}
	f := &failure{code: "coverage_incomplete", scope: "coverage", exit: ExitTempFail,
		message: "no usable evidence from expected peer routes: " + strings.Join(gaps, ", "),
		next:    "The result covers the routes with usable evidence; run again once the missing evidence is imported."}
	if incompatible {
		f.exit = ExitError
		f.next = "An expected peer route is recorded as permanently incompatible; its evidence cannot be imported."
	}
	return out, f
}

// finish reports a reader result: partial when coverage is incomplete,
// otherwise empty when the view has no rows and ok when it has.
func finish(env Env, asJSON bool, command string, data any, cov *failure, rows int, human func(io.Writer) error) int {
	r := reply{command: command, outcome: OutcomeOK, data: data, human: human}
	switch {
	case cov != nil:
		r.outcome, r.failure = OutcomePartial, cov
	case rows == 0:
		r.outcome = OutcomeEmpty
	}
	return report(env, asJSON, r)
}

// roleJSON is one role row.
type roleJSON struct {
	ID               string           `json:"id"`
	Kind             string           `json:"kind"`
	ParentID         *string          `json:"parent_id"`
	ProjectID        *string          `json:"project_id"`
	TaskID           *string          `json:"task_id"`
	Placement        *placementJSON   `json:"placement"`
	Generation       int64            `json:"generation"`
	Phase            string           `json:"phase"`
	EvidenceRefs     []string         `json:"evidence_refs"`
	BindingState     string           `json:"binding_state"`
	Binding          *bindingJSON     `json:"binding"`
	ObservationState string           `json:"observation_state"`
	ObservedAt       *string          `json:"observed_at"`
	Observation      *observationJSON `json:"observation"`
	*workerJSON
}

type placementJSON struct {
	MachineID      string `json:"machine_id"`
	Target         string `json:"target"`
	TargetRevision int64  `json:"target_revision"`
}

type bindingJSON struct {
	ServerInstance string `json:"server_instance"`
	PaneID         string `json:"pane_id"`
	AgentSessionID string `json:"agent_session_id"`
	ProofRef       string `json:"proof_ref"`
	VerifiedAt     string `json:"verified_at"`
}

type observationJSON struct {
	ExecutionState string `json:"execution_state"`
}

type workerJSON struct {
	Mode            string  `json:"mode"`
	TaskState       string  `json:"task_state"`
	ExecutionState  string  `json:"execution_state"`
	ReportState     string  `json:"report_state"`
	CollectionState string  `json:"collection_state"`
	ParkReason      *string `json:"park_reason"`
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func toRoleJSON(r store.Role) roleJSON {
	out := roleJSON{
		ID:               r.ID,
		Kind:             r.Kind,
		ParentID:         r.ParentID,
		ProjectID:        r.ProjectID,
		Generation:       r.Generation,
		Phase:            r.Phase,
		EvidenceRefs:     r.EvidenceRefs,
		BindingState:     "unverified",
		ObservationState: "absent",
	}
	if out.EvidenceRefs == nil {
		out.EvidenceRefs = []string{}
	}
	if r.Target != nil {
		out.Placement = &placementJSON{MachineID: r.MachineID, Target: *r.Target, TargetRevision: *r.TargetRev}
	}
	if b := r.Binding; b != nil {
		out.BindingState = "verified"
		out.Binding = &bindingJSON{ServerInstance: b.ServerInstance, PaneID: b.PaneID,
			AgentSessionID: b.AgentSessionID, ProofRef: b.ProofRef, VerifiedAt: stamp(b.VerifiedAt)}
	}
	if o := r.Observation; o != nil {
		out.ObservationState = "incomplete"
		if o.Complete {
			out.ObservationState = "complete"
		}
		at := stamp(o.ObservedAt)
		out.ObservedAt = &at
		out.Observation = &observationJSON{ExecutionState: o.ExecutionState}
	}
	if w := r.Worker; w != nil {
		task := w.TaskID
		out.TaskID = &task
		out.workerJSON = &workerJSON{Mode: w.Mode, TaskState: w.TaskState, ExecutionState: w.ExecutionState,
			ReportState: w.ReportState, CollectionState: w.CollectionState, ParkReason: w.ParkReason}
	}
	return out
}

// orDash returns *s, or "-" for nil.
func orDash(s *string) string {
	if s == nil {
		return "-"
	}
	return *s
}

// observationText describes the observation of r for people.
func observationText(r roleJSON) string {
	if r.Observation == nil {
		return r.ObservationState
	}
	return fmt.Sprintf("%s %s at %s", r.ObservationState, r.Observation.ExecutionState, *r.ObservedAt)
}

// --- status ---

const statusLong = `Show the stored inventory of the local store: counts of Leads, Workers,
tasks, open blockers and unread queue entries, the age of the oldest unread
entry, open blockers, stored service health and the coverage of each
expected peer route. --tree adds the role tree.

` + readersNote

func newStatusCmd(env Env) *cobra.Command {
	var tree, asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show stored counts, blockers, health and coverage",
		Long:  statusLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runStatus(cmd.Context(), env, tree, asJSON))
		},
	}
	cmd.Flags().BoolVar(&tree, "tree", false, "also show the role tree")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type statusJSON struct {
	identity
	Counts                 countsJSON    `json:"counts"`
	OldestUnreadAgeSeconds *int64        `json:"oldest_unread_age_seconds"`
	OpenBlockers           []blockerJSON `json:"open_blockers"`
	Health                 healthJSON    `json:"health"`
}

type countsJSON struct {
	Leads        int `json:"leads"`
	Workers      int `json:"workers"`
	Tasks        int `json:"tasks"`
	OpenBlockers int `json:"open_blockers"`
	Unread       int `json:"unread"`
}

type blockerJSON struct {
	ID       string `json:"id"`
	Revision int64  `json:"revision"`
}

type healthJSON struct {
	Patrol healthEntry `json:"patrol"`
	Wake   healthEntry `json:"wake"`
	Import healthEntry `json:"import"`
}

type healthEntry struct {
	State     string  `json:"state"`
	SampledAt *string `json:"sampled_at"`
}

type treeJSON struct {
	statusJSON
	Tree []treeNode `json:"tree"`
}

type treeNode struct {
	roleJSON
	Children []treeNode `json:"children"`
}

func runStatus(ctx context.Context, env Env, tree, asJSON bool) int {
	snap, f := readInventory(ctx, env, true)
	if f != nil {
		return report(env, asJSON, reply{command: "status", outcome: OutcomeError, failure: f})
	}
	id, cov := snap.identity()
	sum := snap.summary
	data := statusJSON{
		identity: id,
		Counts: countsJSON{Leads: sum.Leads, Workers: sum.Workers, Tasks: sum.Tasks,
			OpenBlockers: len(sum.OpenBlockers), Unread: sum.Unread},
		OpenBlockers: []blockerJSON{},
	}
	if sum.OldestUnread != nil {
		age := max(int64(snap.readAt.Sub(*sum.OldestUnread)/time.Second), 0)
		data.OldestUnreadAgeSeconds = &age
	}
	for _, b := range sum.OpenBlockers {
		data.OpenBlockers = append(data.OpenBlockers, blockerJSON{ID: b.ID, Revision: b.Revision})
	}
	health := func(name string) healthEntry {
		h, ok := sum.Health[name]
		if !ok {
			return healthEntry{State: "unknown"}
		}
		at := stamp(h.SampledAt)
		return healthEntry{State: h.State, SampledAt: &at}
	}
	data.Health = healthJSON{Patrol: health("patrol"), Wake: health("wake"), Import: health("import")}
	if !tree {
		return finish(env, asJSON, "status", data, cov, 1, func(w io.Writer) error { return writeStatus(w, data) })
	}
	nodes, err := buildTree(snap.roles)
	if err != nil {
		return report(env, asJSON, reply{command: "status", outcome: OutcomeError, failure: storeFailure(err)})
	}
	out := treeJSON{statusJSON: data, Tree: nodes}
	return finish(env, asJSON, "status", out, cov, len(nodes), func(w io.Writer) error {
		if err := writeStatus(w, data); err != nil {
			return err
		}
		return writeTree(w, nodes)
	})
}

// buildTree nests roles under their parents. A role whose parent is not in
// the snapshot is a root. Roles and children stay in ID order.
func buildTree(roles []store.Role) ([]treeNode, error) {
	local := map[string]bool{}
	for _, r := range roles {
		local[r.ID] = true
	}
	children := map[string][]store.Role{}
	var roots []store.Role
	for _, r := range roles {
		if r.ParentID != nil && local[*r.ParentID] {
			children[*r.ParentID] = append(children[*r.ParentID], r)
		} else {
			roots = append(roots, r)
		}
	}
	placed := 0
	var build func([]store.Role) []treeNode
	build = func(rs []store.Role) []treeNode {
		nodes := []treeNode{}
		for _, r := range rs {
			placed++
			nodes = append(nodes, treeNode{roleJSON: toRoleJSON(r), Children: build(children[r.ID])})
		}
		return nodes
	}
	nodes := build(roots)
	if placed != len(roles) {
		return nil, &store.Error{Code: store.CodeCorrupt, Err: errors.New("role parents form a cycle")}
	}
	return nodes, nil
}

func writeStatus(w io.Writer, d statusJSON) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "store\t%s\n", d.StoreID)
	fmt.Fprintf(tw, "machine\t%s\n", d.MachineID)
	fmt.Fprintf(tw, "coverage\t%s\n", coverageText(d.Coverage))
	c := d.Counts
	fmt.Fprintf(tw, "counts\tleads %d, workers %d, tasks %d, open blockers %d, unread %d\n",
		c.Leads, c.Workers, c.Tasks, c.OpenBlockers, c.Unread)
	age := "-"
	if d.OldestUnreadAgeSeconds != nil {
		age = fmt.Sprintf("%ds", *d.OldestUnreadAgeSeconds)
	}
	fmt.Fprintf(tw, "oldest unread\t%s\n", age)
	blockers := "-"
	if len(d.OpenBlockers) > 0 {
		var parts []string
		for _, b := range d.OpenBlockers {
			parts = append(parts, fmt.Sprintf("%s (revision %d)", b.ID, b.Revision))
		}
		blockers = strings.Join(parts, ", ")
	}
	fmt.Fprintf(tw, "open blockers\t%s\n", blockers)
	h := d.Health
	fmt.Fprintf(tw, "health\tpatrol %s, wake %s, import %s\n", healthText(h.Patrol), healthText(h.Wake), healthText(h.Import))
	return tw.Flush()
}

func coverageText(c coverageJSON) string {
	parts := []string{"local " + c.Local.Status}
	for _, id := range slices.Sorted(maps.Keys(c.Sources)) {
		parts = append(parts, id+" "+c.Sources[id].Status)
	}
	return strings.Join(parts, ", ")
}

func healthText(h healthEntry) string {
	if h.SampledAt == nil {
		return h.State
	}
	return h.State + " at " + *h.SampledAt
}

func writeTree(w io.Writer, nodes []treeNode) error {
	if _, err := fmt.Fprintln(w, "tree"); err != nil {
		return err
	}
	var write func([]treeNode, string) error
	write = func(nodes []treeNode, indent string) error {
		for _, n := range nodes {
			line := fmt.Sprintf("%s%s %s %s", indent, n.Kind, n.ID, n.Phase)
			if n.ProjectID != nil {
				line += " project " + *n.ProjectID
			}
			if n.TaskID != nil {
				line += " task " + *n.TaskID
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
			if err := write(n.Children, indent+"  "); err != nil {
				return err
			}
		}
		return nil
	}
	return write(nodes, "  ")
}

// --- lead list ---

func newLeadCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "lead", Short: "Show Leads", Args: cobra.NoArgs}
	cmd.AddCommand(newLeadListCmd(env))
	return cmd
}

func newLeadListCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List the stored Leads and sub-Leads",
		Long:  "List the stored Leads and sub-Leads of the local store, ordered by ID.\n\n" + readersNote,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runLeadList(cmd.Context(), env, asJSON))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type leadsJSON struct {
	identity
	Leads []roleJSON `json:"leads"`
}

func runLeadList(ctx context.Context, env Env, asJSON bool) int {
	snap, f := readInventory(ctx, env, false)
	if f != nil {
		return report(env, asJSON, reply{command: "lead list", outcome: OutcomeError, failure: f})
	}
	id, cov := snap.identity()
	data := leadsJSON{identity: id, Leads: []roleJSON{}}
	for _, r := range snap.roles {
		if r.Kind == "lead" {
			data.Leads = append(data.Leads, toRoleJSON(r))
		}
	}
	return finish(env, asJSON, "lead list", data, cov, len(data.Leads), func(w io.Writer) error {
		return writeRows(w, "No leads.", data.Leads,
			[]string{"ID", "PARENT", "PROJECT", "PHASE", "GENERATION", "BINDING", "OBSERVATION"},
			func(r roleJSON) []string {
				return []string{r.ID, orDash(r.ParentID), orDash(r.ProjectID), r.Phase,
					fmt.Sprint(r.Generation), r.BindingState, observationText(r)}
			})
	})
}

// --- worker list ---

func newWorkerCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "worker", Short: "Show Workers", Args: cobra.NoArgs}
	cmd.AddCommand(newWorkerListCmd(env))
	return cmd
}

func newWorkerListCmd(env Env) *cobra.Command {
	var task string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list [--task TASK]",
		Short: "List the stored Workers",
		Long:  "List the stored Workers of the local store, ordered by ID. --task keeps the\nWorkers of one task, by task UUID.\n\n" + readersNote,
		Args:  cobra.NoArgs,
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			if !cmd.Flags().Changed("task") {
				return nil
			}
			if id, err := uuid.Parse(task); err != nil || id.String() != task {
				return errors.New("--task must be a task UUID in canonical form")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, _ []string) error {
			var filter *string
			if cmd.Flags().Changed("task") {
				filter = &task
			}
			return done(runWorkerList(cmd.Context(), env, filter, asJSON))
		},
	}
	cmd.Flags().StringVar(&task, "task", "", "show only the Workers of this task UUID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

type workersJSON struct {
	identity
	Workers []roleJSON `json:"workers"`
}

func runWorkerList(ctx context.Context, env Env, task *string, asJSON bool) int {
	snap, f := readInventory(ctx, env, false)
	if f != nil {
		return report(env, asJSON, reply{command: "worker list", outcome: OutcomeError, failure: f})
	}
	id, cov := snap.identity()
	data := workersJSON{identity: id, Workers: []roleJSON{}}
	for _, r := range snap.roles {
		if r.Worker != nil && (task == nil || r.Worker.TaskID == *task) {
			data.Workers = append(data.Workers, toRoleJSON(r))
		}
	}
	return finish(env, asJSON, "worker list", data, cov, len(data.Workers), func(w io.Writer) error {
		return writeRows(w, "No workers.", data.Workers,
			[]string{"ID", "PARENT", "TASK", "MODE", "PHASE", "TASK STATE", "EXECUTION", "REPORT", "COLLECTION", "PARKED", "BINDING", "OBSERVATION"},
			func(r roleJSON) []string {
				return []string{r.ID, orDash(r.ParentID), orDash(r.TaskID), r.Mode, r.Phase, r.TaskState,
					r.ExecutionState, r.ReportState, r.CollectionState, orDash(r.ParkReason), r.BindingState, observationText(r)}
			})
	})
}

func writeRows(w io.Writer, none string, rows []roleJSON, header []string, cells func(roleJSON) []string) error {
	if len(rows) == 0 {
		_, err := fmt.Fprintln(w, none)
		return err
	}
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, strings.Join(header, "\t"))
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(cells(r), "\t"))
	}
	return tw.Flush()
}
