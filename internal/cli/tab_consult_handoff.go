package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/store"
)

type tabConsultHandoffOptions struct {
	to, due, file, taskID string
	after                 []string
	ask, note, asJSON     bool
}

func newTabConsultHandoffCmd(env Env) *cobra.Command {
	var o tabConsultHandoffOptions
	cmd := &cobra.Command{
		Use:   "handoff --to ROLE (--ask --due T [--after REF...] | --note) [--file PATH | BODY...|-] [--task ID] [--json]",
		Short: "Send a waking ask or note from a consultation pane to a role",
		Args:  cobra.ArbitraryArgs,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			if o.to == "" {
				return errors.New("--to ROLE is required")
			}
			if o.ask == o.note {
				return errors.New("choose exactly one of --ask or --note")
			}
			if o.ask && o.due == "" {
				return errors.New("--ask requires --due")
			}
			if !o.ask && cmd.Flags().Changed("due") {
				return errors.New("--due requires --ask")
			}
			if !o.ask && len(o.after) > 0 {
				return errors.New("--after requires --ask")
			}
			for _, ref := range o.after {
				if strings.TrimSpace(ref) == "" {
					return errors.New("--after refs must not be empty")
				}
			}
			if cmd.Flags().Changed("task") && o.taskID == "" {
				return errors.New("--task must not be empty")
			}
			if cmd.Flags().Changed("file") {
				if strings.TrimSpace(o.file) == "" {
					return errors.New("--file must not be empty")
				}
				if len(args) != 0 {
					return errors.New("--file cannot be combined with an inline body")
				}
			} else if len(args) == 0 {
				return errors.New("pass a body, '-', or --file PATH")
			}
			if o.ask {
				if _, err := parseDue(o.due, env.Now()); err != nil {
					return err
				}
			}
			return nil
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return done(runTabConsultHandoff(cmd.Context(), env, o, args))
		},
	}
	cmd.Flags().StringVar(&o.to, "to", "", "recipient role: meta or an active tracked role")
	cmd.Flags().BoolVar(&o.ask, "ask", false, "send an ask that needs an answer by --due")
	cmd.Flags().BoolVar(&o.note, "note", false, "send a note")
	cmd.Flags().StringVar(&o.due, "due", "", "ask deadline: +DURATION or an RFC 3339 time, at most 4h ahead")
	cmd.Flags().StringArrayVar(&o.after, "after", nil, "dependency reference that must complete before the ask wakes its recipient (repeatable)")
	cmd.Flags().StringVar(&o.file, "file", "", "read the message body from a file")
	cmd.Flags().StringVar(&o.taskID, "task", "", "optional external task ID")
	cmd.Flags().BoolVar(&o.asJSON, "json", false, "write the result as JSON")
	return writesResult(cmd)
}

