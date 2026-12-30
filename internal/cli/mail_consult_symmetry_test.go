package cli

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const symmetryPane = handoffPaneID

func newMailConsultSymmetryHarness(t *testing.T, marked bool, name, kind, pane string) *harness {
	h := newConsultHandoffHarness(t, marked)
	h.config(soloConfig + "\n[hierarchy]\nmode = \"enforce\"\n")
	previous := h.runner.Handle
	h.runner.Handle = func(command string, args []string) ([]byte, error) {
		if command == "herdr" && len(args) > 1 {
			switch args[0] + " " + args[1] {
			case "agent list":
				tokens := map[bool]string{true: `,"tokens":{"herdarchy-consult":"1"}`}[marked]
				return []byte(`{"result":{"agents":[{"name":"` + name + `","agent":"` + kind + `","pane_id":"` + symmetryPane + `","agent_status":"idle"` + tokens + `}]}}`), nil
			case "pane read":
				return []byte(pane), nil
			}
		}
		return previous(command, args)
	}
	return h
}
func sendSymmetryNote(t *testing.T, h *harness, from, to, body string, wakes bool) store.Message {
	var m store.Message
	h.storeWrite(func(tx *store.Tx) error {
		var err error
		m, err = tx.Send(store.Message{From: from, To: to, Kind: store.KindNote, Wakes: wakes, Body: body}, "test")
		return err
	})
	return m
}
func closeSymmetryMail(t *testing.T, h *harness, id string, want int) {
	h.env = map[string]string{"HERDR_PANE_ID": symmetryPane, "HOME": h.stateHome}
	if code, doc := h.result("mail", "close", id, "Synthetic reason"); code != want {
		t.Fatalf("close: exit=%d doc=%v", code, doc)
	}
}
func hookEnv(h *harness) Env {
	return Env{Runner: h.runner, Now: h.now, Getenv: func(key string) string {
		return map[string]string{"XDG_CONFIG_HOME": h.configHome, "XDG_STATE_HOME": h.stateHome, "HERDR_PANE_ID": symmetryPane}[key]
	}}
}

func TestConsultSymmetryNudgeAndIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, agent, kind, pane                      string
		marked, trackedName, trackedPane, claude, ok bool
		want                                         int
	}{
		{"codex ask", "", "codex", testCodexIdlePane, true, false, false, false, true, 1},
		{"agy ask", "", "agy", testAgyIdlePane, true, false, false, false, true, 1},
		{"typed", "", "codex", testCodexTypedPane, true, false, false, false, true, 0},
		{"unmarked", "", "codex", testCodexIdlePane, false, false, false, false, false, 0},
		{"mismatched name", "consult-deadbeef", "codex", testCodexIdlePane, true, false, false, false, false, 0},
		{"tracked name", "", "codex", testCodexIdlePane, true, true, false, false, false, 0},
		{"tracked pane", "", "codex", testCodexIdlePane, true, false, true, false, false, 0},
		{"claude empty", "", "claude", testClaudeIdlePane, true, false, false, true, true, 1},
		{"claude typed", "", "claude", testClaudeTypedPane, true, false, false, true, true, 0},
		{"claude unmarked", "", "claude", testClaudeIdlePane, false, false, false, true, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name := tc.agent
			if name == "" {
				name = consultAgentName(symmetryPane)
			}
			h := newMailConsultSymmetryHarness(t, tc.marked, name, tc.kind, tc.pane)
			if tc.trackedName {
				h.bindRole(name, "w8:p8")
			}
			if tc.trackedPane {
				h.bindRole("worker-demo", symmetryPane)
			}
			if tc.claude {
				h.storeWrite(func(tx *store.Tx) error {
					if err := tx.SetTurn(name, store.RoleTurn{Session: "session-synthetic", Turn: store.TurnIdle}); err != nil {
						return err
					}
					_, err := tx.Send(store.Message{From: store.Meta, To: name, Kind: store.KindNote, Wakes: true, Body: "Synthetic mail"}, "test")
					return err
				})
				h.at = clock.Add(10 * time.Minute)
				d, failure := loadDeployment(hookEnv(h))
				if failure != nil {
					t.Fatal(failure)
				}
				nudgeClaudeNoWaiter(context.Background(), hookEnv(h), d, []herdr.Agent{{Name: name, Agent: tc.kind, PaneID: symmetryPane, Status: "idle"}})
			} else {
				seedConsultCloseAsk(t, h, store.Meta, name)
				nudgeWaiting(context.Background(), hookEnv(h), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, []herdr.Agent{{Name: name, Agent: tc.kind, PaneID: symmetryPane, Status: "idle"}}, nil)
			}
			if got := len(promptedPanes(h)); got != tc.want {
				t.Fatalf("prompts=%v, want %d", promptedPanes(h), tc.want)
			}
			resolved, err := resolveHook(context.Background(), hookEnv(h), "session-synthetic")
			if got := err == nil && resolved.consult; got != tc.ok {
				t.Fatalf("resolved=%+v, err=%v; consult=%v", resolved, err, tc.ok)
			}
		})
	}
}

