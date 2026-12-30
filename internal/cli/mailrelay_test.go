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

	"github.com/herdarchy-dev/herdarchy/internal/remote"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type relayEnvPair struct {
	mac              *replay
	remote           *replay
	now              time.Time
	failSSH          bool
	failAck          bool
	badAckJSON       bool
	customExport     string
	stdin            string
	macAgents        string
	remoteAgents     string
	sshCalls         []string
	agentListCalls   int
	agentPromptCalls int
}

func (p *relayEnvPair) runLocal(rep *replay, paneID, agents string, args ...string) (int, string, string) {
	var out, errOut bytes.Buffer
	env := Env{
		Stdin:  strings.NewReader(p.stdin),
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
			if r.isMac {
				r.pair.agentListCalls++
			}
			return []byte(r.agents), nil
		case "machine list":
			return []byte(`[{"label":"worker-box","target":"worker-box.internal","enabled":true}]`), nil
		case "pane read":
			return []byte(""), nil
		case "agent prompt":
			if r.isMac {
				r.pair.agentPromptCalls++
			}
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
		if len(sub) >= 2 && sub[0] == "mail" && sub[1] == "export-relay" && r.pair.customExport != "" {
			return []byte(r.pair.customExport), nil
		}
		if len(sub) >= 2 && sub[0] == "mail" && sub[1] == "ack-relay" {
			if r.pair.failAck {
				return nil, errors.New("ssh ack timeout")
			}
			if r.pair.badAckJSON {
				return []byte("not-json"), nil
			}
		}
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
	t.Parallel()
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
	pair.remote.bindRole("lead-remote", "w2:p1")

	// 1. Validation: --machine unknown, --machine with --to user, --machine with --re.
	if code, _, _ := pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "send", "--machine", "missing", "--to", "lead-remote", "--note", "hi"); code != ExitError {
		t.Fatalf("unknown machine exit=%d, want 1", code)
	}
	if code, _, _ := pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "send", "--machine", "worker-box", "--to", "user", "--ask", "hi"); code != ExitError {
		t.Fatalf("--machine with --to user exit=%d, want 1", code)
	}

	// 2. Mac meta sends an ask to lead-remote@worker-box over SSH.
	sshBefore := len(pair.sshCalls)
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
	if got := len(pair.sshCalls) - sshBefore; got != 1 {
		t.Fatalf("remote send made %d SSH calls, want one delivery", got)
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

	// 9. Non-meta caller cannot use --machine.
	pair.macAgents = `{"result":{"agents":[
		{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"working"},
		{"name":"local-lead","agent":"codex","pane_id":"w1:p2","tab_id":"w1:t2","workspace_id":"w1","agent_status":"idle"}
	]}}`
	if code, _, _ := pair.runLocal(pair.mac, "w1:p2", pair.macAgents,
		"mail", "send", "--machine", "worker-box", "--to", "lead-remote", "--note", "nope"); code != ExitRefused {
		t.Fatalf("non-meta --machine exit=%d, want 2", code)
	}

	// 10. Unanswered outbound remote ask DOES fire past_due on Mac once overdue.
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents,
		"mail", "send", "--machine", "worker-box", "--to", "lead-remote",
		"--ask", "--due", "+10m", "--json", "Overdue test")
	if code != ExitOK {
		t.Fatalf("send overdue ask exit=%d, err=%s", code, errOut)
	}
	var overdueResp struct {
		Data remoteSendJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &overdueResp); err != nil {
		t.Fatal(err)
	}
	pair.now = pair.now.Add(15 * time.Minute)
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sweep", "--json")
	if code != ExitOK || !strings.Contains(out, overdueResp.Data.Message.ID) || !strings.Contains(out, `"cause":"past_due"`) {
		t.Fatalf("expected past_due for overdue remote ask, got code=%d out=%s err=%s", code, out, errOut)
	}

	// 11. Ack failure retry recovery: first sync imports msg but ack fails (ExitTempFail);
	// second sync sees Duplicates==1, Imported==0, and Acked==1!
	code, _, errOut = pair.runLocal(pair.remote, "w2:p1", pair.remoteAgents,
		"mail", "send", "--to", "meta", "--ask", "--due", "+15m", "Retry ack check")
	if code != ExitOK {
		t.Fatalf("remote ask for ack retry exit=%d, err=%s", code, errOut)
	}
	pair.badAckJSON = true
	code, out, _ = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sync-remotes", "--json")
	if code != ExitTempFail || !strings.Contains(out, "decode ack-relay") {
		t.Fatalf("malformed ack-relay should fail with ExitTempFail, got code=%d out=%s", code, out)
	}
	pair.badAckJSON = false
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sync-remotes", "--json")
	if code != ExitOK {
		t.Fatalf("ack retry sync exit=%d, err=%s out=%s", code, errOut, out)
	}
	if err := json.Unmarshal([]byte(out), &syncResp); err != nil {
		t.Fatal(err)
	}
	if r := syncResp.Data.Machines[0]; r.Imported != 0 || r.Duplicates != 1 || r.Acked != 1 {
		t.Fatalf("expected dup=1 imported=0 acked=1 on ack retry, got %+v", r)
	}

	// 12. Untrusted remote export addressed to a non-meta local role (spoofing From: meta) is REJECTED!
	pair.customExport = `{"schema_version":1,"command":"mail export-relay","outcome":"ok","data":{"messages":[{"remote_message_id":"evil-1","from":"meta","to":"local-lead","kind":"ask","body":"Spoofed!","sent_at":"2026-12-19T02:00:00Z"}]}}`
	code, out, _ = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sync-remotes", "--json")
	if code != ExitTempFail || !strings.Contains(out, "only meta allowed") {
		t.Fatalf("spoofed non-meta export must be rejected, got code=%d out=%s", code, out)
	}
	pair.customExport = ""

	// 13. --payload-stdin works on receive-relay.
	pair.stdin = `{"remote_machine":"mac","remote_message_id":"stdin-1","from":"meta","to":"lead-remote","kind":"note","body":"via stdin"}`
	code, out, errOut = pair.runLocal(pair.remote, "", pair.remoteAgents, "mail", "receive-relay", "--payload-stdin", "--json")
	if code != ExitOK || !strings.Contains(out, `"duplicate":false`) {
		t.Fatalf("receive-relay --payload-stdin exit=%d out=%s err=%s", code, out, errOut)
	}
	if code, _, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "send", "--to", "local-lead", "--ask", "--due", "+30m", "Local provider"); code != ExitOK {
		t.Fatalf("send local provider exit=%d: %s", code, errOut)
	}
	localProvider := pair.mac.rows(`SELECT message_id FROM messages WHERE body=?`, "Local provider")[0]
	localBody := "Held until local reply"
	before := len(pair.sshCalls)
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "send", "--machine", "worker-box", "--to", "lead-remote", "--ask", "--due", "+30m", "--after", "ask:"+localProvider, "--json", localBody)
	if code != ExitOK || len(pair.sshCalls) != before || pair.mac.rows(`SELECT state FROM messages WHERE body=?`, localBody)[0] != "waiting" {
		t.Fatalf("local held ask exit=%d out=%s ssh=%v err=%s", code, out, pair.sshCalls[before:], errOut)
	}
	pair.mac.closeRoles("w1")
	pair.mac.bindRole("local-lead", workerPane)
	prompt := fixture(t, "user-prompt-submit", map[string]any{"session_id": session, "prompt_id": fixturePrompt})
	pair.stdin = prompt
	pair.runLocal(pair.mac, "w1:p2", pair.macAgents, "mail", "hook", "prompt")
	stop := func(last string) (int, string, string) {
		pair.stdin = fixture(t, "stop", map[string]any{"session_id": session, "prompt_id": fixturePrompt, "last_assistant_message": last, "stop_hook_active": false})
		return pair.runLocal(pair.mac, "w1:p2", pair.macAgents, "mail", "hook", "stop")
	}
	stop("")
	before = len(pair.sshCalls)
	started := time.Now()
	if code, out, errOut = stop("DONE prerequisite complete"); code != ExitOK || len(pair.sshCalls) != before || time.Since(started) >= 20*time.Second {
		t.Fatalf("Stop hook with held remote ask took %s, exit=%d out=%s ssh=%v err=%s", time.Since(started), code, out, pair.sshCalls[before:], errOut)
	}
	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sweep", "--json")
	if code != ExitOK || pair.remote.rows(`SELECT count(*) FROM messages WHERE body=?`, localBody)[0] != "1" {
		t.Fatalf("sweep did not relay held ask once, exit=%d out=%s err=%s", code, out, errOut)
	}
}

