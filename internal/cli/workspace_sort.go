package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type workspaceOrder struct {
	ID    string `json:"workspace_id"`
	Label string `json:"label"`
}
type machineOrder struct {
	Before  []string `json:"before"`
	After   []string `json:"after"`
	Changed bool     `json:"changed"`
}
type remoteSortResult struct {
	Machine string `json:"machine"`
	Output  string `json:"output,omitempty"`
	Error   string `json:"error,omitempty"`
}
type workspaceSortData struct {
	Before   []workspaceOrder   `json:"before"`
	After    []workspaceOrder   `json:"after"`
	Changed  bool               `json:"changed"`
	Machines *machineOrder      `json:"machines,omitempty"`
	Remotes  []remoteSortResult `json:"remotes,omitempty"`
}

func newWorkspaceCmd(env Env) *cobra.Command {
	return newParent("workspace", "Sort Herdr sidebar workspaces", newWorkspaceSortCmd(env))
}

func newWorkspaceSortCmd(env Env) *cobra.Command {
	var dryRun, remotes, localOnly, machines, herdrEvent, asJSON bool
	cmd := &cobra.Command{
		Use: "sort", Short: "Sort workspaces and saved SSH machines",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runWorkspaceSort(cmd.Context(), env, dryRun, remotes, localOnly, machines, herdrEvent, asJSON))
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "print the planned order without changing it")
	cmd.Flags().BoolVar(&remotes, "remotes", false, "sort enabled remote workspaces over SSH")
	cmd.Flags().BoolVar(&localOnly, "local-only", false, "sort only the local Herdr host")
	cmd.Flags().BoolVar(&machines, "machines", true, "sort saved SSH machines in endpoints.json")
	cmd.Flags().BoolVar(&herdrEvent, "herdr-event", false, "handle a workspace event from stdin or HERDR_PLUGIN_EVENT")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.MarkFlagsMutuallyExclusive("remotes", "local-only")
	return writesResult(cmd)
}

func runWorkspaceSort(ctx context.Context, env Env, dryRun, remotes, localOnly, machines, herdrEvent, asJSON bool) int {
	r := reply{command: "workspace sort", outcome: OutcomeError}
	if herdrEvent {
		ok, err := workspaceSortEvent(env.Stdin, env.Getenv)
		if err != nil {
			r.failure = &failure{code: "invalid_event", scope: "stdin", message: err.Error(), next: "Pass a Herdr workspace event as JSON or set HERDR_PLUGIN_EVENT."}
			return report(env, asJSON, r)
		}
		if !ok {
			r.outcome = OutcomeOK
			r.data = map[string]any{"skipped": true}
			r.human = func(w io.Writer) error { _, e := fmt.Fprintln(w, "no workspace sort needed"); return e }
			return report(env, asJSON, r)
		}
		remotes, localOnly, machines = false, true, false
	}
	local, err := sortLocalWorkspaces(ctx, env, dryRun)
	if err != nil {
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", message: err.Error(), next: "Retry when the Herdr workspace list and socket are available."}
		return report(env, asJSON, r)
	}
	data := workspaceSortData{Before: workspaceOrders(local.before), After: workspaceOrders(local.after), Changed: local.changed}
	if machines {
		changed, before, after, err := sortHerdrEndpoints(env.Getenv, dryRun)
		if err != nil {
			r.failure = &failure{code: "endpoint_sort_failed", scope: "herdr", message: err.Error(), next: "Check the Herdr client endpoints.json file."}
			return report(env, asJSON, r)
		}
		data.Machines = &machineOrder{Before: before, After: after, Changed: changed}
	}
	if remotes && !localOnly {
		rows, err := listRemoteMachinesStrict(ctx, env)
		if err != nil {
			r.failure = &failure{code: "remote_list_failed", scope: "herdr", message: err.Error(), next: "Check the enabled SSH machine list."}
			return report(env, asJSON, r)
		}
		for _, m := range rows {
			command := remotePathSetup + " workspace sort --local-only --machines=false"
			if dryRun {
				command += " --dry-run"
			}
			if asJSON {
				command += " --json"
			}
			out, err := runRemoteSSH(ctx, env, m.Target, command, remoteSweepTimeout)
			row := remoteSortResult{Machine: m.Label, Output: strings.TrimSpace(string(out))}
			if err != nil {
				row.Error = err.Error()
				r.failure = &failure{code: "remote_sort_failed", scope: "ssh", message: fmt.Sprintf("%s: %v", m.Label, err), next: "Retry after the remote Herdr host is available."}
			}
			data.Remotes = append(data.Remotes, row)
		}
		if r.failure != nil {
			r.data = data
			r.keepData = true
			return report(env, asJSON, r)
		}
	}
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		for _, ws := range data.After {
			if _, err := fmt.Fprintf(w, "%s\t%s\n", ws.ID, ws.Label); err != nil {
				return err
			}
		}
		if data.Machines != nil && data.Machines.Changed {
			_, err := fmt.Fprintf(w, "machines: %s\n", strings.Join(data.Machines.After, ", "))
			if err != nil {
				return err
			}
		}
		for _, m := range data.Remotes {
			if _, err := fmt.Fprintf(w, "%s: %s\n", m.Machine, m.Output); err != nil {
				return err
			}
		}
		return nil
	}
	return report(env, asJSON, r)
}

