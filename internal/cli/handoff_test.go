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
	"testing"
	"time"
)

type handoffTestRunner struct {
	agents          string
	failRename      string // the exact `herdr agent rename` args that fail
	renames         []string
	tabLabels       map[string]string
	tabRenames      []string
	panes           []handoffTestPane
	tabCloses       []string
	paneCloses      []string
	preserveOnClose bool
}

type handoffTestPane struct {
	PaneID       string                   `json:"pane_id"`
	TabID        string                   `json:"tab_id"`
	WorkspaceID  string                   `json:"workspace_id"`
	Status       string                   `json:"agent_status"`
	AgentSession *handoffTestAgentSession `json:"agent_session,omitempty"`
}

type handoffTestAgentSession struct {
	Value string `json:"value"`
}

func (r *handoffTestRunner) paneState() []handoffTestPane {
	if r.panes == nil {
		return []handoffTestPane{
			{PaneID: "w1:p1", TabID: "w1:t1", WorkspaceID: "w1", Status: "done"},
			{PaneID: "w1:p2", TabID: "w1:t2", WorkspaceID: "w1", Status: "working", AgentSession: &handoffTestAgentSession{Value: "session-incoming"}},
		}
	}
	return r.panes
}

func (r *handoffTestRunner) removePanes(remove func(handoffTestPane) bool) {
	panes := r.paneState()
	r.panes = make([]handoffTestPane, 0, len(panes))
	for _, pane := range panes {
		if !remove(pane) {
			r.panes = append(r.panes, pane)
		}
	}
}

func (r *handoffTestRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
		return []byte(r.agents), nil
	}
	if name == "herdr" && len(args) >= 2 && args[0] == "pane" && args[1] == "list" {
		return json.Marshal(map[string]any{"result": map[string]any{"panes": r.paneState()}})
	}
	if name == "herdr" && len(args) == 3 && args[0] == "tab" && args[1] == "get" {
		return json.Marshal(map[string]any{"result": map[string]any{"tab": map[string]any{
			"tab_id": args[2], "label": r.tabLabels[args[2]],
		}}})
	}
	if name == "herdr" && len(args) == 4 && args[0] == "tab" && args[1] == "rename" {
		if r.tabLabels == nil {
			r.tabLabels = map[string]string{}
		}
		r.tabLabels[args[2]] = args[3]
		r.tabRenames = append(r.tabRenames, strings.Join(args[2:], " "))
		return []byte(`{"result":{"ok":true}}`), nil
	}
	if name == "herdr" && len(args) == 3 && args[0] == "tab" && args[1] == "close" {
		r.tabCloses = append(r.tabCloses, args[2])
		if !r.preserveOnClose {
			r.removePanes(func(p handoffTestPane) bool { return p.TabID == args[2] })
		}
		return []byte(`{"result":{"ok":true}}`), nil
	}
	if name == "herdr" && len(args) == 3 && args[0] == "pane" && args[1] == "close" {
		r.paneCloses = append(r.paneCloses, args[2])
		if !r.preserveOnClose {
			r.removePanes(func(p handoffTestPane) bool { return p.PaneID == args[2] })
		}
		return []byte(`{"result":{"ok":true}}`), nil
	}
	if name == "herdr" && len(args) == 4 && args[0] == "agent" && args[1] == "rename" {
		call := strings.Join(args[2:], " ")
		r.renames = append(r.renames, call)
		if call == r.failRename {
			return nil, errors.New("simulated rename failure")
		}
		return []byte(`{"result":{"ok":true}}`), nil
	}
	return nil, errors.New("unexpected command: " + name)
}

