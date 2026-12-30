package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/remote"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/spf13/cobra"
)

const remotePolicyTimeout = 15 * time.Second

type policyOverrideData struct {
	Overrides []store.PolicyOverride      `json:"overrides"`
	Events    []store.PolicyOverrideEvent `json:"events,omitempty"`
	// Notified lists the Leads that --resume-blocked sent a note to.
	Notified []string `json:"notified,omitempty"`
}
type policyOverrideValue struct{ key, value string }

func newPolicyCmd(env Env) *cobra.Command {
	var worker, backend, until, reason, key string
	var limits []string
	var all, expired, resume, asJSON bool
	var fleet policyFleet
	set := &cobra.Command{Use: "set", Short: "Set timed policy overrides", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		return done(runPolicyOverrideSet(c.Context(), env, c.Flags().Changed("worker-kind"), worker, c.Flags().Changed("review-backend"), backend, limits, until, reason, resume, fleet, asJSON))
	}}
	f := set.Flags()
	f.StringVar(&worker, "worker-kind", "", "default worker kind: claude, codex, or agy")
	f.StringVar(&backend, "review-backend", "", "default review backend: claude, codex, or agy")
	f.StringArrayVar(&limits, "max-concurrent", nil, "worker limit as KIND=N or profile:NAME=N; repeat for multiple limits")
	f.StringVar(&until, "until", "", "expiry as RFC3339 or +DURATION (required; at most 24h)")
	f.StringVar(&reason, "reason", "", "why this override is set (required)")
	f.BoolVar(&resume, "resume-blocked", false, "also send a waking note to each active local Lead that patrol reports stopped with api_quota_limit")
	f.BoolVar(&asJSON, "json", false, "write the result as JSON")
	set.MarkFlagsOneRequired("worker-kind", "review-backend", "max-concurrent")
	_ = set.MarkFlagRequired("until")
	_ = set.MarkFlagRequired("reason")
	fleet.addFlags(set)
	set.MarkFlagsMutuallyExclusive("resume-blocked", "machine")
	status := &cobra.Command{Use: "status", Short: "Show active policy overrides", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		return done(fleet.run(c.Context(), env, "status", []string{fmt.Sprintf("--include-expired=%t", expired)}, asJSON, func(env Env, asJSON bool) int {
			return runPolicyOverrideStatus(c.Context(), env, expired, asJSON)
		}))
	}}
	status.Flags().BoolVar(&expired, "include-expired", false, "include recent policy override events")
	status.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	fleet.addFlags(status)
	clear := &cobra.Command{Use: "clear", Short: "Clear policy overrides", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		target := "--key=" + key
		if all {
			target = "--all"
		}
		if strings.TrimSpace(reason) == "" || !all && !store.ValidOverrideKey(key) {
			fleet = policyFleet{} // the local command refuses these; contact no host
		}
		return done(fleet.run(c.Context(), env, "clear", []string{target, "--reason=" + reason}, asJSON, func(env Env, asJSON bool) int {
			return runPolicyOverrideClear(c.Context(), env, c.Flags().Changed("key"), key, all, reason, asJSON)
		}))
	}}
	f = clear.Flags()
	f.StringVar(&key, "key", "", "override key to clear")
	f.BoolVar(&all, "all", false, "clear every policy override")
	f.StringVar(&reason, "reason", "", "why the override is cleared (required)")
	f.BoolVar(&asJSON, "json", false, "write the result as JSON")
	clear.MarkFlagsOneRequired("key", "all")
	clear.MarkFlagsMutuallyExclusive("key", "all")
	_ = clear.MarkFlagRequired("reason")
	fleet.addFlags(clear)
	writesResult(set)
	writesResult(status)
	writesResult(clear)
	return newParent("policy", "Set, inspect, and clear policy overrides", newParent("override", "Manage timed policy overrides", set, status, clear))
}

