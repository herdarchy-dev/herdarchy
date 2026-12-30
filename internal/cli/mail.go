package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/actor"
	gatecore "github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const mailLong = `Mail between roles, kept in the local store. The caller's role is the
active role assigned to the pane that HERDR_PANE_ID names; no flag sets it.

An agent sends asks and notes with 'mail send'. It does not read mail
itself: the hooks under 'mail hook' deliver it and file the last message
of each turn. 'mail sweep' writes the Inbox feed file of the mail that no
role acts on.`

func newMailCmd(env Env) *cobra.Command {
	cmd := newParent("mail", "Send, forward, reply to and close mail between roles, run hooks and sweep",
		newMailSendCmd(env), newMailForwardCmd(env), newMailReplyCmd(env),
		newMailCloseCmd(env), markInternal(newMailHookCmd(env)), newMailSweepCmd(env),
		markInternal(newMailReceiveRelayCmd(env)), markInternal(newMailExportRelayCmd(env)),
		markInternal(newMailAckRelayCmd(env)), newMailSyncRemotesCmd(env))
	cmd.Long = mailLong
	return cmd
}

const mailSendLong = `Send an ask or a note from the caller's role to the role that --to names,
or send on a message to the caller.

  --ask --due T  an ask. Use repeatable --after REF to wait for prerequisites.
                 The recipient's hooks deliver it, and the last
                 message of the recipient's turn is filed on it: DONE
                 answers it. T is +DURATION, such as +30m, or an RFC 3339
                 time.
  --note         a note. It needs no answer and wakes nobody.
  --task ID      optional task ID to link the message (and its thread) to an
                 external task. Inherited automatically by replies, forwards
                 and notes on the message.
  --machine M    deliver over SSH to a role on enabled remote herdr machine M
                 (only meta may send cross-host mail). With --after, hold
                 the ask locally until its prerequisites are satisfied.
  --re ID        on an open ask to the caller: the reply to its sender,
                 which answers the ask, as a DONE does. On an open reply
                 to the caller: a note to its sender that wakes nobody,
                 which closes the reply. It takes no --to, --ask, --note
                 or --due.

BODY is the remaining arguments joined by spaces, or standard input when
it is a single "-".

