package cli

import (
	"context"
	"errors"
	"slices"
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

func TestNudgeWaitingTrackedRoleDoesNotListPanes(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	h.storeWrite(func(tx *store.Tx) error {
		_, err := tx.Send(store.Message{From: store.Meta, To: "w1", Kind: store.KindNote, Wakes: true, Body: "Synthetic mail"}, "test")
		return err
	})
	paneLists := 0
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"pane", "list"}) {
			paneLists++
			return []byte(`{"result":{"panes":[]}}`), nil
		}
		if name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "read" {
			return []byte(testCodexIdlePane), nil
		}
		return []byte(`{"result":{"ok":true}}`), nil
	}
	nudgeWaiting(context.Background(), Env{Runner: h.runner, Now: h.now}, h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"},
		[]herdr.Agent{{Name: "w1", Agent: "codex", PaneID: workerPane, Status: "idle"}}, nil)
	if paneLists != 0 {
		t.Fatalf("tracked-role nudge called pane list %d time(s)", paneLists)
	}
}

func TestNudgeWaitingListsPanesOnceForUntrackedCandidates(t *testing.T) {
	t.Parallel()
	h := newMailHarness(t)
	paneLists := 0
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"pane", "list"}) {
			paneLists++
			return []byte(`{"result":{"panes":[]}}`), nil
		}
		return []byte(`{"result":{"ok":true}}`), nil
	}
	agents := []herdr.Agent{
		{Name: "worker-untracked-a", Agent: "codex", PaneID: "w-demo:p10", Status: "idle"},
		{Name: "worker-untracked-b", Agent: "codex", PaneID: "w-demo:p11", Status: "idle"},
	}
	nudgeWaiting(context.Background(), Env{Runner: h.runner, Now: h.now}, h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, agents, nil)
	if paneLists != 1 {
		t.Fatalf("untracked candidates called pane list %d times, want one", paneLists)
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

func promptedPanes(h *harness) []string {
	var panes []string
	for _, c := range h.runner.Calls() {
		if c.Name == "herdr" && len(c.Args) > 2 && c.Args[0] == "agent" && c.Args[1] == "prompt" {
			panes = append(panes, c.Args[2])
		}
	}
	return panes
}

func TestWriteAndWake(t *testing.T) {
	h := newDepWakeHarness(t) // meta runs Claude; the idle consumer runs Codex.
	h.config(soloConfig + "\n[mail]\ntask_command = \"task-sync\"\n")
	env := Env{Runner: h.runner, Now: h.now, Getenv: func(k string) string {
		return map[string]string{"XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome}[k]
	}}
	d, f := loadDeployment(env)
	if f != nil {
		t.Fatal(f)
	}
	ctx := context.Background()
	send := func(m store.Message) func(*store.Tx) error {
		return func(tx *store.Tx) error { _, err := tx.Send(m, "test"); return err }
	}
	mail := store.Message{From: "meta", To: "consumer", Kind: store.KindNote, Wakes: true, Body: "look"}
	calls := func() string { return strings.Join(h.commands(), "\n") }

	// A gated ask waits; answering its prerequisite in a transaction that
	// rolls back neither reports nor nudges.
	gated := store.Message{From: "meta", To: "consumer", Kind: store.KindAsk, TaskID: "gated", Body: "work", DueAfterSec: 60, Prerequisites: []string{"decision:gate"}}
	if err := writeAndWake(ctx, env, d, h.now(), wakeOpts{}, send(gated)); err != nil {
		t.Fatal(err)
	}
	approve := func(tx *store.Tx) error {
		_, err := tx.RecordDecision(store.DecisionRecord{DecisionKey: "gate", Answer: "yes"})
		return err
	}
	refused, ran := errors.New("refused"), false
	committed := func() []string { ran = true; return []string{"consumer"} }
	err := writeAndWake(ctx, env, d, h.now(), wakeOpts{committed: committed}, func(tx *store.Tx) error {
		if err := approve(tx); err != nil {
			return err
		}
		if len(tx.UnblockedAsks()) != 1 || len(tx.WakingRecipients()) != 1 {
			t.Error("the rolled back write had nothing to wake for")
		}
		return refused
	})
	if err == nil || ran || calls() != "" {
		t.Fatalf("rollback: err %v, committed ran %v, commands %q", err, ran, calls())
	}

	// The same write committed reports the ask, then nudges its recipient once.
	if err := writeAndWake(ctx, env, d, h.now(), wakeOpts{}, approve); err != nil {
		t.Fatal(err)
	}
	if task, nudge := strings.Index(calls(), "task-sync working --task gated"), strings.Index(calls(), "agent prompt"); task < 0 || nudge < task || len(promptedPanes(h)) != 1 {
		t.Fatalf("commit: commands %q, want a task report and then one nudge", calls())
	}

	// A batch collects the roles of its writes, and nudges none.
	batch := map[string]bool{"meta": true}
	if err := writeAndWake(ctx, env, d, h.now(), wakeOpts{batch: batch}, send(mail)); err != nil {
		t.Fatal(err)
	}
	if !batch["meta"] || !batch["consumer"] || len(promptedPanes(h)) != 1 {
		t.Fatalf("batch %v, nudges %v", batch, promptedPanes(h))
	}

	// Roles that committed returns join those of the write: the consumer's
	// mail is still unread, and this write sends it none.
	quiet := mail
	quiet.Wakes = false
	if err := writeAndWake(ctx, env, d, h.now(), wakeOpts{committed: committed}, send(quiet)); err != nil || len(promptedPanes(h)) != 2 {
		t.Fatalf("extra role: err %v, nudges %v", err, promptedPanes(h))
	}
}

func TestFailedPrerequisiteNudgesTheAsker(t *testing.T) {
	h := newDepWakeHarness(t)
	h.send("p-consumer", "--to", "meta", "--ask", "--due", "+30m", "--after", "decision:gate", "gated")
	h.env = map[string]string{"HERDR_PANE_ID": metaPane}
	if code := h.run("decision", "record", "--key", "gate", "--head", "abcdef", "rejected"); code != ExitOK {
		t.Fatalf("decision record: %d %s", code, h.stderr.String())
	}
	if got := promptedPanes(h); !slices.Equal(got, []string{"p-consumer"}) {
		t.Fatalf("nudges %q, want the asker's pane", got)
	}
}

func TestAckRelayNudgesTheAskerOfAGatedAsk(t *testing.T) {
	h := newDepWakeHarness(t)
	exported := h.send("p-consumer", "--to", "meta", "--ask", "--due", "+30m", "provide")["id"].(string)
	h.send("p-consumer", "--to", "w1", "--ask", "--due", "+30m", "--after", "ask:"+exported, "gated")
	if code := h.run("mail", "ack-relay", "--machine", "coordinator", exported); code != ExitOK {
		t.Fatalf("ack-relay: %d %s", code, h.stderr.String())
	}
	if got := promptedPanes(h); !slices.Equal(got, []string{"p-consumer"}) {
		t.Fatalf("nudges %q, want the asker's pane", got)
	}
}

func TestStopFailureNudgesTheAsker(t *testing.T) {
	h := newDepWakeHarness(t)
	list := `{"result":{"agents":[{"name":"w1","agent":"claude","pane_id":"` + workerPane + `","agent_status":"working"},{"name":"consumer","agent":"codex","pane_id":"p-consumer","agent_status":"idle"}]}}`
	inner := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && slices.Equal(args, []string{"agent", "list"}) {
			return []byte(list), nil
		}
		return inner(name, args)
	}
	h.send("p-consumer", "--to", "w1", "--ask", "--due", "+30m", "the task")
	h.showAsks(workerPane)
	if r := h.endTurn(workerPane, "stopfailure", nil); r != (hookResult{}) {
		t.Fatalf("stopfailure: %+v", r)
	}
	if got := promptedPanes(h); !slices.Equal(got, []string{"p-consumer"}) {
		t.Fatalf("nudges %q, want the asker's pane", got)
	}
	if got := strings.Join(h.commands(), "\n"); strings.Contains(got, "ssh") || strings.Contains(got, "machine list") {
		t.Fatalf("the hook relayed mail: %s", got)
	}
}

func TestMailNudgeCircuitOpensOnceAndResetsForNewOldestMessage(t *testing.T) {
	h := newDepWakeHarness(t)
	ctx, root, seed := context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}
	now := h.now()
	const role, pane = "consumer", "p-consumer"
	check := func(query, want string) {
		t.Helper()
		if got := h.rows(query); len(got) != 1 || got[0] != want {
			t.Fatalf("query %q = %v, want %s", query, got, want)
		}
	}
	var first store.Message
	if err := store.Write(ctx, root, seed, now, func(tx *store.Tx) error {
		var err error
		first, err = tx.Send(store.Message{From: store.Meta, To: role, Kind: store.KindNote, Wakes: true, Body: "First task"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "read" {
			return []byte(testCodexIdlePane), nil
		}
		if name == "herdr" && len(args) >= 4 && args[0] == "agent" && args[1] == "prompt" {
			return []byte(`{"result":{"ok":true}}`), nil
		}
		return nil, nil
	}
	env := Env{Runner: h.runner, Now: func() time.Time { return now }}
	agents := []herdr.Agent{{Name: role, Agent: "codex", PaneID: pane, Status: "idle"}}
	for range 4 {
		nudgeWaiting(ctx, env, root, seed, agents, nil)
	}
	if got := len(promptedPanes(h)); got != 3 {
		t.Fatalf("nudge count = %d, want three before circuit opens", got)
	}
	check(`SELECT count(*) FROM enforcer_events WHERE enforcer = 'mail_nudge' AND role = '`+role+`' AND decision = 'allow' AND detail = '`+first.ID+`'`, "3")
	nudgeWaiting(ctx, env, root, seed, agents, nil)
	if got := len(promptedPanes(h)); got != 3 {
		t.Fatalf("open circuit sent another nudge: %d prompts", got)
	}
	check(`SELECT count(*) FROM enforcer_events WHERE enforcer = 'mail_nudge_circuit_open' AND role = '`+role+`' AND decision = 'refuse' AND detail = '`+first.ID+`'`, "1")
	check(`SELECT count(*) FROM messages WHERE sender = 'patrol' AND recipient = 'meta' AND kind = 'note' AND wakes = 1`, "1")

	var second store.Message
	if err := store.Write(ctx, root, seed, now, func(tx *store.Tx) error {
		if _, err := tx.Deliver(role, "test"); err != nil {
			return err
		}
		var err error
		second, err = tx.Send(store.Message{From: store.Meta, To: role, Kind: store.KindNote, Wakes: true, Body: "Next task"}, "test")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	nudgeWaiting(ctx, env, root, seed, agents, nil)
	if got := len(promptedPanes(h)); got != 4 {
		t.Fatalf("nudge count after oldest message changes = %d, want 4", got)
	}
	check(`SELECT count(*) FROM enforcer_events WHERE enforcer = 'mail_nudge' AND role = '`+role+`' AND decision = 'allow' AND detail = '`+second.ID+`'`, "1")
}
