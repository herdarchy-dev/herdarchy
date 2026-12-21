package cli

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestNudgeTextExplainsMailHandling(t *testing.T) {
	t.Parallel()
	if strings.Contains(nudgeText, "without running tools") || strings.Contains(nudgeText, "End this turn") {
		t.Fatalf("nudge text still tells the agent to stop: %q", nudgeText)
	}
	if !strings.Contains(nudgeText, "only makes room") || !strings.Contains(nudgeText, "carry it out normally") || !strings.Contains(nudgeText, "using tools as needed") {
		t.Fatalf("nudge text incomplete: %q", nudgeText)
	}
	if !strings.HasPrefix(nudgeText, "📥 Herdarchy:") || isUserPrompt(nudgeText) {
		t.Fatalf("nudge text prefix/classification broken: %q", nudgeText)
	}
}

func TestNudgeWaitingActiveOnlyAndStuckBusyRecovery(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	ctx, root, seed := context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}
	now := h.now()
	var askID string
	if err := store.Write(ctx, root, seed, now, func(tx *store.Tx) error {
		for _, rec := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "p-meta", AgentKind: "claude"},
			{Role: "worker-codex-active", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-active", AgentKind: "codex"},
			{Role: "worker-codex-col", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-col", AgentKind: "codex"},
			{Role: "worker-codex-cls", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-cls", AgentKind: "codex"},
			{Role: "worker-agy-stuck", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-stuck", AgentKind: "agy"},
		} {
			if _, err := tx.AdoptRole(rec); err != nil {
				return err
			}
		}
		if _, err := tx.CollectRole("worker-codex-col", false, true); err != nil {
			return err
		}
		if _, err := tx.CollectRole("worker-codex-cls", true, true); err != nil {
			return err
		}
		due := now.Add(30 * time.Minute)
		for _, to := range []string{"worker-codex-active", "worker-codex-col", "worker-codex-cls", "worker-codex-miss"} {
			if _, err := tx.Send(store.Message{From: "meta", To: to, Kind: store.KindAsk, Due: &due, Body: "Check status"}, "test"); err != nil {
				return err
			}
		}
		m, err := tx.Send(store.Message{From: "meta", To: "worker-agy-stuck", Kind: store.KindAsk, Due: &due, Body: "Do work"}, "test")
		if err != nil {
			return err
		}
		if err := tx.ShowAsk(&m, "test"); err != nil {
			return err
		}
		askID = m.ID
		last, err := tx.LastEvent()
		if err != nil {
			return err
		}
		return tx.SetTurn("worker-agy-stuck", store.RoleTurn{Session: "s1", Turn: store.TurnBusy, Ask: askID, Prompt: "p1", StartEvent: last})
	}); err != nil {
		t.Fatal(err)
	}

	paneText := map[string]string{"p-active": testCodexIdlePane, "p-stuck": testAgyIdlePane}
	var reads, prompts []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "read" {
			pid := args[len(args)-1]
			reads = append(reads, pid)
			return []byte(paneText[pid]), nil
		}
		if name == "herdr" && len(args) >= 4 && args[0] == "agent" && args[1] == "prompt" {
			prompts = append(prompts, args[2])
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, nil
	}
	agents := []herdr.Agent{
		{Name: "worker-codex-active", Agent: "codex", PaneID: "p-active", Status: "idle"},
		{Name: "worker-codex-col", Agent: "codex", PaneID: "p-col", Status: "idle"},
		{Name: "worker-codex-cls", Agent: "codex", PaneID: "p-cls", Status: "idle"},
		{Name: "worker-codex-miss", Agent: "codex", PaneID: "p-miss", Status: "idle"},
		{Name: "worker-agy-stuck", Agent: "agy", PaneID: "p-stuck", Status: "done"},
	}
	makeEnv := func(at time.Time) Env {
		return Env{Runner: h.runner, Now: func() time.Time { return at }}
	}

	// Within grace period: only active role nudged; stuck busy stays busy; non-active never read.
	nudgeWaiting(ctx, makeEnv(now.Add(stuckBusyGrace-time.Second)), root, seed, agents, nil)
	if strings.Join(prompts, ",") != "p-active" {
		t.Fatalf("prompts within grace = %v, want [p-active]", prompts)
	}
	for _, r := range reads {
		if r == "p-col" || r == "p-cls" || r == "p-miss" {
			t.Fatalf("non-active pane %s must not be read", r)
		}
	}

	// Past grace with non-empty input: stuck busy still untouched.
	paneText["p-stuck"] = testAgyTypedPane
	prompts = nil
	nudgeWaiting(ctx, makeEnv(now.Add(stuckBusyGrace)), root, seed, agents, nil)
	var rt store.RoleTurn
	_ = store.Read(ctx, root, func(s *store.Snapshot) error { rt, _ = s.Turn("worker-agy-stuck"); return nil })
	if rt.Turn != store.TurnBusy {
		t.Fatalf("non-empty input must not recover stuck turn, got %+v", rt)
	}

	// Past grace with empty input: recover once, release held ask, advance WakeAfterEvent, send 1 waking note.
	paneText["p-stuck"] = testAgyIdlePane
	prompts = nil
	nudgeWaiting(ctx, makeEnv(now.Add(stuckBusyGrace)), root, seed, agents, nil)
	var wakingOld bool
	_ = store.Read(ctx, root, func(s *store.Snapshot) error {
		rt, _ = s.Turn("worker-agy-stuck")
		wakingOld, _ = s.Waking("worker-agy-stuck", rt.WakeAfterEvent)
		return nil
	})
	notes := h.rows(`SELECT wakes, coalesce(re, '') FROM messages WHERE sender = 'worker-agy-stuck' AND recipient = 'meta' AND kind = 'note' ORDER BY wakes, message_id`)
	askState := h.rows(`SELECT state FROM messages WHERE message_id = '` + askID + `'`)
	requeueEv := h.rows(`SELECT state, actor FROM message_events WHERE message_id = '` + askID + `' AND actor = 'mail nudge-recovery'`)
	if rt.Turn != store.TurnIdle || !rt.APIError || wakingOld ||
		len(askState) != 1 || askState[0] != "sent" ||
		len(requeueEv) != 1 || requeueEv[0] != "sent|mail nudge-recovery" ||
		len(notes) != 2 || notes[0] != "0|"+askID || notes[1] != "1|"+askID {
		t.Fatalf("recovery state wrong: rt=%+v wakingOld=%v ask=%v requeueEv=%v notes=%v", rt, wakingOld, askState, requeueEv, notes)
	}

	// Next sweep: old unread does not wake stuck role, and no duplicate note is sent.
	prompts = nil
	nudgeWaiting(ctx, makeEnv(now.Add(2*stuckBusyGrace)), root, seed, agents, nil)
	for _, p := range prompts {
		if p == "p-stuck" {
			t.Fatalf("old unread mail must not re-nudge recovered role: %v", prompts)
		}
	}
	notes = h.rows(`SELECT message_id FROM messages WHERE sender = 'worker-agy-stuck' AND recipient = 'meta' AND kind = 'note'`)
	if len(notes) != 2 {
		t.Fatalf("expected exactly 2 notes (requeue + 1 recovery), got %v", notes)
	}

	// New mail arriving after recovery wakes immediately.
	if err := store.Write(ctx, root, seed, now.Add(3*stuckBusyGrace), func(tx *store.Tx) error {
		due := now.Add(3*stuckBusyGrace + 30*time.Minute)
		_, err := tx.Send(store.Message{From: "meta", To: "worker-agy-stuck", Kind: store.KindAsk, Due: &due, Body: "Follow up"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	prompts = nil
	nudgeWaiting(ctx, makeEnv(now.Add(3*stuckBusyGrace)), root, seed, agents, map[string]bool{"worker-agy-stuck": true})
	if strings.Join(prompts, ",") != "p-stuck" {
		t.Fatalf("new mail must wake recovered role, got %v", prompts)
	}
}

func TestNudgeRecoveryPreservesNewMailAfterStartEvent(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	ctx, root, seed := context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}
	now := h.now()
	var heldID string
	var heldStart, noAskStart int64
	if err := store.Write(ctx, root, seed, now, func(tx *store.Tx) error {
		for _, rec := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "p-meta", AgentKind: "codex"},
			{Role: "worker-codex-held", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-held", AgentKind: "codex"},
			{Role: "worker-codex-noask", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "p-noask", AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(rec); err != nil {
				return err
			}
		}
		due := now.Add(30 * time.Minute)
		held, err := tx.Send(store.Message{From: "meta", To: "worker-codex-held", Kind: store.KindAsk, Due: &due, Body: "Initial task"}, "test")
		if err != nil {
			return err
		}
		if err := tx.ShowAsk(&held, "test"); err != nil {
			return err
		}
		heldID = held.ID
		heldStart, _ = tx.LastEvent()
		if err := tx.SetTurn("worker-codex-held", store.RoleTurn{Session: "s1", Turn: store.TurnBusy, Ask: heldID, Prompt: "p1", StartEvent: heldStart}); err != nil {
			return err
		}
		noAskStart, _ = tx.LastEvent()
		if err := tx.SetTurn("worker-codex-noask", store.RoleTurn{Session: "s2", Turn: store.TurnBusy, StartEvent: noAskStart}); err != nil {
			return err
		}
		if err := tx.SetTurn("meta", store.RoleTurn{Session: "s3", Turn: store.TurnBusy, StartEvent: noAskStart}); err != nil {
			return err
		}
		// New mail sent after StartEvent must not be silenced and must wake immediately.
		for _, to := range []string{"worker-codex-held", "worker-codex-noask"} {
			if _, err := tx.Send(store.Message{From: "meta", To: to, Kind: store.KindAsk, Due: &due, Body: "Urgent follow up"}, "test"); err != nil {
				return err
			}
		}
		if _, err := tx.Send(store.Message{From: "worker-codex-held", To: "meta", Kind: store.KindNote, Wakes: true, Body: "Need review"}, "test"); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var prompts []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "read" {
			return []byte(testCodexIdlePane), nil
		}
		if name == "herdr" && len(args) >= 4 && args[0] == "agent" && args[1] == "prompt" {
			prompts = append(prompts, args[2])
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, nil
	}
	agents := []herdr.Agent{
		{Name: "meta", Agent: "codex", PaneID: "p-meta", Status: "idle"},
		{Name: "worker-codex-held", Agent: "codex", PaneID: "p-held", Status: "done"},
		{Name: "worker-codex-noask", Agent: "codex", PaneID: "p-noask", Status: "idle"},
	}
	nudgeWaiting(ctx, Env{Runner: h.runner, Now: func() time.Time { return now.Add(stuckBusyGrace) }}, root, seed, agents, nil)
	if got := strings.Join(prompts, ","); got != "p-meta,p-held,p-noask" {
		t.Fatalf("new mail after StartEvent must nudge in the same call: got %q, want p-meta,p-held,p-noask", got)
	}
	_ = store.Read(ctx, root, func(s *store.Snapshot) error {
		for name, wantStart := range map[string]int64{"worker-codex-held": heldStart, "worker-codex-noask": noAskStart, "meta": noAskStart} {
			rt, err := s.Turn(name)
			if err != nil || rt.Turn != store.TurnIdle || !rt.APIError || rt.WakeAfterEvent != wantStart {
				t.Fatalf("%s turn wrong: %+v wantStart=%d err=%v", name, rt, wantStart, err)
			}
		}
		return nil
	})
	if st := h.rows(`SELECT state FROM messages WHERE message_id = '` + heldID + `'`); len(st) != 1 || st[0] != "sent" {
		t.Fatalf("held ask must be requeued to sent, got %v", st)
	}
	if n := h.rows(`SELECT wakes, coalesce(re, '') FROM messages WHERE sender = 'worker-codex-noask' AND recipient = 'meta' AND kind = 'note'`); len(n) != 1 || n[0] != "1|" {
		t.Fatalf("no-ask recovery must send 1 waking note to parent, got %v", n)
	}
	if n := h.rows(`SELECT message_id FROM messages WHERE sender = 'meta' AND recipient = 'meta' AND kind = 'note'`); len(n) != 0 {
		t.Fatalf("meta recovery must not send a note to itself, got %v", n)
	}
}
