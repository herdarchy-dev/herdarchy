package cli

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// nudgeText is the fixed new-mail wake prompt used by idle Codex or
// Antigravity panes with an empty input box, and by Claude Code panes that
// nudgeClaudeNoWaiter finds without a waiter.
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
// and is never nudged here; see nudgeClaudeNoWaiter. All failures are ignored
// because mail is stored and sweep retries.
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
	oldest := make(map[string]string)
	verifier := newConsultPaneVerifier(env)
	err := store.Read(ctx, root, func(s *store.Snapshot) error {
		for _, a := range eligible {
			rec, ok, err := s.Role(a.Name)
			if err != nil {
				return err
			}
			resolved, resolveErr := resolveMailNudgeActor(ctx, s, seed.MachineID, agents, a, verifier)
			if resolveErr != nil {
				continue
			}
			capabilities := actor.CapabilitiesOf(resolved.Kind)
			if !capabilities.MailNudge {
				continue
			}
			if capabilities.MailSend == actor.MailSendHandoffOnly {
				if ok {
					continue
				}
				rt, err := s.Turn(resolved.Role)
				if err != nil {
					return err
				}
				if rt.Turn == store.TurnBusy {
					continue
				}
				id, err := s.OldestWakingID(resolved.Role, rt.WakeAfterEvent)
				if err != nil {
					return err
				}
				if id != "" {
					if resolved.Role == a.Name {
						ready = append(ready, a)
						oldest[a.Name] = id
					}
				}
				continue
			}
			if !ok {
				continue
			}
			if rec.State != store.RoleActive || rec.IsPausedAt(now) {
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
			id, err := s.OldestWakingID(a.Name, rt.WakeAfterEvent)
			if err != nil {
				return err
			}
			if id != "" {
				ready = append(ready, a)
				oldest[a.Name] = id
			}
		}
		return nil
	})
	if err != nil || (len(ready) == 0 && len(stuck) == 0) {
		return
	}
	client := herdr.Client{Runner: env.Runner}
	var recovered []herdr.Agent
	for _, c := range stuck {
		pane, err := client.PaneRead(ctx, c.agent.PaneID)
		if err != nil || !herdr.EmptyInput(c.agent.Agent, pane) {
			continue
		}
		if shouldNudge, err := recoverStuckBusyTurn(ctx, env, root, seed, c.agent.Name, c.changedAt); err == nil && shouldNudge {
			ready = append(ready, c.agent)
			recovered = append(recovered, c.agent)
		}
	}
	if len(recovered) > 0 {
		if err := store.Read(ctx, root, func(s *store.Snapshot) error {
			for _, a := range recovered {
				rt, err := s.Turn(a.Name)
				if err != nil {
					return err
				}
				if oldest[a.Name], err = s.OldestWakingID(a.Name, rt.WakeAfterEvent); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return
		}
	}
	for _, a := range ready {
		if oldest[a.Name] == "" {
			continue
		}
		pane, err := client.PaneRead(ctx, a.PaneID)
		if err != nil || !herdr.EmptyInput(a.Agent, pane) {
			continue
		}
		if allowed, err := claimMailNudge(ctx, env, root, seed, agents, a, oldest[a.Name], verifier); err == nil && allowed {
			_ = client.AgentPrompt(ctx, a.PaneID, nudgeText)
		}
	}
}

func claimMailNudge(ctx context.Context, env Env, root string, seed store.Seed, agents []herdr.Agent, a herdr.Agent, messageID string, verifier *consultPaneVerifier) (bool, error) {
	allowed := false
	err := store.Write(ctx, root, seed, env.Now(), func(tx *store.Tx) error {
		resolved, err := resolveMailNudgeActor(ctx, tx.Snapshot, seed.MachineID, agents, a, verifier)
		if err != nil {
			return err
		}
		capabilities := actor.CapabilitiesOf(resolved.Kind)
		if !capabilities.MailNudge {
			return nil
		}
		role := resolved.Role
		if capabilities.MailSend != actor.MailSendHandoffOnly {
			rec, ok, err := tx.Role(role)
			if err != nil || !ok || rec.State != store.RoleActive || rec.IsPausedAt(env.Now()) {
				return err
			}
		} else {
			if role != a.Name {
				return nil
			}
		}
		rt, err := tx.Turn(role)
		if err != nil || rt.Turn == store.TurnBusy {
			return err
		}
		oldest, err := tx.OldestWakingID(role, rt.WakeAfterEvent)
		if err != nil || oldest == "" || oldest != messageID {
			return err
		}
		count, open, err := tx.MailNudgeState(role, messageID)
		if err != nil || open {
			return err
		}
		if count >= 3 {
			opened, err := tx.RecordEnforcerEventOnce(store.EnforcerEvent{
				Enforcer: "mail_nudge_circuit_open", Role: role, Decision: "refuse", Detail: messageID,
			})
			if err != nil || !opened {
				return err
			}
			_, err = tx.Send(store.Message{
				From: store.Patrol, To: store.Meta, Kind: store.KindNote, Wakes: true,
				Body: fmt.Sprintf("enforcer_down: role %q left waking message %q unread after three nudges; a stale HERDR_PANE_ID or broken Stop hook may prevent collection.", role, messageID),
			}, store.Patrol)
			return err
		}
		if _, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "mail_nudge", Role: role, Decision: "allow", Detail: messageID,
		}); err != nil {
			return err
		}
		allowed = true
		return nil
	})
	return allowed, err
}

