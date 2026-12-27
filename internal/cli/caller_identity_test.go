package cli

import (
	"context"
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

func TestCallerIdentityUsesPaneInsteadOfSharedSession(t *testing.T) {
	f := newNameRestoreFixture(t, "codex")
	f.write(func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-codex-next", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: identityNextPane, AgentKind: "codex"})
		return err
	})
	session := &herdr.AgentSession{Value: identitySession}
	f.setAgents([]herdr.Agent{
		{Name: "", Agent: "codex", PaneID: restoreTestPane, AgentSession: session},
		{Name: "", Agent: "codex", PaneID: identityNextPane, AgentSession: session},
	})
	for pane, want := range map[string]string{restoreTestPane: restoreTestRole, identityNextPane: "worker-codex-next"} {
		got, err := resolveCallerByPane(context.Background(), identityEnv(f, pane, ""), f.d)
		if err != nil || got.Role != want {
			t.Errorf("pane %q resolves to (%q, %v), want %q", pane, got.Role, err, want)
		}
	}
	if _, err := resolveHook(context.Background(), identityEnv(f, "pane-stale", ""), identitySession); err != errNoHook {
		t.Fatalf("stale pane resolveHook error = %v, want errNoHook", err)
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