func runPolicyOverrideSet(ctx context.Context, env Env, workerSet bool, worker string, backendSet bool, backend string, limits []string, until, reason string, resume bool, fleet policyFleet, asJSON bool) int {
	r, now := reply{command: "policy override set", outcome: OutcomeError}, env.Now()
	expires, err := parsePolicyOverrideExpiry(until, now)
	values := make([]policyOverrideValue, 0, 2+len(limits))
	args := []string{"--until=" + store.Stamp(expires), "--reason=" + reason}
	if workerSet {
		values = append(values, policyOverrideValue{store.OverrideWorkerKind, worker})
		args = append(args, "--worker-kind="+worker)
	}
	if backendSet {
		values = append(values, policyOverrideValue{store.OverrideReviewBackend, backend})
		args = append(args, "--review-backend="+backend)
	}
	for _, raw := range limits {
		kind, value, ok := strings.Cut(raw, "=")
		if !ok {
			value = ""
		}
		values = append(values, policyOverrideValue{store.OverrideMaxConcurrentPrefix + kind, value})
		args = append(args, "--max-concurrent="+raw)
	}
	seen := make(map[string]bool, len(values))
	for _, v := range values {
		if seen[v.key] && err == nil {
			err = fmt.Errorf("--max-concurrent may specify each limit once")
		}
		seen[v.key] = true
		if err == nil {
			err = store.ValidOverrideKeyValue(v.key, v.value)
		}
	}
	if err != nil {
		return policyFailure(env, asJSON, r, policyOverrideInputFailure(err))
	}
	if strings.TrimSpace(reason) == "" {
		fleet = policyFleet{} // the local command refuses the reason; contact no host
	}
	write := func(tx *store.Tx, actor string) (any, int, error) {
		saved := make([]store.PolicyOverride, 0, len(values))
		for _, v := range values {
			o, err := tx.SetPolicyOverride(v.key, v.value, expires, reason, actor)
			if err != nil {
				return nil, 0, err
			}
			saved = append(saved, o)
		}
		data := policyOverrideData{Overrides: saved}
		var err error
		if resume {
			data.Notified, err = notifyQuotaBlockedLeads(tx, saved, actor)
		}
		return data, len(saved), err
	}
	return fleet.run(ctx, env, "set", args, asJSON, func(env Env, asJSON bool) int {
		return runPolicyOverrideWrite(ctx, env, "set", "set", reason, now, asJSON, write)
	})
}

// notifyQuotaBlockedLeads sends each quota-blocked Lead one waking note about
// the overrides just saved. It never replays the Lead's failed command.
func notifyQuotaBlockedLeads(tx *store.Tx, saved []store.PolicyOverride, actor string) ([]string, error) {
	leads, err := tx.QuotaBlockedLeads()
	if err != nil {
		return nil, err
	}
	body := "A runtime policy override is now active on this host:"
	for _, o := range saved {
		body += "\n- " + policyOverrideSummary(o)
	}
	body += "\nPatrol reports that you stopped on an API quota limit. Check 'herdarchy policy override status', then decide how to continue; no failed command was replayed."
	for _, lead := range leads {
		if _, err := tx.Send(store.Message{From: store.Meta, To: lead, Kind: store.KindNote, Body: body, Wakes: true}, actor); err != nil {
			return nil, err
		}
	}
	return leads, nil
}

