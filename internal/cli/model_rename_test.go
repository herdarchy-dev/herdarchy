package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/store/storetest"
)

var testEngines = map[string]string{"model-alpha": "alpha", "model-beta": "beta"}

func TestPlannedModelRename(t *testing.T) {
	role := store.RoleRecord{Role: "worker-alpha-task", Tier: store.TierWorker, State: store.RoleActive}
	if got, ok := plannedModelRename(role, "model-beta", testEngines); !ok || got != "worker-beta-task" {
		t.Fatalf("engine change = %q, %v", got, ok)
	}
	for _, tc := range []struct {
		role  store.RoleRecord
		model string
	}{{role, "model-alpha"}, {role, "unknown"}, {store.RoleRecord{Role: "lead-alpha-task", Tier: store.TierLead, State: store.RoleActive}, "model-beta"}, {store.RoleRecord{Role: "meta", Tier: store.TierMeta, State: store.RoleActive}, "model-beta"}, {store.RoleRecord{Role: "worker-alpha-" + strings.Repeat("x", 24), Tier: store.TierWorker, State: store.RoleActive}, "model-beta"}} {
		if got, ok := plannedModelRename(tc.role, tc.model, testEngines); ok || got != "" {
			t.Errorf("plannedModelRename(%+v, %q) = %q, %v", tc.role, tc.model, got, ok)
		}
	}
}