Exit status: 0 sent, 1 error, 2 refused (mail_* codes), 75 herdr
unavailable or the store busy.`

func newMailSendCmd(env Env) *cobra.Command {
	var to, due, re, taskID, machine string
	var after []string
	var isAsk, isNote, asJSON bool
	cmd := &cobra.Command{
		Use:   "send (--to ROLE (--ask --due T [--after REF...] | --note) [--task ID] [--machine LABEL] | --re ID) BODY...|-",
		Short: "Send an ask or a note to a role, or answer or close mail",
		Long:  mailSendLong,
		Args:  cobra.MinimumNArgs(1),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			if len(after) > 0 && (!isAsk || to == store.User) {
				return errors.New("--after requires --ask to a role")
			}
			switch {
			case cmd.Flags().Changed("re"):
				if re == "" {
					return errors.New("--re must not be empty")
				}
				return nil
			case to == "":
				return errors.New("--to or --re is required, and --to must not be empty")
			case cmd.Flags().Changed("machine") && machine == "":
				return errors.New("--machine must not be empty")
			case machine != "" && to == store.User:
				return errors.New("--machine cannot be used when sending to user")
			case cmd.Flags().Changed("task") && taskID == "":
				return errors.New("--task must not be empty")
			case isAsk && to == store.User && cmd.Flags().Changed("due"):
				return errors.New("--ask to user takes no --due")
			case isAsk && to != store.User && due == "":
				return errors.New("--ask needs --due")
			case isNote && cmd.Flags().Changed("due"):
				return errors.New("--note takes no --due")
			}
			if isAsk && due != "" {
				if _, err := parseDue(due, time.Time{}); err != nil {
					return err
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			kind := store.KindNote
			if isAsk {
				kind = store.KindAsk
			}
			a := mailSendArgs{to: to, kind: kind, due: due, re: re, taskID: taskID, machine: machine, after: after}
			return done(runMailSend(cmd.Context(), env, a, args, asJSON))
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "the recipient role")
	cmd.Flags().BoolVar(&isAsk, "ask", false, "send an ask, which needs an answer by --due")
	cmd.Flags().BoolVar(&isNote, "note", false, "send a note, which needs no answer")
	cmd.Flags().StringVar(&due, "due", "", "when the answer is due: +DURATION or an RFC 3339 time")
	cmd.Flags().StringVar(&re, "re", "", "answer the open ask, or close the open reply, with this ID")
	cmd.Flags().StringVar(&taskID, "task", "", "optional task ID to link the message and its thread")
	cmd.Flags().StringVar(&machine, "machine", "", "deliver over SSH to a role on this enabled remote herdr machine")
	cmd.Flags().StringArrayVar(&after, "after", nil, "dependency reference that must complete before the ask wakes its recipient (repeatable)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.MarkFlagsMutuallyExclusive("ask", "note", "re")
	cmd.MarkFlagsMutuallyExclusive("to", "re")
	cmd.MarkFlagsMutuallyExclusive("due", "re")
	cmd.MarkFlagsMutuallyExclusive("task", "re")
	cmd.MarkFlagsMutuallyExclusive("machine", "re")
	cmd.MarkFlagsOneRequired("ask", "note", "re")
	return writesResult(cmd)
}

const mailForwardLong = `Forward an open ask or forward addressed to the caller's role up the chain
to --to ROLE (or to 'user' when the caller is meta). When BODY is omitted,
the original message body is kept verbatim. Answering the forward relays
the answer back down the chain in the same transaction.

Exit status: 0 forwarded, 1 error, 2 refused (mail_* codes), 75 herdr
unavailable or the store busy.`

func newMailForwardCmd(env Env) *cobra.Command {
	var to string
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "forward ID --to ROLE [BODY...|-]",
		Short: "Forward an open ask or forward to another role or to user",
		Long:  mailForwardLong,
		Args:  cobra.MinimumNArgs(1),
		PreRunE: func(_ *cobra.Command, _ []string) error {
			if to == "" {
				return errors.New("--to is required and must not be empty")
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runMailForward(cmd.Context(), env, args[0], to, args[1:], asJSON))
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "the recipient role (or user when caller is meta)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runMailForward(ctx context.Context, env Env, id, to string, bodyArgs []string, asJSON bool) int {
	r := reply{command: "mail forward", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	from, agents, f := callerRoleAndAgents(ctx, env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	body := ""
	if len(bodyArgs) > 0 {
		body, f = readBody(env, bodyArgs)
		if f != nil {
			r.failure = f
			return report(env, asJSON, r)
		}
	}
	var sent store.Message
	err := writeAndWake(ctx, env, d, env.Now(), wakeOpts{agents: agents}, func(tx *store.Tx) error {
		var err error
		sent, err = tx.Forward(from, id, to, body, "mail forward")
		return err
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	data := toMessageJSON(sent)
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		line := fmt.Sprintf("forwarded %s as %s from %s to %s", id, data.ID, data.From, data.To)
		if data.Due != nil {
			line += ", due " + *data.Due
		}
		_, err := fmt.Fprintln(w, line)
		return err
	}
	return report(env, asJSON, r)
}

const mailReplyLong = `Reply to an open ask or forward addressed to the caller's role (or, for
meta, an open ask or forward addressed to user). When ID is a forward, the
same transaction relays the answer down to every open ancestor in the chain.

BODY is the remaining arguments joined by spaces, or standard input when
it is a single "-".

