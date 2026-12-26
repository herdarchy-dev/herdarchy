package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command/commandtest"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

func TestMailTaskLinkageAndTaskCommand(t *testing.T) {
	t.Parallel()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2030, 1, 1, 9, 0, 0, 0, time.UTC)

	var mu sync.Mutex
	var taskCalls [][]string
	failTaskCmd := false

	agentsJSON := `{"result":{"agents":[
		{"name":"meta","agent":"claude","pane_id":"p-meta","agent_status":"idle"},
		{"name":"lead","agent":"claude","pane_id":"p-lead","agent_status":"idle"},
		{"name":"w1","agent":"claude","pane_id":"p-w1","agent_status":"idle"}
	]}}`
	runner := &commandtest.Fake{Handle: func(name string, args []string) ([]byte, error) {
		mu.Lock()
		defer mu.Unlock()
		if name == "task-sync" {
			taskCalls = append(taskCalls, append([]string{name}, args...))
			if failTaskCmd {
				return nil, errors.New("task-sync failed")
			}
			return nil, nil
		}
		return []byte(agentsJSON), nil
	}}

	run := func(pane, stdin string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		env := Env{
			Stdin:  strings.NewReader(stdin),
			Stdout: &out,
			Stderr: &errOut,
			Runner: runner,
			Now:    func() time.Time { return now },
			Getenv: func(k string) string {
				switch k {
				case "HOME":
					return home
				case "HERDR_PANE_ID":
					return pane
				default:
					return ""
				}
			},
		}
		return Run(context.Background(), args, env), out.String(), errOut.String()
	}

	cfgDir := filepath.Join(home, ".config", "herdarchy")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := "[mail]\ntask_command = \"task-sync\"\n\n[deployment]\nlocal_target = \"mac\"\n[targets.mac]\nmachine_id = \"local\"\n"
	if err := os.WriteFile(filepath.Join(cfgDir, "private.toml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run("p-lead", "", "store", "init", "--target", "mac"); code != ExitOK {
		t.Fatalf("store init: %d %s", code, errOut)
	}
	if err := store.Write(context.Background(), filepath.Join(home, ".local", "state", "herdarchy"), store.Seed{Target: "mac", MachineID: "local"}, now, func(tx *store.Tx) error {
		for _, role := range []store.RoleRecord{
			{Role: "lead", ParentRole: store.Meta, Tier: store.TierLead, Machine: "local", PaneID: "p-lead", AgentKind: "claude"},
			{Role: "w1", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "p-w1", AgentKind: "claude"},
		} {
			if _, err := tx.AdoptRole(role); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Invalid --task is refused with ExitRefused (mail_invalid_task).
	code, out, _ := run("p-lead", "", "mail", "send", "--to", "w1", "--ask", "--due", "+30m", "--task", "bad id", "--json", "Work")
	if code != ExitRefused || !strings.Contains(out, `"mail_invalid_task"`) {
		t.Fatalf("bad task = (%d, %q)", code, out)
	}

	// Send ask with --task t-42 -> emits working notification and includes task_id in JSON.
	code, out, errOut := run("p-lead", "", "mail", "send", "--to", "w1", "--ask", "--due", "+30m", "--task", "t-42", "--json", "Build feature\nsecond line")
	if code != ExitOK {
		t.Fatalf("mail send: %d %s %s", code, out, errOut)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	data := doc["data"].(map[string]any)
	askID := data["id"].(string)
	if data["task_id"] != "t-42" {
		t.Fatalf("task_id = %v, want t-42", data["task_id"])
	}
	if len(taskCalls) != 1 || !slices.Equal(taskCalls[0], []string{
		"task-sync", "working", "--task", "t-42", "--message", askID, "--from", "lead", "--to", "w1", "--", "Build feature",
	}) {
		t.Fatalf("taskCalls after send = %v", taskCalls)
	}

	// Worker receives ask via Stop (header shows ", task t-42") and replies BLOCKED -> notifies blocked.
	run("p-w1", `{"session_id":"s1"}`, "mail", "hook", "start")
	run("p-w1", `{"session_id":"s1","prompt_id":"p1"}`, "mail", "hook", "prompt")
	_, showOut, _ := run("p-w1", `{"session_id":"s1","prompt_id":"p1","last_assistant_message":"check"}`, "mail", "hook", "stop")
	if !strings.Contains(showOut, ", task t-42") {
		t.Fatalf("stop delivery missing task header: %q", showOut)
	}
	code, _, errOut = run("p-w1", `{"session_id":"s1","prompt_id":"p1","last_assistant_message":"BLOCKED need API key"}`, "mail", "hook", "stop")
	if code != ExitOK {
		t.Fatalf("w1 blocked stop: %d %s", code, errOut)
	}
	if len(taskCalls) != 2 || taskCalls[1][1] != "blocked" || taskCalls[1][3] != "t-42" || taskCalls[1][11] != "BLOCKED need API key" {
		t.Fatalf("taskCalls after blocked = %v", taskCalls)
	}
	blockedID := taskCalls[1][5]

	// Lead forwards BLOCKED ask to meta, meta replies -> relays down and notifies working (NOT done!).
	code, out, errOut = run("p-lead", "", "mail", "forward", blockedID, "--to", "meta", "--json")
	if code != ExitOK {
		t.Fatalf("forward: %d %s %s", code, out, errOut)
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatal(err)
	}
	fwdID := doc["data"].(map[string]any)["id"].(string)
	code, _, errOut = run("p-meta", "", "mail", "reply", fwdID, "Use key X.")
	if code != ExitOK {
		t.Fatalf("reply: %d %s", code, errOut)
	}
	if len(taskCalls) != 3 || taskCalls[2][1] != "working" || taskCalls[2][3] != "t-42" {
		t.Fatalf("taskCalls after answering BLOCKED forward = %v", taskCalls)
	}

	// Worker receives ask again and finishes with DONE -> notifies done (even when task-sync fails, hook still succeeds!).
	failTaskCmd = true
	run("p-w1", `{"session_id":"s1","prompt_id":"p2"}`, "mail", "hook", "prompt")
	run("p-w1", `{"session_id":"s1","prompt_id":"p2","last_assistant_message":"check"}`, "mail", "hook", "stop")
	code, _, errOut = run("p-w1", `{"session_id":"s1","prompt_id":"p2","last_assistant_message":"DONE Shipped parser.\nAll green."}`, "mail", "hook", "stop")
	if code != ExitOK {
		t.Fatalf("w1 done stop failed despite best-effort task_command: %d %s", code, errOut)
	}
	if len(taskCalls) != 4 || taskCalls[3][1] != "done" || taskCalls[3][3] != "t-42" || taskCalls[3][11] != "DONE Shipped parser." {
		t.Fatalf("taskCalls after DONE = %v", taskCalls)
	}
}
