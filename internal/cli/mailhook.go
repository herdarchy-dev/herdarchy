package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/store"
)

const mailHookLong = `Run one mail step from a Claude Code hook. Claude Code passes the hook input
as JSON on standard input.

  start        SessionStart: add the role's unread mail to the context.
  prompt       UserPromptSubmit: the same.
  stop         Stop: file the last message on the oldest ask the role
               holds: DONE answers it, BLOCKED or QUESTION wakes the
               asker, and other text goes to the asker as a note that wakes
               nobody, and the first time on an ask also blocks the stop
               to ask for one of these words. Then block with unread mail
               that wakes the role.
  stopfailure  StopFailure: send the API error to the role's parent in a
               note that wakes it.
  interrupt    Interrupt: tell the role's parent in a note that wakes
               nobody.
  wait         Run with asyncRewake: wait until mail that wakes the role
               arrives, print it on standard error and exit 2.

The role is the herdr agent name of the pane that HERDR_PANE_ID names. Its
parent is the sender of its oldest open ask, or meta. Meta files nothing at
the end of its turns.

With no HERDR_PANE_ID, deployment config, store or agent name, a hook does
nothing and exits 0. A fault is reported on standard error with exit 1, and
Claude Code goes on. Only wait exits 2.`

// hookHost is the only --host value: the hook input and output of Claude Code.
const hookHost = "claude"

// Hook limits.
var (
	// waitPoll is how often wait reads the store.
	waitPoll = 2 * time.Second
	// hookAttempts bounds the writes a hook tries while the store is busy.
	hookAttempts = 3
	// parentPID returns the process ID of the parent: the session that
	// runs the hook.
	parentPID = os.Getppid
)

// Mail longer than mailInlineLimit characters is written to a file in the
// mail directory of the state root, and only its first mailShownLimit
// characters are shown. Claude Code moves hook output over 10,000
// characters to a file of its own and shows 2,000.
const (
	mailInlineLimit = 9000
	mailShownLimit  = 8000
)

type hookStep struct {
	name, short string
	run         func(ctx context.Context, env Env, h hook, in hookInput) error
}

var hookSteps = []hookStep{
	{"start", "SessionStart: add unread mail to the context", deliverToContext("hook:start")},
	{"prompt", "UserPromptSubmit: add unread mail to the context", deliverToContext("hook:prompt")},
	{"stop", "Stop: deliver mail that wakes, or file the last message", stopHook},
	{"stopfailure", "StopFailure: wake the parent with the API error", stopFailureHook},
	{"interrupt", "Interrupt: tell the parent in a note that wakes nobody", interruptHook},
}

func newMailHookCmd(env Env) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "hook",
		Short: "Run a mail step from a Claude Code hook",
		Long:  mailHookLong,
		Args:  cobra.NoArgs,
	}
	for _, step := range hookSteps {
		cmd.AddCommand(newHookStepCmd(env, step))
	}
	cmd.AddCommand(newHookWaitCmd(env))
	return cmd
}

func hostFlag(cmd *cobra.Command, host *string) {
	cmd.Flags().StringVar(host, "host", "", "the agent CLI that runs the hook: claude")
	if err := cmd.MarkFlagRequired("host"); err != nil {
		panic(err)
	}
	cmd.PreRunE = func(*cobra.Command, []string) error {
		if *host != hookHost {
			return fmt.Errorf("--host %q is not supported; use --host %s", *host, hookHost)
		}
		return nil
	}
}

func newHookStepCmd(env Env, step hookStep) *cobra.Command {
	var host string
	cmd := &cobra.Command{
		Use:   step.name + " --host claude",
		Short: step.short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHook(cmd.Context(), env, step))
		},
	}
	hostFlag(cmd, &host)
	return cmd
}

func newHookWaitCmd(env Env) *cobra.Command {
	var host string
	var limit time.Duration
	cmd := &cobra.Command{
		Use:   "wait --host claude [--for DURATION]",
		Short: "asyncRewake: wait for mail that wakes the role, then exit 2",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runWait(cmd.Context(), env, limit))
		},
	}
	hostFlag(cmd, &host)
	cmd.Flags().DurationVar(&limit, "for", 23*time.Hour, "exit 0 after this long without mail; keep it below the hook timeout")
	return cmd
}

// hookInput holds the fields of the Claude Code hook input that the hooks
// read.
type hookInput struct {
	LastAssistantMessage *string `json:"last_assistant_message"`
	Error                string  `json:"error"`
	ErrorDetails         any     `json:"error_details"`
	Source               string  `json:"source"`
	Reason               string  `json:"reason"`
	Via                  string  `json:"via"`
}

