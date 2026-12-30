package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/remote"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const (
	remoteRelayTimeout = 15 * time.Second
	maxRelayPayloadB64 = 65536
	ackRelayBatchSize  = 100
)

// relayPayload is one message carried over SSH. ReRemoteID is the
// receiver's ID of the mail, pulled from the receiver, that the message goes
// back on.
type relayPayload struct {
	RemoteMachine   string  `json:"remote_machine"`
	RemoteMessageID string  `json:"remote_message_id"`
	From            string  `json:"from"`
	To              string  `json:"to"`
	Kind            string  `json:"kind"`
	ReRemoteID      string  `json:"re_remote_id,omitempty"`
	TaskID          string  `json:"task_id,omitempty"`
	Body            string  `json:"body"`
	Due             *string `json:"due,omitempty"`
}

type receiveRelayJSON struct {
	Message   messageJSON `json:"message"`
	Duplicate bool        `json:"duplicate"`
}

type exportRelayJSON struct {
	Messages []store.ExportedRelayMessage `json:"messages"`
}

type ackRelayJSON struct {
	Acked int `json:"acked"`
}

type syncMachineResult struct {
	Machine         string `json:"machine"`
	FlushedOutbound int    `json:"flushed_outbound"`
	Imported        int    `json:"imported"`
	Duplicates      int    `json:"duplicates"`
	Acked           int    `json:"acked"`
	Error           string `json:"error,omitempty"`
}

type syncRemotesJSON struct {
	Machines []syncMachineResult `json:"machines"`
}

type remoteSendJSON struct {
	Message         messageJSON `json:"message"`
	Machine         string      `json:"machine"`
	RelayID         string      `json:"relay_id"`
	RemoteMessageID string      `json:"remote_message_id,omitempty"`
	Delivered       bool        `json:"delivered"`
}

func safeRelayToken(s string) bool {
	if s == "" || s[0] == '-' || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func encodeRelayPayload(p relayPayload) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	b64 := base64.StdEncoding.EncodeToString(raw)
	if len(b64) > maxRelayPayloadB64 {
		return "", fmt.Errorf("relay payload exceeds maximum size (%d > %d bytes)", len(b64), maxRelayPayloadB64)
	}
	return b64, nil
}

func findRemoteMachine(ctx context.Context, env Env, label string) (remote.Machine, *failure) {
	if !remote.ValidLabel(label) {
		return remote.Machine{}, &failure{
			code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("invalid --machine %q", label),
			next:    "Pass a machine label listed by 'herdr machine list --json'.",
		}
	}
	machines, err := remote.ListMachinesStrict(ctx, env.Runner, env.Stderr)
	if err != nil {
		return remote.Machine{}, &failure{
			code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
			message: err.Error(),
			next:    "Verify 'herdr machine list --json' succeeds and retry.",
		}
	}
	for _, m := range machines {
		if m.Label == label {
			return m, nil
		}
	}
	return remote.Machine{}, &failure{
		code: "invalid_invocation", scope: "cli", exit: ExitError,
		message: fmt.Sprintf("remote machine %q is not registered or not enabled in herdr", label),
		next:    "Run 'herdr machine list --json' to see enabled remote machines.",
	}
}

