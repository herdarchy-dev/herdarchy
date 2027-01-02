package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
)

const (
	handoffRecoverPollAttempts = 5
	handoffRecoverPollDelay    = 150 * time.Millisecond
	handoffRecoverTailLines    = 50
)

type handoffRecoverResult struct {
	Role      string `json:"role"`
	PaneID    string `json:"pane_id"`
	Dismissed bool   `json:"dismissed"`
	Nudged    bool   `json:"nudged"`
	Attempts  int    `json:"attempts"`
}

func newHandoffRecoverCmd(env Env) *cobra.Command {
	var role, nudge string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "recover --role ROLE [--nudge TEXT] [--json]",
		Short: "Dismiss a visible interactive quota modal in a live role pane",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHandoffRecover(cmd.Context(), env, role, nudge, asJSON, waitHandoffRecoverPoll))
		},
	}
	cmd.Flags().StringVar(&role, "role", "", "live role whose pane shows the quota modal")
	cmd.Flags().StringVar(&nudge, "nudge", "", "optional prompt to send after dismissal is confirmed")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	_ = cmd.MarkFlagRequired("role")
	return writesResult(cmd)
}

func waitHandoffRecoverPoll(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(handoffRecoverPollDelay):
		return nil
	}
}

func runHandoffRecover(ctx context.Context, env Env, role, nudge string, asJSON bool, wait func(context.Context) error) int {
	r := reply{command: "handoff recover", outcome: OutcomeError}
	fail := func(f *failure) int { r.failure = f; return report(env, asJSON, r) }
	role = strings.TrimSpace(role)
	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		return fail(&failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(), next: "Retry when herdr agent list answers."})
	}
	var target *herdr.Agent
	for i := range agents {
		if role == "" || agents[i].Name != role {
			continue
		}
		if target != nil {
			target = nil
			break
		}
		target = &agents[i]
	}
	if target == nil || target.PaneID == "" {
		return fail(&failure{code: "role_not_found", scope: "herdr", exit: ExitRefused, message: fmt.Sprintf("no unique live pane found for role %q", role), next: "Check 'herdr agent list' and pass a live role name."})
	}
	result := handoffRecoverResult{Role: role, PaneID: target.PaneID}

	initial, err := client.PaneRead(ctx, target.PaneID)
	if err != nil {
		return fail(&failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(), next: "Retry when herdr can read the role pane."})
	}
	if !hasQuotaModal(initial) {
		return fail(&failure{code: "handoff_recover_no_modal", scope: "handoff", exit: ExitRefused, message: "the role pane does not show an interactive quota modal", next: "Run recover only while the quota modal and its Escape dismissal cue are visible."})
	}
	if err := client.PaneSendKeys(ctx, target.PaneID, "esc"); err != nil {
		return fail(&failure{code: "handoff_recover_failed", scope: "handoff", exit: ExitTempFail, message: fmt.Sprintf("could not send Escape to the quota modal: %v", err), next: "Inspect the role pane and retry after herdr is available."})
	}

	for attempt := 1; attempt <= handoffRecoverPollAttempts; attempt++ {
		if attempt > 1 && wait != nil {
			if err := wait(ctx); err != nil {
				return fail(&failure{code: "handoff_recover_failed", scope: "handoff", exit: ExitTempFail, message: fmt.Sprintf("could not confirm quota modal dismissal: %v", err), next: "Inspect the role pane before retrying."})
			}
		}
		pane, readErr := client.PaneRead(ctx, target.PaneID)
		result.Attempts = attempt
		if readErr != nil {
			return fail(&failure{code: "handoff_recover_failed", scope: "handoff", exit: ExitTempFail, message: fmt.Sprintf("could not confirm quota modal dismissal: %v", readErr), next: "Inspect the role pane before retrying."})
		}
		if !hasQuotaModal(pane) {
			result.Dismissed = true
			break
		}
	}
	if !result.Dismissed {
		return fail(&failure{code: "handoff_recover_failed", scope: "handoff", exit: ExitTempFail, message: "the quota modal remained visible after Escape", next: "Inspect the role pane and resolve the modal before retrying."})
	}
	if nudge != "" {
		if err := client.AgentPrompt(ctx, target.PaneID, nudge); err != nil {
			return fail(&failure{code: "handoff_recover_failed", scope: "handoff", exit: ExitTempFail, message: fmt.Sprintf("quota modal was dismissed but the nudge failed: %v", err), next: "The modal is dismissed; inspect the role pane before resending the nudge."})
		}
		result.Nudged = true
	}
	r.outcome, r.data = OutcomeOK, result
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "recovered quota modal for %s in pane %s (attempts %d, nudged %t)\n", result.Role, result.PaneID, result.Attempts, result.Nudged)
		return err
	}
	return report(env, asJSON, r)
}

func hasQuotaModal(pane string) bool {
	lines := strings.Split(patrol.StripANSI(pane), "\n")
	nonblank := make([]string, 0, handoffRecoverTailLines)
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line != "" {
			nonblank = append(nonblank, line)
		}
	}
	if len(nonblank) > handoffRecoverTailLines {
		nonblank = nonblank[len(nonblank)-handoffRecoverTailLines:]
	}
	tail := strings.ToLower(strings.Join(nonblank, "\n"))
	return strings.Contains(tail, "quota limit reached") &&
		(strings.Contains(tail, "esc close") || strings.Contains(tail, "esc to close"))
}
