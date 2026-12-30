package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/spf13/cobra"
)

type planManifest struct {
	PlanID string     `toml:"plan_id" json:"plan_id"`
	Steps  []planStep `toml:"steps" json:"steps"`
}
type planStep struct {
	ID        string   `toml:"id" json:"id"`
	To        string   `toml:"to" json:"to"`
	Kind      string   `toml:"kind" json:"kind"`
	Due       string   `toml:"due" json:"due"`
	Resource  string   `toml:"resource" json:"resource"`
	After     []string `toml:"after" json:"after"`
	Body      string   `toml:"body" json:"body"`
	BodyFile  string   `toml:"body_file" json:"body_file"`
	Preset    string   `toml:"preset" json:"preset"`
	GateTo    *string  `toml:"gate_to" json:"gate_to"`
	RolloutTo *string  `toml:"rollout_to" json:"rollout_to"`
	Decision  *string  `toml:"decision" json:"decision"`
	taskID    string
	providers []string
	dueAt     *time.Time
	dueAfter  int64
	dueOffset time.Duration
	dueFixed  bool
	fixedAt   *time.Time
}

var errPlanConflict, errPlanNoop, errPlanInvalid = errors.New("plan_conflict"), errors.New("plan_noop"), errors.New("plan_invalid")

func newPlanApplyCmd(env Env) *cobra.Command {
	var file string
	var format string
	var dry, asJSON bool
	c := &cobra.Command{Use: "apply --file PATH [--dry-run] [--format text|mermaid|json] [--json]", Short: "Validate or atomically apply a TOML or JSON task plan", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return done(runPlanApply(c.Context(), env, file, dry, format, asJSON))
		}}
	c.Flags().StringVar(&file, "file", "", "TOML or JSON plan manifest")
	_ = c.MarkFlagRequired("file")
	c.Flags().BoolVar(&dry, "dry-run", false, "validate without writing")
	c.Flags().StringVar(&format, "format", "text", "output format: text, mermaid, or json")
	c.Flags().BoolVar(&asJSON, "json", false, "write the standard Herdarchy JSON result")
	return writesResult(c)
}

func runPlanApply(ctx context.Context, env Env, file string, dry bool, format string, asJSON bool) int {
	const name = "plan apply"
	jsonOutput := asJSON || format == "json"
	fail := func(f *failure) int {
		return report(env, jsonOutput, reply{command: name, outcome: OutcomeError, failure: f})
	}
	if format != "text" && format != "mermaid" && format != "json" {
		return fail(&failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("unsupported plan format %q (valid formats: text, mermaid, json)", format), next: "Pass --format text, --format mermaid, or --format json."})
	}
	m, err := readPlan(file)
	if err != nil {
		return fail(planFailure("plan_invalid", err.Error()))
	}
	d, f := loadDeployment(env)
	if f != nil {
		return fail(f)
	}
	caller, agents, err := resolveCallerByPaneAndAgents(ctx, env, d)
	now := env.Now()
	if err != nil {
		return fail(callerIdentityFailure(err))
	}
	m, err = expandPlanPresets(m)
	if err != nil {
		return fail(planFailure("plan_invalid", err.Error()))
	}
	steps, err := normalizePlan(m, caller.Role, now)
	if err != nil {
		return fail(planFailure("plan_invalid", err.Error()))
	}
	var same bool
	var messageIDs []string
	if dry {
		err = store.Read(ctx, d.root, func(s *store.Snapshot) (e error) {
			same, messageIDs, e = checkPlanState(s, m.PlanID, caller.Role, steps)
			return
		})
	} else {
		err = writeAndWake(ctx, env, d, now, wakeOpts{agents: agents}, func(tx *store.Tx) error {
			var e error
			same, messageIDs, e = checkPlanState(tx.Snapshot, m.PlanID, caller.Role, steps)
			if e != nil {
				return e
			}
			if same {
				return errPlanNoop
			}
			for _, s := range steps {
				msg := store.Message{From: caller.Role, To: s.To, Kind: s.Kind, TaskID: s.taskID, Body: s.Body, Due: s.dueAt, DueAfterSec: s.dueAfter, Prerequisites: s.providers}
				stored, e := tx.Send(msg, name)
				if e != nil {
					return e
				}
				messageIDs = append(messageIDs, stored.ID)
			}
			return nil
		})
		if err == nil || errors.Is(err, errPlanNoop) {
			return planOutput(env, name, format, jsonOutput, m.PlanID, steps, messageIDs, false, same)
		}
	}
	if err != nil {
		f := storeFailure(err)
		if errors.Is(err, errPlanConflict) {
			f = planFailure("plan_conflict", "existing messages differ from this plan")
		}
		if errors.Is(err, errPlanInvalid) {
			f = planFailure("plan_invalid", strings.TrimPrefix(err.Error(), errPlanInvalid.Error()+": "))
		}
		return fail(f)
	}
	return planOutput(env, name, format, jsonOutput, m.PlanID, steps, messageIDs, true, same)
}