func policyOverrideSummary(o store.PolicyOverride) string {
	return fmt.Sprintf("%s=%s until %s", o.Key, o.Value, o.ExpiresAt)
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
	err := writeAndWake(ctx, env, d, now, wakeOpts{}, func(tx *store.Tx) error { var e error; data, count, e = write(tx, actor); return e })
	if err != nil {
		return policyFailure(env, asJSON, r, storeFailure(err))
	}
	if set, ok := data.(policyOverrideData); ok && len(set.Notified) > 0 {
		return policySuccess(env, asJSON, r, data, "%s %d policy override(s); notified %s\n", verb, count, strings.Join(set.Notified, ", "))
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

// policyFleet selects the hosts of a policy override command: one remote
// machine, or the local host and every enabled remote machine. The zero value
// selects the local host only.
type policyFleet struct {
	machine    string
	oneMachine bool
	remotes    bool
}

func (p *policyFleet) addFlags(cmd *cobra.Command) {
	cmd.Flags().Func("machine", "run only on this enabled remote herdr machine over SSH", func(label string) error {
		p.machine, p.oneMachine = label, true
		return nil
	})
	cmd.Flags().BoolVar(&p.remotes, "remotes", false, "run on the local host and every enabled remote herdr machine over SSH")
	cmd.MarkFlagsMutuallyExclusive("machine", "remotes")
}

// policyHostResult is the outcome of a policy override command on one host.
// Data is the data that the same command reports without a host flag.
type policyHostResult struct {
	Machine   string          `json:"machine"`
	OK        bool            `json:"ok"`
	Data      json.RawMessage `json:"data,omitempty"`
	ErrorCode string          `json:"error_code,omitempty"`
	Error     string          `json:"error,omitempty"`
}

// run runs local as it is without a host flag. Otherwise it runs the command
// on each selected host, passing args to the remote ones, and reports a
// result for each host. A failed host does not stop the others.
func (p policyFleet) run(ctx context.Context, env Env, command string, args []string, asJSON bool, local func(Env, bool) int) int {
	if !p.oneMachine && !p.remotes {
		return local(env, asJSON)
	}
	r := reply{command: "policy override " + command, outcome: OutcomeError}
	var machines []remote.Machine
	var hosts []policyHostResult
	if p.oneMachine {
		m, f := findRemoteMachine(ctx, env, p.machine)
		if f != nil {
			return policyFailure(env, asJSON, r, f)
		}
		machines = []remote.Machine{m}
	} else {
		var err error
		if machines, err = remote.ListMachinesStrict(ctx, env.Runner, env.Stderr); err != nil {
			return policyFailure(env, asJSON, r, &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
				message: err.Error(), next: "No host was changed. Verify 'herdr machine list --json' succeeds and retry."})
		}
		var out bytes.Buffer
		localEnv := env
		localEnv.Stdout, localEnv.Stderr = &out, io.Discard
		local(localEnv, true)
		hosts = append(hosts, newPolicyHostResult("local", out.Bytes(), nil))
	}
	remoteCmd := remote.PathSetup + " policy override " + command + " --json"
	for _, arg := range args {
		remoteCmd += " " + shellQuote(arg)
	}
	remotes := make([]policyHostResult, len(machines))
	remote.ForEachBounded(machines, remote.SweepConcurrency, func(i int, m remote.Machine) {
		out, err := remote.RunSSH(ctx, env.Runner, env.Getenv, m.Target, remoteCmd, remotePolicyTimeout)
		remotes[i] = newPolicyHostResult(m.Label, out, err)
	})
	hosts = append(hosts, remotes...)
	r.outcome, r.data = OutcomeOK, map[string]any{"hosts": hosts}
	r.human = func(w io.Writer) error { _, err := io.WriteString(w, policyHostsText(command, hosts)); return err }
	failed := slices.DeleteFunc(slices.Clone(hosts), func(h policyHostResult) bool { return h.OK })
	if len(failed) > 0 {
		r.outcome = OutcomePartial
		r.failure = &failure{code: "policy_override_partial", scope: "ssh", exit: ExitTempFail,
			message: fmt.Sprintf("policy override %s failed on %d of %d host(s)", command, len(failed), len(hosts)),
			next:    "Fix the hosts that report an error, then rerun the command; hosts that succeeded can safely run it again."}
	}
	return report(env, asJSON, r)
}

// newPolicyHostResult reads the Result that a host wrote. A Result explains a
// failure better than the exit status, so runErr counts only without one.
func newPolicyHostResult(machine string, out []byte, runErr error) policyHostResult {
	h := policyHostResult{Machine: machine}
	var data json.RawMessage
	res := Result{Data: &data}
	err := json.Unmarshal(out, &res)
	switch {
	case err == nil && res.Error != nil:
		h.ErrorCode, h.Error = patrol.Printable(res.Error.Code), patrol.Printable(res.Error.Message)
	case errors.Is(runErr, remote.ErrConfig):
		h.ErrorCode, h.Error = "config_invalid", patrol.Printable(runErr.Error())
	case runErr != nil:
		h.ErrorCode, h.Error, _ = patrol.ClassifyRemoteError(runErr)
	case err != nil || res.Outcome != OutcomeOK:
		h.ErrorCode, h.Error = "invalid_response", "no policy override result; check that the host runs a matching version of herdarchy"
	default:
		h.OK, h.Data = true, data
	}
	return h
}

func policyHostsText(command string, hosts []policyHostResult) string {
	var b strings.Builder
	for _, h := range hosts {
		if !h.OK {
			fmt.Fprintf(&b, "%-24s error(%s) %s\n", h.Machine, h.ErrorCode, h.Error)
			continue
		}
		fmt.Fprintf(&b, "%-24s ok\n", h.Machine)
		var data policyOverrideData
		if command != "status" || json.Unmarshal(h.Data, &data) != nil {
			continue
		}
		var text strings.Builder
		_ = writePolicyOverrideStatus(&text, data, len(data.Events) > 0)
		for line := range strings.Lines(text.String()) {
			fmt.Fprintf(&b, "  %s\n", patrol.Printable(strings.TrimSuffix(line, "\n")))
		}
	}
	return b.String()
}
