package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const (
	identityNextPane = "w-demo:p2"
	identitySession  = "synthetic-shared-session"
)

func identityEnv(f *nameRestoreFixture, pane, review string) Env {
	f.envValues["HERDR_PANE_ID"], f.envValues["HERDARCHY_REVIEW"] = pane, review
	return f.env
}

func addIdentityRole(f *nameRestoreFixture, role, pane, session string) {
	f.write(func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{Role: role, ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: pane, AgentKind: "codex"})
		if err != nil || session == "" {
			return err
		}
		return tx.SetTurn(role, store.RoleTurn{Session: session, Turn: store.TurnIdle})
	})
}

func TestCallerIdentityUsesPaneRoleWhenLiveNameIsBlank(t *testing.T) {
	f := newNameRestoreFixture(t, "codex")
	f.agents[0].Name = ""
	f.setAgents(f.agents)
	f.h.env = map[string]string{"HERDR_PANE_ID": restoreTestPane}
	if code := f.h.run("mail", "send", "--to", store.Meta, "--note", "synthetic note"); code != ExitOK {
		t.Fatalf("mail send exit=%d stderr=%s", code, f.h.stderr.String())
	}
	if got := f.h.rows(`SELECT sender, recipient FROM messages`); len(got) != 1 || got[0] != restoreTestRole+"|meta" {
		t.Fatalf("mail sender rows = %v", got)
	}
	f.h.env = nil
	env := identityEnv(f, restoreTestPane, "")
	if h, err := resolveHook(context.Background(), env, identitySession); err != nil || h.role != restoreTestRole {
		t.Fatalf("resolveHook = (%q, %v)", h.role, err)
	}
	recordGateEventForHostBestEffort(context.Background(), env, "codex", "gate_bash", true, "synthetic")
	if got := f.h.rows(`SELECT role FROM enforcer_events WHERE enforcer = 'gate_bash'`); len(got) != 1 || got[0] != restoreTestRole {
		t.Fatalf("gate role = %q", got)
	}
	env = identityEnv(f, restoreTestPane, "1")
	before := len(f.h.commands())
	if h, err := resolveHook(context.Background(), env, identitySession); err != errNoHook || h.role != "" {
		t.Fatalf("review resolveHook = (%q, %v), want errNoHook", h.role, err)
	}
	if got := f.h.commands()[before:]; len(got) != 0 {
		t.Fatalf("review hook ran commands: %v", got)
	}
	if len(f.renamed) != 0 {
		t.Fatalf("agent rename calls = %v, want none", f.renamed)
	}
}

func TestCallerIdentityUsesPaneWhenLiveNamesAreBlankAndSessionsAreAbsent(t *testing.T) {
	f := newNameRestoreFixture(t, "codex")
	addIdentityRole(f, "worker-codex-next", identityNextPane, "")
	f.setAgents([]herdr.Agent{
		{Name: "", Agent: "codex", PaneID: restoreTestPane},
		{Name: "", Agent: "codex", PaneID: identityNextPane},
	})
	for pane, want := range map[string]string{restoreTestPane: restoreTestRole, identityNextPane: "worker-codex-next"} {
		got, err := resolveCallerByPane(context.Background(), identityEnv(f, pane, ""), f.d)
		if err != nil || got.Role != want {
			t.Errorf("pane %q resolves to (%q, %v), want %q", pane, got.Role, err, want)
		}
	}
	if _, err := resolveStaleCallerBySession(context.Background(), f.d, "pane-stale", identitySession, nil); !errors.Is(err, errUnresolvedCaller) {
		t.Fatalf("stale pane fallback error = %v, want unresolved caller", err)
	}
	f.write(func(tx *store.Tx) error {
		if _, err := tx.CollectRole(restoreTestRole, false, true); err != nil {
			return err
		}
		_, err := tx.CollectRole("worker-codex-next", true, true)
		return err
	})
	for _, pane := range []string{restoreTestPane, identityNextPane} {
		if _, err := resolveCallerByPane(context.Background(), identityEnv(f, pane, ""), f.d); err != errUnresolvedCaller {
			t.Errorf("pane %q error = %v, want unresolved", pane, err)
		}
	}
}

