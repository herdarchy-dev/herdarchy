package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type handoffTestRunner struct {
	agents string
}

func (r *handoffTestRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
		return []byte(r.agents), nil
	}
	return nil, errors.New("unexpected command: " + name)
}

func TestHandoffPrepareStageCommitAbortCLI(t *testing.T) {
	rep := newReplay(t, clock, clock)
	if err := os.MkdirAll(rep.home(), 0o755); err != nil {
		t.Fatal(err)
	}
	notesPath := filepath.Join(rep.home(), "notes.md")
	if err := os.WriteFile(notesPath, []byte("Current priority: ship Phase 3."), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &handoffTestRunner{
		agents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"working"},
			{"name":"other-lead","agent":"codex","pane_id":"w1:p9","tab_id":"w1:t9","workspace_id":"w1","agent_status":"idle"},
			{"name":"","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"idle"}
		]}}`,
	}

	runCLI := func(paneID string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		env := Env{
			Stdout: &out,
			Stderr: &errOut,
			Getenv: func(k string) string {
				switch k {
				case "HOME":
					return rep.home()
				case "XDG_CONFIG_HOME":
					return rep.configHome
				case "XDG_STATE_HOME":
					return rep.stateHome
				case "HERDR_PANE_ID":
					return paneID
				}
				return ""
			},
			Runner: runner,
			Now:    func() time.Time { return time.Date(2026, 12, 19, 5, 0, 0, 0, time.UTC) },
		}
		return Run(context.Background(), args, env), out.String(), errOut.String()
	}

	// 1. Prepare handoff meta -> codex with notes file.
	code, out, errOut := runCLI("w1:p1", "handoff", "prepare", "--role", "meta", "--target-kind", "codex", "--notes-file", notesPath, "--json")
	if code != ExitOK {
		t.Fatalf("prepare exit=%d, stderr=%s", code, errOut)
	}
	var prepResp struct {
		Data struct {
			HandoffID  string `json:"handoff_id"`
			Role       string `json:"role"`
			FromPaneID string `json:"from_pane_id"`
			TargetKind string `json:"target_kind"`
			BundlePath string `json:"bundle_path"`
			State      string `json:"state"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &prepResp); err != nil {
		t.Fatalf("decode prepare: %v (%s)", err, out)
	}
	hid := prepResp.Data.HandoffID
	if hid == "" || prepResp.Data.FromPaneID != "w1:p1" || prepResp.Data.State != "preparing" {
		t.Fatalf("unexpected prepare data: %+v", prepResp.Data)
	}
	info, err := os.Stat(prepResp.Data.BundlePath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("bundle stat = (%v, %v), want mode 0600", info, err)
	}
	rawBundle, err := os.ReadFile(prepResp.Data.BundlePath)
	if err != nil || !strings.Contains(string(rawBundle), "ship Phase 3") {
		t.Fatalf("bundle missing notes: %s (err=%v)", string(rawBundle), err)
	}

	// 2. Duplicate concurrent prepare is refused.
	if code, _, _ := runCLI("w1:p1", "handoff", "prepare", "--role", "meta", "--target-kind", "agy"); code != ExitRefused {
		t.Fatalf("duplicate prepare exit=%d, want 2", code)
	}

	// 3. Stage rejects missing pane, wrong kind, and pane owned by another named role.
	if code, _, _ := runCLI("w1:p1", "handoff", "stage", "--id", hid, "--pane", "w9:p9"); code != ExitRefused {
		t.Fatalf("stage missing pane exit=%d, want 2", code)
	}
	if code, _, _ := runCLI("w1:p1", "handoff", "stage", "--id", hid, "--pane", "w1:p1"); code != ExitRefused {
		t.Fatalf("stage wrong kind/same pane exit=%d, want 2", code)
	}
	if code, _, _ := runCLI("w1:p1", "handoff", "stage", "--id", hid, "--pane", "w1:p9"); code != ExitRefused {
		t.Fatalf("stage other role's pane exit=%d, want 2", code)
	}

	// 4. Stage valid codex pane w1:p2, then commit!
	if code, _, errOut := runCLI("w1:p1", "handoff", "stage", "--id", hid, "--pane", "w1:p2"); code != ExitOK {
		t.Fatalf("stage w1:p2 exit=%d, stderr=%s", code, errOut)
	}
	if code, out, errOut := runCLI("w1:p1", "handoff", "commit", "--id", hid, "--json"); code != ExitOK || !strings.Contains(out, `"state":"committed"`) {
		t.Fatalf("commit exit=%d, out=%s, stderr=%s", code, out, errOut)
	}

	// 5. worker list confirms meta is now bound to w1:p2 (codex).
	code, out, errOut = runCLI("w1:p1", "worker", "list", "--json")
	if code != ExitOK || !strings.Contains(out, `"pane_id":"w1:p2"`) || !strings.Contains(out, `"agent_kind":"codex"`) {
		t.Fatalf("worker list after commit: code=%d out=%s err=%s", code, out, errOut)
	}

	// 6. Staging an already committed handoff is refused without needing herdr.
	if code, _, _ := runCLI("w1:p1", "handoff", "stage", "--id", hid, "--pane", "w1:p2"); code != ExitRefused {
		t.Fatalf("stage committed handoff exit=%d, want 2", code)
	}

	// 7. Oversized --notes-file (>128 KiB) is refused cleanly.
	bigNotes := filepath.Join(rep.home(), "big-notes.md")
	if err := os.WriteFile(bigNotes, bytes.Repeat([]byte("a"), maxHandoffNotesBytes+10), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := runCLI("w1:p1", "handoff", "prepare", "--role", "meta", "--target-kind", "agy", "--notes-file", bigNotes); code != ExitError {
		t.Fatalf("oversized notes exit=%d, want 1", code)
	}

	// 8. Commit re-checks pane liveness, kind, and ownership if pane changes after stage!
	runner.agents = `{"result":{"agents":[
		{"name":"meta","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working"},
		{"name":"","agent":"agy","pane_id":"w1:p3","tab_id":"w1:t3","workspace_id":"w1","agent_status":"idle"},
		{"name":"","agent":"","pane_id":"w1:p4","tab_id":"w1:t4","workspace_id":"w1","agent_status":"idle"}
	]}}`
	code, out, errOut = runCLI("w1:p2", "handoff", "prepare", "--role", "meta", "--target-kind", "agy", "--json")
	if code != ExitOK {
		t.Fatalf("second prepare exit=%d, stderr=%s", code, errOut)
	}
	if err := json.Unmarshal([]byte(out), &prepResp); err != nil {
		t.Fatal(err)
	}
	hid2 := prepResp.Data.HandoffID
	// Unknown agent kind (empty target.Agent) must be rejected on stage.
	if code, _, _ := runCLI("w1:p2", "handoff", "stage", "--id", hid2, "--pane", "w1:p4"); code != ExitRefused {
		t.Fatalf("stage empty-kind pane exit=%d, want 2", code)
	}
	if code, _, errOut := runCLI("w1:p2", "handoff", "stage", "--id", hid2, "--pane", "w1:p3"); code != ExitOK {
		t.Fatalf("stage w1:p3 exit=%d, stderr=%s", code, errOut)
	}
	// If w1:p3 disappears or changes kind/owner before commit, commit refuses!
	runner.agents = `{"result":{"agents":[
		{"name":"meta","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working"},
		{"name":"","agent":"claude","pane_id":"w1:p3","tab_id":"w1:t3","workspace_id":"w1","agent_status":"idle"}
	]}}`
	if code, _, _ := runCLI("w1:p2", "handoff", "commit", "--id", hid2); code != ExitRefused {
		t.Fatalf("commit after kind drift exit=%d, want 2", code)
	}
	runner.agents = `{"result":{"agents":[
		{"name":"meta","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working"},
		{"name":"other-lead","agent":"agy","pane_id":"w1:p3","tab_id":"w1:t3","workspace_id":"w1","agent_status":"idle"}
	]}}`
	if code, _, _ := runCLI("w1:p2", "handoff", "commit", "--id", hid2); code != ExitRefused {
		t.Fatalf("commit after owner hijack exit=%d, want 2", code)
	}
	runner.agents = `{"result":{"agents":[
		{"name":"meta","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working"}
	]}}`
	if code, _, _ := runCLI("w1:p2", "handoff", "commit", "--id", hid2); code != ExitRefused {
		t.Fatalf("commit after pane died exit=%d, want 2", code)
	}
	if code, _, errOut := runCLI("w1:p2", "handoff", "abort", "--id", hid2); code != ExitOK {
		t.Fatalf("abort exit=%d, stderr=%s", code, errOut)
	}

	// 9. handoff status --all --json returns both handoffs in {"handoffs":[...]}.
	code, out, errOut = runCLI("w1:p2", "handoff", "status", "--all", "--json")
	if code != ExitOK {
		t.Fatalf("status --all exit=%d, stderr=%s", code, errOut)
	}
	var statusResp struct {
		Data handoffStatusJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &statusResp); err != nil || len(statusResp.Data.Handoffs) != 2 {
		t.Fatalf("unexpected status --all: %s (err=%v)", out, err)
	}
}