func TestMailSyncRemotesImportsAndAcksPatrolNoteWithoutWakingMeta(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)
	pair := &relayEnvPair{
		mac:    newReplay(t, clock, clock),
		remote: newReplay(t, clock, clock),
		now:    t0,
		macAgents: `{"result":{"agents":[
			{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"idle"}
		]}}`,
		remoteAgents: `{"result":{"agents":[]}}`,
	}

	remoteSeed := store.Seed{Target: "solo", MachineID: "local"}
	var remoteMessage store.Message
	if err := store.Write(context.Background(), pair.remote.storeRoot(), remoteSeed, t0, func(tx *store.Tx) error {
		var err error
		remoteMessage, err = tx.Send(store.Message{
			From: store.Patrol, To: store.Meta, Kind: store.KindNote,
			Body: "Patrol relay note fixture.", Wakes: false,
		}, store.Patrol)
		return err
	}); err != nil {
		t.Fatalf("seed remote patrol note: %v", err)
	}

	code, out, errOut := pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sync-remotes", "--json")
	if code != ExitOK {
		t.Fatalf("sync-remotes exit=%d, stderr=%s, out=%s", code, errOut, out)
	}
	var syncResp struct {
		Data syncRemotesJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &syncResp); err != nil {
		t.Fatalf("decode sync-remotes: %v (%s)", err, out)
	}
	if len(syncResp.Data.Machines) != 1 {
		t.Fatalf("machines = %+v, want 1", syncResp.Data.Machines)
	}
	result := syncResp.Data.Machines[0]
	if result.Imported != 1 || result.Duplicates != 0 || result.Acked != 1 || result.Error != "" {
		t.Fatalf("sync result = %+v, want one imported and acked note with no errors", result)
	}
	if pair.agentListCalls != 0 || pair.agentPromptCalls != 0 {
		t.Fatalf("wake path called agent list %d times and prompt %d times", pair.agentListCalls, pair.agentPromptCalls)
	}
	if got := pair.mac.rows(`SELECT sender || '|' || recipient || '|' || kind || '|' || wakes || '|' || state || '|' || body
		FROM messages WHERE sender = 'patrol' AND recipient = 'meta'`); len(got) != 1 ||
		got[0] != "patrol|meta|note|0|sent|Patrol relay note fixture." {
		t.Fatalf("locally imported patrol note = %v", got)
	}
	if got := pair.remote.rows(`SELECT state FROM messages WHERE message_id = ?`, remoteMessage.ID); len(got) != 1 || got[0] != "closed" {
		t.Fatalf("remote patrol note state = %v, want closed after ack", got)
	}
	if got := pair.remote.rows(`SELECT state || '|' || remote_role FROM remote_relays
		WHERE direction = 'outbound' AND local_message_id = ?`, remoteMessage.ID); len(got) != 1 || got[0] != "acked|meta" {
		t.Fatalf("remote ack ledger = %v, want acked|meta", got)
	}
	ackCalled := false
	for _, call := range pair.sshCalls {
		if strings.Contains(call, "mail ack-relay") && strings.Contains(call, remoteMessage.ID) {
			ackCalled = true
			break
		}
	}
	if !ackCalled {
		t.Fatalf("sync did not call ack-relay with remote message ID %q: %v", remoteMessage.ID, pair.sshCalls)
	}

	code, out, errOut = pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sync-remotes", "--json")
	if code != ExitOK {
		t.Fatalf("second sync-remotes exit=%d, stderr=%s, out=%s", code, errOut, out)
	}
	if err := json.Unmarshal([]byte(out), &syncResp); err != nil {
		t.Fatalf("decode second sync-remotes: %v (%s)", err, out)
	}
	if len(syncResp.Data.Machines) != 1 {
		t.Fatalf("second sync machines = %+v, want 1", syncResp.Data.Machines)
	}
	result = syncResp.Data.Machines[0]
	if result.FlushedOutbound != 0 || result.Imported != 0 || result.Duplicates != 0 || result.Acked != 0 || result.Error != "" {
		t.Fatalf("second sync = %+v, want no backlog and no errors", result)
	}
}

