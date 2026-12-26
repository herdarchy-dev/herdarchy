package cli

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

const (
	restoreTestRole = "worker-codex-restore"
	restoreTestPane = "w-demo:p1"
)

type nameRestoreFixture struct {
	h         *harness
	env       Env
	d         deployment
	client    herdr.Client
	agents    []herdr.Agent
	renameErr error
	renamed   []string
}

func newNameRestoreFixture(t *testing.T, roleKind string) *nameRestoreFixture {
	t.Helper()
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{
			Role: restoreTestRole, ParentRole: store.Meta, Tier: store.TierWorker,
			Machine: "local", PaneID: restoreTestPane, AgentKind: roleKind,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	f := &nameRestoreFixture{h: h, agents: []herdr.Agent{{
		Name: " \t", Agent: " CoDeX ", PaneID: restoreTestPane, CWD: "/synthetic/restore",
	}}}
	values := map[string]string{
		"XDG_CONFIG_HOME": h.configHome,
		"XDG_STATE_HOME":  h.stateHome,
		"HOME":            "/nonexistent",
		"HERDR_PANE_ID":   restoreTestPane,
	}
	f.env = Env{
		Getenv: func(key string) string { return values[key] },
		Runner: harnessRunner{delegate: h.runner},
		Now:    h.now,
		Stdout: &h.stdout,
		Stderr: &h.stderr,
	}
	var loadFailure *failure
	f.d, loadFailure = loadDeployment(f.env)
	if loadFailure != nil {
		t.Fatalf("load deployment: %v", loadFailure)
	}
	f.client = herdr.Client{Runner: f.env.Runner}
	f.setAgents(f.agents)
	return f
}

func (f *nameRestoreFixture) setAgents(agents []herdr.Agent) {
	f.agents = agents
	raw, err := json.Marshal(map[string]any{"result": map[string]any{"agents": agents}})
	if err != nil {
		f.h.t.Fatal(err)
	}
	f.h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) == 2 && args[0] == "agent" && args[1] == "list" {
			return raw, nil
		}
		if name == "herdr" && len(args) == 4 && args[0] == "agent" && args[1] == "rename" {
			f.renamed = append(f.renamed, strings.Join(args, " "))
			return nil, f.renameErr
		}
		return nil, nil
	}
}

func (f *nameRestoreFixture) unnamedRuntime(consult bool) *[]string {
	f.agents = []herdr.Agent{{Agent: "codex", PaneID: restoreTestPane, Status: "idle"}}
	f.renamed = nil
	prompts := []string{}
	f.h.runner.Handle = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "herdr" && strings.Join(args, " ") == "agent list":
			return json.Marshal(map[string]any{"result": map[string]any{"agents": f.agents}})
		case name == "herdr" && strings.Join(args, " ") == "pane list":
			panes := []herdr.Pane{}
			if consult {
				panes = append(panes, herdr.Pane{PaneID: restoreTestPane, Tokens: map[string]string{consultToken: "1"}})
			}
			return json.Marshal(map[string]any{"result": map[string]any{"panes": panes}})
		case name == "herdr" && len(args) == 4 && args[0] == "agent" && args[1] == "rename":
			f.renamed = append(f.renamed, strings.Join(args, " "))
			if f.renameErr == nil {
				for i := range f.agents {
					if f.agents[i].PaneID == args[2] {
						f.agents[i].Name = args[3]
					}
				}
			}
			return nil, f.renameErr
		case name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "read":
			return []byte(testCodexIdlePane), nil
		case name == "herdr" && len(args) == 4 && args[0] == "agent" && args[1] == "prompt":
			prompts = append(prompts, args[2])
		}
		return nil, nil
	}
	return &prompts
}

func (f *nameRestoreFixture) sendWakeAsk() {
	f.write(func(tx *store.Tx) error {
		due := f.h.now().Add(time.Hour)
		_, err := tx.Send(store.Message{From: store.Meta, To: restoreTestRole, Kind: store.KindAsk, Body: "Review the fixture", Wakes: true, Due: &due}, "test")
		return err
	})
}

func (f *nameRestoreFixture) runRestorePath(path string) int {
	if path == "sweep" {
		return f.h.run("mail", "sweep", "--json")
	}
	nudgeWaiting(context.Background(), f.env, f.d.root, f.d.seed(), f.agents, map[string]bool{restoreTestRole: true})
	return ExitOK
}

func TestDroppedNameRestoresAndNudgesOnTickZero(t *testing.T) {
	for _, path := range []string{"nudge", "sweep"} {
		t.Run(path, func(t *testing.T) {
			f := newNameRestoreFixture(t, "codex")
			prompts := f.unnamedRuntime(false)
			f.sendWakeAsk()
			if code := f.runRestorePath(path); code != ExitOK {
				t.Fatalf("%s exit=%d stderr=%s", path, code, f.h.stderr.String())
			}
			if len(f.renamed) != 1 || f.agents[0].Name != restoreTestRole || len(*prompts) != 1 || (*prompts)[0] != restoreTestPane {
				t.Fatalf("restored=%+v renames=%v prompts=%v", f.agents, f.renamed, *prompts)
			}
		})
	}
}