func allowMetaCodexHandoff(t *testing.T, configHome string) {
	t.Helper()
	path := filepath.Join(configHome, "herdarchy", "private.toml")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("\n[spawn]\nmeta_allowed_kinds = [\"agy\", \"claude\", \"codex\"]\n")...)
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestHandoffPrepareStageCommitAbortCLI(t *testing.T) {
	t.Parallel()
	rep := newReplay(t, clock, clock)
	rep.closeRoles("w1", "lead")
	allowMetaCodexHandoff(t, rep.configHome)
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
			{"name":"","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working","agent_session":{"value":"session-incoming"}}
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
	// The outgoing agent is working while it runs commit itself, so it is refused outright.
	if code, out, _ := runCLI("w1:p1", "handoff", "commit", "--id", hid, "--json"); code != ExitRefused || !strings.Contains(out, "cannot commit its own handoff") {
		t.Fatalf("commit from outgoing pane exit=%d, out=%s, want 2", code, out)
	}
	// The incoming agent (w1:p2, working while it runs commit) is refused while the outgoing agent is mid-turn.
	if code, out, _ := runCLI("w1:p2", "handoff", "commit", "--id", hid, "--json"); code != ExitRefused || !strings.Contains(out, "is working") {
		t.Fatalf("commit with working outgoing exit=%d, out=%s, want 2", code, out)
	}
	if len(runner.renames) != 0 {
		t.Fatalf("refused commit renamed agents: %v", runner.renames)
	}
	// A blocked outgoing agent passes; when the second rename fails, the first is undone
	// and the store keeps the old binding.
	runner.agents = strings.Replace(runner.agents, `"agent_status":"working"`, `"agent_status":"blocked"`, 1)
	runner.failRename = "w1:p2 meta"
	if code, _, errOut := runCLI("w1:p2", "handoff", "commit", "--id", hid); code != ExitTempFail || !strings.Contains(errOut, "binding is unchanged") {
		t.Fatalf("commit with failing rename exit=%d, stderr=%s, want 75", code, errOut)
	}
	if want := []string{"w1:p1 --clear", "w1:p2 meta", "w1:p1 meta"}; strings.Join(runner.renames, "|") != strings.Join(want, "|") {
		t.Fatalf("renames = %q, want %q", runner.renames, want)
	}
	if code, out, _ := runCLI("w1:p1", "handoff", "status", "--json"); code != ExitOK || !strings.Contains(out, `"state":"staged"`) {
		t.Fatalf("store changed after failed rename: %s", out)
	}
	if code, out, _ := runCLI("w1:p1", "worker", "list", "--json"); code != ExitOK || strings.Contains(out, `"pane_id":"w1:p2"`) {
		t.Fatalf("role rebound after failed rename: %s", out)
	}
	runner.agents = strings.Replace(runner.agents, `"agent_status":"blocked"`, `"agent_status":"done"`, 1)
	runner.failRename, runner.renames = "", nil
	runner.tabLabels = map[string]string{"w1:t2": "temporary handoff label"}
	if code, out, errOut := runCLI("w1:p2", "handoff", "commit", "--id", hid, "--json"); code != ExitOK || !strings.Contains(out, `"state":"committed"`) {
		t.Fatalf("commit exit=%d, out=%s, stderr=%s", code, out, errOut)
	}
	if want := []string{"w1:p1 --clear", "w1:p2 meta"}; strings.Join(runner.renames, "|") != strings.Join(want, "|") {
		t.Fatalf("renames = %q, want %q", runner.renames, want)
	}
	if got := runner.tabLabels["w1:t2"]; got != "🤖 🚧 meta" {
		t.Fatalf("committed tab label = %q, want managed label", got)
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
	// If w1:p3 disappears or changes kind/owner before commit, commit refuses. The outgoing
	// meta has ended its turn (idle) and the operator shell (no HERDR_PANE_ID) runs commit,
	// so each refusal can only come from its own check.
	for _, tc := range []struct{ name, staged, reason string }{
		{"kind drift", `,{"name":"","agent":"claude","pane_id":"w1:p3","tab_id":"w1:t3","workspace_id":"w1","agent_status":"idle"}`, "now runs"},
		{"owner hijack", `,{"name":"other-lead","agent":"agy","pane_id":"w1:p3","tab_id":"w1:t3","workspace_id":"w1","agent_status":"idle"}`, "is now named"},
		{"pane died", "", "no longer live"},
	} {
		runner.agents = `{"result":{"agents":[
		{"name":"meta","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"idle"}` + tc.staged + `]}}`
		if code, _, errOut := runCLI("", "handoff", "commit", "--id", hid2); code != ExitRefused || !strings.Contains(errOut, tc.reason) {
			t.Fatalf("commit after %s exit=%d, stderr=%s, want 2 with %q", tc.name, code, errOut, tc.reason)
		}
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

func TestHandoffCommitClosesOutgoingPaneAfterArrangement(t *testing.T) {
	for _, tc := range []struct {
		name            string
		leadFirstTab    bool
		keepOld         bool
		preserveOnClose bool
		addPaneOnClose  bool
		wantExit        int
	}{
		{name: "default closes evicted t6 and keeps incoming t2", leadFirstTab: true, wantExit: ExitOK},
		{name: "keep old leaves evicted t6 open", leadFirstTab: true, keepOld: true, wantExit: ExitOK},
		{name: "pane remaining after close fails commit command", leadFirstTab: true, preserveOnClose: true, wantExit: ExitTempFail},
		{name: "pane arriving in evicted tab during close survives", leadFirstTab: true, addPaneOnClose: true, wantExit: ExitOK},
		{name: "shared old tab closes only old pane", wantExit: ExitOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, runner := leadFirstTabHarness(t, tc.leadFirstTab)
			if tc.leadFirstTab {
				runner.tabs = []leadFirstTabTestTab{
					{TabID: "w2:t2", WorkspaceID: "w2", Label: "2", Number: 2},
					{TabID: "w2:t5", WorkspaceID: "w2", Label: "5", Number: 5},
				}
				runner.panes = []leadFirstTabTestPane{
					{PaneID: "w2:p1", TabID: "w2:t2", WorkspaceID: "w2"},
					{PaneID: "w2:p2", TabID: "w2:t5", WorkspaceID: "w2"},
				}
				runner.nextTabNumber = 6
			} else {
				runner.tabs = []leadFirstTabTestTab{
					{TabID: "w2:t2", WorkspaceID: "w2", Label: "2", Number: 2},
					{TabID: "w2:t5", WorkspaceID: "w2", Label: "5", Number: 5},
				}
				runner.panes = []leadFirstTabTestPane{
					{PaneID: "w2:p1", TabID: "w2:t2", WorkspaceID: "w2"},
					{PaneID: "w2:p2", TabID: "w2:t5", WorkspaceID: "w2"},
					{PaneID: "w2:p3", TabID: "w2:t2", WorkspaceID: "w2"},
				}
			}
			runner.preserveOnClose = tc.preserveOnClose
			runner.addPaneOnClose = tc.addPaneOnClose
			seedLeadFirstTabLead(t, h, "w2:p1", "w2:t2")
			runner.agents = `{"result":{"agents":[
				{"name":"lead-layout","agent":"codex","pane_id":"w2:p1","tab_id":"w2:t2","workspace_id":"w2","agent_status":"done"},
				{"name":"","agent":"agy","pane_id":"w2:p2","tab_id":"w2:t5","workspace_id":"w2","agent_status":"idle"}
			]}}`

			if code := h.run("handoff", "prepare", "--role", "lead-layout", "--target-kind", "agy", "--json"); code != ExitOK {
				t.Fatalf("prepare exit=%d stderr=%s", code, h.stderr.String())
			}
			var prep struct {
				Data struct {
					HandoffID string `json:"handoff_id"`
				} `json:"data"`
			}
			if err := json.Unmarshal(h.stdout.Bytes(), &prep); err != nil || prep.Data.HandoffID == "" {
				t.Fatalf("prepare output=%s err=%v", h.stdout.String(), err)
			}
			if code := h.run("handoff", "stage", "--id", prep.Data.HandoffID, "--pane", "w2:p2"); code != ExitOK {
				t.Fatalf("stage exit=%d stderr=%s", code, h.stderr.String())
			}
			commitArgs := []string{"handoff", "commit", "--id", prep.Data.HandoffID}
			if tc.keepOld {
				commitArgs = append(commitArgs, "--keep-old")
			}
			if code := h.run(commitArgs...); code != tc.wantExit {
				t.Fatalf("commit exit=%d want=%d stdout=%s stderr=%s", code, tc.wantExit, h.stdout.String(), h.stderr.String())
			}

			if tc.leadFirstTab {
				if tc.keepOld || tc.preserveOnClose || tc.addPaneOnClose {
					if got := tabLabel(runner.tabs, "w2:t6"); got != "2" {
						t.Fatalf("retained tab t6 label=%q, want \"2\"; tabs=%+v", got, runner.tabs)
					}
				} else if got := tabLabel(runner.closedTabs, "w2:t6"); got != "2" {
					t.Fatalf("evicted tab t6 label=%q, want \"2\"; tabs=%+v", got, runner.closedTabs)
				}
				if tc.keepOld || tc.preserveOnClose {
					if got := tabLabel(runner.tabs, "w2:t6"); got != "2" || !slices.ContainsFunc(runner.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p1" && p.TabID == "w2:t6" }) {
						t.Fatalf("outgoing pane/tab not retained as expected: tabs=%+v panes=%+v", runner.tabs, runner.panes)
					}
				} else if tc.addPaneOnClose {
					if got := tabLabel(runner.tabs, "w2:t6"); got != "2" || slices.ContainsFunc(runner.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p1" }) || !slices.ContainsFunc(runner.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p-race" && p.TabID == "w2:t6" }) {
						t.Fatalf("pane arriving during close was not preserved with its tab: tabs=%+v panes=%+v", runner.tabs, runner.panes)
					}
				} else {
					if slices.ContainsFunc(runner.tabs, func(tab leadFirstTabTestTab) bool { return tab.TabID == "w2:t6" }) || slices.ContainsFunc(runner.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p1" }) {
						t.Fatalf("outgoing pane/tab survived default close: tabs=%+v panes=%+v", runner.tabs, runner.panes)
					}
				}
				if !slices.ContainsFunc(runner.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p2" && p.TabID == "w2:t2" }) {
					t.Fatalf("incoming pane not preserved in t2: %+v", runner.panes)
				}
				if !tc.keepOld && (!slices.Contains(runner.calls, "herdr pane close w2:p1") || slices.Contains(runner.calls, "herdr tab close w2:t6")) {
					t.Fatalf("automatic cleanup must close only the outgoing pane: %v", runner.calls)
				}
			} else {
				if !slices.ContainsFunc(runner.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p2" && p.TabID == "w2:t5" }) || !slices.ContainsFunc(runner.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p3" && p.TabID == "w2:t2" }) || !slices.ContainsFunc(runner.tabs, func(tab leadFirstTabTestTab) bool { return tab.TabID == "w2:t2" }) {
					t.Fatalf("shared tab cleanup removed a surviving pane/tab: tabs=%+v panes=%+v", runner.tabs, runner.panes)
				}
				if slices.ContainsFunc(runner.panes, func(p leadFirstTabTestPane) bool { return p.PaneID == "w2:p1" }) {
					t.Fatalf("outgoing pane survived in shared tab: %+v", runner.panes)
				}
				if !slices.Contains(runner.calls, "herdr pane close w2:p1") || slices.Contains(runner.calls, "herdr tab close w2:t2") {
					t.Fatalf("shared tab used an unsafe close operation: %v", runner.calls)
				}
			}
			if tc.preserveOnClose {
				if !strings.Contains(h.stdout.String()+h.stderr.String(), "w2:p1") || !strings.Contains(h.stdout.String()+h.stderr.String(), "w2:t6") {
					t.Fatalf("close verification error lacks remaining pane/tab: stdout=%s stderr=%s", h.stdout.String(), h.stderr.String())
				}
			}
		})
	}
}