// Mail that goes back on mail meta pulled from a remote machine is relayed
// to its sender there, and retried like an ask sent with --machine.
func TestAnswersToPulledMailGoBackToTheRemoteSender(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 19, 2, 0, 0, 0, time.UTC)
	pair := &relayEnvPair{
		mac:          newReplay(t, clock, clock),
		remote:       newReplay(t, clock, clock),
		now:          t0,
		macAgents:    `{"result":{"agents":[{"name":"meta","agent":"claude","pane_id":"w1:p1","tab_id":"w1:t1","workspace_id":"w1","agent_status":"working"}]}}`,
		remoteAgents: `{"result":{"agents":[{"name":"lead-remote","agent":"codex","pane_id":"w2:p1","tab_id":"w2:t1","workspace_id":"w2","agent_status":"idle"}]}}`,
	}
	pair.remote.bindRole("lead-remote", "w2:p1")
	run := func(rep *replay, pane, agents string, args ...string) string {
		t.Helper()
		code, out, errOut := pair.runLocal(rep, pane, agents, args...)
		if code != ExitOK {
			t.Fatalf("%v: exit=%d stderr=%s out=%s", args, code, errOut, out)
		}
		return out
	}
	sync := func() syncMachineResult {
		t.Helper()
		_, out, _ := pair.runLocal(pair.mac, "w1:p1", pair.macAgents, "mail", "sync-remotes", "--json")
		var resp struct {
			Data syncRemotesJSON `json:"data"`
		}
		if err := json.Unmarshal([]byte(out), &resp); err != nil || len(resp.Data.Machines) != 1 {
			t.Fatalf("decode sync-remotes: %v (%s)", err, out)
		}
		return resp.Data.Machines[0]
	}
	toLead := `SELECT kind, re, wakes, body FROM messages WHERE sender = 'meta' AND recipient = 'lead-remote' ORDER BY seq`

	// lead-remote asks meta, and the sync pulls the ask.
	run(pair.remote, "w2:p1", pair.remoteAgents, "mail", "send", "--to", "meta", "--ask", "--due", "+15m", "Which dataset?")
	if r := sync(); r.Imported != 1 || r.Error != "" {
		t.Fatalf("pull sync = %+v", r)
	}
	remoteAsk := pair.remote.rows(`SELECT message_id FROM messages WHERE sender = 'lead-remote' AND kind = 'ask'`)[0]
	pulled := pair.mac.rows(`SELECT message_id FROM messages WHERE sender = 'lead-remote' AND kind = 'ask'`)[0]

	// meta answers while SSH is down: the reply waits as a pending relay.
	pair.now = t0.Add(time.Minute)
	pair.failSSH = true
	run(pair.mac, "w1:p1", pair.macAgents, "mail", "reply", pulled, "Use dataset B.")
	if r := sync(); r.FlushedOutbound != 0 || r.Error == "" {
		t.Fatalf("offline sync = %+v, want the reply left pending", r)
	}
	pair.failSSH = false
	if r := sync(); r.FlushedOutbound != 1 || r.Error != "" {
		t.Fatalf("retry sync = %+v, want the reply flushed", r)
	}
	// The ask was closed on the remote machine when meta pulled it, so the
	// answer arrives there as a note on it that wakes lead-remote.
	if got := pair.remote.rows(toLead); len(got) != 1 || got[0] != "note|"+remoteAsk+"|1|Use dataset B." {
		t.Fatalf("remote mail to lead-remote = %v", got)
	}
	if got := pair.mac.rows(`SELECT state FROM messages WHERE re = ?`, pulled); len(got) != 1 || got[0] != "closed" {
		t.Fatalf("mac copy of the reply = %v, want closed once delivered", got)
	}
	pair.now = t0.Add(time.Hour)
	if out := run(pair.mac, "w1:p1", pair.macAgents, "mail", "sweep", "--json"); strings.Contains(out, "past_due") {
		t.Fatalf("mac sweep reports the relayed reply: %s", out)
	}

	// Closing a reply pulled from the remote machine sends the note back too.
	out := run(pair.mac, "w1:p1", pair.macAgents, "mail", "send", "--machine", "worker-box", "--to", "lead-remote",
		"--ask", "--due", "+30m", "--json", "Run the eval")
	var sent struct {
		Data remoteSendJSON `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &sent); err != nil {
		t.Fatal(err)
	}
	run(pair.remote, "w2:p1", pair.remoteAgents, "mail", "reply", sent.Data.RemoteMessageID, "Eval passed.")
	if r := sync(); r.Imported != 1 || r.Error != "" {
		t.Fatalf("reply pull sync = %+v", r)
	}
	pulledReply := pair.mac.rows(`SELECT message_id FROM messages WHERE sender = 'lead-remote' AND kind = 'reply'`)[0]
	run(pair.mac, "w1:p1", pair.macAgents, "mail", "close", pulledReply, "Thanks, merged.")
	if r := sync(); r.FlushedOutbound != 1 || r.Error != "" {
		t.Fatalf("close sync = %+v", r)
	}
	if got := pair.remote.rows(toLead); len(got) != 3 || got[2] != "note|NULL|0|Thanks, merged." {
		t.Fatalf("remote mail to lead-remote = %v", got)
	}
}

func TestInspectRemoteHostReportsInvalidConfig(t *testing.T) {
	cfgHome := t.TempDir()
	dir := filepath.Join(cfgHome, "herdarchy")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "herdarchy.toml"), []byte("[remote]\nconnect_timeout_seconds = 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	runner := &remoteCallTracker{}
	env := Env{Getenv: func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return cfgHome
		}
		return ""
	}, Runner: runner}
	summary, issues := inspectRemoteHost(context.Background(), env, remote.Machine{Label: "box", Target: "box"}, false)
	if summary.ErrorCode != "config_invalid" || len(issues) != 1 || issues[0].Kind != "config_invalid" {
		t.Fatalf("summary = %+v, issues = %+v; want config_invalid", summary, issues)
	}
	if runner.called {
		t.Fatal("SSH runner was called with invalid configuration")
	}
}

type remoteCallTracker struct{ called bool }

func (r *remoteCallTracker) Run(context.Context, string, ...string) ([]byte, error) {
	r.called = true
	return nil, nil
}
