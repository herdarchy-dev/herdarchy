package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/spf13/cobra"
)

type policyOverrideData struct {
	Overrides []store.PolicyOverride      `json:"overrides"`
	Events    []store.PolicyOverrideEvent `json:"events,omitempty"`
}
type policyOverrideValue struct{ key, value string }

func newPolicyCmd(env Env) *cobra.Command {
	var worker, backend, until, reason, key string
	var limits []string
	var all, expired, asJSON bool
	set := &cobra.Command{Use: "set", Short: "Set timed policy overrides", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		return done(runPolicyOverrideSet(c.Context(), env, c.Flags().Changed("worker-kind"), worker, c.Flags().Changed("review-backend"), backend, limits, until, reason, asJSON))
	}}
	f := set.Flags()
	f.StringVar(&worker, "worker-kind", "", "default worker kind: claude, codex, or agy")
	f.StringVar(&backend, "review-backend", "", "default review backend: claude, codex, or agy")
	f.StringArrayVar(&limits, "max-concurrent", nil, "worker limit as KIND=N; repeat for multiple kinds")
	f.StringVar(&until, "until", "", "expiry as RFC3339 or +DURATION (required; at most 24h)")
	f.StringVar(&reason, "reason", "", "why this override is set (required)")
	f.BoolVar(&asJSON, "json", false, "write the result as JSON")
	set.MarkFlagsOneRequired("worker-kind", "review-backend", "max-concurrent")
	_ = set.MarkFlagRequired("until")
	_ = set.MarkFlagRequired("reason")
	status := &cobra.Command{Use: "status", Short: "Show active policy overrides", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		return done(runPolicyOverrideStatus(c.Context(), env, expired, asJSON))
	}}
	status.Flags().BoolVar(&expired, "include-expired", false, "include recent policy override events")
	status.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	clear := &cobra.Command{Use: "clear", Short: "Clear policy overrides", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		return done(runPolicyOverrideClear(c.Context(), env, c.Flags().Changed("key"), key, all, reason, asJSON))
	}}
	f = clear.Flags()
	f.StringVar(&key, "key", "", "override key to clear")
	f.BoolVar(&all, "all", false, "clear every policy override")
	f.StringVar(&reason, "reason", "", "why the override is cleared (required)")
	f.BoolVar(&asJSON, "json", false, "write the result as JSON")
	clear.MarkFlagsOneRequired("key", "all")
	clear.MarkFlagsMutuallyExclusive("key", "all")
	_ = clear.MarkFlagRequired("reason")
	writesResult(set)
	writesResult(status)
	writesResult(clear)
	return newParent("policy", "Set, inspect, and clear local policy overrides", newParent("override", "Manage timed policy overrides", set, status, clear))
}

func runPolicyOverrideSet(ctx context.Context, env Env, workerSet bool, worker string, backendSet bool, backend string, limits []string, until, reason string, asJSON bool) int {
	r, now := reply{command: "policy override set", outcome: OutcomeError}, env.Now()
	expires, err := parsePolicyOverrideExpiry(until, now)
	values := make([]policyOverrideValue, 0, 2+len(limits))
	if workerSet {
		values = append(values, policyOverrideValue{store.OverrideWorkerKind, worker})
	}
	if backendSet {
		values = append(values, policyOverrideValue{store.OverrideReviewBackend, backend})
	}
	for _, raw := range limits {
		kind, value, ok := strings.Cut(raw, "=")
		if !ok {
			value = ""
		}
		values = append(values, policyOverrideValue{store.OverrideMaxConcurrentPrefix + kind, value})
	}
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v.key] && err == nil {
			err = fmt.Errorf("--max-concurrent may specify each kind once")
		}
		seen[v.key] = true
		if err == nil {
			err = store.ValidOverrideKeyValue(v.key, v.value)
		}
	}
	if err != nil {
		return policyFailure(env, asJSON, r, policyOverrideInputFailure(err))
	}
	return runPolicyOverrideWrite(ctx, env, "set", "set", reason, now, asJSON, func(tx *store.Tx, actor string) (any, int, error) {
		saved := make([]store.PolicyOverride, 0, len(values))
		for _, v := range values {
			o, err := tx.SetPolicyOverride(v.key, v.value, expires, reason, actor)
			if err != nil {
				return nil, 0, err
			}
			saved = append(saved, o)
		}
		return policyOverrideData{Overrides: saved}, len(saved), nil
	})
}

