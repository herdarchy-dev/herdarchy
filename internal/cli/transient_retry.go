package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const transientRetryPromptPrefix = "Herdarchy: transient stream disconnect (retry "

var transientDisconnectPhrases = []string{"connection lost mid-response", "stream disconnected before completion", "unexpected eof", "connection reset by peer", "broken pipe", "incomplete chunked read", "premature close"}
var nonTransientErrorMarkers = []string{"rate_limit", "rate limit", "authentication_failed", "unauthorized", "billing_error", "billing", "model_not_found", "invalid_request", "max_output_tokens", "unknown"}

func isTransientStreamDisconnect(in hookInput) bool {
	if !strings.EqualFold(strings.TrimSpace(in.Error), "server_error") ||
		strings.EqualFold(strings.TrimSpace(in.HookEventName), "interrupt") ||
		strings.EqualFold(strings.TrimSpace(in.Reason), "interrupt") ||
		strings.EqualFold(strings.TrimSpace(in.TerminationReason), "USER_CANCELED") {
		return false
	}
	text := fmt.Sprint(in.ErrorDetails)
	if in.LastAssistantMessage != nil {
		text += " " + *in.LastAssistantMessage
	}
	structured := strings.ToLower(text)
	for _, marker := range nonTransientErrorMarkers {
		if strings.Contains(structured, marker) {
			return false
		}
	}
	for _, phrase := range transientDisconnectPhrases {
		if strings.Contains(structured, phrase) {
			return true
		}
	}
	return false
}

func dispatchTransientRetries(ctx context.Context, env Env, root string, agents []herdr.Agent) {
	d, f := loadDeployment(env)
	if f != nil || d.root != root {
		return
	}
	now := env.Now()
	var due []store.RoleTurn
	if err := store.Read(ctx, root, func(s *store.Snapshot) error { var err error; due, err = s.DueTransientRetries(now); return err }); err != nil {
		return
	}
	client := herdr.Client{Runner: env.Runner}
	for _, rt := range due {
		var a herdr.Agent
		matches := 0
		for _, candidate := range agents {
			if candidate.Name == rt.Role {
				a, matches = candidate, matches+1
			}
		}
		if matches != 1 || a.PaneID == "" ||
			(a.Status != string(herdr.Idle) && a.Status != string(herdr.Done)) ||
			(a.AgentSession != nil && a.AgentSession.Value != rt.Session) {
			continue
		}
		pane, err := client.PaneRead(ctx, a.PaneID)
		if err != nil || !herdr.EmptyInputForRetry(a.Agent, pane) {
			continue
		}
		claimed := false
		err = store.Write(ctx, root, d.seed(), now, func(tx *store.Tx) error {
			if claimed, err = tx.ClaimTransientRetry(rt.Role, rt.Session); err != nil || !claimed {
				return err
			}
			_, err = tx.RecordEnforcerEvent(store.EnforcerEvent{
				Enforcer: "transient_api_retry", Role: rt.Role, SessionID: rt.Session,
				Decision: "allow", Detail: fmt.Sprintf("dispatched %d/%d", rt.RetryCount, d.cfg.Mail.EffectiveTransientRetryMax()),
			})
			return err
		})
		if err != nil || !claimed {
			continue
		}
		_ = client.AgentPrompt(ctx, a.PaneID, fmt.Sprintf("%s%d/%d). Continue the interrupted response.", transientRetryPromptPrefix, rt.RetryCount, d.cfg.Mail.EffectiveTransientRetryMax()))
	}
}
