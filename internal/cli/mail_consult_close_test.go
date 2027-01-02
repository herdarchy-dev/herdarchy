package cli

import (
	"errors"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func seedConsultCloseAsk(t *testing.T, h *harness, from, to string) store.Message {
	t.Helper()
	due := h.now().Add(time.Hour)
	var sent store.Message
	h.storeWrite(func(tx *store.Tx) error {
		var err error
		sent, err = tx.Send(store.Message{From: from, To: to, Kind: store.KindAsk, Body: "Review this", Wakes: true, Due: &due}, "test")
		return err
	})
	return sent
}

func TestMailCloseConsultPaneWithdrawsOwnAsk(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, true)
	sender := consultAgentName(handoffPaneID)
	ask := seedConsultCloseAsk(t, h, sender, "worker-codex-active")
	paneLists := 0
	previous := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "list" {
			paneLists++
		}
		return previous(name, args)
	}
	h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
	code, doc := h.result("mail", "close", ask.ID, "No longer needed")
	if code != ExitOK {
		t.Fatalf("exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
	}
	if got := h.rows(`SELECT sender, recipient, kind, state, wakes, re FROM messages ORDER BY seq`); len(got) != 2 ||
		got[0] != sender+"|worker-codex-active|ask|closed|1|NULL" || got[1] != sender+"|worker-codex-active|note|sent|1|"+ask.ID {
		t.Fatalf("withdrawal messages = %v", got)
	}
	if data := doc["data"].(map[string]any); data["kind"] != "note" || data["from"] != sender || data["to"] != "worker-codex-active" {
		t.Fatalf("close result = %v", data)
	}
	woke := false
	for _, call := range h.runner.Calls() {
		if call.Name == "herdr" && len(call.Args) > 2 && call.Args[0] == "agent" && call.Args[1] == "prompt" && call.Args[2] == "w1:p88" {
			woke = true
		}
	}
	if !woke {
		t.Fatalf("close did not wake the ask recipient: %v", h.commands())
	}
	if paneLists != 1 {
		t.Fatalf("consult close called pane list %d times, want one pre-transaction lookup", paneLists)
	}
}

func TestMailCloseConsultPaneRefusesOtherSenders(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ sender, recipient string }{
		"other consult pane": {consultAgentName("w-demo:p9"), "worker-codex-active"},
		"tracked role":       {"worker-codex-active", "meta"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newConsultHandoffHarness(t, true)
			ask := seedConsultCloseAsk(t, h, tc.sender, tc.recipient)
			h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
			code, doc := h.result("mail", "close", ask.ID, "Withdraw")
			assertError(t, code, doc, ExitRefused, store.CodeMailClose)
			if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, ask.ID); len(got) != 1 || got[0] != store.StateSent {
				t.Fatalf("other sender's ask state = %v", got)
			}
			if got := h.rows(`SELECT count(*) FROM messages WHERE kind = 'note'`); got[0] != "0" {
				t.Fatalf("refusal wrote a note: %v", got)
			}
		})
	}
}

func TestMailCloseConsultPaneClosesRepliesAndNotes(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, true)
	sender := consultAgentName(handoffPaneID)
	ask := seedConsultCloseAsk(t, h, sender, "worker-codex-active")
	var reply store.Message
	h.storeWrite(func(tx *store.Tx) error {
		replies, err := tx.Reply("worker-codex-active", ask.ID, "Reviewed", "test")
		if err == nil {
			reply = replies[0]
		}
		return err
	})
	var note store.Message
	h.storeWrite(func(tx *store.Tx) error {
		var err error
		note, err = tx.Send(store.Message{From: "worker-codex-active", To: sender, Kind: store.KindNote, Body: "A note", Wakes: true}, "test")
		return err
	})
	for name, target := range map[string]store.Message{"reply": reply, "note": note} {
		t.Run(name, func(t *testing.T) {
			h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
			code, doc := h.result("mail", "close", target.ID, "Withdraw")
			if code != ExitOK {
				t.Fatalf("close result = %v", doc)
			}
			if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, target.ID); len(got) != 1 || got[0] != store.StateClosed {
				t.Fatalf("%s state = %v", name, got)
			}
		})
	}
}