func readHookInput(r io.Reader) (hookInput, error) {
	var in hookInput
	data, err := io.ReadAll(r)
	if err != nil {
		return in, fmt.Errorf("read the hook input: %w", err)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return in, nil
	}
	if err := json.Unmarshal(data, &in); err != nil {
		return in, fmt.Errorf("the hook input is not JSON: %w", err)
	}
	return in, nil
}

// hook is the role a hook runs for and its store.
type hook struct {
	d    deployment
	role string
}

// errNoHook means the hook has nothing to do.
var errNoHook = errors.New("no role to run the hook for")

// resolveHook returns the role and store of the hook, or errNoHook.
func resolveHook(ctx context.Context, env Env) (hook, error) {
	if env.Getenv("HERDR_PANE_ID") == "" {
		return hook{}, errNoHook
	}
	d, f := loadDeployment(env)
	if f != nil {
		if f.code == "config_missing" {
			return hook{}, errNoHook
		}
		return hook{}, errors.New(f.message)
	}
	name, missing, err := callerName(ctx, env)
	if err != nil {
		return hook{}, err
	}
	if missing != "" || store.ValidRole(name) != nil {
		return hook{}, errNoHook
	}
	return hook{d: d, role: name}, nil
}

// write runs fn in a write transaction, trying again while the store is
// busy. fn must set every result it returns, since it can run more than once.
func (h hook) write(ctx context.Context, env Env, fn func(*store.Tx) error) error {
	var err error
	for range hookAttempts {
		err = store.Write(ctx, h.d.root, h.d.seed(), env.Now(), fn)
		if !isStoreCode(err, store.CodeBusy) {
			return err
		}
	}
	return err
}

func isStoreCode(err error, code string) bool {
	var e *store.Error
	return errors.As(err, &e) && e.Code == code
}

// runHook runs one hook step and returns its exit code: 0, or 1 on a fault.
func runHook(ctx context.Context, env Env, step hookStep) int {
	in, err := readHookInput(env.Stdin)
	if err == nil {
		var h hook
		h, err = resolveHook(ctx, env)
		if err == nil {
			err = step.run(ctx, env, h, in)
		}
	}
	return hookExit(env, step.name, err)
}

func hookExit(env Env, step string, err error) int {
	if err == nil || errors.Is(err, errNoHook) || isStoreCode(err, store.CodeMissing) {
		return ExitOK
	}
	fmt.Fprintf(env.Stderr, "herdarchy mail hook %s: %v\n", step, err)
	return ExitError
}

// deliverToContext returns a step that prints the role's unread mail,
// which Claude Code adds to the context. The mail is printed before it is
// marked delivered, so a failed write loses none.
func deliverToContext(actor string) func(context.Context, Env, hook, hookInput) error {
	return func(ctx context.Context, env Env, h hook, _ hookInput) error {
		return h.write(ctx, env, func(tx *store.Tx) error {
			msgs, err := tx.Deliver(h.role, actor)
			if err != nil || len(msgs) == 0 {
				return err
			}
			text, err := deliverText(h.d.root, msgs)
			if err != nil {
				return err
			}
			_, err = io.WriteString(env.Stdout, text)
			return err
		})
	}
}

// stopDecision is the Stop hook output that keeps the turn going.
type stopDecision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

