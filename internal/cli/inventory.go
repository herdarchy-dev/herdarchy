package cli

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// status shows what the local store records about itself. It reads one
// snapshot and nothing else: no herdr call, no network and no change to the
// store. SQLite creates the -wal and -shm files of the WAL database when they
// are missing.

const statusLong = `Show what the local store records about itself: its store ID, its machine
ID and the coverage of each expected peer route. This version imports no
evidence from peer routes, so it reports each expected route as missing.

It reads one consistent snapshot of the local store and nothing else: no
herdr call, no network access and no change to the store. When they are
missing, SQLite creates the store's -wal and -shm files.`

// readEnrollment opens the local store and reads its enrollment.
func readEnrollment(ctx context.Context, env Env) (store.Identity, *failure) {
	d, f := loadDeployment(env)
	if f != nil {
		return store.Identity{}, f
	}
	var id store.Identity
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		var err error
		id, err = s.Enrollment(d.seed())
		return err
	})
	if err != nil {
		return store.Identity{}, storeFailure(err)
	}
	return id, nil
}

// identity is the data of status.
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

// newIdentity returns the identity and coverage of the enrollment id and,
// when it expects peer routes, the coverage failure. This version imports
// no evidence from peer routes, so each expected route is missing.
func newIdentity(id store.Identity) (identity, *failure) {
	out := identity{
		StoreID:   id.StoreID,
		MachineID: id.MachineID,
		Coverage: coverageJSON{
			Local:   localCoverage{Status: "available", Kinds: store.Kinds},
			Sources: map[string]sourceCoverage{},
		},
	}
	var gaps []string
	for _, r := range id.Routes {
		out.Coverage.Sources[r.ID] = sourceCoverage{
			StoreID:   r.StoreID,
			MachineID: r.MachineID,
			Kinds:     r.Kinds,
			Status:    "missing",
		}
		gaps = append(gaps, r.ID+" missing")
	}
	if len(gaps) == 0 {
		return out, nil
	}
	return out, &failure{code: "coverage_incomplete", scope: "coverage", exit: ExitTempFail,
		message: "no usable evidence from expected peer routes: " + strings.Join(gaps, ", "),
		next:    "The result covers the routes with usable evidence; run again once the missing evidence is imported."}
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
	cmd.Flags().BoolVar(&showEnforcers, "enforcers", false, "also show recent hook/gate liveness events and Codex hook trust status")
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

// runStatus reports the store's identity: partial when coverage is
// incomplete, otherwise ok.
func runStatus(ctx context.Context, env Env, asJSON, showEnforcers bool) int {
	enrolled, f := readEnrollment(ctx, env)
	if f != nil {
		return report(env, asJSON, reply{command: "status", outcome: OutcomeError, failure: f})
	}
	id, cov := newIdentity(enrolled)
	if !showEnforcers {
		r := reply{
			command: "status",
			outcome: OutcomeOK,
			data:    id,
			human:   func(w io.Writer) error { return writeStatus(w, id) },
		}
		if cov != nil {
			r.outcome, r.failure = OutcomePartial, cov
		}
		return report(env, asJSON, r)
	}
	out := statusWithEnforcers{
		identity:       id,
		EnforcerEvents: make([]enforcerEventJSON, 0),
		EnforcerIssues: make([]enforcerIssueJSON, 0),
	}
	if d, df := loadDeployment(env); df == nil {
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
					if _, err := fmt.Fprintf(w, "  %s: %s — %s\n", iss.Subject, iss.Title, iss.Detail); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}
	if cov != nil {
		r.outcome, r.failure = OutcomePartial, cov
	}
	return report(env, asJSON, r)
}

func writeStatus(w io.Writer, d identity) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintf(tw, "store\t%s\n", d.StoreID)
	fmt.Fprintf(tw, "machine\t%s\n", d.MachineID)
	fmt.Fprintf(tw, "coverage\t%s\n", coverageText(d.Coverage))
	return tw.Flush()
}

func coverageText(c coverageJSON) string {
	parts := []string{"local " + c.Local.Status}
	for _, id := range slices.Sorted(maps.Keys(c.Sources)) {
		parts = append(parts, id+" "+c.Sources[id].Status)
	}
	return strings.Join(parts, ", ")
}