func deliverPayloadOverSSH(ctx context.Context, env Env, target string, p relayPayload) (string, error) {
	b64, err := encodeRelayPayload(p)
	if err != nil {
		return "", err
	}
	remoteCmd := remote.PathSetup + " mail receive-relay --payload-b64 " + shellQuote(b64) + " --json"
	out, err := remote.RunSSH(ctx, env.Runner, env.Getenv, target, remoteCmd, remoteRelayTimeout)
	if err != nil {
		return "", err
	}
	var resp struct {
		Outcome Outcome          `json:"outcome"`
		Data    receiveRelayJSON `json:"data"`
		Error   *ErrorInfo       `json:"error"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return "", fmt.Errorf("decode remote receive-relay response: %v", err)
	}
	if resp.Outcome != OutcomeOK {
		if resp.Error != nil {
			return "", fmt.Errorf("remote rejected relay (%s): %s", resp.Error.Code, resp.Error.Message)
		}
		return "", errors.New("remote receive-relay returned non-ok outcome")
	}
	if !safeRelayToken(resp.Data.Message.ID) {
		return "", fmt.Errorf("remote receive-relay returned invalid message id %q", resp.Data.Message.ID)
	}
	return resp.Data.Message.ID, nil
}

func runMailSendRemote(ctx context.Context, env Env, d deployment, from, machine string, a mailSendArgs, body string, asJSON bool) int {
	r := reply{command: "mail send", outcome: OutcomeError}
	if from != store.Meta {
		r.failure = &failure{
			code: store.CodeHierarchyRefused, scope: "hierarchy", exit: ExitRefused,
			message: fmt.Sprintf("only %s may send cross-host mail with --machine (caller is %q)", store.Meta, from),
			next:    "Report to your local parent role; meta coordinates cross-host mail.",
		}
		return report(env, asJSON, r)
	}
	rm, f := findRemoteMachine(ctx, env, machine)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}

	now := env.Now()
	m := store.Message{From: from, To: a.to, Kind: a.kind, TaskID: a.taskID, Body: body}
	if a.kind == store.KindAsk && a.due != "" {
		at, _ := parseDue(a.due, now)
		if len(a.after) > 0 {
			m.Prerequisites, m.DueAfterSec = a.after, dueAfterSeconds(at, now)
		} else {
			m.Due = &at
		}
	}

	// Pre-flight size check before touching the local store.
	preview := relayPayload{
		RemoteMachine:   d.seed().MachineID,
		RemoteMessageID: "00000000-0000-0000-0000-000000000000",
		From:            m.From,
		To:              m.To,
		Kind:            m.Kind,
		TaskID:          m.TaskID,
		Body:            m.Body,
	}
	previewDue := m.Due
	if previewDue == nil && m.DueAfterSec > 0 {
		at := now.Add(time.Duration(m.DueAfterSec) * time.Second)
		previewDue = &at
	}
	if previewDue != nil {
		ds := store.Stamp(*previewDue)
		preview.Due = &ds
	}
	if _, err := encodeRelayPayload(preview); err != nil {
		r.failure = &failure{
			code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: err.Error(),
			next:    "Shorten the message body or place large content in a shared file/commit.",
		}
		return report(env, asJSON, r)
	}

	var sent store.Message
	var unblockedAsks []store.Message
	var waking []string
	var relay store.RelayRecord
	var taskStatus string
	caps := staticProfileCaps(d)
	err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		var werr error
		sent, werr = tx.Send(m, "mail send")
		if werr != nil {
			return werr
		}
		relay, werr = tx.RecordOutboundRelay(rm.Label, sent.To, sent.ID)
		if werr != nil {
			return werr
		}
		if err := tx.EvaluateSlots("mail send", caps); err != nil {
			return err
		}
		updated, werr := tx.Message(sent.ID)
		if werr != nil {
			return werr
		}
		sent.State, sent.Due = updated.State, updated.Due
		if sent.Kind == store.KindAsk && sent.State != store.StateWaiting && sent.TaskID != "" {
			taskStatus = taskStatusWorking
		}
		unblockedAsks = tx.UnblockedAsks()
		waking = tx.WakingRecipients()
		return nil
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	unblockedAsks = slices.DeleteFunc(unblockedAsks, func(ask store.Message) bool { return ask.ID == sent.ID })
	if len(unblockedAsks) > 0 {
		notifyUnblockedTasks(ctx, env, d.taskCommand, unblockedAsks)
		targets := make(map[string]bool, len(waking))
		for _, role := range waking {
			targets[role] = true
		}
		nudgeRoles(ctx, env, d, nil, targets)
		flushOutboundRelays(ctx, env, d, unblockedAsks)
	}
	if sent.State == store.StateWaiting {
		r.outcome, r.data = OutcomeOK, remoteSendJSON{Message: toMessageJSON(sent), Machine: rm.Label, RelayID: relay.RelayID}
		r.human = func(w io.Writer) error {
			_, err := fmt.Fprintf(w, "queued ask %s for %s@%s; waiting for prerequisites\n", sent.ID, sent.To, rm.Label)
			return err
		}
		return report(env, asJSON, r)
	}

	notifyTask(ctx, env, d.taskCommand, taskStatus, &sent)

	payload := relayPayload{
		RemoteMachine:   d.seed().MachineID,
		RemoteMessageID: sent.ID,
		From:            sent.From,
		To:              sent.To,
		Kind:            sent.Kind,
		TaskID:          sent.TaskID,
		Body:            sent.Body,
	}
	if sent.Due != nil {
		ds := store.Stamp(*sent.Due)
		payload.Due = &ds
	}

	remoteMsgID, sshErr := deliverPayloadOverSSH(ctx, env, rm.Target, payload)
	if sshErr != nil {
		data := remoteSendJSON{
			Message:   toMessageJSON(sent),
			Machine:   rm.Label,
			RelayID:   relay.RelayID,
			Delivered: false,
		}
		r.outcome = OutcomePartial
		r.data = data
		r.failure = &failure{
			code:    "relay_delivery_pending",
			scope:   "ssh",
			exit:    ExitTempFail,
			message: fmt.Sprintf("queued locally as %s; SSH delivery to %s failed: %v", sent.ID, rm.Label, sshErr),
			next:    "Check SSH connectivity and run 'herdarchy mail sync-remotes --machine " + rm.Label + "' to retry delivery idempotently.",
		}
		r.human = func(w io.Writer) error {
			_, err := fmt.Fprintf(w, "queued %s %s to %s@%s (pending SSH retry)\n", sent.Kind, sent.ID, sent.To, rm.Label)
			return err
		}
		return report(env, asJSON, r)
	}

	if err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		return tx.MarkOutboundRelayDelivered(relay.RelayID, remoteMsgID, "mail send")
	}); err != nil {
		data := remoteSendJSON{
			Message:         toMessageJSON(sent),
			Machine:         rm.Label,
			RelayID:         relay.RelayID,
			RemoteMessageID: remoteMsgID,
			Delivered:       true,
		}
		r.outcome = OutcomePartial
		r.data = data
		r.failure = storeFailure(err)
		r.human = func(w io.Writer) error {
			_, herr := fmt.Fprintf(w, "delivered %s %s to %s@%s (remote %s), but failed to update local relay state\n",
				sent.Kind, sent.ID, sent.To, rm.Label, remoteMsgID)
			return herr
		}
		return report(env, asJSON, r)
	}
	sent.State = store.StateDelivered

	data := remoteSendJSON{
		Message:         toMessageJSON(sent),
		Machine:         rm.Label,
		RelayID:         relay.RelayID,
		RemoteMessageID: remoteMsgID,
		Delivered:       true,
	}
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "sent %s %s from %s to %s@%s (remote %s)\n",
			sent.Kind, sent.ID, sent.From, sent.To, rm.Label, remoteMsgID)
		return err
	}
	return report(env, asJSON, r)
}

func newMailReceiveRelayCmd(env Env) *cobra.Command {
	var payloadB64 string
	var payloadStdin bool
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "receive-relay (--payload-b64 BASE64 | --payload-stdin)",
		Short: "Idempotently ingest a cross-host message delivered over SSH",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runMailReceiveRelay(cmd.Context(), env, payloadB64, payloadStdin, asJSON))
		},
	}
	cmd.Flags().StringVar(&payloadB64, "payload-b64", "", "base64-encoded JSON relay payload")
	cmd.Flags().BoolVar(&payloadStdin, "payload-stdin", false, "read JSON relay payload from stdin")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.MarkFlagsMutuallyExclusive("payload-b64", "payload-stdin")
	cmd.MarkFlagsOneRequired("payload-b64", "payload-stdin")
	return writesResult(cmd)
}

func runMailReceiveRelay(ctx context.Context, env Env, payloadB64 string, payloadStdin, asJSON bool) int {
	r := reply{command: "mail receive-relay", outcome: OutcomeError}
	var raw []byte
	if payloadStdin {
		if env.Stdin == nil {
			r.failure = &failure{code: "input_unreadable", scope: "cli", exit: ExitError,
				message: "stdin is not readable",
				next:    "Provide a JSON relay payload on stdin or use --payload-b64."}
			return report(env, asJSON, r)
		}
		var err error
		raw, err = io.ReadAll(io.LimitReader(env.Stdin, maxRelayPayloadB64+1))
		if err != nil {
			r.failure = &failure{code: "input_unreadable", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("read stdin payload: %v", err),
				next:    "Provide a valid JSON relay payload on stdin."}
			return report(env, asJSON, r)
		}
		if len(raw) > maxRelayPayloadB64 {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "stdin relay payload exceeds maximum size",
				next:    "Keep relay payloads under 64 KiB."}
			return report(env, asJSON, r)
		}
	} else {
		if len(payloadB64) > maxRelayPayloadB64 {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: "base64 relay payload exceeds maximum size",
				next:    "Keep relay payloads under 64 KiB."}
			return report(env, asJSON, r)
		}
		var err error
		raw, err = base64.StdEncoding.DecodeString(payloadB64)
		if err != nil {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("decode --payload-b64: %v", err),
				next:    "Pass valid standard base64 JSON."}
			return report(env, asJSON, r)
		}
	}

	var p relayPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("decode relay payload JSON: %v", err),
			next:    "Pass valid JSON matching the relay payload schema."}
		return report(env, asJSON, r)
	}
	if !safeRelayToken(p.RemoteMachine) || !safeRelayToken(p.RemoteMessageID) {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: "relay payload has invalid remote_machine or remote_message_id",
			next:    "Provide non-empty remote_machine and remote_message_id tokens without whitespace or control characters."}
		return report(env, asJSON, r)
	}
	if p.ReRemoteID != "" && !safeRelayToken(p.ReRemoteID) {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: "relay payload has invalid re_remote_id",
			next:    "Provide a valid re_remote_id token or omit it."}
		return report(env, asJSON, r)
	}
	var due *time.Time
	if p.Due != nil && strings.TrimSpace(*p.Due) != "" {
		t, err := time.Parse(time.RFC3339Nano, *p.Due)
		if err != nil {
			r.failure = &failure{code: store.CodeMailDue, scope: "mail", exit: ExitRefused,
				message: fmt.Sprintf("invalid due timestamp %q: %v", *p.Due, err),
				next:    "Pass an RFC 3339 timestamp."}
			return report(env, asJSON, r)
		}
		due = &t
	}

	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}

	var msg store.Message
	var dup bool
	err := writeAndWake(ctx, env, d, env.Now(), wakeOpts{}, func(tx *store.Tx) error {
		var werr error
		msg, dup, werr = tx.ReceiveInboundRelay(store.InboundRelayInput{
			RemoteMachine:   p.RemoteMachine,
			RemoteMessageID: p.RemoteMessageID,
			From:            p.From,
			To:              p.To,
			Kind:            p.Kind,
			ReRemoteID:      p.ReRemoteID,
			TaskID:          p.TaskID,
			Body:            p.Body,
			Due:             due,
		}, "mail receive-relay")
		return werr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}

	data := receiveRelayJSON{Message: toMessageJSON(msg), Duplicate: dup}
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		status := "received"
		if dup {
			status = "duplicate"
		}
		_, err := fmt.Fprintf(w, "%s %s %s from %s@%s to %s\n", status, msg.Kind, msg.ID, msg.From, p.RemoteMachine, msg.To)
		return err
	}
	return report(env, asJSON, r)
}

func newMailExportRelayCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "export-relay",
		Short: "Export unread messages addressed to meta for SSH pull sync",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runMailExportRelay(cmd.Context(), env, asJSON))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runMailExportRelay(ctx context.Context, env Env, asJSON bool) int {
	r := reply{command: "mail export-relay", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var msgs []store.ExportedRelayMessage
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		msgs, err = s.ExportPendingForMeta()
		return err
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, exportRelayJSON{Messages: msgs}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "%d message(s) pending export for meta\n", len(msgs))
		return err
	}
	return report(env, asJSON, r)
}

func newMailAckRelayCmd(env Env) *cobra.Command {
	var machine string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "ack-relay --machine LABEL MESSAGE_ID...",
		Short: "Acknowledge exported meta-bound messages after the coordinator has stored them",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runMailAckRelay(cmd.Context(), env, machine, args, asJSON))
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "", "coordinator machine identifier acknowledging receipt")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	_ = cmd.MarkFlagRequired("machine")
	return writesResult(cmd)
}

func runMailAckRelay(ctx context.Context, env Env, machine string, ids []string, asJSON bool) int {
	r := reply{command: "mail ack-relay", outcome: OutcomeError}
	if !safeRelayToken(machine) {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("invalid --machine %q", machine),
			next:    "Pass a valid coordinator machine identifier."}
		return report(env, asJSON, r)
	}
	for _, id := range ids {
		if !safeRelayToken(id) {
			r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
				message: fmt.Sprintf("invalid message id %q", id),
				next:    "Pass valid message IDs returned by export-relay."}
			return report(env, asJSON, r)
		}
	}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var acked int
	if err := writeAndWake(ctx, env, d, env.Now(), wakeOpts{}, func(tx *store.Tx) error {
		var err error
		acked, err = tx.AckExportedToMeta(machine, ids, "mail ack-relay")
		return err
	}); err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	r.outcome, r.data = OutcomeOK, ackRelayJSON{Acked: acked}
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "acked %d message(s)\n", acked)
		return err
	}
	return report(env, asJSON, r)
}

func newMailSyncRemotesCmd(env Env) *cobra.Command {
	var machine string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "sync-remotes",
		Short: "Flush pending outbound relays and pull meta-bound messages from remote machines over SSH",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runMailSyncRemotes(cmd.Context(), env, machine, asJSON))
		},
	}
	cmd.Flags().StringVar(&machine, "machine", "", "sync only this enabled remote machine label")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runMailSyncRemotes(ctx context.Context, env Env, onlyMachine string, asJSON bool) int {
	r := reply{command: "mail sync-remotes", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var machines []remote.Machine
	if onlyMachine != "" {
		rm, mf := findRemoteMachine(ctx, env, onlyMachine)
		if mf != nil {
			r.failure = mf
			return report(env, asJSON, r)
		}
		machines = []remote.Machine{rm}
	} else {
		var err error
		machines, err = remote.ListMachinesStrict(ctx, env.Runner, env.Stderr)
		if err != nil {
			r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail,
				message: err.Error(),
				next:    "Verify 'herdr machine list --json' succeeds and retry."}
			return report(env, asJSON, r)
		}
	}

	results := syncMachines(ctx, env, d, machines)
	failed := 0
	for _, res := range results {
		if res.Error != "" {
			failed++
		}
	}
	r.data = syncRemotesJSON{Machines: results}
	if failed > 0 {
		r.outcome = OutcomePartial
		r.failure = &failure{
			code:    "relay_sync_partial",
			scope:   "ssh",
			exit:    ExitTempFail,
			message: fmt.Sprintf("%d of %d remote machine(s) failed during sync", failed, len(results)),
			next:    "Inspect per-machine errors and retry once SSH/host connectivity recovers.",
		}
	} else {
		r.outcome = OutcomeOK
	}
	r.human = func(w io.Writer) error {
		if len(results) == 0 {
			_, err := fmt.Fprintln(w, "no enabled remote machines")
			return err
		}
		for _, res := range results {
			line := fmt.Sprintf("%-26s flushed=%d imported=%d dup=%d acked=%d",
				res.Machine, res.FlushedOutbound, res.Imported, res.Duplicates, res.Acked)
			if res.Error != "" {
				line += " error=" + res.Error
			}
			if _, err := fmt.Fprintln(w, line); err != nil {
				return err
			}
		}
		return nil
	}
	return report(env, asJSON, r)
}

func syncMachines(ctx context.Context, env Env, d deployment, machines []remote.Machine) []syncMachineResult {
	results := make([]syncMachineResult, len(machines))
	if len(machines) == 0 {
		return results
	}
	var storeMu sync.Mutex
	var wakeMu sync.Mutex
	wakeTargets := map[string]bool{}

	remote.ForEachBounded(machines, remote.SweepConcurrency, func(idx int, rm remote.Machine) {
		res, wake := syncOneMachine(ctx, env, d, rm, &storeMu, true)
		results[idx] = res
		if len(wake) > 0 {
			wakeMu.Lock()
			for role := range wake {
				wakeTargets[role] = true
			}
			wakeMu.Unlock()
		}
	})

	nudgeRoles(ctx, env, d, nil, wakeTargets)
	return results
}

func appendSyncErr(res *syncMachineResult, msg string) {
	if res.Error == "" {
		res.Error = msg
	} else {
		res.Error += "; " + msg
	}
}

func flushOutboundRelays(ctx context.Context, env Env, d deployment, asks []store.Message) {
	wanted, labels := map[string]bool{}, map[string]bool{}
	for _, m := range asks {
		wanted[m.ID] = true
	}
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		queued, err := s.OutboundRelayMessageIDs(true)
		if err != nil {
			return err
		}
		for id, label := range queued {
			if asks == nil || wanted[id] {
				labels[label] = true
			}
		}
		return nil
	}); err != nil || len(labels) == 0 {
		return
	}
	machines, err := remote.ListMachinesStrict(ctx, env.Runner, io.Discard)
	if err != nil {
		return
	}
	var storeMu sync.Mutex
	remote.ForEachBounded(machines, remote.SweepConcurrency, func(_ int, machine remote.Machine) {
		if labels[machine.Label] {
			_, _ = syncOneMachine(ctx, env, d, machine, &storeMu, false)
		}
	})
}

func syncOneMachine(ctx context.Context, env Env, d deployment, rm remote.Machine, storeMu *sync.Mutex, pullMeta bool) (syncMachineResult, map[string]bool) {
	res := syncMachineResult{Machine: rm.Label}
	wake := map[string]bool{}
	var unblocked []store.Message
	defer func() {
		if len(unblocked) > 0 {
			flushOutboundRelays(ctx, env, d, unblocked)
		}
	}()

	// Phase A: retry any pending outbound relays to rm.
	// Continue to Phase B/C even if one pending item hits a non-transport error,
	// so inbound replies for meta are never starved.
	var pending []store.PendingOutboundRelay
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(d.seed()); err != nil {
			return err
		}
		var err error
		pending, err = s.PendingOutboundRelays(rm.Label)
		return err
	}); err != nil {
		res.Error = err.Error()
		return res, wake
	}
	for _, p := range pending {
		payload := relayPayload{
			RemoteMachine:   d.seed().MachineID,
			RemoteMessageID: p.Message.ID,
			From:            p.Message.From,
			To:              p.Message.To,
			Kind:            p.Message.Kind,
			ReRemoteID:      p.ReRemoteID,
			TaskID:          p.Message.TaskID,
			Body:            p.Message.Body,
		}
		if p.Message.Due != nil {
			ds := store.Stamp(*p.Message.Due)
			payload.Due = &ds
		}
		remoteID, err := deliverPayloadOverSSH(ctx, env, rm.Target, payload)
		if err != nil {
			appendSyncErr(&res, fmt.Sprintf("flush outbound %s: %v", p.Message.ID, err))
			continue
		}
		storeMu.Lock()
		werr := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
			return tx.MarkOutboundRelayDelivered(p.Relay.RelayID, remoteID, "mail sync-remotes")
		})
		storeMu.Unlock()
		if werr != nil {
			appendSyncErr(&res, fmt.Sprintf("record delivery %s: %v", p.Message.ID, werr))
			continue
		}
		res.FlushedOutbound++
	}
	if !pullMeta {
		return res, wake
	}

	// Phase B: pull pending meta-bound messages from rm.
	out, err := remote.RunSSH(ctx, env.Runner, env.Getenv, rm.Target, remote.PathSetup+" mail export-relay --json", remoteRelayTimeout)
	if err != nil {
		appendSyncErr(&res, fmt.Sprintf("export-relay: %v", err))
		return res, wake
	}
	var exportResp struct {
		Outcome Outcome         `json:"outcome"`
		Data    exportRelayJSON `json:"data"`
		Error   *ErrorInfo      `json:"error"`
	}
	if err := json.Unmarshal(out, &exportResp); err != nil {
		appendSyncErr(&res, fmt.Sprintf("decode export-relay: %v", err))
		return res, wake
	}
	if exportResp.Outcome != OutcomeOK {
		if exportResp.Error != nil {
			appendSyncErr(&res, fmt.Sprintf("remote export-relay (%s): %s", exportResp.Error.Code, exportResp.Error.Message))
		} else {
			appendSyncErr(&res, "remote export-relay failed")
		}
		return res, wake
	}
	if len(exportResp.Data.Messages) == 0 {
		return res, wake
	}

	// Validate and import each message in isolation so one malformed entry
	// cannot poison-pill the batch or leak uncommitted counts/wakes on rollback.
	ackIDs := make([]string, 0, len(exportResp.Data.Messages))
	for _, em := range exportResp.Data.Messages {
		if !safeRelayToken(em.RemoteMessageID) {
			appendSyncErr(&res, fmt.Sprintf("rejected export with invalid remote_message_id %q", em.RemoteMessageID))
			continue
		}
		if em.To != store.Meta {
			appendSyncErr(&res, fmt.Sprintf("rejected export %s addressed to %q (only %s allowed)", em.RemoteMessageID, em.To, store.Meta))
			continue
		}
		if em.ReRemoteID != "" && !safeRelayToken(em.ReRemoteID) {
			appendSyncErr(&res, fmt.Sprintf("rejected export %s with invalid re_remote_id", em.RemoteMessageID))
			continue
		}
		if len(em.Body) > maxRelayPayloadB64 {
			appendSyncErr(&res, fmt.Sprintf("rejected export %s exceeding max body size", em.RemoteMessageID))
			continue
		}
		var due *time.Time
		if em.Due != nil && strings.TrimSpace(*em.Due) != "" {
			if parsed, perr := time.Parse(time.RFC3339Nano, *em.Due); perr == nil {
				due = &parsed
			}
		}
		var dup bool
		var unblockedAsks []store.Message
		storeMu.Lock()
		ierr := writeAndWake(ctx, env, d, env.Now(), wakeOpts{batch: wake, unblocked: &unblockedAsks}, func(tx *store.Tx) error {
			var err error
			_, dup, err = tx.ReceiveInboundRelay(store.InboundRelayInput{
				RemoteMachine:   rm.Label,
				RemoteMessageID: em.RemoteMessageID,
				From:            em.From,
				To:              store.Meta,
				Kind:            em.Kind,
				ReRemoteID:      em.ReRemoteID,
				TaskID:          em.TaskID,
				Body:            em.Body,
				Due:             due,
			}, "mail sync-remotes")
			return err
		})
		storeMu.Unlock()
		if ierr != nil {
			appendSyncErr(&res, fmt.Sprintf("import %s: %v", em.RemoteMessageID, ierr))
			continue
		}
		if dup {
			res.Duplicates++
		} else {
			res.Imported++
			unblocked = append(unblocked, unblockedAsks...)
		}
		ackIDs = append(ackIDs, em.RemoteMessageID)
	}

	if len(ackIDs) == 0 {
		return res, wake
	}

	// Phase C: acknowledge stored messages on the remote host in bounded chunks.
	for start := 0; start < len(ackIDs); start += ackRelayBatchSize {
		chunk := ackIDs[start:min(start+ackRelayBatchSize, len(ackIDs))]
		var cmd strings.Builder
		cmd.WriteString(remote.PathSetup)
		cmd.WriteString(" mail ack-relay --machine ")
		cmd.WriteString(shellQuote(d.seed().MachineID))
		cmd.WriteString(" --json --")
		for _, id := range chunk {
			cmd.WriteByte(' ')
			cmd.WriteString(shellQuote(id))
		}
		ackOut, err := remote.RunSSH(ctx, env.Runner, env.Getenv, rm.Target, cmd.String(), remoteRelayTimeout)
		if err != nil {
			appendSyncErr(&res, fmt.Sprintf("ack-relay: %v", err))
			return res, wake
		}
		var ackResp struct {
			Outcome Outcome      `json:"outcome"`
			Data    ackRelayJSON `json:"data"`
			Error   *ErrorInfo   `json:"error"`
		}
		if err := json.Unmarshal(ackOut, &ackResp); err != nil {
			appendSyncErr(&res, fmt.Sprintf("decode ack-relay: %v", err))
			return res, wake
		}
		if ackResp.Outcome != OutcomeOK {
			if ackResp.Error != nil {
				appendSyncErr(&res, fmt.Sprintf("remote ack-relay (%s): %s", ackResp.Error.Code, ackResp.Error.Message))
			} else {
				appendSyncErr(&res, "remote ack-relay returned non-ok outcome")
			}
			return res, wake
		}
		res.Acked += ackResp.Data.Acked
	}
	return res, wake
}

func syncRemotesQuiet(ctx context.Context, env Env, machines []remote.Machine) {
	if len(machines) == 0 {
		return
	}
	d, f := loadDeployment(env)
	if f != nil {
		return
	}
	for _, res := range syncMachines(ctx, env, d, machines) {
		if res.Error != "" {
			fmt.Fprintf(env.Stderr, "herdarchy mail sweep --remotes: relay sync %s: %s\n", res.Machine, res.Error)
		}
	}
}