func TestDroppedNameNudgeAndSweepRespectConsultAndRenameFailure(t *testing.T) {
	for _, path := range []string{"nudge", "sweep"} {
		for _, tc := range []struct {
			name       string
			consult    bool
			renameFail bool
		}{{name: "consult", consult: true}, {name: "rename error", renameFail: true}} {
			t.Run(path+"/"+tc.name, func(t *testing.T) {
				f := newNameRestoreFixture(t, "codex")
				prompts := f.unnamedRuntime(tc.consult)
				if tc.renameFail {
					f.renameErr = errors.New("rename failed")
				}
				f.sendWakeAsk()
				if code := f.runRestorePath(path); code != ExitOK {
					t.Fatalf("%s exit=%d stderr=%s", path, code, f.h.stderr.String())
				}
				if f.agents[0].Name != "" || len(*prompts) != 0 || (tc.consult && len(f.renamed) != 0) || (tc.renameFail && len(f.renamed) == 0) {
					t.Fatalf("agent=%+v renames=%v prompts=%v", f.agents, f.renamed, *prompts)
				}
			})
		}
	}
}

func (f *nameRestoreFixture) write(fn func(*store.Tx) error) {
	f.h.t.Helper()
	if err := store.Write(context.Background(), f.d.root, f.d.seed(), f.h.now(), fn); err != nil {
		f.h.t.Fatal(err)
	}
}

func (f *nameRestoreFixture) assertNoRename(t *testing.T) {
	t.Helper()
	if len(f.renamed) != 0 {
		t.Fatalf("agent rename calls = %v, want none", f.renamed)
	}
	if f.agents[0].Name != " \t" {
		t.Fatalf("failed restore changed name to %q", f.agents[0].Name)
	}
}

func TestDroppedNameRestoresInCallerHookAndGate(t *testing.T) {
	t.Run("callerName", func(t *testing.T) {
		f := newNameRestoreFixture(t, "codex")
		name, missing, agents, err := callerName(context.Background(), f.env)
		if err != nil || missing != "" || name != restoreTestRole || agents[0].Name != restoreTestRole {
			t.Fatalf("callerName = (%q, %q, %+v, %v)", name, missing, agents, err)
		}
		if len(f.renamed) != 1 || f.renamed[0] != "agent rename "+restoreTestPane+" "+restoreTestRole {
			t.Fatalf("renames = %v", f.renamed)
		}
	})
	t.Run("mailhook", func(t *testing.T) {
		f := newNameRestoreFixture(t, "codex")
		h, err := resolveHook(context.Background(), f.env, "session-demo", "/synthetic/restore", "codex")
		if err != nil || h.role != restoreTestRole || len(f.renamed) != 1 {
			t.Fatalf("resolveHook = (%q, %v), renames=%v", h.role, err, f.renamed)
		}
	})
	t.Run("gate", func(t *testing.T) {
		f := newNameRestoreFixture(t, "codex")
		role := resolveGateEventRole(context.Background(), f.env, "codex", "/synthetic/restore")
		if role != restoreTestRole || len(f.renamed) != 1 {
			t.Fatalf("resolveGateEventRole = %q, renames=%v", role, f.renamed)
		}
	})
}

func TestPatrolRestoresDroppedNameAndDryModesStayReadOnly(t *testing.T) {
	t.Run("normal", func(t *testing.T) {
		f := newNameRestoreFixture(t, "codex")
		if code := f.h.run("patrol", "--local-only", "--notify-meta=false", "--json"); code != ExitOK {
			t.Fatalf("patrol exit=%d stderr=%s", code, f.h.stderr.String())
		}
		if len(f.renamed) != 1 || strings.Contains(f.h.stdout.String(), "name_dropped") {
			t.Fatalf("patrol renames=%v output=%s", f.renamed, f.h.stdout.String())
		}
	})
	for _, flag := range []string{"--dry-run", "--check-clean"} {
		t.Run(flag, func(t *testing.T) {
			f := newNameRestoreFixture(t, "codex")
			if code := f.h.run("patrol", "--local-only", flag, "--json"); (flag == "--check-clean" && code != ExitError) || (flag == "--dry-run" && code != ExitOK) {
				t.Fatalf("patrol %s exit=%d stderr=%s", flag, code, f.h.stderr.String())
			}
			if !strings.Contains(f.h.stdout.String(), "name_dropped") {
				t.Fatalf("patrol %s omitted name_dropped: %s", flag, f.h.stdout.String())
			}
			f.assertNoRename(t)
		})
	}
}