func expandPlanPresets(m planManifest) (planManifest, error) {
	steps := make([]planStep, 0, len(m.Steps))
	terminals := make(map[string]string)
	baseIDs := make(map[string]bool, len(m.Steps))
	expandedIDs := make(map[string]bool)
	for _, step := range m.Steps {
		if baseIDs[step.ID] {
			return planManifest{}, fmt.Errorf("duplicate step id %q", step.ID)
		}
		baseIDs[step.ID] = true
	}
	for _, step := range m.Steps {
		preset := strings.TrimSpace(step.Preset)
		if preset == "" {
			if step.GateTo != nil || step.RolloutTo != nil || step.Decision != nil {
				return planManifest{}, fmt.Errorf("preset-only fields require a preset in step %q", step.ID)
			}
			step.After = slices.Clone(step.After)
			steps = append(steps, step)
			continue
		}
		if preset != "pr-rollout" {
			return planManifest{}, fmt.Errorf("unknown preset %q in step %q", preset, step.ID)
		}
		if strings.TrimSpace(step.ID) == "" {
			return planManifest{}, fmt.Errorf("preset %q requires a non-empty step id", preset)
		}
		if step.Kind == store.KindNote {
			return planManifest{}, fmt.Errorf("preset %q cannot use kind %q in step %q", preset, step.Kind, step.ID)
		}
		if step.Kind != "" && step.Kind != store.KindAsk {
			return planManifest{}, fmt.Errorf("invalid kind %q for preset %q in step %q", step.Kind, preset, step.ID)
		}
		decision := ""
		if step.Decision != nil {
			decision = strings.TrimSpace(*step.Decision)
		}
		if decision == "" {
			return planManifest{}, fmt.Errorf("preset %q requires decision in step %q", preset, step.ID)
		}
		if !strings.HasPrefix(decision, "decision:") {
			decision = "decision:" + decision
		}
		if _, err := store.ParseDepRef(decision); err != nil {
			return planManifest{}, fmt.Errorf("invalid decision %q in step %q", decision, step.ID)
		}
		gateTo := ""
		if step.GateTo != nil {
			gateTo = strings.TrimSpace(*step.GateTo)
		}
		if gateTo == "" {
			gateTo = store.Meta
		}
		rolloutTo := ""
		if step.RolloutTo != nil {
			rolloutTo = strings.TrimSpace(*step.RolloutTo)
		}
		brief := strings.TrimSpace(step.Body)
		implID := step.ID + "-impl"
		approveID := step.ID + "-approve-merge"
		collectID := step.ID + "-merge-and-collect"
		generated := []planStep{
			planStep{ID: implID, To: step.To, Kind: store.KindAsk, Due: step.Due, Resource: step.Resource, After: slices.Clone(step.After),
				Body: "Implement this brief:\n\n" + brief + "\n\nProvide local evidence and request an independent review."},
			planStep{ID: approveID, To: gateTo, Kind: store.KindAsk, Due: step.Due, After: []string{implID},
				Body: "Request approval to merge under " + decision + "."},
			planStep{ID: collectID, To: step.To, Kind: store.KindAsk, Due: step.Due, After: []string{approveID, decision},
				Body: "Merge the approved change and collect the implementation work."},
		}
		terminal := collectID
		if rolloutTo != "" {
			rolloutID := step.ID + "-rollout"
			generated = append(generated, planStep{ID: rolloutID, To: rolloutTo, Kind: store.KindAsk, Due: step.Due,
				After: []string{collectID}, Body: "Roll out the merged change and verify the result."})
			terminal = rolloutID
		}
		for _, expanded := range generated {
			if baseIDs[expanded.ID] || expandedIDs[expanded.ID] {
				return planManifest{}, fmt.Errorf("expanded step id %q collides with another step id", expanded.ID)
			}
			expandedIDs[expanded.ID] = true
		}
		steps = append(steps, generated...)
		terminals[step.ID] = terminal
	}
	for i := range steps {
		for j, ref := range steps[i].After {
			if terminal, ok := terminals[ref]; ok {
				steps[i].After[j] = terminal
				continue
			}
			if taskID, ok := strings.CutPrefix(ref, "task:"+m.PlanID+"/"); ok {
				if terminal, found := terminals[taskID]; found {
					steps[i].After[j] = "task:" + m.PlanID + "/" + terminal
				}
			}
		}
	}
	m.Steps = steps
	return m, nil
}

