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
	"sync/atomic"
	"testing"
	"time"

	"github.com/herdarchy-dev/herdarchy/internal/command"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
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
		case "pane list":
			return []byte(`{"result":{"panes":[]}}`), nil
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

	var remoteDryRunCommands atomic.Int32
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
			if strings.Contains(remoteCmd, "--dry-run") {
				remoteDryRunCommands.Add(1)
			}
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
	if remoteDryRunCommands.Load() != 3 {
		t.Fatalf("remote commands with --dry-run = %d, want 3", remoteDryRunCommands.Load())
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
			case "pane list":
				return []byte(`{"result":{"panes":[]}}`), nil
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
	snap := collectLocalPatrolSnapshot(context.Background(), env, "local", false, false)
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

func TestPatrolLocalSnapshotDetectsWorkerMenusAndAddsBlockedExcerpt(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	runner := &patrolRemotesRunner{
		localAgents: `{"result":{"agents":[
			{"name":"worker-menu","agent":"claude","pane_id":"w1:p1","agent_status":"idle"},
			{"name":"worker-safety","agent":"codex","pane_id":"w1:p2","agent_status":"idle"},
			{"name":"worker-blocked","agent":"claude","pane_id":"w1:p3","agent_status":"blocked"}
		]}}`,
		panes: map[string]string{
			"w1:p1": "╭ Usage limit reached ─────────╮\n│ ❯ 1. Stop and wait for limit to reset │\n│   2. Wait here, then continue automatically shortly │\n╰───────────────────────────────╯",
			"w1:p2": "API Error: HTTP 400 FAILED_PRECONDITION: Request blocked by content safety filters",
			"w1:p3": "\x1b[32mApprove command?\x1b[0m\nWaiting for input\x01",
		},
	}
	env := Env{
		Getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		},
		Runner: runner,
		Now:    func() time.Time { return clock },
	}
	snap := collectLocalPatrolSnapshot(context.Background(), env, "local", false, false)
	byKind := map[string]patrolIssue{}
	for _, issue := range snap.Issues {
		if issue.Subject == "worker-menu" || issue.Subject == "worker-safety" || issue.Subject == "worker-blocked" {
			byKind[issue.Subject+":"+issue.Kind] = issue
		}
	}
	if _, ok := byKind["worker-menu:api_quota_limit"]; !ok {
		t.Fatalf("worker Claude menu did not produce api_quota_limit: %+v", snap.Issues)
	}
	if _, ok := byKind["worker-safety:api_content_safety"]; !ok {
		t.Fatalf("worker content safety error did not produce api_content_safety: %+v", snap.Issues)
	}
	blocked, ok := byKind["worker-blocked:blocked"]
	if !ok || !strings.HasPrefix(blocked.Detail, "status=blocked pane=w1:p3") || !strings.Contains(blocked.Detail, "Approve command?") || !strings.Contains(blocked.Detail, `\x01`) {
		t.Fatalf("blocked issue lacks sanitized pane excerpt: %+v", blocked)
	}
	if strings.ContainsAny(blocked.Detail, "\x1b\x01") {
		t.Fatalf("blocked detail contains raw ANSI/control characters: %q", blocked.Detail)
	}
}