func TestCallerIdentityRejectsCrossRoleSessionCollisions(t *testing.T) {
	for _, tc := range []struct {
		name, otherRecorded, otherLive, want, localMachine string
		otherUnpaneledMeta                                 bool
	}{
		{name: "live-live", otherLive: identitySession, want: "live pane"},
		{name: "live-live on enrolled host with local role marker", otherLive: identitySession, want: "live pane", localMachine: "machine-a"},
		{name: "live with unpaneled active Meta", want: "live pane", otherUnpaneledMeta: true},
		{name: "live-recorded", otherRecorded: identitySession, want: "recorded role_turns session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNameRestoreFixture(t, "codex")
			addIdentityRole(f, "role-b", identityNextPane, tc.otherRecorded)
			agents := []herdr.Agent{{Name: "", Agent: "codex", PaneID: restoreTestPane, AgentSession: &herdr.AgentSession{Value: identitySession}}}
			if tc.otherLive != "" {
				agents = append(agents, herdr.Agent{Name: "", Agent: "codex", PaneID: identityNextPane, AgentSession: &herdr.AgentSession{Value: tc.otherLive}})
			}
			if tc.otherUnpaneledMeta {
				agents = append(agents, herdr.Agent{Name: store.Meta, Agent: "claude", PaneID: "w-demo:p3", AgentSession: &herdr.AgentSession{Value: identitySession}})
			}
			f.setAgents(agents)
			d := f.d
			if tc.localMachine != "" {
				d.local.MachineID = tc.localMachine
			}
			_, err := resolveCallerByPane(context.Background(), identityEnv(f, restoreTestPane, ""), d)
			if !errors.Is(err, errCallerSessionCollision) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("resolveCallerByPane error = %v, want diagnostic collision from %s", err, tc.want)
			}
			if strings.Contains(err.Error(), identitySession) {
				t.Fatalf("collision diagnostic exposed the session value: %v", err)
			}
			if tc.otherUnpaneledMeta {
				if _, err := resolveCallerByPane(context.Background(), identityEnv(f, "w-demo:p3", ""), d); !errors.Is(err, errCallerSessionCollision) {
					t.Fatalf("Meta bootstrap error = %v, want collision with active role", err)
				}
				role := store.RoleRecord{Role: restoreTestRole, Machine: "local", State: store.RoleActive, PaneID: restoreTestPane}
				if err := rejectCallerSessionCollision(role, restoreTestPane, identitySession, []store.RoleRecord{role}, nil, agents, "machine-a"); !errors.Is(err, errCallerSessionCollision) {
					t.Fatalf("unseeded Meta collision error = %v, want collision", err)
				}
			}
		})
	}
}

func TestCallerIdentityAllowsNonCollidingSessions(t *testing.T) {
	for _, tc := range []struct {
		name, ownRecorded, otherRecorded, otherLive string
		callerLive                                  *herdr.AgentSession
	}{
		{name: "distinct live", callerLive: &herdr.AgentSession{Value: "session-a"}, otherLive: "session-b"},
		{name: "session absent", otherRecorded: identitySession},
		{name: "session empty", callerLive: &herdr.AgentSession{}, otherRecorded: identitySession},
		{name: "single role turn", ownRecorded: identitySession, callerLive: &herdr.AgentSession{Value: identitySession}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNameRestoreFixture(t, "codex")
			if tc.otherRecorded != "" || tc.otherLive != "" {
				addIdentityRole(f, "role-b", identityNextPane, tc.otherRecorded)
			}
			if tc.ownRecorded != "" {
				f.write(func(tx *store.Tx) error {
					return tx.SetTurn(restoreTestRole, store.RoleTurn{Session: tc.ownRecorded, Turn: store.TurnIdle})
				})
			}
			agents := []herdr.Agent{{Name: "", Agent: "codex", PaneID: restoreTestPane, AgentSession: tc.callerLive}}
			if tc.otherLive != "" {
				agents = append(agents, herdr.Agent{Name: "", Agent: "codex", PaneID: identityNextPane, AgentSession: &herdr.AgentSession{Value: tc.otherLive}})
			}
			f.setAgents(agents)
			if got, err := resolveCallerByPane(context.Background(), identityEnv(f, restoreTestPane, ""), f.d); err != nil || got.Role != restoreTestRole {
				t.Fatalf("resolveCallerByPane = (%q, %v), want caller role", got.Role, err)
			}
		})
	}
}

func TestCallerIdentityAllowsExactMetaBootstrapOnly(t *testing.T) {
	f := newNameRestoreFixture(t, "codex")
	env := identityEnv(f, "w-demo:p3", "")
	f.setAgents([]herdr.Agent{{Name: store.Meta, Agent: "claude", PaneID: "w-demo:p3"}})
	if got, err := resolveCallerByPane(context.Background(), env, f.d); err != nil || got.Role != store.Meta {
		t.Fatalf("bootstrap = (%q, %v), want meta", got.Role, err)
	}
	f.setAgents([]herdr.Agent{{Name: store.Meta, Agent: "claude", PaneID: "pane-other"}, {Name: " meta ", PaneID: "w-demo:p3"}})
	if _, err := resolveCallerByPane(context.Background(), env, f.d); err != errUnresolvedCaller {
		t.Errorf("unexpected meta bootstrap error = %v", err)
	}
}

