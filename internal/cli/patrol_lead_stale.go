package cli

import (
	"fmt"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func leadSessionStartedAt(role store.RoleRecord) time.Time {
	var started time.Time
	for _, raw := range []string{role.CreatedAt, role.UpdatedAt} {
		if parsed, err := time.Parse(time.RFC3339Nano, raw); err == nil && parsed.After(started) {
			started = parsed
		}
	}
	return started
}

func leadStaleIssues(machine string, now time.Time, agents []herdr.Agent, roles []store.RoleRecord, starts map[string]time.Time) []patrolIssue {
	var issues []patrolIssue
	for _, role := range roles {
		if role.Tier != store.TierLead || role.State != store.RoleActive {
			continue
		}
		live := false
		for _, agent := range agents {
			if agent.Name == role.Role || role.PaneID != "" && agent.PaneID == role.PaneID {
				live = true
				break
			}
		}
		started, known := starts[role.Role]
		age := now.Sub(started)
		if !live || !known || age < leadStaleAfter {
			continue
		}
		issues = append(issues, patrolIssue{
			Machine: machine,
			Kind:    "lead_stale",
			Subject: patrol.Printable(role.Role),
			Title:   fmt.Sprintf("[%s] lead_stale: %s", machine, patrol.Printable(role.Role)),
			Detail:  fmt.Sprintf("session age=%dd %dh; consider a handoff or session refresh.", int(age/(24*time.Hour)), int(age%(24*time.Hour)/time.Hour)),
		})
	}
	return issues
}
