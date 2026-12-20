package cli

import (
	"context"
	"fmt"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// hookRevisionIssues reports live named agents whose hooks are older than
// this binary's (stale_hooks), and those that have made no hook call since
// patrol first saw their session, past grace (no_hooks). Roles that already
// carry an enforcer_down issue are not reported again as no_hooks.
func hookRevisionIssues(ctx context.Context, d deployment, agents []herdr.Agent, grace time.Duration,
	now time.Time, machine string, reported map[string]bool) []patrolIssue {
	if grace <= 0 {
		grace = config.Default().Patrol.HookGrace
	}
	var issues []patrolIssue
	add := func(kind string, a herdr.Agent, detail string) {
		issues = append(issues, patrolIssue{
			Machine: machine, Kind: kind, Subject: patrol.Printable(a.Name), PaneID: patrol.Printable(a.PaneID),
			Title:  fmt.Sprintf("[%s] %s: %s", machine, kind, patrol.Printable(a.Name)),
			Detail: detail,
		})
	}
	err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		stale, err := tx.StaleHookRoles()
		if err != nil {
			return err
		}
		for _, a := range agents {
			if a.Name == "" || store.ValidRole(a.Name) != nil ||
				(a.Agent != hostClaude && a.Agent != hostCodex && a.Agent != hostAgy) {
				continue
			}
			if stale[a.Name] {
				add("stale_hooks", a, fmt.Sprintf("The session's hooks are older than the installed herdarchy "+
					"(hooks revision %d). Restart or resume the session in pane %s.", hooksRevision, patrol.Printable(a.PaneID)))
			}
			session := ""
			if a.AgentSession != nil {
				session = a.AgentSession.Value
			}
			first, hooked, err := tx.SightAgent(a.Name, session)
			if err != nil {
				return err
			}
			if hooked || reported[a.Name] || now.Sub(first) < grace {
				continue
			}
			add("no_hooks", a, fmt.Sprintf("No hook call recorded since %s; the session has not loaded the "+
				"herdarchy plugin. Restart or resume it in pane %s.", first.UTC().Format(patrol.DueLayout), patrol.Printable(a.PaneID)))
		}
		return nil
	})
	if err != nil {
		return nil
	}
	return issues
}