func readPlan(path string) (planManifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return planManifest{}, err
	}
	var m planManifest
	if strings.EqualFold(filepath.Ext(path), ".json") {
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&m); err != nil {
			return m, err
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			if err == nil {
				return m, errors.New("unexpected trailing JSON value")
			}
			return m, err
		}
	} else {
		md, err := toml.Decode(string(b), &m)
		if err != nil {
			return m, err
		}
		if keys := md.Undecoded(); len(keys) > 0 {
			return m, fmt.Errorf("unknown TOML key %q", keys[0].String())
		}
	}
	if err := resolvePlanBodyFiles(path, &m); err != nil {
		return m, err
	}
	return m, nil
}

func resolvePlanBodyFiles(manifestPath string, m *planManifest) error {
	root, err := filepath.Abs(filepath.Dir(manifestPath))
	if err != nil {
		return fmt.Errorf("resolve manifest directory: %w", err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return fmt.Errorf("resolve manifest directory: %w", err)
	}
	for i := range m.Steps {
		s := &m.Steps[i]
		inline := strings.TrimSpace(s.Body)
		bodyFile := strings.TrimSpace(s.BodyFile)
		if (s.Body != "" && s.BodyFile != "") || (inline == "" && bodyFile == "") {
			return fmt.Errorf("step %q must set exactly one of body or body_file", s.ID)
		}
		if bodyFile == "" {
			continue
		}
		if filepath.IsAbs(bodyFile) || filepath.VolumeName(bodyFile) != "" {
			return fmt.Errorf("body_file for step %q must be relative to the manifest", s.ID)
		}
		resolved, err := filepath.EvalSymlinks(filepath.Join(root, bodyFile))
		if err != nil {
			return fmt.Errorf("resolve body_file for step %q: %w", s.ID, err)
		}
		rel, err := filepath.Rel(root, resolved)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
			return fmt.Errorf("body_file for step %q escapes the manifest directory", s.ID)
		}
		body, err := os.ReadFile(resolved)
		if err != nil {
			return fmt.Errorf("read body_file for step %q: %w", s.ID, err)
		}
		s.Body = strings.TrimSpace(string(body))
		if s.Body == "" {
			return fmt.Errorf("body_file for step %q is empty", s.ID)
		}
		s.BodyFile = ""
	}
	return nil
}

