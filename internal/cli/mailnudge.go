package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// nudgeText is the fixed new-mail wake prompt used by idle Codex or
// Antigravity panes with an empty input box.
// It begins with "📥 Herdarchy:" so isUserPrompt does not mistake it for human input,
// and explains that this prompt only makes room for the mail shown by Stop,
// which the agent should then carry out normally, using tools as needed.
const nudgeText = "📥 Herdarchy: new mail is waiting; this prompt only makes room for it. The Stop hook will show the mail next; carry it out normally, using tools as needed."

// stuckBusyGrace avoids treating a turn as stuck right after UserPromptSubmit,
// before herdr updates the pane state from idle/done to working.
const stuckBusyGrace = 30 * time.Second

type stuckCandidate struct {
	agent     herdr.Agent
	changedAt string
}

// nudgeWaiting wakes idle Codex and Antigravity agents that are active roles
// with unread waking mail and an empty input box. It also recovers active
// Codex/Antigravity roles whose turn stayed busy past stuckBusyGrace while
// herdr reports idle/done with an empty input box. Claude Code uses asyncRewake
// and is never nudged. All failures are ignored because mail is stored and sweep retries.
func nudgeWaiting(
	ctx context.Context,
	env Env,
	root string,
	seed store.Seed,
	agents []herdr.Agent,
	targets map[string]bool,
) {
	counts := map[string]int{}
	for _, a := range agents {
		if a.Name != "" {
			counts[a.Name]++
		}
	}
	var eligible []herdr.Agent
	for _, a := range agents {
		if a.Name == "" || counts[a.Name] != 1 || a.PaneID == "" || store.ValidRole(a.Name) != nil {
			continue
		}
		if targets != nil && !targets[a.Name] {
			continue
		}
		if !herdr.SupportsNudge(a.Agent) {
			continue
		}
		st := herdr.State(a.Status)
		if st != herdr.Idle && st != herdr.Done {
			continue
		}
		eligible = append(eligible, a)
	}
	if len(eligible) == 0 {
		return
	}
	slices.SortFunc(eligible, func(a, b herdr.Agent) int {
		return cmp.Compare(a.Name, b.Name)
	})
	now := env.Now()
	var ready []herdr.Agent
	var stuck []stuckCandidate
	err := store.Read(ctx, root, func(s *store.Snapshot) error {
		for _, a := range eligible {
			rec, ok, err := s.Role(a.Name)
			if err != nil {
				return err
			}
			if !ok || rec.State != store.RoleActive || rec.IsPausedAt(now) {
				continue
			}
			rt, err := s.Turn(a.Name)
			if err != nil {
				return err
			}
			if rt.Turn == store.TurnBusy {
				if changedAt, perr := time.Parse(time.RFC3339Nano, rt.ChangedAt); perr == nil && now.Sub(changedAt) >= stuckBusyGrace {
					stuck = append(stuck, stuckCandidate{agent: a, changedAt: rt.ChangedAt})
				}
				continue
			}
			waking, err := s.Waking(a.Name, rt.WakeAfterEvent)
			if err != nil {
				return err
			}
			if waking {
				ready = append(ready, a)
			}
		}
		return nil
	})
	if err != nil || (len(ready) == 0 && len(stuck) == 0) {
		return
	}
	client := herdr.Client{Runner: env.Runner}
	for _, c := range stuck {
		pane, err := client.PaneRead(ctx, c.agent.PaneID)
		if err != nil || !herdr.EmptyInput(c.agent.Agent, pane) {
			continue
		}
		if shouldNudge, err := recoverStuckBusyTurn(ctx, env, root, seed, c.agent.Name, c.changedAt); err == nil && shouldNudge {
			ready = append(ready, c.agent)
		}
	}
	for _, a := range ready {
		pane, err := client.PaneRead(ctx, a.PaneID)
		if err != nil || !herdr.EmptyInput(a.Agent, pane) {
			continue
		}
		_ = client.AgentPrompt(ctx, a.PaneID, nudgeText)
	}
}