Exit status: 0 replied, 1 error, 2 refused (mail_* codes), 75 herdr
unavailable or the store busy.`

type replyJSON struct {
	Reply   messageJSON   `json:"reply"`
	Relayed []messageJSON `json:"relayed"`
}

func newMailReplyCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "reply ID BODY...|-",
		Short: "Answer an open ask or forward, relaying answers down any forward chain",
		Long:  mailReplyLong,
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runMailReply(cmd.Context(), env, args[0], args[1:], asJSON))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runMailReply(ctx context.Context, env Env, id string, args []string, asJSON bool) int {
	r := reply{command: "mail reply", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	caller, agents, f := callerRoleAndAgents(ctx, env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	body, f := readBody(env, args)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	isImpl, headSHA, headErr := resolveRoleWorktreeHead(ctx, env, d.root, caller)
	if headErr != nil {
		r.failure = storeFailure(headErr)
		return report(env, asJSON, r)
	}
	wf, workflowEnabled, wfErr := workflowFor(ctx, env, d, caller, "", "", headSHA)
	if wfErr != nil {
		r.failure = storeFailure(wfErr)
		return report(env, asJSON, r)
	}
	var replies []store.Message
	var taskStatus string
	var unblockedAsks []store.Message
	committed := func() []string {
		if len(replies) > 0 {
			notifyTask(ctx, env, d.taskCommand, taskStatus, &replies[0])
		}
		return nil
	}
	err := writeAndWake(ctx, env, d, env.Now(), wakeOpts{agents: agents, committed: committed, unblocked: &unblockedAsks}, func(tx *store.Tx) error {
		taskStatus = ""
		var err error
		orig, err := tx.Message(id)
		if err != nil {
			return err
		}
		if isOpenAskToRole(orig, caller) {
			if workflowEnabled {
				if err := gatecore.CheckWorkflowDoneInTx(tx, caller, wf.gitCommonDir, wf.branch, wf.headSHA, wf.reviewVerified, wf.requireVerifiedReview); err != nil {
					return err
				}
			}
			if evErr := gatecore.CheckDoneEvidenceInTx(tx, caller, orig, isImpl, headSHA); evErr != nil {
				return evErr
			}
		}
		replies, err = tx.Reply(caller, id, body, "mail reply")
		if err != nil {
			return err
		}
		if len(replies) > 0 && replies[0].TaskID != "" {
			taskStatus, err = taskStatusForAnswer(tx.Snapshot, orig)
		}
		return err
	})
	if err != nil {
		if isDoneRefusal(err) {
			recordDoneGateBlock(ctx, env, d, caller, err.Error())
		}
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	flushOutboundRelays(ctx, env, d, append(replies, unblockedAsks...))
	out := replyJSON{Reply: toMessageJSON(replies[0]), Relayed: []messageJSON{}}
	for _, m := range replies[1:] {
		out.Relayed = append(out.Relayed, toMessageJSON(m))
	}
	r.outcome, r.data = OutcomeOK, out
	r.human = func(w io.Writer) error {
		line := fmt.Sprintf("replied %s on %s from %s to %s",
			out.Reply.ID, id, out.Reply.From, out.Reply.To)
		if len(out.Relayed) > 0 {
			line += fmt.Sprintf(" (relayed %d answer(s) down the chain)", len(out.Relayed))
		}
		_, err := fmt.Fprintln(w, line)
		return err
	}
	return report(env, asJSON, r)
}

const mailCloseLong = `Close an open message to or from the caller's role, and send REASON to the
other role in a note on it.

  An ask is closed only by its sender, which withdraws it.
  The note wakes the recipient. The recipient of an ask cannot close it:
  it answers it with 'mail send --re ID'.
  A verified consultation pane can withdraw its own ask or close replies and
  notes addressed to it; it cannot close asks addressed to it or others' asks.
  A reply or a note is closed only by its recipient. The note wakes
  nobody. 'mail send --re ID' on a reply does the same.

REASON is the remaining arguments joined by spaces, or standard input when
it is a single "-".