func normalizePlan(m planManifest, caller string, now time.Time) ([]planStep, error) {
	if store.ValidTaskID(m.PlanID) != nil || utf8.RuneCountInString(m.PlanID) > 64 || strings.ContainsAny(m.PlanID, "/:") || len(m.Steps) == 0 {
		return nil, errors.New("plan_id or steps is invalid")
	}
	index := map[string]int{}
	for i := range m.Steps {
		s := &m.Steps[i]
		if store.ValidTaskID(s.ID) != nil || utf8.RuneCountInString(s.ID) > 64 || strings.ContainsAny(s.ID, "/:") || index[s.ID] > 0 {
			return nil, fmt.Errorf("invalid or duplicate step id %q", s.ID)
		}
		index[s.ID] = i + 1
		s.taskID = m.PlanID + "/" + s.ID
		if store.ValidTaskID(s.taskID) != nil || store.ValidRole(s.To) != nil || s.To == caller {
			return nil, fmt.Errorf("invalid task ID or recipient in step %q", s.ID)
		}
		if s.Kind == "" {
			s.Kind = store.KindAsk
		}
		if s.Kind != store.KindAsk && s.Kind != store.KindNote {
			return nil, fmt.Errorf("invalid kind in step %q", s.ID)
		}
		if s.Resource != "" {
			slot := "slot:" + s.Resource
			if _, err := store.ParseDepRef(slot); err != nil {
				return nil, fmt.Errorf("invalid resource in step %q: %w", s.ID, err)
			}
			if !slices.Contains(s.After, slot) {
				s.After = append(s.After, slot)
			}
		}
		if strings.TrimSpace(s.BodyFile) != "" {
			return nil, fmt.Errorf("body_file for step %q was not resolved", s.ID)
		}
		s.Body = strings.TrimSpace(s.Body)
		if s.Body == "" {
			return nil, fmt.Errorf("empty body in step %q", s.ID)
		}
		if s.Kind == store.KindNote {
			if s.Due != "" || len(s.After) > 0 {
				return nil, fmt.Errorf("note step %q cannot have due or after", s.ID)
			}
			continue
		}
		due := s.Due
		if due == "" {
			due = "+30m"
		}
		at, err := parseDue(due, now)
		if err != nil {
			return nil, err
		}
		if err = store.CheckAskDue(at, now); err != nil {
			return nil, err
		}
		if len(s.After) == 0 {
			s.dueAt = &at
			if strings.HasPrefix(due, "+") {
				s.dueOffset = at.Sub(now)
			} else {
				s.dueFixed = true
			}
		} else {
			s.dueAfter = dueAfterSeconds(at, now)
			if !strings.HasPrefix(due, "+") {
				s.fixedAt = &at
			}
		}
	}
	for i := range m.Steps {
		s := &m.Steps[i]
		for _, ref := range s.After {
			if strings.Contains(ref, ":") {
				d, err := store.ParseDepRef(ref)
				if err != nil {
					return nil, err
				}
				ref = d.String()
			} else {
				j := index[ref] - 1
				if j < 0 {
					return nil, fmt.Errorf("unknown step %q", ref)
				}
				ref = "task:" + m.Steps[j].taskID
			}
			id, planRef := strings.CutPrefix(ref, "task:"+m.PlanID+"/")
			if ref == "task:"+s.taskID || slices.Contains(s.providers, ref) || planRef && (index[id] == 0 || m.Steps[index[id]-1].Kind == store.KindNote) {
				return nil, fmt.Errorf("invalid prerequisite in step %q", s.ID)
			}
			s.providers = append(s.providers, ref)
		}
		sort.Strings(s.providers)
	}
	state := make([]uint8, len(m.Steps))
	var visit func(int) bool
	visit = func(i int) bool {
		if state[i] == 1 {
			return false
		}
		if state[i] == 2 {
			return true
		}
		state[i] = 1
		for _, p := range m.Steps[i].providers {
			if id, ok := strings.CutPrefix(p, "task:"+m.PlanID+"/"); ok {
				if j := index[id]; j > 0 && !visit(j-1) {
					return false
				}
			}
		}
		state[i] = 2
		return true
	}
	for i := range m.Steps {
		if !visit(i) {
			return nil, errors.New("dependency cycle")
		}
	}
	return m.Steps, nil
}

func checkPlanState(s *store.Snapshot, id, caller string, steps []planStep) (bool, []string, error) {
	got, err := s.PlanMessages(id)
	if err != nil {
		return false, nil, err
	}
	if len(got) > 0 {
		if len(got) != len(steps) {
			return false, nil, errPlanConflict
		}
		byTask := make(map[string]store.PlanMessage, len(got))
		for _, p := range got {
			byTask[p.TaskID] = p
		}
		ids := make([]string, 0, len(steps))
		for _, step := range steps {
			p, ok := byTask[step.taskID]
			dueMatches := p.DueAfterSec == step.dueAfter
			if step.fixedAt != nil {
				dueMatches = p.DueAfterSec == dueAfterSeconds(*step.fixedAt, p.SentAt)
			} else if step.dueAt != nil {
				dueMatches = dueMatches && p.Due != nil && (step.dueFixed && p.Due.Equal(*step.dueAt) || !step.dueFixed && p.Due.Sub(p.SentAt) == step.dueOffset)
			}
			if !ok || p.From != caller || p.To != step.To || p.Kind != step.Kind || p.Body != step.Body || !dueMatches || !slices.Equal(p.Providers, step.providers) {
				return false, nil, errPlanConflict
			}
			ids = append(ids, p.ID)
		}
		return true, ids, nil
	}
	for _, step := range steps {
		r, ok, err := s.Role(step.To)
		if err != nil {
			return false, nil, err
		}
		if step.To != store.Meta && (!ok || r.State != store.RoleActive) {
			return false, nil, fmt.Errorf("%w: recipient %q is unavailable", errPlanInvalid, step.To)
		}
	}
	return false, nil, nil
}