func TestDetectSessionModel(t *testing.T) {
	write := func(name, text string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if got := detectSessionModel("codex", "", write("codex.jsonl", `{"type":"turn_context","payload":{"model":"model-alpha"}}`+"\n")); got != "model-alpha" {
		t.Fatalf("Codex model = %q", got)
	}
	if got := detectSessionModel("codex", "", write("codex-collab.jsonl", `{"type":"turn_context","payload":{"collaboration_mode":{"settings":{"model":"model-beta"}}}}`+"\n")); got != "model-beta" {
		t.Fatalf("Codex collaboration model = %q", got)
	}
	if got := detectSessionModel("codex", "model-beta", ""); got != "model-beta" {
		t.Fatalf("Codex hook model = %q", got)
	}
	claude := write("claude.jsonl", `{"message":{"model":"model-alpha"}}`+"\n"+`{"model":"model-beta"}`+"\n")
	if got := detectSessionModel("claude", "", claude); got != "model-beta" {
		t.Fatalf("Claude transcript model = %q", got)
	}
	if got := detectSessionModel("claude", "model-alpha", claude); got != "model-alpha" {
		t.Fatalf("Claude hook model = %q", got)
	}
	agy := write("agy.jsonl", `{"type":"PLANNER_RESPONSE","model":"model-alpha"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","model":"model-alpha","tool_calls":[{"name":"exit_plan_mode"}]}`+"\n"+
		`{"type":"SYSTEM_MESSAGE","content":"Plan mode is off: this turn runs on the execution model"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","model":"model-beta"}`+"\n")
	if got := detectSessionModel("agy", "", agy); got != "model-alpha" {
		t.Fatalf("Antigravity execution model thrashed primary: %q", got)
	}
	agy = write("agy-switch.jsonl", `{"type":"PLANNER_RESPONSE","model":"gemini-api://model-alpha"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","model":"model-alpha","tool_calls":[{"name":"exit_plan_mode"}]}`+"\n"+
		`{"type":"PLANNER_RESPONSE","model":"model-beta"}`+"\n"+
		`{"type":"USER_INPUT"}`+"\n"+
		`{"type":"PLANNER_RESPONSE","model":"gemini-api://model-beta"}`+"\n")
	if got := detectSessionModel("agy", "", agy); got != "model-beta" {
		t.Fatalf("Antigravity explicit model switch = %q", got)
	}
}

func TestFindSessionTranscriptUsesProvidedEnvironment(t *testing.T) {
	home := t.TempDir()
	codexHome := filepath.Join(t.TempDir(), "codex")
	paths := map[string]string{
		"codex":  filepath.Join(codexHome, "sessions", "nested", "rollout-x-session-model-test-a.jsonl"),
		"claude": filepath.Join(home, ".claude", "projects", "project", "session-model-test-b.jsonl"),
		"agy":    filepath.Join(home, ".gemini", "antigravity-cli", "brain", "session-model-test-c", ".system_generated", "logs", "transcript.jsonl"),
	}
	for _, path := range paths {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	getenv := func(key string) string {
		if key == "HOME" {
			return home
		}
		if key == "CODEX_HOME" {
			return codexHome
		}
		return ""
	}
	for host, session := range map[string]string{"codex": "session-model-test-a", "claude": "session-model-test-b", "agy": "session-model-test-c"} {
		if got := findSessionTranscript(getenv, host, session); got != paths[host] {
			t.Errorf("%s transcript = %q, want %q", host, got, paths[host])
		}
	}
}

func TestModelRenameHookAndSweepRoundTrip(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig + "\n[naming.engines]\n\"model-alpha\" = \"alpha\"\n\"model-beta\" = \"beta\"\n")
	h.init("solo")
	const oldName, pane, session = "worker-alpha-demo", "pane-model-test", "session-model-test"
	storetest.Exec(t, h.storeRoot(),
		`INSERT INTO roles(role,tier,machine,state,created_at,updated_at) VALUES('meta','meta','local','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`,
		`INSERT INTO roles(role,parent_role,tier,machine,pane_id,state,created_at,updated_at) VALUES('worker-alpha-demo','meta','worker','local','`+pane+`','active','2030-01-01T09:00:00Z','2030-01-01T09:00:00Z')`)
	liveName := oldName
	var renames []string
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(fmt.Sprintf(`{"result":{"agents":[{"name":%q,"agent":"codex","pane_id":%q,"agent_status":"idle","agent_session":{"value":%q}}]}}`, liveName, pane, session)), nil
		case "agent rename":
			liveName = args[3]
			renames = append(renames, liveName)
		}
		return nil, nil
	}
	hookInput := fmt.Sprintf(`{"session_id":%q,"prompt_id":"prompt-a","last_assistant_message":"finished","model":"model-beta"}`, session)
	hook := h.hook(pane, "stop", hookInput, "--host", "codex")
	if hook.code != ExitOK || liveName != "worker-beta-demo" {
		t.Fatalf("stop rename = %+v, live name %q", hook, liveName)
	}
	transcript := filepath.Join(h.home(), ".codex", "sessions", "nested", "rollout-x-session-model-test.jsonl")
	if err := os.MkdirAll(filepath.Dir(transcript), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(transcript, []byte(`{"type":"turn_context","payload":{"model":"model-alpha"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := h.sweep(); code != ExitOK || liveName != oldName {
		t.Fatalf("sweep round-trip exit=%d live name=%q stderr=%q", code, liveName, h.stderr.String())
	}
	requestInput := fmt.Sprintf(`{"session_id":%q,"status":"completed","model":"model-beta"}`, session)
	request := h.hook(pane, "model-request", requestInput, "--host", "codex")
	if request.code != ExitOK || liveName != "worker-beta-demo" {
		t.Fatalf("model-request rename = %+v, live name %q", request, liveName)
	}
	if got := strings.Join(renames, ","); got != "worker-beta-demo,worker-alpha-demo,worker-beta-demo" {
		t.Fatalf("herdr renames = %s", got)
	}
	if got := storetest.Rows(t, h.storeRoot(), `SELECT role FROM roles WHERE tier='worker' AND state='active'`); len(got) != 1 || got[0] != "worker-beta-demo" {
		t.Fatalf("active roles = %v", got)
	}
	if got := storetest.Rows(t, h.storeRoot(), `SELECT old_role,new_role,state FROM role_renames WHERE state='applied'`); len(got) != 1 || got[0] != "worker-alpha-demo|worker-beta-demo|applied" {
		t.Fatalf("role aliases = %v", got)
	}
	if got := storetest.Rows(t, h.storeRoot(), `SELECT count(*) FROM enforcer_events WHERE enforcer='model_rename'`); len(got) != 1 || got[0] != "3" {
		t.Fatalf("model rename events = %v", got)
	}
}