func runPolicyOverrideStatus(ctx context.Context, env Env, includeExpired, asJSON bool) int {
	r := reply{command: "policy override status", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		return policyFailure(env, asJSON, r, f)
	}
	data := policyOverrideData{}
	err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		data.Overrides, err = s.ActivePolicyOverrides(env.Now())
		if err == nil && includeExpired {
			data.Events, err = s.ListPolicyOverrideEvents(50)
		}
		return err
	})
	if err != nil {
		return policyFailure(env, asJSON, r, storeFailure(err))
	}
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error { return writePolicyOverrideStatus(w, data, includeExpired) }
	return report(env, asJSON, r)
}

func writePolicyOverrideStatus(w io.Writer, data policyOverrideData, includeExpired bool) error {
	if _, err := fmt.Fprintln(w, "Active overrides:"); err != nil {
		return err
	}
	for _, o := range data.Overrides {
		if _, err := fmt.Fprintf(w, "  %s=%s reason=%q set_by=%s expires_at=%s\n", o.Key, o.Value, o.Reason, o.SetBy, o.ExpiresAt); err != nil {
			return err
		}
	}
	if includeExpired {
		if _, err := fmt.Fprintln(w, "Recent events:"); err != nil {
			return err
		}
		for _, e := range data.Events {
			expires := "none"
			if e.ExpiresAt != nil {
				expires = *e.ExpiresAt
			}
			if _, err := fmt.Fprintf(w, "  #%d %s %s=%s actor=%s reason=%q expires_at=%s at=%s\n", e.EventID, e.Action, e.Key, e.Value, e.Actor, e.Reason, expires, e.At); err != nil {
				return err
			}
		}
	}
	return nil
}

func runPolicyOverrideClear(ctx context.Context, env Env, keySet bool, key string, all bool, reason string, asJSON bool) int {
	r := reply{command: "policy override clear", outcome: OutcomeError}
	if keySet == all {
		return policyFailure(env, asJSON, r, policyOverrideInputFailure(errors.New("pass exactly one of --key or --all")))
	}
	return runPolicyOverrideWrite(ctx, env, "clear", "cleared", reason, env.Now(), asJSON, func(tx *store.Tx, actor string) (any, int, error) {
		if all {
			n, err := tx.ClearAllPolicyOverrides(reason, actor)
			return map[string]any{"cleared": n}, n, err
		}
		ok, err := tx.ClearPolicyOverride(key, reason, actor)
		n := 0
		if ok {
			n = 1
		}
		return map[string]any{"cleared": n}, n, err
	})
}

func runPolicyOverrideWrite(ctx context.Context, env Env, command, verb, reason string, now time.Time, asJSON bool, write func(*store.Tx, string) (any, int, error)) int {
	r := reply{command: "policy override " + command, outcome: OutcomeError}
	if strings.TrimSpace(reason) == "" {
		return policyFailure(env, asJSON, r, policyOverrideInputFailure(errors.New("--reason must not be empty")))
	}
	d, f := loadDeployment(env)
	if f != nil {
		return policyFailure(env, asJSON, r, f)
	}
	actor, f := policyOverrideActor(ctx, env)
	if f != nil {
		return policyFailure(env, asJSON, r, f)
	}
	var data any
	var count int
	err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error { var e error; data, count, e = write(tx, actor); return e })
	if err != nil {
		return policyFailure(env, asJSON, r, storeFailure(err))
	}
	return policySuccess(env, asJSON, r, data, "%s %d policy override(s)\n", verb, count)
}

func parsePolicyOverrideExpiry(raw string, now time.Time) (time.Time, error) {
	expiry, err := parseDueFlag(raw, now, "--until")
	if err != nil {
		return time.Time{}, err
	}
	if !expiry.After(now) || expiry.After(now.Add(store.MaxPolicyOverrideTTL)) {
		return time.Time{}, &store.Error{Code: store.CodePolicyRefused, Err: fmt.Errorf("--until must be in the next %s", store.MaxPolicyOverrideTTL)}
	}
	return expiry, nil
}

func policyOverrideActor(ctx context.Context, env Env) (string, *failure) {
	if env.Getenv == nil || strings.TrimSpace(env.Getenv("HERDR_PANE_ID")) == "" {
		return "operator", nil
	}
	actor, f := callerRole(ctx, env)
	if f != nil && f.code == "mail_no_caller" {
		return "operator", nil
	}
	return actor, f
}

func policyOverrideInputFailure(err error) *failure {
	var se *store.Error
	if errors.As(err, &se) {
		return storeFailure(err)
	}
	return &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: err.Error(), next: "Check the policy override flags and retry."}
}

func policyFailure(env Env, asJSON bool, r reply, f *failure) int {
	r.failure = f
	return report(env, asJSON, r)
}
func policySuccess(env Env, asJSON bool, r reply, data any, format string, args ...any) int {
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error { _, err := fmt.Fprintf(w, format, args...); return err }
	return report(env, asJSON, r)
}
