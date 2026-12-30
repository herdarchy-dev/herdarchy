package cli

import (
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/spf13/cobra"
)

const defaultProfileCooldown = 30 * time.Minute
const invalidProfileUntil = "--until must be a future RFC3339 timestamp or positive +DURATION"

type profileCooldownStatus struct {
	Profile string    `json:"profile"`
	Until   time.Time `json:"until"`
	Reason  string    `json:"reason,omitempty"`
}

func newProfileCmd(env Env) *cobra.Command {
	return newParent("profile", "Pause, resume, and inspect profile cooldowns",
		newProfilePauseCmd(env), newProfileResumeCmd(env), newProfileStatusCmd(env))
}

func newProfilePauseCmd(env Env) *cobra.Command {
	var until, reason string
	cmd := &cobra.Command{Use: "pause NAME", Short: "Pause automatic profile selection", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runProfilePause(env, args[0], until, reason))
		}}
	cmd.Flags().StringVar(&until, "until", "", "future RFC3339 timestamp or +DURATION such as +30m")
	cmd.Flags().StringVar(&reason, "reason", "", "optional pause reason")
	_ = cmd.MarkFlagRequired("until")
	return writesResult(cmd)
}

func newProfileResumeCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{Use: "resume NAME", Short: "Resume automatic profile selection", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error { return done(runProfileResume(env, args[0])) }}
	return writesResult(cmd)
}

func newProfileStatusCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "status", Short: "Show active profile cooldowns", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return done(runProfileStatus(env, asJSON)) }}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func parseProfileCooldownUntil(value string, now time.Time) (time.Time, error) {
	value = strings.TrimSpace(value)
	var until time.Time
	if strings.HasPrefix(value, "+") {
		duration, err := time.ParseDuration(strings.TrimPrefix(value, "+"))
		if err != nil || duration <= 0 {
			return time.Time{}, errors.New(invalidProfileUntil)
		}
		until = now.Add(duration)
	} else if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
		until = parsed
	} else {
		return time.Time{}, errors.New(invalidProfileUntil)
	}
	if !until.After(now) {
		return time.Time{}, errors.New(invalidProfileUntil)
	}
	return until, nil
}

func profileNameValid(name string) bool {
	return strings.TrimSpace(name) != "" && strings.IndexFunc(name, unicode.IsControl) < 0
}

func profileCooldownFailure(err error) *failure {
	return &failure{code: "profile_cooldown_unavailable", scope: "state", exit: ExitError, message: err.Error(), next: "Check that the state root and profile cooldown file are owned by you and private."}
}

func profileError(env Env, r reply, f *failure, asJSON bool) int {
	r.failure = f
	return report(env, asJSON, r)
}

func runProfilePause(env Env, name, untilValue, reason string) int {
	r := reply{command: "profile pause", outcome: OutcomeError}
	if !profileNameValid(name) {
		return profileError(env, r, &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: "profile name must be non-empty and contain no control characters", next: "Pass the configured profile name."}, false)
	}
	now := env.Now()
	until, err := parseProfileCooldownUntil(untilValue, now)
	if err != nil {
		return profileError(env, r, &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: err.Error(), next: "Pass --until +30m or a future RFC3339 timestamp."}, false)
	}
	d, f := loadDeployment(env)
	if f != nil {
		return profileError(env, r, f, false)
	}
	if err := updateProfileCooldown(d.root, name, &profileCooldown{Until: until, Reason: strings.TrimSpace(reason)}, now); err != nil {
		return profileError(env, r, profileCooldownFailure(err), false)
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"profile": name, "paused_until": until, "reason": strings.TrimSpace(reason)}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "paused profile %s until %s\n", name, until.Format(time.RFC3339))
		return err
	}
	return report(env, false, r)
}

func runProfileResume(env Env, name string) int {
	r := reply{command: "profile resume", outcome: OutcomeError}
	if !profileNameValid(name) {
		return profileError(env, r, &failure{code: "invalid_invocation", scope: "cli", exit: ExitError, message: "profile name must be non-empty and contain no control characters", next: "Pass the configured profile name."}, false)
	}
	d, f := loadDeployment(env)
	if f != nil {
		return profileError(env, r, f, false)
	}
	if err := updateProfileCooldown(d.root, name, nil, env.Now()); err != nil {
		return profileError(env, r, profileCooldownFailure(err), false)
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"profile": name, "resumed": true}
	r.human = func(w io.Writer) error { _, err := fmt.Fprintf(w, "resumed profile %s\n", name); return err }
	return report(env, false, r)
}

func runProfileStatus(env Env, asJSON bool) int {
	r := reply{command: "profile status", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		return profileError(env, r, f, asJSON)
	}
	entries, err := readProfileCooldowns(d.root, env.Now())
	if err != nil {
		return profileError(env, r, profileCooldownFailure(err), asJSON)
	}
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	sort.Strings(names)
	rows := make([]profileCooldownStatus, 0, len(names))
	for _, name := range names {
		entry := entries[name]
		rows = append(rows, profileCooldownStatus{Profile: name, Until: entry.Until, Reason: entry.Reason})
	}
	r.outcome, r.data = OutcomeOK, map[string]any{"cooldowns": rows}
	r.human = func(w io.Writer) error {
		if len(rows) == 0 {
			_, err := fmt.Fprintln(w, "no active profile cooldowns")
			return err
		}
		for _, row := range rows {
			if _, err := fmt.Fprintf(w, "%s paused until %s: %s\n", row.Profile, row.Until.Format(time.RFC3339), row.Reason); err != nil {
				return err
			}
		}
		return nil
	}
	return report(env, asJSON, r)
}