func TestDroppedNameRestoreRejectsUnsafeState(t *testing.T) {
	cases := []struct {
		name string
		kind string
		prep func(*nameRestoreFixture) error
	}{
		{name: "open preparing handoff on role", kind: "codex", prep: func(f *nameRestoreFixture) error {
			_, err := f.h.storeWriteHandoff(restoreTestRole, "other-pane", "")
			return err
		}},
		{name: "open staged handoff on role", kind: "codex", prep: func(f *nameRestoreFixture) error {
			_, err := f.h.storeWriteHandoff(restoreTestRole, "other-pane", "staged-pane")
			return err
		}},
		{name: "open handoff from pane", kind: "codex", prep: func(f *nameRestoreFixture) error {
			_, err := f.h.storeWriteHandoff("worker-codex-other", restoreTestPane, "")
			return err
		}},
		{name: "open handoff to pane", kind: "codex", prep: func(f *nameRestoreFixture) error {
			_, err := f.h.storeWriteHandoff("worker-codex-other", "other-pane", "staged-pane")
			if err == nil {
				storetest.Exec(f.h.t, f.d.root, "UPDATE handoffs SET to_pane_id='"+restoreTestPane+"' WHERE handoff_id='handoff-restore'")
			}
			return err
		}},
		{name: "live name collision", kind: "codex", prep: func(f *nameRestoreFixture) error {
			f.setAgents(append(f.agents, herdr.Agent{Name: restoreTestRole, Agent: "claude", PaneID: "w-other:p1"}))
			return nil
		}},
		{name: "agent kind mismatch", kind: "claude"},
		{name: "empty agent kind", kind: ""},
		{name: "empty live process kind", kind: "codex", prep: func(f *nameRestoreFixture) error {
			f.agents[0].Agent = " \t"
			f.setAgents(f.agents)
			return nil
		}},
		{name: "collected role", kind: "codex", prep: func(f *nameRestoreFixture) error {
			f.write(func(tx *store.Tx) error { _, err := tx.CollectRole(restoreTestRole, false, true); return err })
			return storetest.TryExec(f.d.root, "UPDATE roles SET pane_id='"+restoreTestPane+"' WHERE role='"+restoreTestRole+"'")
		}},
		{name: "closed role", kind: "codex", prep: func(f *nameRestoreFixture) error {
			f.write(func(tx *store.Tx) error { _, err := tx.CollectRole(restoreTestRole, true, true); return err })
			return storetest.TryExec(f.d.root, "UPDATE roles SET pane_id='"+restoreTestPane+"' WHERE role='"+restoreTestRole+"'")
		}},
		{name: "remote role", kind: "codex", prep: func(f *nameRestoreFixture) error {
			return storetest.TryExec(f.d.root, "UPDATE roles SET machine='remote' WHERE role='"+restoreTestRole+"'")
		}},
		{name: "duplicate active pane records", kind: "codex", prep: func(f *nameRestoreFixture) error {
			f.write(func(tx *store.Tx) error {
				_, err := tx.RegisterRole(store.RoleRecord{Role: "worker-codex-duplicate", ParentRole: store.Meta,
					Tier: store.TierWorker, Machine: "local", PaneID: "w-other:p1", AgentKind: "codex"})
				return err
			})
			return storetest.TryExec(f.d.root, "UPDATE roles SET pane_id='"+restoreTestPane+"' WHERE role='worker-codex-duplicate'")
		}},
		{name: "rename error", kind: "codex", prep: func(f *nameRestoreFixture) error { f.renameErr = errors.New("rename failed"); return nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newNameRestoreFixture(t, tc.kind)
			if tc.prep != nil {
				if err := tc.prep(f); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "open preparing handoff on role" {
				_, err := resolveHook(context.Background(), f.env, "session-demo", "/synthetic/restore", "codex")
				if !errors.Is(err, errNoHook) {
					t.Fatalf("resolveHook error = %v, want errNoHook", err)
				}
				f.assertNoRename(t)
				return
			}
			if tc.name == "agent kind mismatch" {
				if role := resolveGateEventRole(context.Background(), f.env, "codex", "/synthetic/restore"); role != "local" {
					t.Fatalf("resolveGateEventRole = %q, want local", role)
				}
				f.assertNoRename(t)
				return
			}
			if tc.name == "rename error" {
				name, missing, agents, err := callerName(context.Background(), f.env)
				if err != nil || name != "" || missing == "" || agents[0].Name != " \t" || len(f.renamed) != 1 {
					t.Fatalf("callerName after rename error = (%q, %q, %+v, %v), renames=%v", name, missing, agents, err, f.renamed)
				}
				return
			}
			if restoreDroppedAgentName(context.Background(), f.client, f.d, &f.agents[0], f.agents) {
				t.Fatal("unsafe name was restored")
			}
			f.assertNoRename(t)
		})
	}
}

func (h *harness) storeWriteHandoff(role, fromPane, toPane string) (string, error) {
	h.t.Helper()
	id := "handoff-restore"
	return id, store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		if _, err := tx.PrepareHandoff(id, role, fromPane, "codex", ""); err != nil {
			return err
		}
		if toPane != "" {
			_, err := tx.StageHandoff(id, toPane)
			return err
		}
		return nil
	})
}