func block(w io.Writer, reason string) error {
	data, err := json.Marshal(stopDecision{Decision: "block", Reason: reason})
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// noText is filed when a turn ends with no text.
const noText = "(The turn ended with no text.)"

func stopHook(ctx context.Context, env Env, h hook, in hookInput) error {
	last := ""
	if in.LastAssistantMessage != nil {
		last = *in.LastAssistantMessage
	}
	return h.write(ctx, env, func(tx *store.Tx) error {
		// File the turn first, so that mail arriving during the turn does
		// not push its report onto the next one.
		ask, err := fileTurnEnd(tx, h.role, last)
		if err != nil {
			return err
		}
		reason := ""
		if ask != nil {
			reason = fmt.Sprintf("Your last message went to %s as a note on its ask %s, without a verdict. "+
				"End the turn with a line that starts with DONE (finished; this answers the ask), "+
				"BLOCKED (cannot go on) or QUESTION (needs an answer).", ask.From, ask.ID)
		}
		waking, err := tx.Waking(h.role)
		if err != nil {
			return err
		}
		if waking {
			msgs, err := tx.Deliver(h.role, "hook:stop")
			if err != nil {
				return err
			}
			text, err := deliverText(h.d.root, msgs)
			if err != nil {
				return err
			}
			reason = strings.TrimSpace(text + "\n" + reason)
		}
		if reason == "" {
			return nil
		}
		return block(env.Stdout, reason)
	})
}

// fileTurnEnd files last on the ask that role holds, and returns that ask
// when the stop is to be blocked to ask for a verdict: the first time a
// turn ends without one on the ask. It files nothing for Meta or a role
// that holds no ask. The store, not stop_hook_active, says whether it has
// asked: Claude Code sets stop_hook_active on the turns that an
// asyncRewake hook starts, too.
func fileTurnEnd(tx *store.Tx, role, last string) (*store.Message, error) {
	if role == store.Meta {
		return nil, nil
	}
	held, err := tx.HeldAsk(role)
	if err != nil || held == nil {
		return nil, err
	}
	verdict := verdictOf(last)
	asked := true
	if verdict == "" {
		if asked, err = tx.QuietNoteOn(role, held.ID); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(last) == "" {
		last = noText
	}
	if _, err := tx.FileTurnEnd(role, verdict, last, "hook:stop"); err != nil || asked {
		return nil, err
	}
	return held, nil
}

func stopFailureHook(ctx context.Context, env Env, h hook, in hookInput) error {
	if h.role == store.Meta {
		return nil
	}
	body := fmt.Sprintf("%s: the turn ended on an API error: %s", h.role, orUnknown(in.Error))
	if in.ErrorDetails != nil {
		details, ok := in.ErrorDetails.(string)
		if !ok {
			data, err := json.Marshal(in.ErrorDetails)
			if err != nil {
				return err
			}
			details = string(data)
		}
		body += "\nDetails: " + details
	}
	if in.LastAssistantMessage != nil && *in.LastAssistantMessage != "" {
		body += "\nLast message: " + *in.LastAssistantMessage
	}
	return noteParent(ctx, env, h, body, true, "hook:stopfailure")
}

func interruptHook(ctx context.Context, env Env, h hook, in hookInput) error {
	if h.role == store.Meta {
		return nil
	}
	body := fmt.Sprintf("%s: the turn was interrupted (source %s, reason %s", h.role, orUnknown(in.Source), orUnknown(in.Reason))
	if in.Via != "" {
		body += ", via " + in.Via
	}
	return noteParent(ctx, env, h, body+").", false, "hook:interrupt")
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// noteParent sends body to the role's parent as a note about the ask the
// role holds, if any.
func noteParent(ctx context.Context, env Env, h hook, body string, wakes bool, actor string) error {
	return h.write(ctx, env, func(tx *store.Tx) error {
		parent, err := tx.ParentOf(h.role)
		if err != nil {
			return err
		}
		held, err := tx.HeldAsk(h.role)
		if err != nil {
			return err
		}
		m := store.Message{From: h.role, To: parent, Kind: store.KindNote, Body: body, Wakes: wakes}
		if held != nil {
			m.Re = &held.ID
		}
		_, err = tx.Send(m, actor)
		return err
	})
}

var verdicts = []string{store.VerdictDone, store.VerdictBlocked, store.VerdictQuestion}

// verdictOf returns the verdict word that starts the last non-empty line of
// text, or else its first non-empty line, after any Markdown markers. It
// returns "" when neither line starts with one.
func verdictOf(text string) string {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	for _, line := range []string{lines[len(lines)-1], lines[0]} {
		word := strings.TrimLeft(line, "*_`#>- \t")
		for _, v := range verdicts {
			rest, ok := strings.CutPrefix(word, v)
			if !ok {
				continue
			}
			if r, _ := utf8.DecodeRuneInString(rest); rest == "" || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
				return v
			}
		}
	}
	return ""
}

// deliverText renders msgs, oldest first. When the text is longer than
// mailInlineLimit characters, it is written in full to the mail directory
// of root, named after the first message, and only its start is returned.
func deliverText(root string, msgs []store.Message) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Herdarchy mail: %d message(s), oldest first.\n", len(msgs))
	for _, m := range msgs {
		if m.Kind == store.KindAsk || m.Kind == store.KindForward {
			b.WriteString("The last message of your turn is filed on the oldest ask you hold. " +
				"Start its first or last line with DONE (finished), BLOCKED (cannot go on) or QUESTION (needs an answer).\n")
			break
		}
	}
	for _, m := range msgs {
		fmt.Fprintf(&b, "\n--- %s %s from %s", m.Kind, m.ID, m.From)
		if m.Re != nil {
			fmt.Fprintf(&b, ", re %s", *m.Re)
		}
		if m.Due != nil {
			fmt.Fprintf(&b, ", due %s", stamp(*m.Due))
		}
		fmt.Fprintf(&b, ", sent %s\n%s\n", stamp(m.SentAt), m.Body)
	}
	text := b.String()
	n := utf8.RuneCountInString(text)
	if n <= mailInlineLimit {
		return text, nil
	}
	dir, err := store.PrivateDir(root, "mail")
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, msgs[0].ID+".md")
	if err := writePrivateFile(path, text); err != nil {
		return "", err
	}
	shown := []rune(text)[:mailShownLimit]
	return fmt.Sprintf("%s\n\n[Cut at %d of %d characters. The full mail is in %s.]\n", string(shown), mailShownLimit, n, path), nil
}