const (
	// claudeNudgeEnforcer names the enforcer events of nudgeClaudeNoWaiter.
	claudeNudgeEnforcer = "claude_no_waiter_nudge"
	// claudeNudgeMinCooldown is the least time between two such nudges of a role.
	claudeNudgeMinCooldown = 10 * time.Minute
)

// nudgeClaudeNoWaiter is the fallback of mail sweep for idle Claude Code roles
// that asyncRewake cannot wake because their session has no live waiter. Each
// nudge is recorded before it is sent, so a role gets at most one per cooldown.
// Any fault leaves the role out.
func nudgeClaudeNoWaiter(ctx context.Context, env Env, d deployment, agents []herdr.Agent) {
	counts := map[string]int{}
	for _, a := range agents {
		counts[a.Name]++
	}
	now := env.Now()
	client := herdr.Client{Runner: env.Runner}
	verifier := newConsultPaneVerifier(env)
	for _, a := range agents {
		st := herdr.State(a.Status)
		if a.Agent != "claude" || counts[a.Name] != 1 || a.PaneID == "" ||
			(st != herdr.Idle && st != herdr.Done) {
			continue
		}
		var due, consult bool
		var role string
		if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
			resolved, err := resolveMailNudgeActor(ctx, s, d.local.MachineID, agents, a, verifier)
			if err != nil {
				return err
			}
			capabilities := actor.CapabilitiesOf(resolved.Kind)
			if !capabilities.MailNudge {
				return nil
			}
			role, consult = resolved.Role, capabilities.MailSend == actor.MailSendHandoffOnly
			_, due, err = claudeNudgeDue(s, d, a, role, consult, now)
			return err
		}); err != nil || !due {
			continue
		}
		pane, err := client.PaneRead(ctx, a.PaneID)
		if err != nil || !herdr.EmptyInputForRetry(a.Agent, pane) {
			continue
		}
		// Check again in the transaction that claims the cooldown: the role may
		// have woken, or another sweep may have nudged it, since the read.
		if err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
			resolved, err := resolveMailNudgeActor(ctx, tx.Snapshot, d.local.MachineID, agents, a, verifier)
			if err != nil {
				due = false
				return err
			}
			capabilities := actor.CapabilitiesOf(resolved.Kind)
			if !capabilities.MailNudge || resolved.Role != role || (capabilities.MailSend == actor.MailSendHandoffOnly) != consult {
				due = false
				return nil
			}
			var session string
			session, due, err = claudeNudgeDue(tx.Snapshot, d, a, role, consult, now)
			if err != nil || !due {
				return err
			}
			_, err = tx.RecordEnforcerEvent(store.EnforcerEvent{
				Enforcer: claudeNudgeEnforcer, Role: role, SessionID: session, Decision: "allow",
			})
			return err
		}); err != nil || !due {
			continue
		}
		_ = client.AgentPrompt(ctx, a.PaneID, nudgeText)
	}
}

// claudeNudgeDue reports whether the store and the waiter lock allow a fallback
// nudge of a at now, and the recorded session of its role. A role with no
// recorded session is left out: none of its hooks has run, so a nudge would
// show no mail, and its event would hide that from patrol's hook check. So is
// a role with a pending transient retry, which prompts the pane itself.
func claudeNudgeDue(s *store.Snapshot, d deployment, a herdr.Agent, role string, consult bool, now time.Time) (string, bool, error) {
	if a.PaneID == "" {
		return "", false, nil
	}
	if !consult {
		rec, ok, err := s.Role(role)
		if err != nil || !ok || rec.State != store.RoleActive || rec.IsPausedAt(now) || rec.AgentKind != "claude" {
			return "", false, err
		}
	}
	rt, err := s.Turn(role)
	if err != nil || rt.Turn == store.TurnBusy || rt.Session == "" || rt.RetryAfter != "" ||
		(a.AgentSession != nil && a.AgentSession.Value != rt.Session) {
		return "", false, err
	}
	grace := d.cfg.Patrol.NoWaiterAfter
	since, err := s.OldestLocalWaking(role, rt.WakeAfterEvent)
	if err != nil || since.IsZero() || now.Sub(since) < grace {
		return "", false, err
	}
	last, err := s.LastEnforcerEvent(claudeNudgeEnforcer, role)
	if err != nil || (!last.IsZero() && now.Sub(last) < max(grace, claudeNudgeMinCooldown)) {
		return "", false, err
	}
	return rt.Session, probeWaiter(d.root, rt.Session) == waiterNone, nil
}

