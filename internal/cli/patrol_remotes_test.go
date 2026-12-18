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
)

type patrolRemotesRunner struct {
	localAgents string
	panes       map[string]string
	machines    string
	sshFn       func(target, cmd string) ([]byte, error)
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
}
