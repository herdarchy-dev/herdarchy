package cli

import (
	"fmt"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// leadSessionStartedAt is the later of role creation or re-spawn and the last committed handoff.
func leadSessionStartedAt(s *store.Snapshot, role store.RoleRecord) (time.Time, error) {
	started, _ := time.Parse(time.RFC3339Nano, role.CreatedAt)
	at, err := s.LastHandoffCommit(role.Role, role.PaneID)
	if committed, perr := time.Parse(time.RFC3339Nano, at); perr == nil && committed.After(started) {
		started = committed
	}
	return started, err
}

func leadStaleIssues(s *store.Snapshot, machine, machineID string, now time.Time, agents []herdr.Agent, roles []store.RoleRecord) ([]patrolIssue, error) {
	var issues []patrolIssue
	live, _ := liveRoleAgents(machineID, agents, roles)
	for _, role := range roles {
		if _, ok := live[role.Role]; !ok || role.Tier != store.TierLead || role.State != store.RoleActive || role.Machine != "" && role.Machine != "local" && role.Machine != machineID {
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