func workspaceSortEvent(input io.Reader, getenv func(string) string) (bool, error) {
	var b []byte
	if input != nil {
		var err error
		b, err = io.ReadAll(io.LimitReader(input, 1<<20+1))
		if err != nil {
			return false, err
		}
		if len(b) > 1<<20 {
			return false, fmt.Errorf("event exceeds size limit")
		}
	}
	if len(bytes.TrimSpace(b)) == 0 {
		if getenv != nil {
			switch getenv("HERDR_PLUGIN_EVENT") {
			case "workspace.created", "workspace.renamed", "workspace.closed":
				return true, nil
			}
		}
		return false, nil
	}
	var event struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(b, &event); err != nil {
		return false, err
	}
	switch event.Type {
	case "workspace.created", "workspace.renamed", "workspace.closed":
		return true, nil
	}
	return false, nil
}

type localWorkspaceSort struct {
	before, after []herdr.Workspace
	changed       bool
}

func workspaceOrders(ws []herdr.Workspace) []workspaceOrder {
	out := make([]workspaceOrder, len(ws))
	for i, v := range ws {
		out[i] = workspaceOrder{v.WorkspaceID, v.Label}
	}
	return out
}

func isHomeWorkspace(ws herdr.Workspace) bool {
	return strings.TrimSpace(ws.Label) == "~" && (ws.Worktree == nil || !ws.Worktree.IsLinkedWorktree)
}

func sortLocalWorkspaces(ctx context.Context, env Env, dryRun bool) (localWorkspaceSort, error) {
	client := herdr.Client{Runner: env.Runner}
	before, err := client.WorkspaceList(ctx)
	if err != nil {
		return localWorkspaceSort{}, err
	}
	agents, err := client.AgentList(ctx)
	if err != nil {
		return localWorkspaceSort{}, err
	}
	var roles []store.RoleRecord
	if env.Getenv != nil {
		if d, f := loadDeployment(env); f == nil {
			_ = store.Read(ctx, d.root, func(s *store.Snapshot) error { var e error; roles, e = s.Roles(); return e })
		}
	}
	after := planWorkspaceSort(before, activeMetaWorkspace(agents, roles))
	changed := !sameWorkspaceIDs(before, after)
	if changed && !dryRun {
		path := herdr.ResolveSocketPath(env.Getenv)
		if path == "" {
			return localWorkspaceSort{}, fmt.Errorf("Herdr socket path is not configured")
		}
		if err := herdr.MoveWorkspaceBlock(ctx, path, workspaceIDs(after)); err != nil {
			return localWorkspaceSort{}, err
		}
	}
	return localWorkspaceSort{before, after, changed}, nil
}

func workspaceIDs(ws []herdr.Workspace) []string {
	ids := make([]string, len(ws))
	for i, v := range ws {
		ids[i] = v.WorkspaceID
	}
	return ids
}
func sameWorkspaceIDs(a, b []herdr.Workspace) bool {
	return slices.Equal(workspaceIDs(a), workspaceIDs(b))
}