Exit status: 0 closed, 1 error, 2 refused (mail_* codes), 75 herdr
unavailable or the store busy.`

func newMailCloseCmd(env Env) *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "close ID REASON...|-",
		Short: "Withdraw your own ask, including a consultation handoff, or close a reply or note sent to you",
		Long:  mailCloseLong,
		Args:  cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runMailClose(cmd.Context(), env, args[0], args[1:], asJSON))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runMailClose(ctx context.Context, env Env, id string, args []string, asJSON bool) int {
	r := reply{command: "mail close", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	resolved, agents, err := resolveCallerActorByPaneAndAgents(ctx, env, d)
	if err != nil {
		r.failure = callerIdentityFailure(err)
		return report(env, asJSON, r)
	}
	if resolved.Kind == actor.KindUntracked {
		panes, paneErr := (herdr.Client{Runner: env.Runner}).PaneList(ctx, "")
		if paneErr != nil {
			r.failure = callerIdentityFailure(paneErr)
			return report(env, asJSON, r)
		}
		resolved, err = resolveCallerActorByPaneAndLive(ctx, env, d, agents, panes)
		if err != nil {
			r.failure = callerIdentityFailure(err)
			return report(env, asJSON, r)
		}
	}
	capabilities := actor.CapabilitiesOf(resolved.Kind)
	consultSender := capabilities.MailSend == actor.MailSendHandoffOnly
	role := resolved.Role
	if capabilities.MailClose == actor.MailCloseNone || role == "" {
		r.failure = callerIdentityFailure(errUnresolvedCaller)
		return report(env, asJSON, r)
	}
	if !consultSender {
		caller, recordErr := callerRecord(resolved)
		if recordErr != nil {
			r.failure = callerIdentityFailure(recordErr)
			return report(env, asJSON, r)
		}
		role = caller.Role
	}
	reason, f := readBody(env, args)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var sent store.Message
	err = writeAndWake(ctx, env, d, env.Now(), wakeOpts{agents: agents}, func(tx *store.Tx) error {
		if consultSender {
			if _, trackedPane, err := tx.RoleByPane(resolved.PaneID); err != nil {
				return err
			} else if trackedPane {
				return consultCloseRefusal("consultation pane is assigned to an active tracked role")
			}
			if _, tracked, err := tx.Role(role); err != nil {
				return err
			} else if tracked {
				return consultCloseRefusal("consult sender identity conflicts with a tracked role")
			}
			original, err := tx.Message(id)
			if err != nil {
				return err
			}
			if original == nil {
				return consultCloseRefusal(fmt.Sprintf("there is no message %s", id))
			}
			withdrawsOwnAsk := original.Kind == store.KindAsk && original.From == role
			closesIncomingReply := (original.Kind == store.KindReply || original.Kind == store.KindNote) && original.To == role
			allowed := capabilities.MailClose == actor.MailCloseOwnAsk && withdrawsOwnAsk
			if capabilities.MailClose == actor.MailCloseOwnAskAndAddressed {
				allowed = withdrawsOwnAsk || closesIncomingReply
			}
			if !allowed {
				return consultCloseRefusal("consult panes can only withdraw their own asks or close replies and notes addressed to them")
			}
		}
		var err error
		sent, err = tx.Close(role, id, reason, "mail close")
		return err
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	data := toMessageJSON(sent)
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "closed %s; sent note %s from %s to %s\n", id, data.ID, data.From, data.To)
		return err
	}
	return report(env, asJSON, r)
}

func consultCloseRefusal(message string) error {
	return &store.Error{Code: store.CodeMailClose, Err: errors.New(message)}
}

// parseDue parses +DURATION, relative to now, or an RFC 3339 time.
func parseDue(s string, now time.Time) (time.Time, error) {
	return parseDueFlag(s, now, "--due")
}

func parseDueFlag(s string, now time.Time, flag string) (time.Time, error) {
	if rest, ok := strings.CutPrefix(s, "+"); ok {
		d, err := time.ParseDuration(rest)
		if err != nil {
			return time.Time{}, fmt.Errorf("%s %q: %v", flag, s, err)
		}
		return now.Add(d), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s %q is neither +DURATION, such as +30m, nor an RFC 3339 time", flag, s)
	}
	return t, nil
}

func dueAfterSeconds(due, now time.Time) int64 {
	return int64((due.Sub(now) + time.Second - 1) / time.Second)
}

// messageJSON is one message in a result.
type messageJSON struct {
	ID     string  `json:"id"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Kind   string  `json:"kind"`
	Re     *string `json:"re"`
	TaskID string  `json:"task_id,omitempty"`
	Wakes  bool    `json:"wakes"`
	Due    *string `json:"due"`
	State  string  `json:"state"`
	SentAt string  `json:"sent_at"`
}

