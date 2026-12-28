package cli

import (
	"fmt"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func leadSessionStartedAt(s *store.Snapshot, role store.RoleRecord) (time.Time, error) {
	var started time.Time
	if parsed, err := time.Parse(time.RFC3339Nano, role.CreatedAt); err == nil {
		started = parsed
	}
	handoffs, err := s.Handoffs(role.Role, true)
	if err != nil {
		return time.Time{}, err
	}
	for _, handoff := range handoffs {
		if handoff.State != store.HandoffCommitted || handoff.ToPaneID != role.PaneID {
			continue
		}
		if parsed, err := time.Parse(time.RFC3339Nano, handoff.UpdatedAt); err == nil && parsed.After(started) {
			started = parsed
		}
	}
	return started, nil
}

func leadStaleIssues(s *store.Snapshot, machine, machineID string, now time.Time, agents []herdr.Agent, roles []store.RoleRecord) ([]patrolIssue, error) {
	var issues []patrolIssue
	for _, role := range roles {
		if role.Tier != store.TierLead || role.State != store.RoleActive || role.Machine != "" && role.Machine != "local" && role.Machine != machineID {
			continue
		}
		live := false
		for _, agent := range agents {
			if agent.Name == role.Role || agent.Name == "" && role.PaneID != "" && agent.PaneID == role.PaneID {
				live = true
				break
			}
		}
		if !live {
			continue
		}
		started, err := leadSessionStartedAt(s, role)
		if err != nil {
			return nil, err
		}
		age := now.Sub(started)
		if started.IsZero() || age < leadStaleAfter {
			continue
		}
		issues = append(issues, patrolIssue{
			Machine: machine,
			Kind:    "lead_stale",
			Subject: patrol.Printable(role.Role),
			Title:   fmt.Sprintf("[%s] lead_stale: %s", machine, patrol.Printable(role.Role)),
			Detail:  fmt.Sprintf("session age=%dd %dh; consider a handoff or re-spawn.", int(age/(24*time.Hour)), int(age%(24*time.Hour)/time.Hour)),
		})
	}
	return issues, nil
}