type metaLayoutTestRunner struct {
	agents        string
	tabs          string
	panes         string
	failTabRename bool
	calls         []string
}

func (r *metaLayoutTestRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	line := name + " " + strings.Join(args, " ")
	r.calls = append(r.calls, line)
	if name != "herdr" || len(args) < 2 {
		return nil, errors.New("unexpected command: " + line)
	}
	switch args[0] + " " + args[1] {
	case "agent list":
		return []byte(r.agents), nil
	case "tab list":
		return []byte(r.tabs), nil
	case "pane list":
		return []byte(r.panes), nil
	case "tab rename":
		if r.failTabRename {
			return nil, errors.New("simulated tab rename failure")
		}
		return []byte(`{"result":{"ok":true}}`), nil
	case "pane move", "agent rename":
		return []byte(`{"result":{"ok":true}}`), nil
	default:
		return nil, errors.New("unexpected command: " + line)
	}
}

func TestHandoffCommitAndStartHookEnforceMetaFirstTabAndLabel(t *testing.T) {
	t.Parallel()
	rep := newReplay(t, clock, clock)
	rep.closeRoles("w1", "lead")
	allowMetaCodexHandoff(t, rep.configHome)
	privPath := filepath.Join(rep.configHome, "herdarchy", "private.toml")
	rawPriv, err := os.ReadFile(privPath)
	if err != nil {
		t.Fatal(err)
	}
	rawPriv = append(rawPriv, []byte("\n[handoff]\nmeta_first_tab = true\nmeta_tab_label = \"🤖 Meta\"\n")...)
	if err := os.WriteFile(privPath, rawPriv, 0o600); err != nil {
		t.Fatal(err)
	}

	runner := &metaLayoutTestRunner{
		agents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"},
			{"name":"","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working"}
		]}}`,
		tabs: `{"result":{"tabs":[
			{"tab_id":"w9:t0","workspace_id":"w9","label":"other-ws","number":1,"pane_count":1,"focused":false},
			{"tab_id":"w1:t1","workspace_id":"w1","label":"old","number":2,"pane_count":2,"focused":true},
			{"tab_id":"w1:t2","workspace_id":"w1","label":"2","number":3,"pane_count":1,"focused":false}
		]}}`,
		panes: `{"result":{"panes":[
			{"pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent":"claude"},
			{"pane_id":"w1:p2","tab_id":"w1:t1","workspace_id":"w1","agent":"codex"},
			{"pane_id":"w1:p9","tab_id":"w1:t1","workspace_id":"w1","agent":""}
		]}}`,
	}

	runCLI := func(paneID string, stdin string, args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		env := Env{
			Stdin:  strings.NewReader(stdin),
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
			Now:    func() time.Time { return time.Date(2026, 12, 20, 1, 0, 0, 0, time.UTC) },
		}
		return Run(context.Background(), args, env), out.String(), errOut.String()
	}

	// After meta (w1:p1) ends its turn, the incoming agent w1:p2 commits: it moves w1:p2 into
	// w1:t1, evicts other panes, renames w1:t1, and stores w1:t1.
	code, out, errOut := runCLI("w1:p1", "", "handoff", "prepare", "--role", "meta", "--target-kind", "codex", "--json")
	if code != ExitOK {
		t.Fatalf("prepare exit=%d err=%s", code, errOut)
	}
	var prep struct {
		Data struct {
			HandoffID string `json:"handoff_id"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &prep); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI("w1:p1", "", "handoff", "stage", "--id", prep.Data.HandoffID, "--pane", "w1:p2"); code != ExitOK {
		t.Fatalf("stage exit=%d err=%s", code, errOut)
	}
	if code, _, errOut := runCLI("w1:p2", "", "handoff", "commit", "--id", prep.Data.HandoffID, "--keep-old"); code != ExitOK {
		t.Fatalf("commit exit=%d err=%s", code, errOut)
	}
	joined := strings.Join(runner.calls, "\n")
	for _, want := range []string{
		"herdr agent rename w1:p1 --clear\nherdr agent rename w1:p2 meta",
		"herdr pane move w1:p2 --tab w1:t1 --split right --no-focus",
		"herdr pane move w1:p1 --new-tab --label old --no-focus",
		"herdr pane move w1:p9 --new-tab --label old --no-focus",
		"herdr tab rename w1:t1 🤖 Meta",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing call %q in:\n%s", want, joined)
		}
	}
	if code, out, errOut := runCLI("w1:p2", "", "worker", "list", "--json"); code != ExitOK || !strings.Contains(out, `"tab_id":"w1:t1"`) {
		t.Fatalf("worker list after commit: code=%d out=%s err=%s", code, out, errOut)
	}

	// Partial failure (tab rename fails after pane move) still commits moved tab w1:t1 with warning.
	runner.calls = nil
	runner.failTabRename = true
	runner.agents = `{"result":{"agents":[
		{"name":"meta","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t1","workspace_id":"w1","agent_status":"working"},
		{"name":"","agent":"agy","pane_id":"w1:p3","tab_id":"w1:t2","workspace_id":"w1","agent_status":"idle"}
	]}}`
	runner.panes = `{"result":{"panes":[{"pane_id":"w1:p3","tab_id":"w1:t1","workspace_id":"w1","agent":"agy"}]}}`
	code, out, errOut = runCLI("w1:p2", "", "handoff", "prepare", "--role", "meta", "--target-kind", "agy", "--json")
	if code != ExitOK {
		t.Fatalf("partial prepare exit=%d err=%s", code, errOut)
	}
	if err := json.Unmarshal([]byte(out), &prep); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := runCLI("w1:p2", "", "handoff", "stage", "--id", prep.Data.HandoffID, "--pane", "w1:p3"); code != ExitOK {
		t.Fatalf("partial stage exit=%d err=%s", code, errOut)
	}
	// The outgoing pane is gone: commit does not check it and only names the incoming pane.
	runner.agents = `{"result":{"agents":[{"name":"","agent":"agy","pane_id":"w1:p3","tab_id":"w1:t2","workspace_id":"w1","agent_status":"working"}]}}`
	if code, _, errOut := runCLI("w1:p3", "", "handoff", "commit", "--id", prep.Data.HandoffID); code != ExitOK || !strings.Contains(errOut, "meta tab layout warning") {
		t.Fatalf("partial commit: code=%d err=%s", code, errOut)
	}
	if code, out, _ := runCLI("w1:p3", "", "worker", "list", "--json"); code != ExitOK || !strings.Contains(out, `"pane_id":"w1:p3"`) || !strings.Contains(out, `"tab_id":"w1:t1"`) {
		t.Fatalf("partial commit lost moved tab_id: out=%s", out)
	}
	runner.failTabRename = false

	// SessionStart hook arranges Meta best-effort and ignores non-meta roles.
	runner.agents = `{"result":{"agents":[
		{"name":"meta","agent":"agy","pane_id":"w1:p3","tab_id":"w1:t2","workspace_id":"w1","agent_status":"idle"},
		{"name":"lead-a","agent":"codex","pane_id":"w1:p8","tab_id":"w1:t2","workspace_id":"w1","agent_status":"idle"}
	]}}`
	runner.calls = nil
	if code, _, _ := runCLI("w1:p8", `{"session_id":"s1","source":"startup"}`, "mail", "hook", "start", "--host", "codex"); code != ExitOK {
		t.Fatalf("lead start hook exit=%d", code)
	}
	if strings.Contains(strings.Join(runner.calls, "\n"), "tab rename") {
		t.Fatalf("non-meta start hook must not rename tab: %v", runner.calls)
	}
	runner.calls = nil
	if code, _, _ := runCLI("w1:p3", `{"session_id":"s2","source":"startup"}`, "mail", "hook", "start", "--host", "agy"); code != ExitOK {
		t.Fatalf("meta start hook exit=%d", code)
	}
	if !strings.Contains(strings.Join(runner.calls, "\n"), "herdr tab rename w1:t1 🤖 Meta") {
		t.Fatalf("meta start hook did not rename tab: %v", runner.calls)
	}

	// Standalone `handoff arrange-meta` moves Meta into tab 1, supports --label override,
	// and refuses another named role's pane or invalid --label without mutating herdr.
	runner.calls = nil
	code, out, errOut = runCLI("w1:p3", "", "handoff", "arrange-meta", "--label", "🤖 Custom", "--json")
	if code != ExitOK || !strings.Contains(out, `"tab_id":"w1:t1"`) || !strings.Contains(out, `"moved":true`) || !strings.Contains(out, `"label":"🤖 Custom"`) {
		t.Fatalf("arrange-meta: code=%d out=%s err=%s", code, out, errOut)
	}
	if !strings.Contains(strings.Join(runner.calls, "\n"), "herdr tab rename w1:t1 🤖 Custom") {
		t.Fatalf("arrange-meta did not rename tab: %v", runner.calls)
	}

	runner.calls = nil
	if code, _, _ := runCLI("w1:p3", "", "handoff", "arrange-meta", "--pane", "w1:p8"); code != ExitRefused {
		t.Fatalf("arrange-meta on other role's pane exit=%d, want 2", code)
	}
	if code, _, _ := runCLI("w1:p3", "", "handoff", "arrange-meta", "--label", "-bad"); code != ExitError {
		t.Fatalf("arrange-meta with leading '-' label exit=%d, want 1", code)
	}
	if strings.Contains(strings.Join(runner.calls, "\n"), "pane move") || strings.Contains(strings.Join(runner.calls, "\n"), "tab rename") {
		t.Fatalf("rejected arrange-meta must not mutate herdr: %v", runner.calls)
	}
}
