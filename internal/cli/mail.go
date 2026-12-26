package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	gatecore "github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const mailLong = `Mail between roles, kept in the local store. A role is the herdr agent
name of a pane. The caller's role is the name of the agent in the pane
that HERDR_PANE_ID names; no flag sets it.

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
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var err error
		sent, err = tx.Forward(from, id, to, body, "mail forward")
		return err
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if sent.Wakes && sent.To != store.User {
		nudgeWaiting(ctx, env, d.root, d.seed(), agents, map[string]bool{sent.To: true})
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
	var replies []store.Message
	var taskStatus string
	var unblockedAsks []store.Message
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		taskStatus = ""
		var err error
		orig, err := tx.Message(id)
		if err != nil {
			return err
		}
		if isOpenAskToRole(orig, caller) {
			if evErr := gatecore.CheckDoneEvidenceInTx(tx, caller, orig.TaskID, isImpl, headSHA); evErr != nil {
				return evErr
			}
		}
		replies, err = tx.Reply(caller, id, body, "mail reply")
		unblockedAsks = tx.UnblockedAsks()
		if err != nil {
			return err
		}
		if len(replies) > 0 && replies[0].TaskID != "" {
			taskStatus, err = taskStatusForAnswer(tx.Snapshot, orig)
		}
		return err
	})
	if err != nil {
		if isStoreCode(err, store.CodeEvidenceMissing) {
			recordDoneGateBlock(ctx, env, d, caller, err.Error())
		}
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if len(replies) > 0 {
		notifyTask(ctx, env, d.taskCommand, taskStatus, &replies[0])
	}
	notifyUnblockedTasks(ctx, env, d.taskCommand, unblockedAsks)
	targets := map[string]bool{}
	for _, m := range replies {
		if m.Wakes && m.To != store.User {
			targets[m.To] = true
		}
	}
	addUnblockedAskTargets(targets, unblockedAsks)
	if len(targets) > 0 {
		nudgeWaiting(ctx, env, d.root, d.seed(), agents, targets)
	}
	flushUnblockedRelays(ctx, env, d.root, unblockedAsks)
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
		Short: "Withdraw an ask you sent, or close a reply or note sent to you",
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
	role, agents, f := callerRoleAndAgents(ctx, env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	reason, f := readBody(env, args)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	var sent store.Message
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var err error
		sent, err = tx.Close(role, id, reason, "mail close")
		return err
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	if sent.Wakes && sent.To != store.User {
		nudgeWaiting(ctx, env, d.root, d.seed(), agents, map[string]bool{sent.To: true})
	}
	data := toMessageJSON(sent)
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		_, err := fmt.Fprintf(w, "closed %s; sent note %s from %s to %s\n", id, data.ID, data.From, data.To)
		return err
	}
	return report(env, asJSON, r)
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
	from, agents, f := callerRoleAndAgents(ctx, env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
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
	var sent store.Message
	var taskStatus string
	var cleared []string
	var unblockedAsks []store.Message
	err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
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
				if evErr := gatecore.CheckDoneEvidenceInTx(tx, from, orig.TaskID, isImpl, headSHA); evErr != nil {
					return evErr
				}
			}
			sent, err = tx.SendOn(from, a.re, m.Body, "mail send")
			unblockedAsks = tx.UnblockedAsks()
			if err != nil {
				return err
			}
			if sent.Kind == store.KindReply && sent.TaskID != "" {
				taskStatus, err = taskStatusForAnswer(tx.Snapshot, orig)
			}
			return err
		}
		sent, err = tx.Send(m, "mail send")
		if err == nil && sent.Kind == store.KindAsk && sent.State != store.StateWaiting && sent.TaskID != "" {
			taskStatus = taskStatusWorking
		}
		return err
	})
	if err != nil {
		if isStoreCode(err, store.CodeEvidenceMissing) {
			recordDoneGateBlock(ctx, env, d, from, err.Error())
		}
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
	}
	notifyTask(ctx, env, d.taskCommand, taskStatus, &sent)
	notifyUnblockedTasks(ctx, env, d.taskCommand, unblockedAsks)
	if (sent.Wakes && sent.To != store.User && sent.State != store.StateWaiting) || len(cleared) > 0 || len(unblockedAsks) > 0 {
		var targets map[string]bool
		if a.re == "" || !sent.Wakes {
			targets = map[string]bool{}
			if sent.Wakes && sent.To != store.User && sent.State != store.StateWaiting {
				targets[sent.To] = true
			}
			for _, role := range cleared {
				targets[role] = true
			}
			addUnblockedAskTargets(targets, unblockedAsks)
		}
		nudgeWaiting(ctx, env, d.root, d.seed(), agents, targets)
	}
	if a.re != "" || len(unblockedAsks) > 0 {
		flushUnblockedRelays(ctx, env, d.root, unblockedAsks)
	}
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

// callerName returns the name of the herdr agent in the pane that
// HERDR_PANE_ID names, along with the full agent list. When there is none,
// name is empty and missing says why. err wraps herdr.ErrUnavailable when
// herdr cannot be asked.
func callerName(ctx context.Context, env Env) (name, missing string, agents []herdr.Agent, err error) {
	pane := env.Getenv("HERDR_PANE_ID")
	if pane == "" {
		return "", "HERDR_PANE_ID is not set", nil, nil
	}
	client := herdr.Client{Runner: env.Runner}
	agents, err = client.AgentList(ctx)
	if err != nil {
		return "", "", nil, err
	}
	for i, a := range agents {
		if a.PaneID != pane {
			continue
		}
		if strings.TrimSpace(a.Name) == "" {
			d, deployFailure := loadDeployment(env)
			if deployFailure == nil && restoreDroppedAgentName(ctx, client, d, &agents[i], agents) {
				return agents[i].Name, "", agents, nil
			}
			return "", fmt.Sprintf("the agent in pane %s has no name", pane), agents, nil
		}
		return a.Name, "", agents, nil
	}
	return "", fmt.Sprintf("herdr lists no agent in pane %s", pane), agents, nil
}

// callerRole returns the caller's role, or the failure that refuses it.
func callerRole(ctx context.Context, env Env) (string, *failure) {
	name, _, f := callerRoleAndAgents(ctx, env)
	return name, f
}

func callerRoleAndAgents(ctx context.Context, env Env) (string, []herdr.Agent, *failure) {
	name, missing, agents, err := callerName(ctx, env)
	switch {
	case err != nil:
		return "", nil, &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(),
			next: "Retry when 'herdr agent list' answers."}
	case missing != "":
		return "", nil, &failure{code: "mail_no_caller", scope: "caller", exit: ExitRefused, message: missing,
			next: "Run it from the pane of a named herdr agent; its name is the sender's role."}
	}
	if err := store.ValidRole(name); err != nil {
		return "", nil, storeFailure(err)
	}
	return name, agents, nil
}
