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

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type patrolRemotesRunner struct {
	localAgents string
	panes       map[string]string
	machines    string
	sshFn       func(target, cmd string) ([]byte, error)
}

type recordingPatrolRunner struct {
	fn func(name string, args ...string) ([]byte, error)
}

func (r *recordingPatrolRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	return r.fn(name, args...)
}

func (r *patrolRemotesRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "herdr" && len(args) >= 2 {
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(r.localAgents), nil
		case "machine list":
			return []byte(r.machines), nil
		case "pane read":
			paneID := args[len(args)-1]
			return []byte(r.panes[paneID]), nil
		}
	}
	if name == "ssh" {
		sep := slices.Index(args, "--")
		if sep < 0 || sep+2 >= len(args) {
			return nil, errors.New("missing -- separator")
		}
		return r.sshFn(args[sep+1], args[sep+2])
	}
	return nil, errors.New("unexpected command: " + name)
}

func TestPatrolRemotesAggregatesInfraBlockedQuotaAndWritesFeed(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	feedsDir := filepath.Join(home, ".local", "state", "inbox", "feeds")
	if err := os.MkdirAll(feedsDir, 0o700); err != nil {
		t.Fatal(err)
	}

	runner := &patrolRemotesRunner{
		localAgents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","agent_status":"working"},
			{"name":"w-blocked","agent":"codex","pane_id":"w1:p2","agent_status":"blocked"},
			{"name":"w-quota","agent":"claude","pane_id":"w1:p3","agent_status":"idle"}
		]}}`,
		panes: map[string]string{
			"w1:p2": "Approve shell command? [y/N]\n",
			"w1:p3": "API Error: spend_limit_exceeded for workspace\n",
		},
		machines: `[
			{"label":"gpu-ok","target":"gpu-ok","enabled":true},
			{"label":"gpu-cert","target":"gpu-cert","enabled":true},
			{"label":"gpu-down","target":"gpu-down","enabled":true}
		]`,
		sshFn: func(target, remoteCmd string) ([]byte, error) {
			if !strings.Contains(remoteCmd, "patrol --local-snapshot") {
				return nil, errors.New("unexpected remote cmd: " + remoteCmd)
			}
			switch target {
			case "gpu-ok":
				return []byte(`{"checked_at":"2026-12-19T06:00:00Z","agent_count":2,"issues":[]}`), nil
			case "gpu-cert":
				return nil, &command.ExitError{Name: "ssh", Code: 255, Stderr: "Certificate expired"}
			case "gpu-down":
				return nil, &command.ExitError{Name: "ssh", Code: 255, Stderr: "Connection timed out"}
			default:
				return nil, errors.New("unexpected target: " + target)
			}
		},
	}

	runCLI := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		env := Env{
			Stdout: &out,
			Stderr: &errOut,
			Getenv: func(k string) string {
				if k == "HOME" {
					return home
				}
				return ""
			},
			Runner: runner,
			Now:    func() time.Time { return time.Date(2026, 12, 19, 6, 0, 0, 0, time.UTC) },
		}
		return Run(context.Background(), args, env), out.String(), errOut.String()
	}

	// 1. --dry-run does not write the feed file.
	feedPath := filepath.Join(feedsDir, "herdarchy-patrol.json")
	code, out, errOut := runCLI("patrol", "--remotes", "--every", "2m", "--dry-run", "--json")
	if code != ExitOK {
		t.Fatalf("dry-run exit=%d, stderr=%s", code, errOut)
	}
	if _, err := os.Stat(feedPath); !os.IsNotExist(err) {
		t.Fatalf("dry-run must not write feed file")
	}

	// 2. Real pass writes herdarchy-patrol.json with all 4 expected issues.
	code, out, errOut = runCLI("patrol", "--remotes", "--every", "2m", "--json")
	if code != ExitOK {
		t.Fatalf("patrol --remotes exit=%d, stderr=%s", code, errOut)
	}
	var rep remotePatrolReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("decode report: %v (%s)", err, out)
	}
	if len(rep.Hosts) != 4 || len(rep.Issues) != 4 {
		t.Fatalf("got %d hosts, %d issues: %+v", len(rep.Hosts), len(rep.Issues), rep)
	}
	wantKinds := map[string]bool{
		"local:blocked":             false,
		"local:api_quota_limit":     false,
		"gpu-cert:ssh_cert_expired": false,
		"gpu-down:ssh_timeout":      false,
	}
	for _, iss := range rep.Issues {
		key := iss.Machine + ":" + iss.Kind
		if _, ok := wantKinds[key]; ok {
			wantKinds[key] = true
		}
	}
	for k, seen := range wantKinds {
		if !seen {
			t.Fatalf("missing expected issue %s in %+v", k, rep.Issues)
		}
	}

	rawFeed, err := os.ReadFile(feedPath)
	if err != nil {
		t.Fatalf("read patrol feed: %v", err)
	}
	var feedDoc map[string]any
	if err := json.Unmarshal(rawFeed, &feedDoc); err != nil {
		t.Fatalf("decode patrol feed: %v", err)
	}
	if feedDoc["source"] != "herdarchy-patrol" || feedDoc["staleAfterMs"] != float64(240000) {
		t.Fatalf("unexpected feed metadata: %v", feedDoc)
	}

	// 3. Negative --every is rejected.
	if code, _, _ := runCLI("patrol", "--remotes", "--every", "-1m"); code != ExitError {
		t.Fatalf("negative --every exit=%d, want 1", code)
	}

	// 4. --local-snapshot outputs JSON (and returns ExitTempFail when herdr fails).
	code, out, errOut = runCLI("patrol", "--local-snapshot")
	if code != ExitOK || !strings.Contains(out, `"agent_count":3`) {
		t.Fatalf("--local-snapshot exit=%d out=%s err=%s", code, out, errOut)
	}
	origAgents := runner.localAgents
	runner.localAgents = "not-json"
	if code, out, _ := runCLI("patrol", "--local-snapshot"); code != ExitTempFail || !strings.Contains(out, `"herdr_unavailable"`) {
		t.Fatalf("--local-snapshot herdr error exit=%d out=%s", code, out)
	}
	runner.localAgents = origAgents

	// 5. Untrusted/malformed remote snapshots ({}, invalid JSON, >100 issues, '/' and ANSI injection) are sanitized/flagged.
	runner.machines = `[
		{"label":"empty-obj","target":"empty-obj","enabled":true},
		{"label":"noisy","target":"noisy","enabled":true}
	]`
	var noisyIssues []patrolIssue
	for i := 0; i < 120; i++ {
		noisyIssues = append(noisyIssues, patrolIssue{
			Kind: "bad/kind", Subject: "sub/ject", PaneID: "w1:p" + string(rune('a'+(i%26))),
			Title: "", Detail: "\x1b[31msecret\x1b[0m",
		})
	}
	noisyPayload, _ := json.Marshal(localPatrolSnapshot{
		CheckedAt: "2026-12-19T06:00:00Z", AgentCount: -5, Issues: noisyIssues,
	})
	runner.sshFn = func(target, _ string) ([]byte, error) {
		switch target {
		case "empty-obj":
			return []byte(`{}`), nil
		case "noisy":
			return noisyPayload, nil
		default:
			return nil, errors.New("unexpected")
		}
	}
	code, out, errOut = runCLI("patrol", "--remotes", "--json")
	if code != ExitOK {
		t.Fatalf("untrusted remote patrol exit=%d, err=%s", code, errOut)
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	foundInvalidSnap := false
	for _, h := range rep.Hosts {
		if h.Machine == "empty-obj" && !h.OK && h.ErrorCode == "invalid_snapshot" {
			foundInvalidSnap = true
		}
		if h.Machine == "noisy" && (h.AgentCount < 0 || h.IssueCount > maxRemoteIssues) {
			t.Fatalf("noisy host not clamped/capped: %+v", h)
		}
	}
	if !foundInvalidSnap {
		t.Fatalf("expected invalid_snapshot for {} remote response: %+v", rep.Hosts)
	}

	// 6. herdr machine list failure emits machine_list_failed instead of clearing remote alerts silently!
	runner.machines = "not-json"
	code, out, errOut = runCLI("patrol", "--remotes", "--json")
	if code != ExitOK || !strings.Contains(out, `"machine_list_failed"`) || !strings.Contains(errOut, "herdarchy patrol --remotes:") {
		t.Fatalf("machine list failure not surfaced: code=%d out=%s err=%s", code, out, errOut)
	}
}

func TestPatrolLocalSnapshotDetectsReconnectingWorkingPane(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	type agentSpec struct {
		Name   string `json:"name"`
		Agent  string `json:"agent"`
		PaneID string `json:"pane_id"`
		Status string `json:"agent_status"`
	}
	agents := []agentSpec{
		{Name: "w-net", Agent: "codex", PaneID: "w1:p1", Status: "working"},
		{Name: "w-stream", Agent: "codex", PaneID: "w1:p2", Status: "working"},
		{Name: "w-conn", Agent: "codex", PaneID: "w1:p3", Status: "working"},
		{Name: "w-ok", Agent: "codex", PaneID: "w1:p4", Status: "working"},
		{Name: "w-idle", Agent: "codex", PaneID: "w1:p5", Status: "idle"},
	}
	panes := map[string]string{
		"w1:p1": "Reconnecting... waiting for network\n",
		"w1:p2": "stream disconnected before completion\n",
		"w1:p3": "Connection failed; retrying request\n",
		"w1:p4": "Running unit tests...\n",
		"w1:p5": "Ready\n",
	}
	// Pad with additional working panes to verify the bounded read cap and priority.
	for i := 6; i <= maxPaneReadsPerHost+5; i++ {
		id := "w1:p" + string('0'+rune(i/10)) + string('0'+rune(i%10))
		agents = append(agents, agentSpec{Name: "w-extra", Agent: "codex", PaneID: id, Status: "working"})
		panes[id] = "Working...\n"
	}
	rawAgents, err := json.Marshal(map[string]any{"result": map[string]any{"agents": agents}})
	if err != nil {
		t.Fatal(err)
	}
	var readOrder []string
	runner := &recordingPatrolRunner{
		fn: func(name string, args ...string) ([]byte, error) {
			if name != "herdr" || len(args) < 2 {
				return nil, errors.New("unexpected command: " + name)
			}
			switch args[0] + " " + args[1] {
			case "agent list":
				return rawAgents, nil
			case "pane read":
				paneID := args[len(args)-1]
				readOrder = append(readOrder, paneID)
				return []byte(panes[paneID]), nil
			default:
				return nil, errors.New("unexpected herdr command: " + args[0] + " " + args[1])
			}
		},
	}
	var out, errOut bytes.Buffer
	env := Env{
		Stdout: &out,
		Stderr: &errOut,
		Getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		},
		Runner: runner,
		Now:    func() time.Time { return time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC) },
	}
	snap := collectLocalPatrolSnapshot(context.Background(), env, "local", false)
	if len(readOrder) != maxPaneReadsPerHost {
		t.Fatalf("pane reads = %d, want cap %d", len(readOrder), maxPaneReadsPerHost)
	}
	if readOrder[0] != "w1:p5" {
		t.Fatalf("expected non-working pane w1:p5 to be inspected first, got %s", readOrder[0])
	}
	got := map[string]string{}
	for _, iss := range snap.Issues {
		if iss.Kind == "api_reconnecting" {
			got[iss.PaneID] = iss.Detail
		}
	}
	for _, paneID := range []string{"w1:p1", "w1:p2", "w1:p3"} {
		if got[paneID] == "" {
			t.Fatalf("expected api_reconnecting issue for %s, got %+v", paneID, snap.Issues)
		}
	}
	if _, bad := got["w1:p4"]; bad {
		t.Fatalf("healthy working pane w1:p4 should not trigger api_reconnecting: %+v", snap.Issues)
	}
}

func TestPatrolLocalSnapshotAuditsRoleDrift(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"meta","agent":"claude","pane_id":"w-meta:p1","workspace_id":"w-meta","agent_status":"working"},
				{"name":"legacy-lead","agent":"codex","pane_id":"w-meta:p2","workspace_id":"w-meta","tab_id":"t2","agent_status":"working"},
				{"name":"worker-codex-guest","agent":"codex","pane_id":"w-meta:p3","workspace_id":"w-meta","agent_status":"working"},
				{"name":"","agent":"codex","pane_id":"w-other:p9","workspace_id":"w-other","agent_status":"idle"}
			]}}`), nil
		case "workspace list":
			return []byte(`{"result":{"workspaces":[{"workspace_id":"w-meta","label":"meta"}]}}`), nil
		case "pane read":
			return []byte(""), nil
		}
		return nil, nil
	}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{
			Role: "legacy-lead", Tier: store.TierLead, Machine: "local",
			PaneID: "w-meta:p2", TabID: "t2", WorkspaceID: "w-meta", AgentKind: "codex",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if code := h.run("patrol", "--local-snapshot"); code != ExitOK {
		t.Fatalf("patrol --local-snapshot exit=%d stderr=%s", code, h.stderr.String())
	}
	var snap localPatrolSnapshot
	if err := json.Unmarshal(h.stdout.Bytes(), &snap); err != nil {
		t.Fatalf("decode snapshot: %v (%s)", err, h.stdout.String())
	}
	got := map[string]bool{}
	for _, iss := range snap.Issues {
		got[iss.Kind+":"+iss.Subject] = true
	}
	for _, want := range []string{
		"misnamed:legacy-lead",
		"misplaced:legacy-lead",
		"unregistered:worker-codex-guest",
		"unregistered:pane:w-other:p9",
	} {
		if !got[want] {
			t.Fatalf("snapshot missing %s; got=%+v", want, snap.Issues)
		}
	}
}