func resolveMailNudgeActor(ctx context.Context, s *store.Snapshot, localMachine string, agents []herdr.Agent, a herdr.Agent, verifier *consultPaneVerifier) (actor.Actor, error) {
	resolve := func(panes []herdr.Pane) (actor.Actor, error) {
		resolved, _, _, err := resolveActorInSnapshot(s, actor.ResolveInput{
			PaneID: a.PaneID, LocalMachine: localMachine, Agents: agents, Panes: panes,
		})
		return resolved, err
	}
	resolved, err := resolve(nil)
	if err != nil || resolved.Kind != actor.KindUntracked || a.Name != actor.ConsultRoleName(a.PaneID) {
		return resolved, err
	}
	if !verifier.loaded {
		verifier.loaded = true
		verifier.panes, verifier.err = verifier.client.PaneList(ctx, "")
	}
	if verifier.err != nil {
		return actor.Actor{}, verifier.err
	}
	return resolve(verifier.panes)
}

func notifyUnblockedTasks(ctx context.Context, env Env, taskCommand string, asks []store.Message) {
	for i := range asks {
		notifyTask(ctx, env, taskCommand, taskStatusWorking, &asks[i])
	}
}

// wakeOpts adjusts what writeAndWake does after the commit.
type wakeOpts struct {
	// agents is the herdr agent list; nil lists them when a role is to be woken.
	agents []herdr.Agent
	// timeout, if set, bounds the nudges.
	timeout time.Duration
	// committed, if set, runs first after the commit and returns further
	// roles to wake.
	committed func() []string
	// batch, if set, collects the roles instead of nudging them, so that a
	// caller with several writes nudges each role once, with nudgeRoles.
	batch      map[string]bool
	deferSlots bool
	afterSlots func(*store.Tx) error
	unblocked  *[]store.Message
}

// writeAndWake runs fn in a write transaction and, only once it has
// committed, reports the asks it unblocked to the task command and nudges
// every role it made waking mail unread for. The error is that of the write:
// nudges are best effort, and sweep retries them. It never relays mail over
// SSH, so Stop hooks may use it.
func writeAndWake(ctx context.Context, env Env, d deployment, now time.Time, o wakeOpts, fn func(*store.Tx) error) error {
	var unblocked []store.Message
	var waking []string
	caps := staticProfileCaps(d)
	if err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		if !o.deferSlots {
			if err := tx.EvaluateSlots("slot evaluation", caps); err != nil {
				return err
			}
		}
		if o.afterSlots != nil {
			if err := o.afterSlots(tx); err != nil {
				return err
			}
		}
		if o.unblocked != nil {
			*o.unblocked = tx.UnblockedAsks()
		}
		unblocked, waking = tx.UnblockedAsks(), tx.WakingRecipients()
		return nil
	}); err != nil {
		return err
	}
	if o.committed != nil {
		waking = append(waking, o.committed()...)
	}
	notifyUnblockedTasks(ctx, env, d.taskCommand, unblocked)
	targets := o.batch
	if targets == nil {
		targets = map[string]bool{}
	}
	for _, role := range waking {
		targets[role] = true
	}
	if o.batch != nil {
		return nil
	}
	if o.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, o.timeout)
		defer cancel()
	}
	nudgeRoles(ctx, env, d, o.agents, targets)
	return nil
}

func staticProfileCaps(d deployment) map[string]int {
	caps := make(map[string]int, len(d.cfg.Spawn.Profiles))
	for name, profile := range d.cfg.Spawn.Profiles {
		if profile.MaxConcurrent != nil {
			caps[name] = *profile.MaxConcurrent
		}
	}
	return caps
}

// nudgeRoles is nudgeWaiting for targets, if any, listing the agents when
// agents is nil.
func nudgeRoles(ctx context.Context, env Env, d deployment, agents []herdr.Agent, targets map[string]bool) {
	if len(targets) == 0 {
		return
	}
	if agents == nil {
		var err error
		if agents, err = (herdr.Client{Runner: env.Runner}).AgentList(ctx); err != nil {
			return
		}
	}
	nudgeWaiting(ctx, env, d.root, d.seed(), agents, targets)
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