func planWorkspaceSort(workspaces []herdr.Workspace, metaWS string) []herdr.Workspace {
	byID := make(map[string]herdr.Workspace, len(workspaces))
	parents := map[string][]herdr.Workspace{}
	for _, ws := range workspaces {
		byID[ws.WorkspaceID] = ws
		if ws.Worktree != nil && !ws.Worktree.IsLinkedWorktree && ws.Worktree.RepoRoot != "" && ws.Worktree.RepoKey != "" {
			key := filepath.Clean(ws.Worktree.RepoRoot) + "\x00" + ws.Worktree.RepoKey
			parents[key] = append(parents[key], ws)
		}
	}
	less := func(a, b herdr.Workspace) int {
		x, y := strings.ToLower(strings.TrimSpace(a.Label)), strings.ToLower(strings.TrimSpace(b.Label))
		if x < y {
			return -1
		}
		if x > y {
			return 1
		}
		if a.Label < b.Label {
			return -1
		}
		if a.Label > b.Label {
			return 1
		}
		return strings.Compare(a.WorkspaceID, b.WorkspaceID)
	}
	priority := func(ws herdr.Workspace) int {
		if metaWS != "" && ws.WorkspaceID == metaWS {
			return 0
		}
		if isHomeWorkspace(ws) {
			return 1
		}
		return 2
	}
	children := map[string][]herdr.Workspace{}
	top := []herdr.Workspace{}
	for key, rows := range parents {
		slices.SortFunc(rows, func(a, b herdr.Workspace) int {
			ap, bp := priority(a), priority(b)
			if ap != bp {
				return ap - bp
			}
			return less(a, b)
		})
		parents[key] = rows
	}
	for _, ws := range workspaces {
		if metaWS != "" && ws.WorkspaceID == metaWS {
			continue
		}
		if ws.Worktree != nil && ws.Worktree.IsLinkedWorktree && ws.Worktree.RepoRoot != "" && ws.Worktree.RepoKey != "" {
			key := filepath.Clean(ws.Worktree.RepoRoot) + "\x00" + ws.Worktree.RepoKey
			if rows := parents[key]; len(rows) > 0 {
				children[rows[0].WorkspaceID] = append(children[rows[0].WorkspaceID], ws)
				continue
			}
		}
		top = append(top, ws)
	}
	slices.SortFunc(top, less)
	for id := range children {
		slices.SortFunc(children[id], less)
	}
	var homes, remaining []herdr.Workspace
	for _, ws := range top {
		if isHomeWorkspace(ws) && ws.WorkspaceID != metaWS {
			homes = append(homes, ws)
		} else {
			remaining = append(remaining, ws)
		}
	}
	slices.SortFunc(homes, less)
	slices.SortFunc(remaining, less)
	out := make([]herdr.Workspace, 0, len(workspaces))
	if meta, ok := byID[metaWS]; metaWS != "" && ok {
		out = append(out, meta)
		out = append(out, children[metaWS]...)
	}
	for _, ws := range homes {
		out = append(out, ws)
		out = append(out, children[ws.WorkspaceID]...)
	}
	for _, ws := range remaining {
		out = append(out, ws)
		out = append(out, children[ws.WorkspaceID]...)
	}
	return out
}

func sortHerdrEndpoints(getenv func(string) string, dryRun bool) (changed bool, before, after []string, err error) {
	if getenv == nil {
		return false, nil, nil, nil
	}
	base := getenv("XDG_STATE_HOME")
	if base == "" {
		home := getenv("HOME")
		if home == "" {
			return false, nil, nil, nil
		}
		base = filepath.Join(home, ".local", "state")
	}
	path := filepath.Join(base, "herdr", "client", "endpoints.json")
	if _, err = os.Stat(path); os.IsNotExist(err) {
		return false, nil, nil, nil
	} else if err != nil {
		return false, nil, nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false, nil, nil, err
	}
	var doc map[string]json.RawMessage
	if err = json.Unmarshal(b, &doc); err != nil {
		return false, nil, nil, err
	}
	var raw []json.RawMessage
	if v, ok := doc["ssh"]; !ok {
		return false, nil, nil, nil
	} else if err = json.Unmarshal(v, &raw); err != nil {
		return false, nil, nil, err
	}
	type entry struct {
		raw       json.RawMessage
		label, id string
	}
	rows := make([]entry, len(raw))
	for i, v := range raw {
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(v, &fields); err != nil {
			return false, nil, nil, err
		}
		_ = json.Unmarshal(fields["label"], &rows[i].label)
		_ = json.Unmarshal(fields["id"], &rows[i].id)
		rows[i].raw = v
		before = append(before, rows[i].label)
	}
	slices.SortStableFunc(rows, func(a, b entry) int {
		if x, y := strings.ToLower(a.label), strings.ToLower(b.label); x < y {
			return -1
		} else if x > y {
			return 1
		}
		if a.label < b.label {
			return -1
		}
		if a.label > b.label {
			return 1
		}
		return strings.Compare(a.id, b.id)
	})
	ordered := make([]json.RawMessage, len(rows))
	for i, v := range rows {
		ordered[i] = v.raw
		after = append(after, v.label)
	}
	for i := range raw {
		if !bytes.Equal(raw[i], ordered[i]) {
			changed = true
			break
		}
	}
	if !changed || dryRun {
		return changed, before, after, nil
	}
	doc["ssh"], err = json.Marshal(ordered)
	if err != nil {
		return false, before, after, err
	}
	b, err = json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return false, before, after, err
	}
	b = append(b, '\n')
	return true, before, after, safefs.WritePrivateFile(path, ".endpoints.*.tmp", b)
}

func sortWorkspacesQuiet(ctx context.Context, env Env, includeRemotes bool) {
	if env.Runner == nil {
		return
	}
	path := herdr.ResolveSocketPath(env.Getenv)
	if path == "" {
		return
	}
	if _, err := os.Stat(path); err != nil {
		return
	}
	_, _ = sortLocalWorkspaces(ctx, env, false)
	if !includeRemotes {
		return
	}
	machines, err := listRemoteMachinesStrict(ctx, env)
	if err != nil {
		return
	}
	for _, m := range machines {
		_, _ = runRemoteSSH(ctx, env, m.Target, remotePathSetup+" workspace sort --local-only --machines=false", remoteSweepTimeout)
	}
}