// writePrivateFile writes text to path with mode 0600 through a temporary
// file in the same directory.
func writePrivateFile(path, text string) (err error) {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".mail-*")
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.Remove(tmp.Name())
		}
	}()
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// runWait waits until mail that wakes the role arrives, delivers it on
// standard error and returns ExitRefused, which tells Claude Code to wake
// the session. It returns ExitOK at once when another waiter holds the
// pane, and without delivering after limit, on a signal or when its parent
// session has gone.
func runWait(ctx context.Context, env Env, limit time.Duration) int {
	parent := parentPID()
	// Claude Code writes the hook input to standard input; drain it so
	// that the write never blocks, but do not wait for it.
	go io.Copy(io.Discard, env.Stdin)
	h, err := resolveHook(ctx, env)
	if err != nil {
		return hookExit(env, "wait", err)
	}
	dir, err := store.PrivateDir(h.d.root, "waiters")
	if err != nil {
		return hookExit(env, "wait", err)
	}
	release, err := lockWaiter(filepath.Join(dir, "pane-"+url.PathEscape(env.Getenv("HERDR_PANE_ID"))+".pid"))
	if err != nil {
		return hookExit(env, "wait", err)
	}
	if release == nil {
		return ExitOK
	}
	defer release()
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	for {
		if parentPID() != parent {
			// The session is gone: mail delivered now would reach nobody.
			return ExitOK
		}
		delivered, err := waitOnce(ctx, env, h)
		switch {
		case delivered:
			return ExitRefused
		case err != nil && !isStoreCode(err, store.CodeBusy):
			return hookExit(env, "wait", err)
		}
		select {
		case <-ctx.Done():
			return ExitOK
		case <-deadline.C:
			return ExitOK
		case <-time.After(waitPoll):
		}
	}
}

// waitOnce delivers the role's unread mail on standard error when some of
// it wakes the role. A read finds out first, so an idle wait takes no write
// lock.
func waitOnce(ctx context.Context, env Env, h hook) (bool, error) {
	var waking bool
	err := store.Read(ctx, h.d.root, func(s *store.Snapshot) error {
		var err error
		waking, err = s.Waking(h.role)
		return err
	})
	if err != nil || !waking {
		return false, err
	}
	var delivered bool
	err = h.write(ctx, env, func(tx *store.Tx) error {
		delivered = false
		msgs, err := tx.Deliver(h.role, "hook:wait")
		if err != nil || len(msgs) == 0 {
			return err
		}
		text, err := deliverText(h.d.root, msgs)
		if err != nil {
			return err
		}
		if _, err := io.WriteString(env.Stderr, text); err != nil {
			return err
		}
		delivered = true
		return nil
	})
	return delivered && err == nil, err
}

// lockWaiter takes the waiter lock at path and writes the process ID into
// it. It returns a nil release when another live waiter holds the lock.
// Release removes the file and drops the lock; a waiter that dies drops
// the lock with it.
func lockWaiter(path string) (func(), error) {
	for range 3 {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, err
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			if errors.Is(err, syscall.EWOULDBLOCK) {
				return nil, nil
			}
			return nil, err
		}
		// A waiter that was exiting may have removed the file between the
		// open and the lock: then lock the file now at path.
		opened, err := f.Stat()
		if err != nil {
			f.Close()
			return nil, err
		}
		if current, err := os.Lstat(path); err != nil || !os.SameFile(opened, current) {
			f.Close()
			continue
		}
		if err := f.Truncate(0); err != nil {
			f.Close()
			return nil, err
		}
		if _, err := fmt.Fprintf(f, "%d\n", os.Getpid()); err != nil {
			f.Close()
			return nil, err
		}
		return func() {
			os.Remove(path)
			f.Close()
		}, nil
	}
	return nil, fmt.Errorf("%s keeps changing", path)
}
