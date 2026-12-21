package cli

import (
	"cmp"
	"context"
	"slices"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

// nudgeText is the fixed wake prompt used by idle Codex or Antigravity panes
// with an empty input box, and by a stale Claude waiter through asyncRewake.
// It begins with "📥 Herdarchy:" so isUserPrompt does not mistake it for human input,
// and explains that this prompt only makes room for the mail shown by Stop,
// which the agent should then carry out normally, using tools as needed.
const nudgeText = "📥 Herdarchy: new mail is waiting; this prompt only makes room for it. The Stop hook will show the mail next; carry it out normally, using tools as needed."

// nudgeWaiting wakes idle Codex and Antigravity agents that have unread waking
// mail and an empty input box. Claude Code uses asyncRewake and is never nudged.
// When targets is non-nil, only roles in targets are considered.
// All failures are ignored because mail is already stored and sweep retries.
func nudgeWaiting(
	ctx context.Context,
	env Env,
	root string,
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
	var ready []herdr.Agent
	err := store.Read(ctx, root, func(s *store.Snapshot) error {
		for _, a := range eligible {
			rt, err := s.Turn(a.Name)
			if err != nil {
				return err
			}
			if rt.Turn == store.TurnBusy {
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
	if err != nil || len(ready) == 0 {
		return
	}
	client := herdr.Client{Runner: env.Runner}
	for _, a := range ready {
		pane, err := client.PaneRead(ctx, a.PaneID)
		if err != nil || !herdr.EmptyInput(a.Agent, pane) {
			continue
		}
		_ = client.AgentPrompt(ctx, a.PaneID, nudgeText)
	}
}
