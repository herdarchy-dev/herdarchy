package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func spawnFixture(t *testing.T, r *workerFlowRunner, liveWS, storedWS, pane string, targetKinds ...string) (*harness, string) {
	t.Helper()
	r.agents = fmt.Sprintf(`{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":%q,"tab_id":"w1:t1","workspace_id":%q,"cwd":"/work","agent_status":"working"}]}}`, pane, liveWS)
	targetKind := "codex"
	if len(targetKinds) > 0 {
		targetKind = targetKinds[0]
	}
	h := newHarness(t)
	h.config(soloConfig + "\n[worker]\ndefault_model = \"example-model\"\n[spawn]\nmeta_allowed_kinds = [\"agy\", \"claude\", \"codex\"]\n")
	h.runner.Handle = func(n string, a []string) ([]byte, error) { return r.Run(context.Background(), n, a...) }
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, clock, func(tx *store.Tx) error {
		_, err := tx.AdoptRole(store.RoleRecord{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: pane, TabID: "w1:t1", WorkspaceID: storedWS, AgentKind: "claude"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if code := h.run("handoff", "prepare", "--role", "meta", "--target-kind", targetKind, "--json"); code != ExitOK {
		t.Fatalf("prepare: %s", h.stderr.String())
	}
	var v struct {
		Data store.HandoffRecord `json:"data"`
	}
	if err := json.Unmarshal(h.stdout.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return h, v.Data.HandoffID
}

func spawnState(t *testing.T, h *harness, id string) (state string) {
	t.Helper()
	_ = store.Read(context.Background(), h.storeRoot(), func(s *store.Snapshot) error { v, _, err := s.Handoff(id); state = v.State; return err })
	return
}

func assertNoSpawnTab(t *testing.T, r *workerFlowRunner) {
	t.Helper()
	if len(r.tabArgs) != 0 {
		t.Fatalf("unexpected tab create: %v", r.tabArgs)
	}
}

func TestHandoffPrepareAndSpawnRefuseDisallowedTierEngine(t *testing.T) {
	t.Run("prepare rejects meta and lead", func(t *testing.T) {
		h := newHarness(t)
		h.config(soloConfig)
		h.init("solo")
		if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
			if _, err := tx.AdoptRole(store.RoleRecord{Role: store.Meta, Tier: store.TierMeta, Machine: "local", PaneID: "p-meta", AgentKind: "claude"}); err != nil {
				return err
			}
			_, err := tx.RegisterRole(store.RoleRecord{Role: "lead-demo", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "p-lead", AgentKind: "claude"})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for _, role := range []string{store.Meta, "lead-demo"} {
			code, doc := h.result("handoff", "prepare", "--role", role, "--target-kind", "codex")
			assertError(t, code, doc, ExitRefused, "policy_refused")
		}
	})

	t.Run("spawn rechecks changed allowlist", func(t *testing.T) {
		r := &workerFlowRunner{}
		h, id := spawnFixture(t, r, "w1", "w1", "w1:p1")
		h.config(soloConfig + "\n[worker]\ndefault_model = \"example-model\"\n")
		code, doc := h.result("handoff", "spawn", "--id", id)
		assertError(t, code, doc, ExitRefused, "policy_refused")
		assertNoSpawnTab(t, r)
		if state := spawnState(t, h, id); state != store.HandoffPreparing {
			t.Fatalf("refused spawn changed handoff state to %s", state)
		}
	})
}

func TestHandoffSpawnAndCommit(t *testing.T) {
	r := &workerFlowRunner{}
	h, id := spawnFixture(t, r, "w1", "w1", "w1:p1")
	if code := h.run("handoff", "spawn", "--id", id, "--json"); code != ExitOK || spawnState(t, h, id) != store.HandoffStaged {
		t.Fatalf("spawn=%d %s", code, h.stdout.String())
	}
	var start, shell, clear bool
	for _, c := range r.calls {
		line := strings.Join(c, " ")
		shell = shell || strings.Contains(line, "pane process-info")
		start = start || strings.Contains(line, "agent start "+uniqueHandoffAgentName(id, nil)) &&
			strings.Contains(line, "--model example-model") && strings.Contains(line, "--no-daemon")
		clear = clear || strings.HasSuffix(line, "agent rename w1:p9 --clear")
	}
	if !strings.Contains(strings.Join(r.tabArgs, " "), "--workspace w1 --cwd /work --label meta") || !start || !shell || !clear {
		t.Fatalf("startup calls tab/start/shell/clear=%v/%v/%v/%v", r.tabArgs, start, shell, clear)
	}
	r.agents = `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","workspace_id":"w1","agent_status":"done"},{"name":"","agent":"codex","pane_id":"w1:p9","tab_id":"w1:t9","workspace_id":"w1","agent_status":"idle"}]}}`
	if code := h.run("handoff", "commit", "--id", id, "--json"); code != ExitOK || spawnState(t, h, id) != store.HandoffCommitted {
		t.Fatalf("commit=%d %s", code, h.stdout.String())
	}
}

func TestHandoffSpawnWorkspaceAndCWD(t *testing.T) {
	for _, tc := range []struct{ name, live, stored, ws, cwd, wantWS, wantCWD string }{{"inferred", "w1", "w1", "", "", "w1", "/work"}, {"explicit", "w1", "w1", "w2", "/tmp/example", "w2", "/tmp/example"}, {"store fallback", "", "w2", "", "", "w2", "/work"}} {
		t.Run(tc.name, func(t *testing.T) {
			r := &workerFlowRunner{}
			h, id := spawnFixture(t, r, tc.live, tc.stored, "w1:p1")
			args := []string{"handoff", "spawn", "--id", id, "--json"}
			if tc.ws != "" {
				args = append(args, "--workspace", tc.ws)
			}
			if tc.cwd != "" {
				args = append(args, "--cwd", tc.cwd)
			}
			if code := h.run(args...); code != ExitOK {
				t.Fatalf("spawn=%d %s", code, h.stderr.String())
			}
			line := strings.Join(r.tabArgs, " ")
			if !strings.Contains(line, "--workspace "+tc.wantWS) || !strings.Contains(line, "--cwd "+tc.wantCWD) {
				t.Fatalf("tab create %s", line)
			}
		})
	}
}

func TestHandoffSpawnValidationAndCleanup(t *testing.T) {
	for _, state := range []string{"unknown", store.HandoffStaged, store.HandoffCommitted, store.HandoffAborted} {
		t.Run(state, func(t *testing.T) {
			r := &workerFlowRunner{}
			h, id := spawnFixture(t, r, "w1", "w1", "w1:p1")
			if state == "unknown" {
				id = "missing-id"
			} else if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, clock, func(tx *store.Tx) error {
				if state == store.HandoffAborted {
					_, e := tx.AbortHandoff(id)
					return e
				}
				if _, e := tx.StageHandoff(id, "w1:p8"); e != nil {
					return e
				}
				if state == store.HandoffCommitted {
					_, e := tx.CommitHandoff(id, "w1:t8", "w1", "")
					return e
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if code := h.run("handoff", "spawn", "--id", id, "--json"); code != ExitRefused || !strings.Contains(h.stdout.String(), "handoff_invalid") {
				t.Fatalf("refusal=%d %s", code, h.stdout.String())
			}
			assertNoSpawnTab(t, r)
		})
	}
	for _, ws := range []string{"", "missing"} {
		r := &workerFlowRunner{}
		h, id := spawnFixture(t, r, "", ws, "w1:p1")
		if code := h.run("handoff", "spawn", "--id", id, "--json"); code != ExitRefused {
			t.Fatalf("workspace %q exit=%d", ws, code)
		}
		assertNoSpawnTab(t, r)
	}
	for _, tc := range []struct {
		start, clear bool
		pane         string
		want         int
	}{{true, false, "w1:p1", ExitTempFail}, {false, true, "w1:p1", ExitTempFail}, {false, false, "w1:p9", ExitRefused}} {
		r := &workerFlowRunner{failStart: tc.start, failClearName: tc.clear}
		h, id := spawnFixture(t, r, "w1", "w1", tc.pane)
		if code := h.run("handoff", "spawn", "--id", id, "--json"); code != tc.want {
			t.Fatalf("cleanup exit=%d", code)
		}
		closed := false
		for _, c := range r.calls {
			closed = closed || len(c) > 2 && c[1] == "tab" && c[2] == "close"
		}
		if !closed || spawnState(t, h, id) != store.HandoffPreparing {
			t.Fatalf("cleanup=%v state=%s", closed, spawnState(t, h, id))
		}
	}
}

func TestHandoffSpawnPolicyAndTemporaryName(t *testing.T) {
	r := &workerFlowRunner{}
	h, id := spawnFixture(t, r, "w1", "w1", "w1:p1")
	if code := h.run("handoff", "spawn", "--id", id, "--json", "--", "--model", "other"); code != ExitRefused || !strings.Contains(h.stdout.String(), "policy_refused") {
		t.Fatalf("policy=%d %s", code, h.stdout.String())
	}
	assertNoSpawnTab(t, r)
	if code := h.run("handoff", "spawn", "--id", id, "--allow-policy-override", "--", "--model", "other"); code != ExitOK {
		t.Fatalf("override=%d", code)
	}
}

func agyHandoffSpawnFixture(t *testing.T, r *workerFlowRunner, storedSession, agentSession, outgoingKind string) (*harness, string) {
	t.Helper()
	h, id := spawnFixture(t, r, "w1", "w1", "w1:p1", "agy")
	agentSessionJSON := ""
	if agentSession != "" {
		agentSessionJSON = fmt.Sprintf(`,"agent_session":{"agent":"agy","value":%q}`, agentSession)
	}
	r.agents = fmt.Sprintf(`{"result":{"agents":[{"name":"meta","agent":%q,"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","cwd":"/work","agent_status":"working"%s}]}}`, outgoingKind, agentSessionJSON)
	if storedSession != "" {
		if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, clock, func(tx *store.Tx) error {
			return tx.SetTurn("meta", store.RoleTurn{Session: storedSession, Turn: store.TurnIdle})
		}); err != nil {
			t.Fatal(err)
		}
	}
	return h, id
}

func TestHandoffSpawnPreservesSameEngineAgySession(t *testing.T) {
	for _, tc := range []struct {
		name, stored, agent, outgoing, wantSession string
		args                                       []string
		fresh                                      bool
		resumeCount                                int
	}{
		{name: "store turn", stored: "stored-session", agent: "agent-session", outgoing: "agy", wantSession: "stored-session", resumeCount: 1},
		{name: "agent session fallback", agent: "agent-session", outgoing: "agy", wantSession: "agent-session", resumeCount: 1},
		{name: "fresh session", stored: "stored-session", outgoing: "agy", fresh: true},
		{name: "explicit resume", stored: "stored-session", outgoing: "agy", args: []string{"--resume", "explicit"}, wantSession: "explicit", resumeCount: 1},
		{name: "explicit conversation", stored: "stored-session", outgoing: "agy", args: []string{"--conversation=explicit"}, wantSession: "--conversation=explicit"},
		{name: "explicit continue", stored: "stored-session", outgoing: "agy", args: []string{"-c"}, wantSession: "-c"},
		{name: "cross engine", stored: "stored-session", agent: "agent-session", outgoing: "codex"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &workerFlowRunner{}
			h, id := agyHandoffSpawnFixture(t, r, tc.stored, tc.agent, tc.outgoing)
			args := []string{"handoff", "spawn", "--id", id, "--json"}
			if tc.fresh {
				args = append(args, "--fresh-session")
			}
			if len(tc.args) > 0 {
				args = append(args, "--")
				args = append(args, tc.args...)
			}
			if code := h.run(args...); code != ExitOK {
				t.Fatalf("spawn=%d stdout=%s stderr=%s", code, h.stdout.String(), h.stderr.String())
			}
			startArgs := strings.Fields(lastAgentStartCall(r.calls))
			resumeCount := 0
			for _, arg := range startArgs {
				if arg == "--resume" || strings.HasPrefix(arg, "--resume=") {
					resumeCount++
				}
			}
			if resumeCount != tc.resumeCount || (tc.wantSession != "" && !slices.Contains(startArgs, tc.wantSession)) {
				t.Fatalf("start args = %v (resume count %d, want %d)", startArgs, resumeCount, tc.resumeCount)
			}
		})
	}
}