func TestPatrolLocalSnapshotDetectsStalledCodexRollout(t *testing.T) {
	t.Parallel()
	home, codexHome := realTempDir(t), realTempDir(t)
	dir := filepath.Join(codexHome, "sessions", "2026", "01", "02")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	stamp := clock.Add(-3 * time.Minute).UTC().Format(time.RFC3339Nano)
	rollout := `{"timestamp":"` + stamp + `","type":"response_item","payload":{"type":"message","role":"developer","content":[{"type":"input_text","text":"API check failed: https://api.example.test/v1/responses HTTP 4xx (429)"}]}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "rollout-2026-01-02T03-04-05-session-test-1.jsonl"), []byte(rollout), 0o600); err != nil {
		t.Fatal(err)
	}
	env := Env{
		Getenv: func(k string) string { return map[string]string{"HOME": home, "CODEX_HOME": codexHome}[k] },
		Runner: &patrolRemotesRunner{
			localAgents: `{"result":{"agents":[
				{"name":"w-stuck","agent":"codex","pane_id":"w1:p1","agent_status":"working","agent_session":{"agent":"codex","kind":"id","source":"hook","value":"session-test-1"}},
				{"name":"w-other","agent":"codex","pane_id":"w1:p2","agent_status":"working","agent_session":{"agent":"codex","kind":"id","source":"hook","value":"session-test-2"}}
			]}}`,
			panes: map[string]string{
				"w1:p1": "• Working (3m 0s • esc to interrupt)\n\n› \n  Context 0% used · 1 warning\n",
				"w1:p2": "• Working (3m 0s • esc to interrupt)\n",
			},
		},
		Now: func() time.Time { return clock },
	}
	var got []patrolIssue
	for _, issue := range collectLocalPatrolSnapshot(context.Background(), env, "local", false, false).Issues {
		if strings.HasPrefix(issue.Kind, "api_") {
			got = append(got, issue)
		}
	}
	if len(got) != 1 || got[0].Kind != "api_rate_limit" || got[0].Subject != "w-stuck" || got[0].PaneID != "w1:p1" || !strings.Contains(got[0].Detail, "(429)") {
		t.Fatalf("api issues = %+v, want one api_rate_limit for w-stuck", got)
	}
}

func TestPatrolQuotaHintsAndProfileCooldown(t *testing.T) {
	h := newHarness(t)
	h.config(soloConfig)
	h.init("solo")
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		_, err := tx.RegisterRole(store.RoleRecord{
			Role: "lead-demo", ParentRole: store.Meta, Tier: store.TierLead,
			Machine: "local", PaneID: "w1:p1", AgentKind: "agy", SpawnProfile: "profile-a",
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	lines := []string{"╭──────────────╮", "│ Antigravity CLI  quota limit reached │"}
	for len(lines) < 30 {
		lines = append(lines, "│ Interactive quota modal detail │")
	}
	lines = append(lines, "│ Resets Jan 4 at 10:20 AM │", "╰──────────────╯")
	paneText := strings.Join(lines, "\n")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[{"name":"lead-demo","agent":"agy","pane_id":"w1:p1","agent_status":"idle"}]}}`), nil
		case "pane read":
			return []byte(paneText), nil
		default:
			return nil, nil
		}
	}

	readReport := func() remotePatrolReport {
		t.Helper()
		var report remotePatrolReport
		if err := json.Unmarshal(h.stdout.Bytes(), &report); err != nil {
			t.Fatalf("decode patrol report: %v (%s)", err, h.stdout.String())
		}
		return report
	}
	findQuota := func(report remotePatrolReport) *patrolIssue {
		t.Helper()
		for i := range report.Issues {
			if report.Issues[i].Kind == patrol.InfraAPIQuotaLimit {
				return &report.Issues[i]
			}
		}
		t.Fatalf("missing quota issue: %+v", report.Issues)
		return nil
	}

	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("dry-run exit=%d stderr=%s", code, h.stderr.String())
	}
	issue := findQuota(readReport())
	if !strings.Contains(issue.Detail, "Resets Jan 4 at 10:20 AM") {
		t.Fatalf("quota detail missing reset hint: %+v", issue)
	}
	cooldownPath := filepath.Join(h.storeRoot(), profileCooldownFile)
	if _, err := os.Stat(cooldownPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dry-run cooldown stat err=%v, want file absent", err)
	}

	if code := h.run("patrol", "--local-only", "--notify-meta=false", "--json"); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	entries, err := readProfileCooldowns(h.storeRoot(), h.now())
	if err != nil {
		t.Fatal(err)
	}
	wantReset := time.Date(2030, 1, 4, 10, 20, 0, 0, time.UTC)
	if !entries["profile-a"].Until.Equal(wantReset) {
		t.Fatalf("parsed cooldown = %s, want %s", entries["profile-a"].Until, wantReset)
	}
	info, err := os.Stat(cooldownPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("cooldown mode = %v, err=%v, want 0600", info, err)
	}

	longer := wantReset.Add(5 * time.Hour)
	if err := updateProfileCooldown(h.storeRoot(), "profile-a", &profileCooldown{Until: longer}, h.now()); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(cooldownPath)
	if err != nil {
		t.Fatal(err)
	}
	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("second dry-run exit=%d stderr=%s", code, h.stderr.String())
	}
	after, err := os.ReadFile(cooldownPath)
	if err != nil || string(after) != string(before) {
		t.Fatalf("dry-run modified cooldown file: err=%v before=%s after=%s", err, before, after)
	}

	if code := h.run("patrol", "--local-only", "--notify-meta=false", "--json"); code != ExitOK {
		t.Fatalf("longer-cooldown patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	entries, err = readProfileCooldowns(h.storeRoot(), h.now())
	if err != nil {
		t.Fatal(err)
	}
	if !entries["profile-a"].Until.Equal(longer) {
		t.Fatalf("longer cooldown overwritten: got %s, want %s", entries["profile-a"].Until, longer)
	}

	if err := updateProfileCooldown(h.storeRoot(), "profile-a", &profileCooldown{Until: wantReset, Reason: "manual pause"}, h.now()); err != nil {
		t.Fatal(err)
	}
	if code := h.run("patrol", "--local-only", "--notify-meta=false", "--json"); code != ExitOK {
		t.Fatalf("equal-cooldown patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	entries, err = readProfileCooldowns(h.storeRoot(), h.now())
	if err != nil {
		t.Fatal(err)
	}
	if got := entries["profile-a"]; !got.Until.Equal(wantReset) || got.Reason != "manual pause" {
		t.Fatalf("equal-deadline cooldown overwritten: got %+v, want until=%s reason=manual pause", got, wantReset)
	}

	if err := updateProfileCooldown(h.storeRoot(), "profile-a", nil, h.now()); err != nil {
		t.Fatal(err)
	}
	paneText = "Individual quota reached"
	if code := h.run("patrol", "--local-only", "--notify-meta=false", "--json"); code != ExitOK {
		t.Fatalf("quota without hint exit=%d stderr=%s", code, h.stderr.String())
	}
	entries, err = readProfileCooldowns(h.storeRoot(), h.now())
	if err != nil {
		t.Fatal(err)
	}
	if want := h.now().Add(30 * time.Minute); !entries["profile-a"].Until.Equal(want) {
		t.Fatalf("default cooldown = %s, want %s", entries["profile-a"].Until, want)
	}
}

func TestPatrolReportsActiveRoleSessionCollisions(t *testing.T) {
	for _, tc := range []struct {
		name, otherRecorded, want string
		otherLive                 bool
	}{
		{name: "live-live", otherLive: true, want: "live pane"},
		{name: "live-recorded", otherRecorded: "session-a", want: "recorded role_turns session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newNameRestoreFixture(t, "codex")
			addIdentityRole(f, "role-b", identityNextPane, tc.otherRecorded)
			agents := []herdr.Agent{{Name: "", Agent: "codex", PaneID: restoreTestPane, AgentSession: &herdr.AgentSession{Value: "session-a"}}}
			if tc.otherLive {
				agents = append(agents, herdr.Agent{Name: "", Agent: "codex", PaneID: identityNextPane, AgentSession: &herdr.AgentSession{Value: "session-a"}})
			}
			f.setAgents(agents)
			snap := collectLocalPatrolSnapshot(context.Background(), f.env, "local", false, false)
			var issue *patrolIssue
			for i := range snap.Issues {
				if snap.Issues[i].Kind == "agent_session_collision" {
					if issue != nil {
						t.Fatalf("multiple session collision findings: %+v", snap.Issues)
					}
					issue = &snap.Issues[i]
				}
			}
			if issue == nil || !strings.Contains(issue.Detail, tc.want) {
				t.Fatalf("session collision finding = %+v, want source %s", issue, tc.want)
			}
			if strings.Contains(issue.Detail, "session-a") {
				t.Fatalf("session collision finding exposed the session value: %+v", issue)
			}
		})
	}
}

func TestPatrolLocalSnapshotDetectsCodexHookReviewScreen(t *testing.T) {
	t.Parallel()
	home := realTempDir(t)
	runner := &patrolRemotesRunner{
		localAgents: `{"result":{"agents":[{"name":"worker-codex","agent":"codex","pane_id":"w1:p1","agent_status":"idle"}]}}`,
		panes: map[string]string{
			"w1:p1": codexHookReviewPaneOutput,
		},
	}
	env := Env{
		Getenv: func(k string) string {
			if k == "HOME" {
				return home
			}
			return ""
		},
		Runner: runner,
		Now:    func() time.Time { return clock },
	}
	snap := collectLocalPatrolSnapshot(context.Background(), env, "local", false, false)
	for _, issue := range snap.Issues {
		if issue.Kind == "enforcer_down" && issue.Subject == "worker-codex" {
			if !strings.Contains(issue.Title, "hooks need approval") || !strings.Contains(issue.Detail, "restart this session") {
				t.Fatalf("hook issue is not actionable: %+v", issue)
			}
			return
		}
	}
	t.Fatalf("expected enforcer_down for Codex hook review screen, got %+v", snap.Issues)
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

func TestPatrolLocalSnapshotReportsConfigDriftAndMissingHookScript(t *testing.T) {
	h := newHarness(t)
	home := filepath.Dir(h.configHome)
	h.env = map[string]string{"HOME": home}
	h.config(soloConfig)
	h.init("solo")
	codexDir := filepath.Join(home, ".codex")
	if err := os.MkdirAll(codexDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(codexDir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(""), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := os.Chtimes(cfgPath, now, now); err != nil {
		t.Fatal(err)
	}
	oldStart := now.Add(-1 * time.Hour).Local().Format("Mon Jan _2 15:04:05 2006")
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		switch {
		case name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"w-missing","agent":"codex","pane_id":"w1:p1","agent_status":"idle"}
			]}}`), nil
		case name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "pane read":
			return []byte("Blocked by hook\npython3: can't open file '/tmp/gone.py': [Errno 2] No such file or directory\n"), nil
		case name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "pane process-info":
			return []byte(`{"result":{"process_info":{"foreground_processes":[{"pid":42,"name":"codex","argv":["codex"]}]}}}`), nil
		case name == "env" && slices.Contains(args, "ps"):
			return []byte("42 " + oldStart + "\n"), nil
		case name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "machine list":
			return []byte(`[{"label":"gpu-a","target":"gpu-a","enabled":true}]`), nil
		case name == "ssh":
			return []byte(`{"checked_at":"2026-12-22T04:00:00Z","agent_count":1,"issues":[{"machine":"local","kind":"stale_process_config","subject":"w-remote","pane_id":"w2:p1","title":"[local] stale_process_config: w-remote","detail":"older"}]}`), nil
		}
		return nil, nil
	}
	if code := h.run("patrol", "--local-snapshot"); code != ExitOK {
		t.Fatalf("local-snapshot exit=%d stderr=%s", code, h.stderr.String())
	}
	var snap localPatrolSnapshot
	if err := json.Unmarshal(h.stdout.Bytes(), &snap); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, iss := range snap.Issues {
		got[iss.Kind+":"+iss.Subject] = true
	}
	if !got["stale_process_config:w-missing"] || !got["enforcer_down:w-missing"] {
		t.Fatalf("snapshot missing expected issues: %+v", snap.Issues)
	}
	if code := h.run("patrol", "--remotes", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol --remotes exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	foundRemote := false
	for _, iss := range rep.Issues {
		if iss.Machine == "gpu-a" && iss.Kind == "stale_process_config" && iss.Subject == "w-remote" {
			foundRemote = true
		}
	}
	if !foundRemote {
		t.Fatalf("remote stale_process_config not forwarded: %+v", rep.Issues)
	}
}

func TestPatrolReportsEnforcerDownUnmessagedWorkerAsLeftoverAndProtectsLeadAndWorking(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	created := h.now().Add(-30 * time.Minute)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, created, func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: "meta", Tier: store.TierMeta, Machine: "local", PaneID: "w1:p0", AgentKind: "claude"},
			{Role: "lead-keep", ParentRole: "meta", Tier: store.TierLead, Machine: "local", PaneID: "w1:p1", AgentKind: "codex"},
			{Role: "worker-codex-silent-idle", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w1:p2", AgentKind: "codex"},
			{Role: "worker-codex-silent-work", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w1:p3", AgentKind: "codex"},
			{Role: "worker-codex-healthy-idle", ParentRole: "meta", Tier: store.TierWorker, Machine: "local", PaneID: "w1:p4", AgentKind: "codex"},
		} {
			if _, err := tx.AdoptRole(r); err != nil {
				return err
			}
		}
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer: "mail-hook-start", Role: "worker-codex-healthy-idle", Decision: "allow", CreatedAt: created,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "agent list" {
			return []byte(`{"result":{"agents":[
				{"name":"meta","agent":"claude","pane_id":"w1:p0","agent_status":"idle"},
				{"name":"lead-keep","agent":"codex","pane_id":"w1:p1","agent_status":"idle"},
				{"name":"worker-codex-silent-idle","agent":"codex","pane_id":"w1:p2","agent_status":"idle"},
				{"name":"worker-codex-silent-work","agent":"codex","pane_id":"w1:p3","agent_status":"working"},
				{"name":"worker-codex-healthy-idle","agent":"codex","pane_id":"w1:p4","agent_status":"idle"}
			]}}`), nil
		}
		if name == "herdr" && len(args) >= 2 && args[0]+" "+args[1] == "pane read" {
			return []byte(""), nil
		}
		return nil, nil
	}
	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	var leftovers []string
	for _, iss := range rep.Issues {
		if iss.Kind == "leftover_tab" {
			leftovers = append(leftovers, iss.Subject)
		}
	}
	if !slices.Equal(leftovers, []string{"worker-codex-silent-idle"}) {
		t.Fatalf("leftover_tab = %v, want [worker-codex-silent-idle] (all=%+v)", leftovers, rep.Issues)
	}
}

func TestPatrolReconcilesInactiveLivePanesAndStuckWorkingTurns(t *testing.T) {
	h := newHarness(t)
	h.env = map[string]string{"HOME": filepath.Dir(h.configHome)}
	h.config(soloConfig)
	h.init("solo")
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, h.now(), func(tx *store.Tx) error {
		for _, r := range []store.RoleRecord{
			{Role: "worker-agy-stuck-task", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "pane-stuck", AgentKind: "agy"},
			{Role: "worker-codex-old-collected", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "pane-collected", AgentKind: "codex"},
			{Role: "worker-codex-old-closed", ParentRole: store.Meta, Tier: store.TierWorker, Machine: "local", PaneID: "pane-closed", AgentKind: "agy"},
		} {
			if _, err := tx.AdoptRole(r); err != nil {
				return err
			}
		}
		if _, err := tx.CollectRole("worker-codex-old-collected", false, false); err != nil {
			return err
		}
		if _, err := tx.CollectRole("worker-codex-old-closed", true, false); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	turnAt := h.now().Add(-3 * time.Hour)
	if err := store.Write(context.Background(), h.storeRoot(), store.Seed{Target: "solo", MachineID: "local"}, turnAt, func(tx *store.Tx) error {
		return tx.SetTurn("worker-agy-stuck-task", store.RoleTurn{Session: "session-stuck", Turn: store.TurnBusy})
	}); err != nil {
		t.Fatal(err)
	}
	h.runner.Handle = func(name string, args []string) ([]byte, error) {
		if name != "herdr" || len(args) < 2 {
			return nil, nil
		}
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(`{"result":{"agents":[
				{"name":"worker-agy-stuck-task","agent":"agy","pane_id":"pane-stuck","agent_status":"working"},
				{"name":"worker-codex-old-collected","agent":"codex","pane_id":"pane-collected","agent_status":"idle"},
				{"name":"worker-codex-old-closed","agent":"agy","pane_id":"pane-closed","agent_status":"idle"}
			]}}`), nil
		case "pane read":
			return []byte(""), nil
		case "pane list":
			return []byte(`{"result":{"panes":[]}}`), nil
		}
		return nil, nil
	}
	if code := h.run("patrol", "--local-only", "--dry-run", "--json"); code != ExitOK {
		t.Fatalf("patrol exit=%d stderr=%s", code, h.stderr.String())
	}
	var rep remotePatrolReport
	if err := json.Unmarshal(h.stdout.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"worker-agy-stuck-task":      "stuck_working",
		"worker-codex-old-collected": "collected_live_pane",
		"worker-codex-old-closed":    "closed_live_pane",
	}
	for _, iss := range rep.Issues {
		if kind, ok := want[iss.Subject]; ok && iss.Kind == kind {
			delete(want, iss.Subject)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing reconciliation findings %v in %+v", want, rep.Issues)
	}
}
