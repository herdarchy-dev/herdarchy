package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const mailLong = `Mail between roles, kept in the local store. A role is the herdr agent
name of a pane. The caller's role is the name of the agent in the pane
that HERDR_PANE_ID names; no flag sets it.

Agents do not read or send mail themselves: the hooks under 'mail hook'
deliver it and file the last message of each turn. 'mail sweep' writes
the Inbox feed file of the mail that no role acts on.`

func newMailCmd(env Env) *cobra.Command {
	cmd := newParent("mail", "Send and close mail between roles, run the mail hooks and the sweep",
		newMailSendCmd(env), newMailCloseCmd(env), newMailHookCmd(env), newMailSweepCmd(env))
	cmd.Long = mailLong
	return cmd
}

const mailSendLong = `Send an ask or a note from the caller's role to the role that --to names,
or send on a message to the caller.

  --ask --due T  an ask. The recipient's hooks deliver it, and the last
                 message of the recipient's turn is filed on it: DONE
                 answers it. T is +DURATION, such as +30m, or an RFC 3339
                 time.
  --note         a note. It needs no answer and wakes nobody.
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
	var to, due, re string
	var isAsk, isNote, asJSON bool
	cmd := &cobra.Command{
		Use:   "send (--to ROLE (--ask --due T | --note) | --re ID) BODY...|-",
		Short: "Send an ask or a note to a role, or answer or close mail",
		Long:  mailSendLong,
		Args:  cobra.MinimumNArgs(1),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			switch {
			case cmd.Flags().Changed("re"):
				if re == "" {
					return errors.New("--re must not be empty")
				}
				return nil
			case to == "":
				return errors.New("--to or --re is required, and --to must not be empty")
			case isAsk && due == "":
				return errors.New("--ask needs --due")
			case isNote && cmd.Flags().Changed("due"):
				return errors.New("--note takes no --due")
			}
			if isAsk {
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
			return done(runMailSend(cmd.Context(), env, mailSendArgs{to: to, kind: kind, due: due, re: re}, args, asJSON))
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "the recipient role")
	cmd.Flags().BoolVar(&isAsk, "ask", false, "send an ask, which needs an answer by --due")
	cmd.Flags().BoolVar(&isNote, "note", false, "send a note, which needs no answer")
	cmd.Flags().StringVar(&due, "due", "", "when the answer is due: +DURATION or an RFC 3339 time")
	cmd.Flags().StringVar(&re, "re", "", "answer the open ask, or close the open reply, with this ID")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.MarkFlagsMutuallyExclusive("ask", "note", "re")
	cmd.MarkFlagsMutuallyExclusive("to", "re")
	cmd.MarkFlagsMutuallyExclusive("due", "re")
	cmd.MarkFlagsOneRequired("ask", "note", "re")
	return writesResult(cmd)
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
	role, f := callerRole(ctx, env)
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
	if rest, ok := strings.CutPrefix(s, "+"); ok {
		d, err := time.ParseDuration(rest)
		if err != nil {
			return time.Time{}, fmt.Errorf("--due %q: %v", s, err)
		}
		return now.Add(d), nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("--due %q is neither +DURATION, such as +30m, nor an RFC 3339 time", s)
	}
	return t, nil
}

// messageJSON is one message in a result.
type messageJSON struct {
	ID     string  `json:"id"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Kind   string  `json:"kind"`
	Re     *string `json:"re"`
	Wakes  bool    `json:"wakes"`
	Due    *string `json:"due"`
	State  string  `json:"state"`
	SentAt string  `json:"sent_at"`
}

// stamp formats a stored time for output.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func toMessageJSON(m store.Message) messageJSON {
	out := messageJSON{ID: m.ID, From: m.From, To: m.To, Kind: m.Kind, Re: m.Re, Wakes: m.Wakes,
		State: m.State, SentAt: stamp(m.SentAt)}
	if m.Due != nil {
		due := stamp(*m.Due)
		out.Due = &due
	}
	return out
}

// mailSendArgs are the flags of mail send: to, kind and due, or re.
type mailSendArgs struct {
	to, kind, due, re string
}

func runMailSend(ctx context.Context, env Env, a mailSendArgs, args []string, asJSON bool) int {
	r := reply{command: "mail send", outcome: OutcomeError}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	from, f := callerRole(ctx, env)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	body, f := readBody(env, args)
	if f != nil {
		r.failure = f
		return report(env, asJSON, r)
	}
	now := env.Now()
	m := store.Message{From: from, To: a.to, Kind: a.kind, Body: body}
	if a.kind == store.KindAsk {
		// PreRunE has checked the form of due.
		at, _ := parseDue(a.due, now)
		m.Due = &at
	}
	var sent store.Message
	err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		var err error
		if a.re != "" {
			sent, err = tx.SendOn(from, a.re, m.Body, "mail send")
		} else {
			sent, err = tx.Send(m, "mail send")
		}
		return err
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, asJSON, r)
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
		if data.Due != nil {
			line += ", due " + *data.Due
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
				message: "read the body from standard input: " + err.Error(), next: "Pass the body as arguments or on a readable standard input."}
		}
		body = string(data)
	}
	return strings.TrimSpace(body), nil
}

// callerName returns the name of the herdr agent in the pane that
// HERDR_PANE_ID names. When there is none, name is empty and missing says
// why. err wraps herdr.ErrUnavailable when herdr cannot be asked.
func callerName(ctx context.Context, env Env) (name, missing string, err error) {
	pane := env.Getenv("HERDR_PANE_ID")
	if pane == "" {
		return "", "HERDR_PANE_ID is not set", nil
	}
	agents, err := herdr.Client{Runner: env.Runner}.AgentList(ctx)
	if err != nil {
		return "", "", err
	}
	for _, a := range agents {
		if a.PaneID != pane {
			continue
		}
		if a.Name == "" {
			return "", fmt.Sprintf("the agent in pane %s has no name", pane), nil
		}
		return a.Name, "", nil
	}
	return "", fmt.Sprintf("herdr lists no agent in pane %s", pane), nil
}

// callerRole returns the caller's role, or the failure that refuses it.
func callerRole(ctx context.Context, env Env) (string, *failure) {
	name, missing, err := callerName(ctx, env)
	switch {
	case err != nil:
		return "", &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(),
			next: "Retry when 'herdr agent list' answers."}
	case missing != "":
		return "", &failure{code: "mail_no_caller", scope: "caller", exit: ExitRefused, message: missing,
			next: "Run it from the pane of a named herdr agent; its name is the sender's role."}
	}
	if err := store.ValidRole(name); err != nil {
		return "", storeFailure(err)
	}
	return name, nil
}
