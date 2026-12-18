package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type relayEnvPair struct {
	mac          *replay
	remote       *replay
	now          time.Time
	failSSH      bool
	macAgents    string
	remoteAgents string
	sshCalls     []string
}

func (p *relayEnvPair) runLocal(rep *replay, paneID, agents string, args ...string) (int, string, string) {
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
		Runner: &pairRunner{pair: p, isMac: rep == p.mac, agents: agents},
		Now:    func() time.Time { return p.now },
	}
	return Run(context.Background(), args, env), out.String(), errOut.String()
}

type pairRunner struct {
	pair   *relayEnvPair
	isMac  bool
	agents string
}

func (r *pairRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	if name == "herdr" && len(args) >= 2 {
		switch args[0] + " " + args[1] {
		case "agent list":
			return []byte(r.agents), nil
		case "machine list":
			return []byte(`[{"label":"worker-box","target":"worker-box.internal","enabled":true}]`), nil
		case "pane read":
			return []byte(""), nil
		case "agent prompt":
			return []byte(`{"result":{"ok":true}}`), nil
		}
	}
	if name == "ssh" {
		if r.pair.failSSH {
			return nil, errors.New("ssh: Connection timed out")
		}
		remoteCmd := args[len(args)-1]
		r.pair.sshCalls = append(r.pair.sshCalls, remoteCmd)
		// Parse the herdarchy subcommand after "exec herdarchy ".
		idx := strings.Index(remoteCmd, "exec herdarchy ")
		if idx < 0 {
			return nil, errors.New("unexpected ssh cmd: " + remoteCmd)
		}
		sub := splitShellArgs(remoteCmd[idx+len("exec herdarchy "):])
		code, out, errOut := r.pair.runLocal(r.pair.remote, "", r.pair.remoteAgents, sub...)
		if code != ExitOK {
			return []byte(out), errors.New("remote exit: " + errOut)
		}
		return []byte(out), nil
	}
	return nil, errors.New("unexpected command: " + name + " " + strings.Join(args, " "))
}

// splitShellArgs decodes simple single-quoted shell tokens produced by shellQuote.
func splitShellArgs(s string) []string {
	var out []string
	var cur strings.Builder
	inQuote := false
	hasToken := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inQuote {
			if c == '\'' {
				inQuote = false
			} else {
				cur.WriteByte(c)
			}
			continue
		}
		if c == '\'' {
			inQuote = true
			hasToken = true
			continue
		}
		if c == ' ' || c == '\t' {
			if hasToken {
				out = append(out, cur.String())
				cur.Reset()
				hasToken = false
			}
			continue
		}
		hasToken = true
		cur.WriteByte(c)
	}
	if hasToken {
		out = append(out, cur.String())
	}
	return out
}