func addUnblockedAskTargets(targets map[string]bool, asks []store.Message) {
	for _, m := range asks {
		targets[m.To] = true
	}
}
func notifyUnblockedTasks(ctx context.Context, env Env, taskCommand string, asks []store.Message) {
	for i := range asks {
		notifyTask(ctx, env, taskCommand, taskStatusWorking, &asks[i])
	}
}
func nudgeUnblocked(ctx context.Context, env Env, root string, seed store.Seed, taskCommand string, asks []store.Message, roles ...string) {
	notifyUnblockedTasks(ctx, env, taskCommand, asks)
	targets := map[string]bool{}
	addUnblockedAskTargets(targets, asks)
	for _, role := range roles {
		if role != "" {
			targets[role] = true
		}
	}
	if len(targets) == 0 {
		flushUnblockedRelays(ctx, env, root, asks)
		return
	}
	if agents, err := (herdr.Client{Runner: env.Runner}).AgentList(ctx); err == nil {
		nudgeWaiting(ctx, env, root, seed, agents, targets)
	}
	flushUnblockedRelays(ctx, env, root, asks)
}

func flushUnblockedRelays(ctx context.Context, env Env, root string, asks []store.Message) {
	ids := map[string]bool{}
	for _, m := range asks {
		if m.State == store.StateSent {
			ids[m.ID] = true
		}
	}
	if len(ids) == 0 {
		return
	}
	var queued map[string]string
	if err := store.Read(ctx, root, func(s *store.Snapshot) error {
		var err error
		queued, err = s.OutboundRelayMessageIDs()
		return err
	}); err != nil {
		return
	}
	labels := map[string]bool{}
	for id := range ids {
		if label := queued[id]; label != "" {
			labels[label] = true
		}
	}
	quiet := env
	quiet.Stdout, quiet.Stderr = io.Discard, io.Discard
	for label := range labels {
		runMailSyncRemotes(ctx, quiet, label, false)
	}
}

// recoverStuckBusyTurn transitions a stuck busy turn back to idle using the
// same invariants as endTurn on API failure: re-check role/turn state against
// expectedChangedAt, check for waking mail newer than StartEvent before
// releasing any held ask, preserve StartEvent when new mail arrived (or when
// no ask was held) so genuinely new mail wakes immediately, otherwise advance
// WakeAfterEvent past the requeue to suppress repeat nudges on old unread mail,
// and send one waking note to the active ask sender (or parent/meta).
func recoverStuckBusyTurn(ctx context.Context, env Env, root string, seed store.Seed, role, expectedChangedAt string) (bool, error) {
	var shouldNudge bool
	err := store.Write(ctx, root, seed, env.Now(), func(tx *store.Tx) error {
		rec, ok, err := tx.Role(role)
		if err != nil || !ok || rec.State != store.RoleActive {
			return err
		}
		rt, err := tx.Turn(role)
		if err != nil || rt.Turn != store.TurnBusy || rt.ChangedAt != expectedChangedAt {
			return err
		}
		hasStart := rt.StartEvent > 0 || rt.TurnID != ""
		wakingSinceStart := false
		if hasStart {
			if wakingSinceStart, err = tx.Waking(role, rt.StartEvent); err != nil {
				return err
			}
		}
		on := rt.Ask
		if err := releaseHeld(tx, role, rt, unfiledWhy, "mail nudge-recovery"); err != nil {
			return err
		}
		next := store.RoleTurn{
			Session:     rt.Session,
			Turn:        store.TurnIdle,
			APIError:    true,
			Interrupted: rt.Interrupted,
			RetryCount:  rt.RetryCount,
			RetryAfter:  rt.RetryAfter,
		}
		if hasStart && (on == "" || wakingSinceStart) {
			next.WakeAfterEvent = rt.StartEvent
			shouldNudge = wakingSinceStart
		} else if next.WakeAfterEvent, err = tx.LastEvent(); err != nil {
			return err
		}
		if err := tx.SetTurn(role, next); err != nil {
			return err
		}
		if role == store.Meta {
			return nil
		}
		m := store.Message{
			From:  role,
			Kind:  store.KindNote,
			Body:  fmt.Sprintf("%s returned to idle with an empty input box while its turn was stuck busy; recovering turn state.", role),
			Wakes: !rt.APIError,
		}
		if on != "" {
			ask, err := tx.Message(on)
			if err != nil {
				return err
			}
			m.To, m.Re = ask.From, &ask.ID
		} else if m.To, err = tx.ParentOf(role); err != nil {
			return err
		}
		_, err = tx.Send(m, "mail nudge-recovery")
		return err
	})
	return shouldNudge, err
}