func toMessageJSON(m store.Message) messageJSON {
	out := messageJSON{ID: m.ID, From: m.From, To: m.To, Kind: m.Kind, Re: m.Re, TaskID: m.TaskID,
		Wakes: m.Wakes, State: m.State, SentAt: store.Stamp(m.SentAt)}
	if m.Due != nil {
		due := store.Stamp(*m.Due)
		out.Due = &due
	}
	return out
}

// mailSendArgs are the flags of mail send: to, kind, due, taskID, machine, or re.
type mailSendArgs struct {
	to, kind, due, re, taskID, machine string
	after                              []string
}

func runMailSend(ctx context.Context, env Env, a mailSendArgs, args []string, asJSON bool) int {
	r := reply{command: "mail send", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	caller, agents, err := resolveCallerActorByPaneAndAgents(ctx, env, d)
	if err != nil {
		r.failure = callerIdentityFailure(err)
		return report(env, asJSON, r)
	}
	capabilities := actor.CapabilitiesOf(caller.Kind)
	if caller.Role == "" || capabilities.MailSend == actor.MailSendNone || capabilities.MailSend == actor.MailSendHandoffOnly {
		r.failure = callerIdentityFailure(errUnresolvedCaller)
		return report(env, asJSON, r)
	}
	from := caller.Role
	body, f := readBody(env, args)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	if a.machine != "" {
		return runMailSendRemote(ctx, env, d, from, a.machine, a, body, asJSON)
	}
	now := env.Now()
	m := store.Message{From: from, To: a.to, Kind: a.kind, TaskID: a.taskID, Body: body}
	if a.kind == store.KindAsk && a.due != "" {
		dueAt, _ := parseDue(a.due, now) // PreRunE checks its form; Send validates its range.
		if len(a.after) > 0 {
			m.Prerequisites, m.DueAfterSec = a.after, dueAfterSeconds(dueAt, now)
		} else {
			m.Due = &dueAt
		}
	}
	var isImpl bool
	var headSHA string
	if a.re != "" {
		var headErr error
		isImpl, headSHA, headErr = resolveRoleWorktreeHead(ctx, env, d.root, from)
		if headErr != nil {
			r.failure = storeFailure(headErr)
			return report(env, asJSON, r)
		}
	}
	var wf workflowContext
	workflowEnabled := false
	if a.re != "" {
		var wfErr error
		wf, workflowEnabled, wfErr = workflowFor(ctx, env, d, from, "", "", headSHA)
		if wfErr != nil {
			r.failure = storeFailure(wfErr)
			return report(env, asJSON, r)
		}
	}
	var sent store.Message
	var taskStatus string
	var cleared []string
	var unblockedAsks []store.Message
	committed := func() []string {
		notifyTask(ctx, env, d.taskCommand, taskStatus, &sent)
		return cleared
	}
	err = writeAndWake(ctx, env, d, now, wakeOpts{agents: agents, committed: committed, unblocked: &unblockedAsks, afterSlots: func(tx *store.Tx) error {
		updated, err := tx.Message(sent.ID)
		if err != nil {
			return err
		}
		sent.State, sent.Due = updated.State, updated.Due
		return nil
	}}, func(tx *store.Tx) error {
		var err error
		if cleared, err = tx.ClearExpiredPauses(now); err != nil {
			return err
		}
		taskStatus = ""
		if a.re != "" {
			orig, err := tx.Message(a.re)
			if err != nil {
				return err
			}
			if isOpenAskToRole(orig, from) {
				if workflowEnabled {
					if err := gatecore.CheckWorkflowDoneInTx(tx, from, wf.gitCommonDir, wf.branch, wf.headSHA, wf.reviewVerified, wf.requireVerifiedReview); err != nil {
						return err
					}
				}
				if evErr := gatecore.CheckDoneEvidenceInTx(tx, from, orig, isImpl, headSHA); evErr != nil {
					return evErr
				}
			}
			sent, err = tx.SendOn(from, a.re, m.Body, "mail send")
			if err != nil {
				return err
			}
			if sent.Kind == store.KindReply && sent.TaskID != "" {
				taskStatus, err = taskStatusForAnswer(tx.Snapshot, orig)
			}
			return err
		}
		sent, err = tx.Send(m, "mail send")
		if err == nil && sent.Kind == store.KindAsk && len(a.after) == 0 && sent.TaskID != "" {
			// writeAndWake reports a gated ask, once it is released.
			taskStatus = taskStatusWorking
		}
		return err
	})
	if err != nil {
		if isDoneRefusal(err) {
			recordDoneGateBlock(ctx, env, d, from, err.Error())
		}
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	flushOutboundRelays(ctx, env, d, append([]store.Message{sent}, unblockedAsks...))
	data := toMessageJSON(sent)
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		line := fmt.Sprintf("sent %s %s from %s to %s", data.Kind, data.ID, data.From, data.To)
		switch data.Kind {
		case store.KindReply:
			line += ", which answers ask " + *data.Re
		case store.KindNote:
			if data.Re != nil {
				line += ", which closes reply " + *data.Re
			}
		}
		if data.TaskID != "" {
			line += ", task " + data.TaskID
		}
		if data.Due != nil {
			line += ", due " + *data.Due
		}
		if data.State == store.StateWaiting {
			line += ", waiting for prerequisites"
		}
		_, err := fmt.Fprintln(w, line)
		return err
	}
	return report(env, asJSON, r)
}

// readBody returns args joined by spaces, or standard input when args is a
// single "-", without leading and trailing space.
func readBody(env Env, args []string) (string, *failure) {
	body := strings.Join(args, " ")
	if len(args) == 1 && args[0] == "-" {
		data, err := io.ReadAll(env.Stdin)
		if err != nil {
			return "", &failure{code: "input_unreadable", scope: "invocation", exit: ExitError,
				message: "read the body from standard input: " + err.Error(),
				next:    "Pass the body as arguments or on a readable standard input."}
		}
		body = string(data)
	}
	return strings.TrimSpace(body), nil
}

// callerRole returns the caller's role, or the failure that refuses it.
func callerRole(ctx context.Context, env Env) (string, *failure) {
	d, f := loadDeployment(env)
	if f != nil {
		return "", f
	}
	caller, err := resolveCallerByPane(ctx, env, d)
	if err != nil {
		return "", callerIdentityFailure(err)
	}
	return caller.Role, nil
}

func callerRoleAndAgents(ctx context.Context, env Env) (string, []herdr.Agent, *failure) {
	d, f := loadDeployment(env)
	if f != nil {
		return "", nil, f
	}
	caller, agents, err := resolveCallerByPaneAndAgents(ctx, env, d)
	if err != nil {
		return "", nil, callerIdentityFailure(err)
	}
	return caller.Role, agents, nil
}