func TestMailCloseUnmarkedPaneKeepsNoCallerRefusal(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, false)
	ask := seedConsultCloseAsk(t, h, consultAgentName(handoffPaneID), "worker-codex-active")
	h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
	code, doc := h.result("mail", "close", ask.ID, "Withdraw")
	assertError(t, code, doc, ExitRefused, "mail_no_caller")
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, ask.ID); len(got) != 1 || got[0] != store.StateSent {
		t.Fatalf("unmarked pane changed ask state: %v", got)
	}
}

func TestMailCloseUnresolvedCallerPropagatesPaneVerificationFailure(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, true)
	previous := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "list" {
			return nil, errors.New("herdr unavailable")
		}
		return previous(name, args)
	}
	h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
	code, doc := h.result("mail", "close", "unknown", "Withdraw")
	assertError(t, code, doc, ExitTempFail, "herdr_unavailable")
}

func TestMailCloseTrackedPaneMarkedConsultUsesTrackedIdentity(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarnessWithTrackedMarker(t, true, true)
	trackedPane := "w1:p88"
	ask := seedConsultCloseAsk(t, h, consultAgentName(trackedPane), "meta")
	h.env = map[string]string{"HERDR_PANE_ID": trackedPane}
	code, doc := h.result("mail", "close", ask.ID, "Withdraw")
	assertError(t, code, doc, ExitRefused, store.CodeMailClose)
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, ask.ID); len(got) != 1 || got[0] != store.StateSent {
		t.Fatalf("tracked pane impersonated consult sender: %v", got)
	}
}

func TestMailCloseConsultPaneRefusesTrackedDerivedRoleName(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, true)
	name := consultAgentName(handoffPaneID)
	h.bindRole(name, "w-demo:p10")
	ask := seedConsultCloseAsk(t, h, name, "worker-codex-active")
	h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
	code, doc := h.result("mail", "close", ask.ID, "Withdraw")
	assertError(t, code, doc, ExitRefused, "mail_no_caller")
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, ask.ID); len(got) != 1 || got[0] != store.StateSent {
		t.Fatalf("tracked derived name impersonated a consult sender: %v", got)
	}
}

func TestMailCloseWhitespacePaneCannotUseConsultIdentity(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarnessWithTrackedMarker(t, true, true)
	trackedPane := "w1:p88"
	ask := seedConsultCloseAsk(t, h, consultAgentName(trackedPane), "meta")
	h.env = map[string]string{"HERDR_PANE_ID": " " + trackedPane + " "}
	code, doc := h.result("mail", "close", ask.ID, "Withdraw")
	assertError(t, code, doc, ExitRefused, "mail_no_caller")
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, ask.ID); len(got) != 1 || got[0] != store.StateSent {
		t.Fatalf("whitespace pane impersonated a consult sender: %v", got)
	}
}

func TestMailCloseConsultPaneRefusesIfTrackedRoleBindsDuringVerification(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarness(t, true)
	ask := seedConsultCloseAsk(t, h, consultAgentName(handoffPaneID), "worker-codex-active")
	previous := h.runner.Handle
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "list" {
			h.storeWrite(func(tx *store.Tx) error {
				_, err := tx.RegisterRole(store.RoleRecord{
					Role: "worker-demo", ParentRole: store.Meta, Tier: store.TierWorker,
					Machine: "local", PaneID: handoffPaneID, TabID: "w9:t99", AgentKind: "codex",
				})
				return err
			})
		}
		return previous(name, args)
	}
	h.env = map[string]string{"HERDR_PANE_ID": handoffPaneID}
	code, doc := h.result("mail", "close", ask.ID, "Withdraw")
	assertError(t, code, doc, ExitRefused, store.CodeMailClose)
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, ask.ID); len(got) != 1 || got[0] != store.StateSent {
		t.Fatalf("newly tracked pane changed ask state: %v", got)
	}
}

func TestMailCloseTrackedRoleBehaviorStillWorks(t *testing.T) {
	t.Parallel()
	h := newConsultHandoffHarnessWithTrackedMarker(t, true, true)
	trackedPane := "w1:p88"
	ask := seedConsultCloseAsk(t, h, "worker-codex-active", "meta")
	h.env = map[string]string{"HERDR_PANE_ID": trackedPane}
	code, doc := h.result("mail", "close", ask.ID, "No longer needed")
	if code != ExitOK {
		t.Fatalf("exit=%d doc=%v stderr=%q", code, doc, h.stderr.String())
	}
	if got := h.rows(`SELECT state FROM messages WHERE message_id = ?`, ask.ID); len(got) != 1 || got[0] != store.StateClosed {
		t.Fatalf("tracked ask state = %v", got)
	}
}
