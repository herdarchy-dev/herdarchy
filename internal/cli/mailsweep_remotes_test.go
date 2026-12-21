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

	"github.com/herdarchy-dev/herdarchy/internal/command"
)

type remoteSweepRunner struct {
	mu       sync.Mutex
	sshCalls [][]string
	machines string
	sshFn    func(target, remoteCmd string) ([]byte, error)
}

func (r *remoteSweepRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "herdr" && len(args) >= 2 && args[0] == "agent" && args[1] == "list" {
		return []byte(`{"result":{"agents":[]}}`), nil
	}
	if name == "herdr" && len(args) >= 3 && args[0] == "machine" && args[1] == "list" && args[2] == "--json" {
		return []byte(r.machines), nil
	}
	if name == "ssh" {
		r.mu.Lock()
		r.sshCalls = append(r.sshCalls, slices.Clone(args))
		r.mu.Unlock()
		sep := slices.Index(args, "--")
		if sep < 0 || sep+2 >= len(args) {
			return nil, errors.New("missing -- separator")
		}
		return r.sshFn(args[sep+1], args[sep+2])
	}
	return nil, errors.New("unexpected command: " + name)
}

func TestMailSweepRemotesMirrorsFeedsAndHardensSSH(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	home := r.home()
	feedsDir := filepath.Join(home, ".local", "state", "inbox", "feeds")
	if err := os.MkdirAll(feedsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	stalePath := filepath.Join(feedsDir, "herdarchy-mail-down-host.json")
	staleContent := `{"version":1,"source":"herdarchy-mail-down-host","writtenAt":42,"entries":[]}` + "\n"
	if err := os.WriteFile(stalePath, []byte(staleContent), 0o600); err != nil {
		t.Fatal(err)
	}

	runner := &remoteSweepRunner{
		machines: `[
			{"label":"gpu1","target":"gpu1","enabled":true},
			{"label":"gpu2","target":"gpu2","enabled":true},
			{"label":"gpu1","target":"gpu1-dup","enabled":true},
			{"label":"disabled-host","target":"disabled-host","enabled":false},
			{"label":"down-host","target":"down-host","enabled":true},
			{"label":"bad-exit","target":"bad-exit","enabled":true},
			{"label":"../evil","target":"evil","enabled":true},
			{"label":"opt-inject","target":"-oProxyCommand=evil","enabled":true}
		]`,
		sshFn: func(target, remoteCmd string) ([]byte, error) {
			if strings.Contains(remoteCmd, "mail export-relay --json") {
				if target == "down-host" {
					return nil, &command.ExitError{Name: "ssh", Code: 255, Stderr: "Connection timed out"}
				}
				return []byte(`{"schema_version":1,"command":"mail export-relay","outcome":"ok","data":{"messages":[]},"operation_id":null,"error":null}`), nil
			}
			switch target {
			case "gpu1":
				return []byte(`{"version":1,"source":"herdarchy-mail-gpu1","displayName":"Herdarchy (gpu1)","target":"asks","noExpiry":true,"staleAfterMs":240000,"writtenAt":1,"entries":[]}`), nil
			case "gpu2":
				return []byte(`{"version":1,"source":"herdarchy-mail-gpu2","displayName":"Herdarchy (gpu2)","target":"asks","noExpiry":true,"staleAfterMs":240000,"writtenAt":2,"entries":[{"key":"mail/sweep/herdr_unavailable","state":"working","title":"down","detail":"d","at":2}]}`), &command.ExitError{Name: "ssh", Code: ExitTempFail, Stderr: "partial"}
			case "down-host":
				return nil, &command.ExitError{Name: "ssh", Code: 255, Stderr: "Connection timed out"}
			case "bad-exit":
				return []byte(`{"version":1,"source":"herdarchy-mail-bad-exit","entries":[]}`), &command.ExitError{Name: "ssh", Code: 1}
			default:
				return nil, errors.New("unexpected target " + target)
			}
		},
	}

	var stdout, stderr bytes.Buffer
	env := Env{
		Stdout: &stdout,
		Stderr: &stderr,
		Getenv: func(k string) string {
			switch k {
			case "HOME":
				return home
			case "XDG_CONFIG_HOME":
				return r.configHome
			case "XDG_STATE_HOME":
				return r.stateHome
			}
			return ""
		},
		Runner: runner,
		Now:    func() time.Time { return time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC) },
	}
	code := Run(context.Background(), []string{"mail", "sweep", "--every", "2m", "--remotes"}, env)
	if code != ExitOK {
		t.Fatalf("exit=%d, want 0; stderr=%s", code, stderr.String())
	}

	// Verify SSH options and targets (deduplicated, unsafe skipped), and that
	// export-relay runs before remote mail sweep so meta-bound asks are synced first.
	var sweepTargets, relayTargets []string
	seenSweep := false
	for _, call := range runner.sshCalls {
		sep := slices.Index(call, "--")
		if sep < 0 {
			t.Fatalf("missing -- in ssh call: %v", call)
		}
		wantOpts := []string{
			"-o", "BatchMode=yes",
			"-o", "ConnectTimeout=15",
			"-o", "ControlMaster=no",
			"-o", "ControlPath=none",
			"-o", "ControlPersist=no",
		}
		if !slices.Equal(call[:sep], wantOpts) {
			t.Fatalf("ssh opts = %v, want %v", call[:sep], wantOpts)
		}
		target := call[sep+1]
		rcmd := call[sep+2]
		switch {
		case strings.Contains(rcmd, `PATH="${HOME}/.local/share/mise/shims:${HOME}/.local/bin${PATH:+:${PATH}}"; export PATH; exec herdarchy mail sweep --every '2m0s'`):
			seenSweep = true
			sweepTargets = append(sweepTargets, target)
		case strings.Contains(rcmd, `PATH="${HOME}/.local/share/mise/shims:${HOME}/.local/bin${PATH:+:${PATH}}"; export PATH; exec herdarchy mail export-relay --json`):
			if seenSweep {
				t.Fatalf("export-relay ran after remote mail sweep; must run before")
			}
			relayTargets = append(relayTargets, target)
		default:
			t.Fatalf("unexpected remote cmd: %s", rcmd)
		}
	}
	slices.Sort(sweepTargets)
	slices.Sort(relayTargets)
	wantTargets := []string{"bad-exit", "down-host", "gpu1", "gpu2"}
	if !slices.Equal(sweepTargets, wantTargets) {
		t.Fatalf("sweep targets = %v, want %v", sweepTargets, wantTargets)
	}
	if !slices.Equal(relayTargets, wantTargets) {
		t.Fatalf("relay targets = %v, want %v", relayTargets, wantTargets)
	}

	for _, name := range []string{"gpu1", "gpu2"} {
		p := filepath.Join(feedsDir, "herdarchy-mail-"+name+".json")
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("missing feed for %s: %v", name, err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 0600", name, info.Mode().Perm())
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if doc["source"] != "herdarchy-mail-"+name {
			t.Fatalf("%s source = %v", name, doc["source"])
		}
	}
	if _, err := os.Stat(filepath.Join(feedsDir, "herdarchy-mail-disabled-host.json")); !os.IsNotExist(err) {
		t.Fatalf("disabled-host should not be written")
	}
	if _, err := os.Stat(filepath.Join(feedsDir, "herdarchy-mail-bad-exit.json")); !os.IsNotExist(err) {
		t.Fatalf("bad-exit should not be written")
	}
	gotStale, err := os.ReadFile(stalePath)
	if err != nil || string(gotStale) != staleContent {
		t.Fatalf("down-host existing feed modified: got %q, err=%v", string(gotStale), err)
	}
	for _, wantErr := range []string{"unsafe machine label", "unsafe ssh target", "down-host:", "bad-exit:"} {
		if !strings.Contains(stderr.String(), wantErr) {
			t.Fatalf("stderr missing %q:\n%s", wantErr, stderr.String())
		}
	}
}

func TestMailSweepRemotesRejectsConflictingFlags(t *testing.T) {
	t.Parallel()
	r := newReplay(t, clock, clock)
	for _, args := range [][]string{
		{"mail", "sweep", "--remotes", "--print-feed"},
		{"mail", "sweep", "--remotes", "--source", "x"},
		{"mail", "sweep", "--remotes", "--display-name", "X"},
	} {
		if code := r.run(args...); code != ExitError {
			t.Fatalf("args %v: code=%d, want 1", args, code)
		}
	}
}
