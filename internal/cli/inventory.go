package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// status shows what the local store records about itself. It reads one
// snapshot and nothing else: no herdr call, no network and no change to the
// store. SQLite creates the -wal and -shm files of the WAL database when they
// are missing. Only --enforcers also lists the live herdr agents.

const statusLong = `Show what the local store records about itself: its store ID, its machine
ID and local availability.

It also lists the active policy overrides, if there are any.

It reads one consistent snapshot of the local store and nothing else: no
herdr call, no network access and no change to the store. When they are
missing, SQLite creates the store's -wal and -shm files.

With --enforcers, it also asks the local herdr for its live agents to check
Meta and Lead engines, and uses the recorded engines when herdr is unavailable.`

// readIdentity opens the local store and reads its enrollment and active
// policy overrides.
func readIdentity(ctx context.Context, env Env) (identity, *failure) {
	d, f := loadDeployment(env)
	if f != nil {
		return identity{}, f
	}
	var id identity
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		enrolled, err := s.Enrollment(d.seed())
		if err != nil {
			return err
		}
		id = newIdentity(enrolled)
		id.PolicyOverrides, err = s.ActivePolicyOverrides(env.Now())
		return err
	})
	if err != nil {
		return identity{}, storeFailure(err)
	}
	return id, nil
}

// identity is the data of status.
type identity struct {
	StoreID   string       `json:"store_id"`
	MachineID string       `json:"machine_id"`
	Coverage  coverageJSON `json:"coverage"`

	PolicyOverrides []store.PolicyOverride `json:"policy_overrides,omitempty"`
}

type coverageJSON struct {
	Local localCoverage `json:"local"`
}

type localCoverage struct {
	Status string `json:"status"`
}

// newIdentity returns the local identity and availability of enrollment id.
func newIdentity(id store.Identity) identity {
	return identity{
		StoreID:   id.StoreID,
		MachineID: id.MachineID,
		Coverage: coverageJSON{
			Local: localCoverage{Status: "available"},
		},
	}
}

func newStatusCmd(env Env) *cobra.Command {
	var asJSON, showEnforcers bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the store ID, machine ID and coverage",
		Long:  statusLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runStatus(cmd.Context(), env, asJSON, showEnforcers))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.Flags().BoolVar(&showEnforcers, "enforcers", false, "also show hook/gate liveness, tier engine policy drift, and Codex hook trust status")
	return writesResult(cmd)
}

type enforcerEventJSON struct {
	Enforcer  string `json:"enforcer"`
	Host      string `json:"host,omitempty"`
	Role      string `json:"role,omitempty"`
	Decision  string `json:"decision"`
	Detail    string `json:"detail,omitempty"`
	CreatedAt string `json:"created_at"`
}

type enforcerIssueJSON struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Title   string `json:"title"`
	Detail  string `json:"detail"`
}

type statusWithEnforcers struct {
	identity
	EnforcerEvents []enforcerEventJSON `json:"enforcer_events"`
	EnforcerIssues []enforcerIssueJSON `json:"enforcer_issues"`
}

// runStatus reports the local store's identity and availability.
func runStatus(ctx context.Context, env Env, asJSON, showEnforcers bool) int {
	id, f := readIdentity(ctx, env)
	if f != nil {
		return report(env, asJSON, reply{command: "status", outcome: OutcomeError, failure: f})
	}
	if !showEnforcers {
		r := reply{
			command: "status",
			outcome: OutcomeOK,
			data:    id,
			human:   func(w io.Writer) error { return writeStatus(w, id) },
		}
		return report(env, asJSON, r)
	}
	out := statusWithEnforcers{
		identity:       id,
		EnforcerEvents: make([]enforcerEventJSON, 0),
		EnforcerIssues: make([]enforcerIssueJSON, 0),
	}
	if d, df := loadDeployment(env); df == nil {
		agents, agentsErr := (herdr.Client{Runner: env.Runner}).AgentList(ctx)
		_ = store.Read(ctx, d.root, func(s *store.Snapshot) error {
			events, err := s.RecentEnforcerEvents(20)
			if err != nil {
				return err
			}
			for _, ev := range events {
				out.EnforcerEvents = append(out.EnforcerEvents, enforcerEventJSON{
					Enforcer:  ev.Enforcer,
					Host:      ev.Host,
					Role:      ev.Role,
					Decision:  ev.Decision,
					Detail:    ev.Detail,
					CreatedAt: ev.CreatedAt.UTC().Format(patrol.DueLayout),
				})
			}
			roles, err := s.Roles()
			if err != nil {
				return err
			}
			live, _ := liveRoleAgents(d.local.MachineID, agents, roles)
			engineRoles := make([]patrol.TierEngineRole, 0)
			for _, role := range roles {
				if role.State != store.RoleActive || (role.Tier != store.TierMeta && role.Tier != store.TierLead) {
					continue
				}
				// Without herdr, only a recorded pane suggests that the role runs.
				a, ok := live[role.Role]
				if (agentsErr == nil && !ok) || (agentsErr != nil && role.PaneID == "") {
					continue
				}
				engineRoles = append(engineRoles, patrol.TierEngineRole{
					Role: role.Role, Tier: role.Tier, Engine: cmp.Or(a.Agent, role.AgentKind), PaneID: cmp.Or(a.PaneID, role.PaneID),
				})
			}
			for _, li := range patrol.CheckTierEnginePolicy(d.cfg.Spawn, engineRoles) {
				out.EnforcerIssues = append(out.EnforcerIssues, enforcerIssueJSON{
					Kind:    li.Kind,
					Subject: li.Subject,
					Title:   li.Title,
					Detail:  li.Detail,
				})
			}
			return nil
		})
	}
	for _, li := range patrol.CheckCodexPluginHookTrust(env.Getenv("HOME"), env.Getenv("CODEX_HOME")) {
		out.EnforcerIssues = append(out.EnforcerIssues, enforcerIssueJSON{
			Kind:    li.Kind,
			Subject: li.Subject,
			Title:   li.Title,
			Detail:  li.Detail,
		})
	}
	r := reply{
		command: "status",
		outcome: OutcomeOK,
		data:    out,
		human: func(w io.Writer) error {
			if err := writeStatus(w, out.identity); err != nil {
				return err
			}
			if _, err := fmt.Fprintf(w, "enforcer_events  %d recent\n", len(out.EnforcerEvents)); err != nil {
				return err
			}
			for _, ev := range out.EnforcerEvents {
				if _, err := fmt.Fprintf(w, "  %s  %-22s  %-14s  %s\n", ev.CreatedAt, ev.Enforcer, ev.Role, ev.Decision); err != nil {
					return err
				}
			}
			if len(out.EnforcerIssues) > 0 {
				if _, err := fmt.Fprintf(w, "enforcer_issues  %d\n", len(out.EnforcerIssues)); err != nil {
					return err
				}
				for _, iss := range out.EnforcerIssues {
					if _, err := fmt.Fprintf(w, "  %s [%s]: %s — %s\n", iss.Subject, iss.Kind, iss.Title, iss.Detail); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
	return report(env, asJSON, r)
}

func writeStatus(w io.Writer, d identity) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "store\t%s\n", d.StoreID)
	fmt.Fprintf(tw, "machine\t%s\n", d.MachineID)
	fmt.Fprintf(tw, "coverage\tlocal %s\n", d.Coverage.Local.Status)
	for _, o := range d.PolicyOverrides {
		fmt.Fprintf(tw, "policy_override\t%s reason=%q\n", policyOverrideSummary(o), o.Reason)
	}
	return tw.Flush()
}
