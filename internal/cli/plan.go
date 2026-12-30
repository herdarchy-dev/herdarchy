package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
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
	PlanID string     `toml:"plan_id"`
	Steps  []planStep `toml:"steps"`
}
type planStep struct {
	ID        string   `toml:"id"`
	To        string   `toml:"to"`
	Kind      string   `toml:"kind"`
	Due       string   `toml:"due"`
	After     []string `toml:"after"`
	Body      string   `toml:"body"`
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
	var dry, asJSON bool
	c := &cobra.Command{Use: "apply --file PATH [--dry-run] [--json]", Short: "Validate or atomically apply a TOML task plan", Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return done(runPlanApply(c.Context(), env, file, dry, asJSON))
		}}
	c.Flags().StringVar(&file, "file", "", "TOML plan manifest")
	_ = c.MarkFlagRequired("file")
	c.Flags().BoolVar(&dry, "dry-run", false, "validate without writing")
	c.Flags().BoolVar(&asJSON, "json", false, "write the standard Herdarchy JSON result")
	return writesResult(c)
}

func runPlanApply(ctx context.Context, env Env, file string, dry, asJSON bool) int {
	const name = "plan apply"
	fail := func(f *failure) int {
		return report(env, asJSON, reply{command: name, outcome: OutcomeError, failure: f})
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
	steps, err := normalizePlan(m, caller.Role, now)
	if err != nil {
		return fail(planFailure("plan_invalid", err.Error()))
	}
	var same bool
	if dry {
		err = store.Read(ctx, d.root, func(s *store.Snapshot) (e error) { same, e = checkPlanState(s, m.PlanID, caller.Role, steps); return })
	} else {
		err = writeAndWake(ctx, env, d, now, wakeOpts{agents: agents}, func(tx *store.Tx) error {
			var e error
			same, e = checkPlanState(tx.Snapshot, m.PlanID, caller.Role, steps)
			if e != nil {
				return e
			}
			if same {
				return errPlanNoop
			}
			for _, s := range steps {
				msg := store.Message{From: caller.Role, To: s.To, Kind: s.Kind, TaskID: s.taskID, Body: s.Body, Due: s.dueAt, DueAfterSec: s.dueAfter, Prerequisites: s.providers}
				if _, e := tx.Send(msg, name); e != nil {
					return e
				}
			}
			return nil
		})
		if err == nil || errors.Is(err, errPlanNoop) {
			return planOutput(env, name, asJSON, m.PlanID, false, same)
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
	return planOutput(env, name, asJSON, m.PlanID, true, same)
}

func readPlan(path string) (planManifest, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return planManifest{}, err
	}
	var m planManifest
	md, err := toml.Decode(string(b), &m)
	if err != nil {
		return m, err
	}
	if keys := md.Undecoded(); len(keys) > 0 {
		return m, fmt.Errorf("unknown TOML key %q", keys[0].String())
	}
	return m, nil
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

func checkPlanState(s *store.Snapshot, id, caller string, steps []planStep) (bool, error) {
	got, err := s.PlanMessages(id)
	if err != nil {
		return false, err
	}
	if len(got) > 0 {
		if len(got) != len(steps) {
			return false, errPlanConflict
		}
		byTask := make(map[string]store.PlanMessage, len(got))
		for _, p := range got {
			byTask[p.TaskID] = p
		}
		for _, s := range steps {
			p, ok := byTask[s.taskID]
			dueMatches := p.DueAfterSec == s.dueAfter
			if s.fixedAt != nil {
				dueMatches = p.DueAfterSec == dueAfterSeconds(*s.fixedAt, p.SentAt)
			} else if s.dueAt != nil {
				dueMatches = dueMatches && p.Due != nil && (s.dueFixed && p.Due.Equal(*s.dueAt) || !s.dueFixed && p.Due.Sub(p.SentAt) == s.dueOffset)
			}
			if !ok || p.From != caller || p.To != s.To || p.Kind != s.Kind || p.Body != s.Body || !dueMatches || !slices.Equal(p.Providers, s.providers) {
				return false, errPlanConflict
			}
		}
		return true, nil
	}
	for _, p := range steps {
		r, ok, err := s.Role(p.To)
		if err != nil {
			return false, err
		}
		if p.To != store.Meta && (!ok || r.State != store.RoleActive) {
			return false, fmt.Errorf("%w: recipient %q is unavailable", errPlanInvalid, p.To)
		}
	}
	return false, nil
}

func planFailure(code, msg string) *failure {
	return &failure{code: code, scope: "plan", exit: ExitRefused, message: msg, next: "Correct the plan manifest or inspect its existing messages."}
}

func planOutput(env Env, cmd string, asJSON bool, id string, dry, same bool) int {
	data := map[string]any{"plan_id": id, "dry_run": dry, "idempotent": same}
	if asJSON {
		return report(env, true, reply{command: cmd, outcome: OutcomeOK, data: data})
	}
	fmt.Fprintf(env.Stdout, "plan %s: dry_run=%t idempotent=%t\n", id, dry, same)
	return ExitOK
}