func TestCrossHostMailRelayEndToEnd(t *testing.T) {
	t0 := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)
	pair := &relayEnvPair{
		mac:    newReplay(t, clock, clock),
		remote: newReplay(t, clock, clock),
		now:    t0,
		macAgents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"working"}
		]}}`,
		remoteAgents: `{"result":{"agents":[
			{"name":"lead-remote","agent":"codex","pane_id":"w2:p1","tab_id":"w2:t1","workspace_id":"w2","agent_status":"idle"}
		]}}`,
	}

	// 1. Validation: --machine unknown, --machine with --to user, --machine with --re.
	if code, _, _ := pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "send", "--machine", "missing", "--to", "lead-remote", "--note", "hi"); code != ExitError {
		t.Fatalf("unknown machine exit=%d, want 1", code)
	}
	if code, _, _ := pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "send", "--machine", "worker-box", "--to", "user", "--ask", "hi"); code != ExitError {
		t.Fatalf("--machine with --to user exit=%d, want 1", code)
	}

	// 2. Mac meta sends an ask to lead-remote@worker-box over SSH.
	code, out, errOut := pair.runLocal(pair.mac, "w1:p1", pair.macAgents,
		"mail", "send", "--machine", "worker-box", "--to", "lead-remote",
		"--ask", "--due", "+30m", "--task", "T-7", "--json", "Run GPU eval")
	if code != ExitOK {
		t.Fatalf("remote mail send exit=%d, stderr=%s", code, errOut)
	}
	var sendResp struct {
		Outcome Outcome        `json:"outcome"`
		Data    remoteSendJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &sendResp); err != nil {
		t.Fatalf("decode sendResp: %v (%s)", err, out)
	}
	if !sendResp.Data.Delivered || sendResp.Data.RemoteMessageID == "" || sendResp.Data.Machine != "worker-box" {
		t.Fatalf("unexpected remoteSendJSON: %+v", sendResp.Data)
	}

	// 3. Mac mail sweep must NOT flag lead-remote as gone!
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sweep", "--json")
	if code != ExitOK {
		t.Fatalf("mac sweep exit=%d, stderr=%s", code, errOut)
	}
	if strings.Contains(out, `"cause":"gone"`) {
		t.Fatalf("mac sweep must not flag outbound-relayed remote role as gone: %s", out)
	}

	// 4. Offline SSH queues outbound locally (OutcomePartial / ExitTempFail), then sync-remotes flushes it!
	pair.failSSH = true
	code, out, _ = pair.runLocal(pair.mac, "w1:p1", pair.macAgents,
		"mail", "send", "--machine", "worker-box", "--to", "lead-remote", "--note", "--json", "Heads up")
	if code != ExitTempFail || !strings.Contains(out, `"delivered":false`) {
		t.Fatalf("offline remote send exit=%d out=%s", code, out)
	}
	pair.failSSH = false

	// 5. Remote lead-remote delivers the ask (simulated by hook/reply) and replies DONE to meta.
	pair.now = t0.Add(5 * time.Minute)
	code, _, errOut = pair.runLocal(pair.remote, "w2:p1", pair.remoteAgents,
		"mail", "reply", sendResp.Data.RemoteMessageID, "DONE GPU eval passed 99.1%")
	if code != ExitOK {
		t.Fatalf("remote reply exit=%d, stderr=%s", code, errOut)
	}
	// Also send a follow-up ask from remote lead-remote to meta.
	code, _, errOut = pair.runLocal(pair.remote, "w2:p1", pair.remoteAgents,
		"mail", "send", "--to", "meta", "--ask", "--due", "+15m", "Approve checkpoint upload?")
	if code != ExitOK {
		t.Fatalf("remote ask to meta exit=%d, stderr=%s", code, errOut)
	}

	// 6. Mac runs mail sync-remotes: flushes the 1 queued outbound note, imports 2 meta messages, acks 2 on remote!
	pair.now = t0.Add(6 * time.Minute)
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sync-remotes", "--json")
	if code != ExitOK {
		t.Fatalf("sync-remotes exit=%d, stderr=%s, out=%s", code, errOut, out)
	}
	var syncResp struct {
		Data syncRemotesJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &syncResp); err != nil {
		t.Fatalf("decode syncResp: %v (%s)", err, out)
	}
	if len(syncResp.Data.Machines) != 1 {
		t.Fatalf("machines = %+v, want 1", syncResp.Data.Machines)
	}
	m := syncResp.Data.Machines[0]
	if m.FlushedOutbound != 1 || m.Imported != 2 || m.Duplicates != 0 || m.Acked != 2 || m.Error != "" {
		t.Fatalf("unexpected sync result: %+v", m)
	}

	// 7. Second sync-remotes is a clean no-op (0 flushed, 0 imported, 0 acked).
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sync-remotes", "--json")
	if code != ExitOK {
		t.Fatalf("second sync-remotes exit=%d, stderr=%s", code, errOut)
	}
	if err := json.Unmarshal([]byte(out), &syncResp); err != nil {
		t.Fatalf("decode second syncResp: %v", err)
	}
	m2 := syncResp.Data.Machines[0]
	if m2.FlushedOutbound != 0 || m2.Imported != 0 || m2.Acked != 0 {
		t.Fatalf("expected no-op second sync, got %+v", m2)
	}

	// 8. Mac past_due must NOT fire for the original ask because the remote reply answered it!
	pair.now = t0.Add(45 * time.Minute)
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sweep", "--json")
	if code != ExitOK {
		t.Fatalf("later mac sweep exit=%d, stderr=%s", code, errOut)
	}
	if strings.Contains(out, sendResp.Data.Message.ID) {
		t.Fatalf("answered remote ask should not appear in sweep: %s", out)
	}
}