func TestConsultSymmetryHookShowsUnreadMailAndQuietTurn(t *testing.T) {
	h := newMailConsultSymmetryHarness(t, true, consultAgentName(symmetryPane), "claude", testClaudeIdlePane)
	ask := seedConsultCloseAsk(t, h, consultAgentName(symmetryPane), store.Meta)
	h.send(metaPane, "--re", ask.ID, "Synthetic reply")
	sendSymmetryNote(t, h, store.Meta, consultAgentName(symmetryPane), "Synthetic note", true)
	seedConsultCloseAsk(t, h, store.Meta, consultAgentName(symmetryPane))
	if r := h.prompt(symmetryPane); r.code != ExitOK || !strings.Contains(r.stdout, "Synthetic reply") || !strings.Contains(r.stdout, "Synthetic note") {
		t.Fatalf("prompt hook did not show reply and note: %+v", r)
	}
	if r := h.stop(symmetryPane, ""); r.code != ExitOK || !strings.Contains(r.stdout, "Review this") {
		t.Fatalf("stop hook did not show the ask: %+v", r)
	}
	if got := h.rows(`SELECT state FROM messages ORDER BY seq`); !slices.Equal(got, []string{store.StateAnswered, store.StateDelivered, store.StateDelivered, store.StateDelivered}) {
		t.Fatalf("delivered states=%v", got)
	}
	quiet := newMailConsultSymmetryHarness(t, true, "", "claude", testClaudeIdlePane)
	if r := quiet.stop(symmetryPane, ""); r.code != ExitOK || strings.Contains(r.stdout, `"decision":"block"`) {
		t.Fatalf("quiet consult turn did not exit cleanly: %+v", r)
	}
	for _, step := range []string{"interrupt", "stopfailure"} {
		r := quiet.endTurn(symmetryPane, step, map[string]any{"error": "synthetic error"})
		if r.code != ExitOK || len(quiet.rows(`SELECT message_id FROM messages WHERE recipient = 'meta'`)) != 0 {
			t.Fatalf("end hook %s=%+v", step, r)
		}
	}
}

func TestConsultSymmetryCloseReplyAndNoteButRefuseOtherMail(t *testing.T) {
	h := newMailConsultSymmetryHarness(t, true, consultAgentName(symmetryPane), "claude", testClaudeIdlePane)
	consult := consultAgentName(symmetryPane)
	task := seedConsultCloseAsk(t, h, consult, store.Meta)
	reply := h.send(metaPane, "--re", task.ID, "Synthetic reply")["id"].(string)
	note := sendSymmetryNote(t, h, store.Meta, consult, "Synthetic note", false)
	h.at = clock.Add(16 * time.Minute)
	h.env = map[string]string{"HOME": h.stateHome}
	if code, doc := h.result("mail", "sweep", "--json"); code != ExitOK || !strings.Contains(fmt.Sprint(doc), "past_due") {
		t.Fatalf("sweep did not report the due reply: %v", doc)
	}
	for _, id := range []string{reply, note.ID} {
		closeSymmetryMail(t, h, id, ExitOK)
	}
	if code, doc := h.result("mail", "sweep", "--json"); code != ExitOK || strings.Contains(fmt.Sprint(doc), "past_due") {
		t.Fatalf("closed mail remains past_due: %v", doc)
	}
	addressedAsk := seedConsultCloseAsk(t, h, store.Meta, consult)
	otherReplyAsk := seedConsultCloseAsk(t, h, "w1", store.Meta)
	otherReply := h.send(metaPane, "--re", otherReplyAsk.ID, "Synthetic reply")["id"].(string)
	otherNote := sendSymmetryNote(t, h, "w1", store.Meta, "Synthetic note", false)
	for _, id := range []string{addressedAsk.ID, otherReply, otherNote.ID} {
		closeSymmetryMail(t, h, id, ExitRefused)
	}
}

func TestConsultSymmetryTrackedNudgeDoesNotListPanes(t *testing.T) {
	h := newMailHarness(t)
	sendSymmetryNote(t, h, store.Meta, "w1", "Synthetic mail", true)
	h.runner.Handle = func(command string, args []string) ([]byte, error) {
		if command == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "read" {
			return []byte(testCodexIdlePane), nil
		}
		return nil, nil
	}
	nudgeWaiting(context.Background(), hookEnv(h), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, []herdr.Agent{{Name: "w1", Agent: "codex", PaneID: workerPane, Status: "idle"}}, nil)
	if slices.Contains(h.commands(), "herdr pane list") {
		t.Fatalf("unexpected pane list: %v", h.commands())
	}
}
