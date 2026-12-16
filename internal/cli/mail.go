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
name of a pane. The caller's role is the name of the agent in the pane that
HERDR_PANE_ID names; no flag sets it.

Agents do not read or send mail themselves: the hooks under 'mail hook'
deliver it and file the last message of each turn.`

func newMailCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mail",
		Short: "Send mail between roles and run the mail hooks",
		Long:  mailLong,
		Args:  cobra.NoArgs,
	}
	cmd.AddCommand(newMailSendCmd(env), newMailHookCmd(env))
	return cmd
}

const mailSendLong = `Send an ask or a note from the caller's role to the role that --to names.

  --ask --due T  an ask. The recipient's hooks deliver it, and the last
                 message of the recipient's turn is filed on it: DONE
                 answers it. T is +DURATION, such as +30m, or an RFC 3339
                 time.
  --note         a note. It needs no answer and wakes nobody.

BODY is the remaining arguments joined by spaces, or standard input when it
is a single "-".

Exit status: 0 sent, 1 error, 2 refused (mail_* codes), 75 herdr
unavailable or the store busy.`

func newMailSendCmd(env Env) *cobra.Command {
	var to, due string
	var isAsk, isNote, asJSON bool
	cmd := &cobra.Command{
		Use:   "send --to ROLE (--ask --due T | --note) BODY...|-",
		Short: "Send an ask or a note to a role",
		Long:  mailSendLong,
		Args:  cobra.MinimumNArgs(1),
		PreRunE: func(cmd *cobra.Command, _ []string) error {
			switch {
			case to == "":
				return errors.New("--to must not be empty")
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
			return done(runMailSend(cmd.Context(), env, to, kind, due, args, asJSON))
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "the recipient role")
	cmd.Flags().BoolVar(&isAsk, "ask", false, "send an ask, which needs an answer by --due")
	cmd.Flags().BoolVar(&isNote, "note", false, "send a note, which needs no answer")
	cmd.Flags().StringVar(&due, "due", "", "when the answer is due: +DURATION or an RFC 3339 time")
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	if err := cmd.MarkFlagRequired("to"); err != nil {
		panic(err)
	}
	cmd.MarkFlagsMutuallyExclusive("ask", "note")
	cmd.MarkFlagsOneRequired("ask", "note")
	return writesResult(cmd)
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

func runMailSend(ctx context.Context, env Env, to, kind, due string, args []string, asJSON bool) int {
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
	body := strings.Join(args, " ")
	if len(args) == 1 && args[0] == "-" {
		data, err := io.ReadAll(env.Stdin)
		if err != nil {
			r.failure = &failure{code: "input_unreadable", scope: "invocation", exit: ExitError,
				message: "read the body from standard input: " + err.Error(), next: "Pass the body as arguments or on a readable standard input."}
			return report(env, asJSON, r)
		}
		body = string(data)
	}
	now := env.Now()
	m := store.Message{From: from, To: to, Kind: kind, Body: strings.TrimSpace(body)}
	if kind == store.KindAsk {
		// PreRunE has checked the form of due.
		at, _ := parseDue(due, now)
		m.Due = &at
	}
	var sent store.Message
	err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		var err error
		sent, err = tx.Send(m, "mail send")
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
		if data.Due != nil {
			line += ", due " + *data.Due
		}
		_, err := fmt.Fprintln(w, line)
		return err
	}
	return report(env, asJSON, r)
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