func staleHookFixture(t *testing.T) (*nameRestoreFixture, Env, string) {
	f := newNameRestoreFixture(t, "codex")
	livePane := "w-demo:p2"
	f.write(func(tx *store.Tx) error {
		return tx.RebindRolePane(restoreTestRole, livePane, "w-demo:t2", "w-demo", "codex")
	})
	return f, identityEnv(f, "w-demo:p9", ""), livePane
}

func TestHookStalePaneFallsBackToUniqueLiveSession(t *testing.T) {
	f, env, livePane := staleHookFixture(t)
	f.setAgents([]herdr.Agent{{Name: restoreTestRole, Agent: "codex", PaneID: livePane, AgentSession: &herdr.AgentSession{Value: identitySession}}})
	f.envValues["CODEX_THREAD_ID"] = identitySession
	got, err := resolveHook(context.Background(), env, "")
	if err != nil || got.role != restoreTestRole || got.paneID != livePane {
		t.Fatalf("resolveHook = (%q, %q, %v), want role on live pane", got.role, got.paneID, err)
	}
	if rows := f.h.rows(`SELECT enforcer, role, decision FROM enforcer_events WHERE enforcer = 'stale_pane_id_fallback'`); len(rows) != 1 || rows[0] != "stale_pane_id_fallback|"+restoreTestRole+"|allow" {
		t.Fatalf("fallback events = %v", rows)
	}
}

func TestHookStalePaneRejectsDuplicateLiveSessionMatches(t *testing.T) {
	f, env, livePane := staleHookFixture(t)
	session := &herdr.AgentSession{Value: identitySession}
	f.setAgents([]herdr.Agent{
		{Name: restoreTestRole, Agent: "codex", PaneID: livePane, AgentSession: session},
		{Name: "worker-demo-extra", Agent: "codex", PaneID: "w-demo:p3", AgentSession: session},
	})
	_, err := resolveHook(context.Background(), env, identitySession)
	var fault *failure
	if !errors.As(err, &fault) || fault.code != "caller_session_collision" {
		t.Fatalf("resolveHook error = %v, want session collision", err)
	}
}

func TestHookStalePaneStillRejectsRecordedSessionCollision(t *testing.T) {
	f, env, livePane := staleHookFixture(t)
	f.write(func(tx *store.Tx) error {
		if _, err := tx.AdoptRole(store.RoleRecord{Role: "worker-demo-other", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "w-demo:p3", AgentKind: "codex"}); err != nil {
			return err
		}
		return tx.SetTurn("worker-demo-other", store.RoleTurn{Session: identitySession, Turn: store.TurnIdle})
	})
	f.setAgents([]herdr.Agent{{Name: restoreTestRole, Agent: "codex", PaneID: livePane, AgentSession: &herdr.AgentSession{Value: identitySession}}})
	_, err := resolveHook(context.Background(), env, identitySession)
	var fault *failure
	if !errors.As(err, &fault) || fault.code != "caller_session_collision" {
		t.Fatalf("resolveHook error = %v, want recorded session collision", err)
	}
}

func TestHookLivePaneDoesNotUseStaleFallback(t *testing.T) {
	f := newNameRestoreFixture(t, "codex")
	f.setAgents([]herdr.Agent{{Name: restoreTestRole, Agent: "codex", PaneID: restoreTestPane, AgentSession: &herdr.AgentSession{Value: identitySession}}})
	if got, err := resolveHook(context.Background(), identityEnv(f, restoreTestPane, ""), identitySession); err != nil || got.role != restoreTestRole {
		t.Fatalf("resolveHook = (%q, %v), want live role", got.role, err)
	}
	if rows := f.h.rows(`SELECT count(*) FROM enforcer_events WHERE enforcer = 'stale_pane_id_fallback'`); len(rows) != 1 || rows[0] != "0" {
		t.Fatalf("fallback event count = %v, want 0", rows)
	}
}

func TestHookStalePaneAllowsExactMetaBootstrap(t *testing.T) {
	f := newNameRestoreFixture(t, "codex")
	livePane := "w-demo:p4"
	f.setAgents([]herdr.Agent{{Name: store.Meta, Agent: "claude", PaneID: livePane, AgentSession: &herdr.AgentSession{Value: identitySession}}})
	f.envValues["ANTIGRAVITY_CONVERSATION_ID"] = identitySession
	got, err := resolveHook(context.Background(), identityEnv(f, "w-demo:p9", ""), "")
	if err != nil || got.role != store.Meta || got.paneID != livePane {
		t.Fatalf("resolveHook = (%q, %q, %v), want exact meta bootstrap", got.role, got.paneID, err)
	}
}