func runTabConsultHandoff(ctx context.Context, env Env, o tabConsultHandoffOptions, args []string) int {
	r := reply{command: "tab consult handoff", outcome: OutcomeError}
	refuse := func(message string) int {
		r.failure = &failure{code: store.CodePolicyRefused, scope: "policy", exit: ExitRefused,
			message: message, next: "Run handoff from a pane marked with herdarchy-consult=1 and name an active role."}
		return report(env, o.asJSON, r)
	}
	paneID := ""
	if env.Getenv != nil {
		paneID = strings.TrimSpace(env.Getenv("HERDR_PANE_ID"))
	}
	if paneID == "" {
		return refuse("HERDR_PANE_ID is required for a consultation handoff")
	}
	marked, err := isConsultPane(ctx, env, paneID)
	if err != nil {
		r.failure = tabConsultHerdrFailure("sender verification", err)
		return report(env, o.asJSON, r)
	}
	if !marked {
		return refuse("the HERDR_PANE_ID pane is not marked as a consultation pane")
	}
	client := herdr.Client{Runner: env.Runner}
	agents, err := client.AgentList(ctx)
	if err != nil {
		r.failure = tabConsultHerdrFailure("agent list", err)
		return report(env, o.asJSON, r)
	}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		return report(env, o.asJSON, r)
	}
	body := ""
	if o.file != "" {
		data, readErr := os.ReadFile(o.file)
		if readErr != nil {
			r.failure = &failure{code: "input_unreadable", scope: "invocation", exit: ExitError,
				message: "read handoff body from file: " + readErr.Error(),
				next:    "Pass a readable --file path or the message body as arguments."}
			return report(env, o.asJSON, r)
		}
		body = strings.TrimSpace(string(data))
	} else {
		body, f = readBody(env, args)
		if f != nil {
			r.failure = f
			return report(env, o.asJSON, r)
		}
	}
	now := env.Now()
	m := store.Message{From: consultAgentName(paneID), To: o.to, Kind: store.KindNote, TaskID: o.taskID, Body: body, Wakes: true}
	if o.ask {
		m.Kind = store.KindAsk
		due, dueErr := parseDue(o.due, now)
		if dueErr != nil {
			r.failure = invalidTabArg(dueErr.Error())
			return report(env, o.asJSON, r)
		}
		if len(o.after) > 0 {
			m.Prerequisites, m.DueAfterSec = o.after, dueAfterSeconds(due, now)
		} else {
			m.Due = &due
		}
	}
	var sent store.Message
	err = writeAndWake(ctx, env, d, now, wakeOpts{agents: agents}, func(tx *store.Tx) error {
		if m.To != store.Meta {
			recipient, ok, err := tx.Role(m.To)
			if err != nil {
				return err
			}
			if !ok || recipient.State != store.RoleActive {
				return &store.Error{Code: store.CodePolicyRefused, Err: fmt.Errorf("recipient role %q is unknown or inactive", m.To)}
			}
		}
		var sendErr error
		sent, sendErr = tx.Send(m, "tab consult handoff")
		return sendErr
	})
	if err != nil {
		r.failure = storeFailure(err)
		return report(env, o.asJSON, r)
	}
	if sent.Kind == store.KindAsk && len(o.after) == 0 && sent.TaskID != "" {
		// writeAndWake reports a gated ask, once it is released.
		notifyTask(ctx, env, d.taskCommand, taskStatusWorking, &sent)
	}
	data := toMessageJSON(sent)
	r.outcome, r.data = OutcomeOK, data
	r.human = func(w io.Writer) error {
		line := fmt.Sprintf("sent %s %s from %s to %s", data.Kind, data.ID, data.From, data.To)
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
	return report(env, o.asJSON, r)
}

func isConsultPane(ctx context.Context, env Env, paneID string) (bool, error) {
	if strings.TrimSpace(paneID) == "" {
		return false, nil
	}
	panes, err := (herdr.Client{Runner: env.Runner}).PaneList(ctx, "")
	if err != nil {
		return false, err
	}
	for _, pane := range panes {
		if pane.PaneID == paneID && pane.Tokens[consultToken] == "1" {
			return true, nil
		}
	}
	return false, nil
}

type consultPaneVerifier struct {
	client herdr.Client
	panes  []herdr.Pane
	loaded bool
	err    error
}

func newConsultPaneVerifier(env Env) *consultPaneVerifier {
	return &consultPaneVerifier{client: herdr.Client{Runner: env.Runner}}
}

func (v *consultPaneVerifier) verify(ctx context.Context, s *store.Snapshot, paneID, agentName string, allowBlank bool) (string, bool, error) {
	name := consultAgentName(paneID)
	if strings.TrimSpace(agentName) == "" && allowBlank {
		agentName = name
	}
	if paneID == "" || agentName != name {
		return "", false, nil
	}
	if _, tracked, err := s.RoleByPane(paneID); err != nil || tracked {
		return "", false, err
	}
	if _, tracked, err := s.Role(name); err != nil || tracked {
		return "", false, err
	}
	if !v.loaded {
		v.loaded = true
		v.panes, v.err = v.client.PaneList(ctx, "")
	}
	if v.err != nil {
		return "", false, v.err
	}
	for _, pane := range v.panes {
		if pane.PaneID == paneID && pane.Tokens[consultToken] == "1" {
			return name, true, nil
		}
	}
	return "", false, nil
}