func planFailure(code, msg string) *failure {
	return &failure{code: code, scope: "plan", exit: ExitRefused, message: msg, next: "Correct the plan manifest or inspect its existing messages."}
}

func planOutput(env Env, cmd, format string, asJSON bool, planID string, steps []planStep, messageIDs []string, dry, same bool) int {
	if messageIDs == nil {
		messageIDs = []string{}
	}
	graph := ""
	if format == "mermaid" {
		graph = renderPlanMermaid(steps)
	}
	if asJSON {
		stepData := make([]map[string]any, 0, len(steps))
		for _, step := range steps {
			after := slices.Clone(step.providers)
			if after == nil {
				after = []string{}
			}
			stepData = append(stepData, map[string]any{"id": step.ID, "task_id": step.taskID, "to": step.To, "kind": step.Kind, "after": after})
		}
		data := map[string]any{"plan_id": planID, "dry_run": dry, "idempotent": same, "steps": stepData, "message_ids": messageIDs}
		if format == "mermaid" {
			data["preview"] = graph
		}
		return report(env, true, reply{command: cmd, outcome: OutcomeOK, data: data})
	}
	if format == "mermaid" {
		if _, err := io.WriteString(env.Stdout, graph); err != nil {
			return ExitError
		}
		return ExitOK
	}
	fmt.Fprintf(env.Stdout, "plan %s: dry_run=%t idempotent=%t\n", planID, dry, same)
	return ExitOK
}

func renderPlanMermaid(steps []planStep) string {
	ordered := slices.Clone(steps)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].ID < ordered[j].ID })
	stepNodes := make(map[string]string, len(ordered))
	for i, step := range ordered {
		stepNodes[step.taskID] = fmt.Sprintf("step%d", i)
	}

	externals := map[string]bool{}
	for _, step := range ordered {
		for _, provider := range step.providers {
			taskID, isTask := strings.CutPrefix(provider, "task:")
			if _, ok := stepNodes[taskID]; !isTask || !ok {
				externals[provider] = true
			}
		}
	}
	prerequisites := make([]string, 0, len(externals))
	for provider := range externals {
		prerequisites = append(prerequisites, provider)
	}
	sort.Strings(prerequisites)
	externalNodes := make(map[string]string, len(prerequisites))
	for i, provider := range prerequisites {
		externalNodes[provider] = fmt.Sprintf("prereq%d", i)
	}

	var out strings.Builder
	out.WriteString("flowchart LR\n")
	for _, step := range ordered {
		label := fmt.Sprintf("id: %s\nto: %s\nkind: %s", step.ID, step.To, step.Kind)
		fmt.Fprintf(&out, "%s[\"%s\"]\n", stepNodes[step.taskID], escapeMermaidLabel(label))
	}
	for _, provider := range prerequisites {
		fmt.Fprintf(&out, "%s[\"%s\"]\n", externalNodes[provider], escapeMermaidLabel("prerequisite: "+provider))
	}
	type edge struct{ from, to string }
	var edges []edge
	for _, step := range ordered {
		for _, provider := range step.providers {
			taskID, isTask := strings.CutPrefix(provider, "task:")
			from, ok := stepNodes[taskID]
			if !isTask || !ok {
				from = externalNodes[provider]
			}
			edges = append(edges, edge{from: from, to: stepNodes[step.taskID]})
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].from == edges[j].from {
			return edges[i].to < edges[j].to
		}
		return edges[i].from < edges[j].from
	})
	for _, edge := range edges {
		fmt.Fprintf(&out, "%s --> %s\n", edge.from, edge.to)
	}
	return out.String()
}
