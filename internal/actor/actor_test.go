package actor

import (
	"errors"
	"reflect"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestCapabilitiesExhaustive(t *testing.T) {
	want := []Capabilities{
		{MailSendNone, MailCloseNone, MailHookNoop, false, false, CleanupGlobal, GateStandard, PatrolExcluded},
		{MailSendNone, MailCloseNone, MailHookNoop, false, false, CleanupDenied, GateSubagentSafe, PatrolExcluded},
		{MailSendAll, MailCloseOwnAskAndAddressed, MailHookMeta, true, true, CleanupGlobal, GateMeta, PatrolResident},
		{MailSendChildParentMeta, MailCloseOwnAskAndAddressed, MailHookRole, true, true, CleanupOwnSubtree, GateLead, PatrolResident},
		{MailSendParentPeers, MailCloseOwnAskAndAddressed, MailHookRole, true, true, CleanupDenied, GateStandard, PatrolTracked},
		{MailSendHandoffOnly, MailCloseOwnAskAndAddressed, MailHookRole, true, true, CleanupProtected, GateStandard, PatrolExcluded},
		{MailSendNone, MailCloseNone, MailHookWarnUnregistered, false, false, CleanupExplicitAll, GateStandard, PatrolUnregistered},
	}
	kinds := AllKinds()
	if len(kinds) != 7 || int(kindCount) != 7 || reflect.TypeOf(Capabilities{}).NumField() != 8 {
		t.Fatalf("matrix dimensions = %d×%d, want 7×8", len(kinds), reflect.TypeOf(Capabilities{}).NumField())
	}
	for i, k := range kinds {
		if got := CapabilitiesOf(k); got != want[i] {
			t.Errorf("%s capabilities = %#v, want %#v", k, got, want[i])
		}
	}
	if got := CapabilitiesOf(Kind(255)); got != (Capabilities{}) {
		t.Errorf("unknown kind capabilities = %#v, want zero", got)
	}
}

func baseInput() ResolveInput {
	r := store.RoleRecord{Role: "worker-demo-a", Tier: store.TierWorker, Machine: "m1", PaneID: "w9:p1", State: store.RoleActive}
	a := herdr.Agent{Name: r.Role, PaneID: r.PaneID, AgentSession: &herdr.AgentSession{Value: "sess-parent"}}
	return ResolveInput{PaneID: r.PaneID, HookSessionID: "sess-parent", Agents: []herdr.Agent{a}, Roles: []store.RoleRecord{r}}
}

func TestResolve(t *testing.T) {
	tests := []struct {
		name                string
		edit                func(*ResolveInput)
		kind                Kind
		role, pane, session string
		stale               bool
		collision           bool
	}{
		{name: "review", edit: func(i *ResolveInput) { i.ReviewMode = true }, kind: KindSubagent, pane: "w9:p1", session: "sess-parent"},
		{name: "claude subagent", edit: func(i *ResolveInput) { i.HookAgentID = "sess-sub" }, kind: KindSubagent, pane: "w9:p1", session: "sess-parent"},
		{name: "antigravity subagent", edit: func(i *ResolveInput) { i.HookSessionID = "sess-sub" }, kind: KindSubagent, pane: "w9:p1", session: "sess-sub"},
		{name: "external", edit: func(i *ResolveInput) { i.PaneID = " " }, kind: KindExternalCLI, session: "sess-parent"},
		{name: "unique stale pane", edit: func(i *ResolveInput) { i.PaneID = "w9:stale" }, kind: KindWorker, role: "worker-demo-a", pane: "w9:p1", session: "sess-parent", stale: true},
		{name: "duplicate stale session", edit: func(i *ResolveInput) { i.PaneID = "w9:stale"; i.Agents = append(i.Agents, i.Agents[0]) }, collision: true},
		{name: "turn session collision", edit: func(i *ResolveInput) {
			i.Roles = append(i.Roles, store.RoleRecord{Role: "lead-demo-b", State: store.RoleActive})
			i.Turns = map[string]store.RoleTurn{"lead-demo-b": {Session: "sess-parent"}}
		}, collision: true},
		{name: "live session collision", edit: func(i *ResolveInput) {
			i.Roles = append(i.Roles, store.RoleRecord{Role: "lead-demo-b", State: store.RoleActive, PaneID: "w9:p2"})
			i.Agents = append(i.Agents, herdr.Agent{PaneID: "w9:p2", AgentSession: &herdr.AgentSession{Value: "sess-parent"}})
		}, collision: true},
		{name: "same pane id across machines", edit: func(i *ResolveInput) {
			i.LocalMachine = "m1"
			i.Roles[0].Machine = "local"
			i.Roles = append(i.Roles, store.RoleRecord{Role: "worker-demo-b", State: store.RoleActive, Machine: "m2", PaneID: "w9:p1"})
		}, kind: KindWorker, role: "worker-demo-a", pane: "w9:p1", session: "sess-parent"},
		{name: "meta bootstrap", edit: func(i *ResolveInput) {
			i.Roles = nil
			i.Agents = []herdr.Agent{{Name: store.Meta, PaneID: "w9:p1", AgentSession: &herdr.AgentSession{Value: "sess-parent"}}}
		}, kind: KindMeta, role: store.Meta, pane: "w9:p1", session: "sess-parent"},
		{name: "tracked beats consult", edit: func(i *ResolveInput) { i.Agents[0].Tokens = map[string]string{ConsultToken: "1"} }, kind: KindWorker, role: "worker-demo-a", pane: "w9:p1", session: "sess-parent"},
		{name: "pane token consult", edit: func(i *ResolveInput) {
			i.Roles = nil
			i.Agents = nil
			i.Panes = []herdr.Pane{{PaneID: "w9:p1", Tokens: map[string]string{ConsultToken: "1"}}}
		}, kind: KindConsult, role: ConsultRoleName("w9:p1"), pane: "w9:p1", session: "sess-parent"},
		{name: "named consult", edit: func(i *ResolveInput) {
			i.Roles = nil
			i.Agents = []herdr.Agent{{Name: ConsultRoleName("w9:p1"), PaneID: "w9:p1", Tokens: map[string]string{ConsultToken: "1"}}}
		}, kind: KindConsult, role: ConsultRoleName("w9:p1"), pane: "w9:p1", session: "sess-parent"},
		{name: "unnamed consult", edit: func(i *ResolveInput) {
			i.Roles = nil
			i.Agents = []herdr.Agent{{PaneID: "w9:p1", Tokens: map[string]string{ConsultToken: "1"}}}
		}, kind: KindConsult, role: ConsultRoleName("w9:p1"), pane: "w9:p1", session: "sess-parent"},
		{name: "consult name reserved", edit: func(i *ResolveInput) {
			i.Roles = []store.RoleRecord{{Role: ConsultRoleName("w9:p1"), State: store.RoleClosed}}
			i.Agents[0].Name = ""
			i.Agents[0].Tokens = map[string]string{ConsultToken: "1"}
		}, kind: KindUntracked, pane: "w9:p1", session: "sess-parent"},
		{name: "mismatched consult agent", edit: func(i *ResolveInput) {
			i.Roles = nil
			i.Agents[0].Name = "worker-demo-a"
			i.Agents[0].Tokens = map[string]string{ConsultToken: "1"}
		}, kind: KindUntracked, pane: "w9:p1", session: "sess-parent"},
		{name: "untracked", edit: func(i *ResolveInput) { i.Roles = nil; i.Agents = nil }, kind: KindUntracked, pane: "w9:p1", session: "sess-parent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			in := baseInput()
			tt.edit(&in)
			got, err := Resolve(in)
			if tt.collision {
				if !errors.Is(err, ErrSessionCollision) {
					t.Fatalf("Resolve error = %v, want session collision", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != tt.kind || got.Role != tt.role || got.PaneID != tt.pane || got.SessionID != tt.session || got.StalePane != tt.stale {
				t.Errorf("Resolve = %#v", got)
			}
			if tt.name == "meta bootstrap" && got.Record != nil {
				t.Errorf("bootstrap Record = %#v, want nil", got.Record)
			}
		})
	}
}
