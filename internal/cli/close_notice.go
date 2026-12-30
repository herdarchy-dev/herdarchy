package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type surfaceCloseNotice struct {
	Source  string
	Surface string
	Target  string
	Role    string
	Actor   string
	Reason  string
}

func closeNoticeActor(ctx context.Context, env Env, d deployment) string {
	paneID := strings.TrimSpace(env.Getenv("HERDR_PANE_ID"))
	if paneID == "" {
		return ""
	}
	var roleName string
	_ = store.Read(ctx, d.root, func(s *store.Snapshot) error {
		resolved, _, _, err := resolveActorInSnapshot(s, actor.ResolveInput{PaneID: paneID, LocalMachine: d.local.MachineID})
		if err != nil {
			return err
		}
		if resolved.Record != nil {
			roleName = resolved.Record.Role
		}
		return nil
	})
	return roleName
}

func notifySurfaceCloseBestEffort(ctx context.Context, env Env, d deployment, client herdr.Client, n surfaceCloseNotice) {
	label := n.Role
	if label == "" {
		label = n.Surface
	}
	title := fmt.Sprintf("Herdarchy %s closed %s", n.Source, label)
	parts := []string{
		fmt.Sprintf("Closed %s %s", n.Surface, n.Target),
	}
	if n.Role != "" {
		parts = append(parts, "Role: "+n.Role)
	}
	if n.Actor != "" {
		parts = append(parts, "Actor: "+n.Actor)
	}
	parts = append(parts, "Reason: "+n.Reason)
	body := strings.Join(parts, "; ")

	now := time.Now()
	if env.Now != nil {
		now = env.Now()
	}
	_ = writeAndWake(ctx, env, d, now, wakeOpts{}, func(tx *store.Tx) error {
		notifyMeta := true
		if n.Actor != "" && n.Role != "" {
			actor, actorOK, err := tx.Role(n.Actor)
			if err != nil {
				return err
			}
			role, roleOK, err := tx.Role(n.Role)
			if err != nil {
				return err
			}
			notifyMeta = !(actorOK && actor.Tier == store.TierLead && actor.State == store.RoleActive &&
				roleOK && role.Tier == store.TierWorker && role.ParentRole == actor.Role)
		}
		if notifyMeta {
			if _, err := tx.Send(store.Message{
				From: store.Patrol, To: store.Meta, Kind: store.KindNote, Body: body, Wakes: false,
			}, store.Patrol); err != nil {
				return err
			}
		}
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "close_notice", Role: n.Role, Decision: "ok", Detail: body,
		})
		return err
	})
	if client.Runner != nil {
		_ = client.NotificationShow(ctx, title, body, "none")
	}
}
