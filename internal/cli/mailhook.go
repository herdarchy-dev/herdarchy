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
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/config"
	gatecore "github.com/herdarchy-dev/herdarchy/internal/gate"
	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

const mailHookLong = `Run one mail step from a Claude Code hook. Claude Code passes the hook
input as JSON on standard input.

An ask is answered only by the end of the turn it was shown to, and a turn
is shown one ask. Only the Stop hook shows asks, and the store records the
ask with the session and the prompt_id of the turn. Every hook that runs
inside a turn has that turn's prompt_id, and a new turn has a new one.
That holds for the UserPromptSubmit of a message that the user types, or
of a task notification, while a turn runs too. Only a later Stop of the
same session and prompt_id files the turn's last message on that ask, and
that Stop shows no other ask. When another Stop hook keeps the turn going,
the last message of each later Stop of the turn goes to the asker in a
note on that ask that wakes nobody. A turn that was shown no ask, such as
one the user typed or one that wait woke, files nothing. Stop, StopFailure
and Interrupt input without a prompt_id is a fault; Claude Code 2.1.347 is
the tested version.

The Stop hook blocks only at the first 8 Stops of a turn, counting every
Stop of its prompt_id, whichever hook blocked the one before. Claude Code
follows a block after at most 8 continuations in a row that call no tool
and ends the turn at the next one, so every block of this hook is
followed. At a later Stop it blocks no more, and wait wakes the session
for the mail left.

  start        SessionStart: record the session, no turn running; add
               unread replies and notes to the context. A session resumed
               after its turn was cut gets that turn's ask again. After
               compaction it changes nothing, and adds the ask that the
               turn of its prompt_id holds to the context again.
  prompt       UserPromptSubmit: a turn runs; add unread replies and notes
               to the context.
  stop         Stop: an ask held by a turn with another prompt_id goes
               back to unread mail: that turn ended without filing an
               answer, and its asker is told. Else file the last message
               on the ask the turn was shown:
               DONE makes it the reply, which answers the ask, and when no
               unread ask is left sends the set-aside ask shown least recently that
               waits on no answer back to unread mail, so that wait wakes
               a turn that is shown it; BLOCKED or QUESTION makes it an
               ask to the asker, once for each ask, and sets the ask
               aside; other text goes to the asker as a note: the first
               time on an ask, it wakes nobody and the hook blocks to ask
               for one of these words; later it wakes the asker and sets
               the ask aside; at a Stop where it blocks no more, that first
               time sends the ask back to unread mail instead. A filed ask,
               and a reply to an ask from mail send, is due 15 minutes after the turn ends. The
               answer to a filed ask makes the ask it was filed on unread
               again, unless a running turn holds it. When the ask was
               answered or closed during the turn, the last message goes
               to its asker in a note that wakes nobody. A later Stop of a
               turn that filed its end sends its last message to the asker
               in a note on that ask that wakes nobody. Else, when the
               turn holds no ask, block when there is an ask to show or
               unread mail that wakes the role, and show the unread
               replies and notes, quiet ones included, and one ask: the
               unread one shown least recently, or else the set-aside one shown least recently that
               waits on no answer. Quiet notes alone do not block.
  stopfailure  StopFailure: the turn ended; set its ask aside and send the
               API error to its asker, or else to the asker of the ask it
               filed its end on, or else to the role's parent, in a note
               that wakes them when it is the first API error since the
               session started or a turn of it ended with a Stop. An ask
               held by a turn with another prompt_id goes back to unread
               mail. The mail that was unread when the turn started, or at
               its end when no hook recorded its start, no longer wakes the
               role.
  interrupt    Interrupt: the turn ended; set its ask aside and tell its
               asker, or else the asker of the ask it filed its end on,
               or else the role's parent, in a note that wakes nobody. An
               ask held by a turn with another prompt_id goes back to
               unread mail. The mail left unread no longer wakes the
               role.
  wait         Run with asyncRewake at SessionStart, UserPromptSubmit and
               Stop: when no turn runs and unread mail wakes the role,
               print a notice on standard error and exit 2 to wake the
               session. After a StopFailure, only mail that became unread
               since its turn started counts, or since its end when no
               hook recorded its start, and after an Interrupt, only mail
               that became unread since, until a turn of the session ends
               with a Stop. The notice shows no mail: the
               hooks of the woken turn show it, one ask per turn, or,
               when the turn that takes the wake in can show no more (it
               filed its end or is past its 8th Stop), those of the next
               turn. At its limit it wakes an idle session once, also
               after a StopFailure or an Interrupt, so that the Stop of
               that turn starts a new waiter; that Stop shows the mail
               left. After an Interrupt that turn is shown no mail and
               its Stop keeps the mark, so the Esc holds until a turn
               that the user starts ends with a Stop or a new session
               starts. It exits 0 when the store names another session of
               the role; one that SessionStart starts first waits up to
               30 seconds for the start hook to record its session. It exits
               76 with the waiter-restart notice if its executable was replaced or
               the store schema is newer; the Claude hook maps 76 to 2 to
               wake the session and start a waiter with the installed binary.

A set-aside ask stays delivered and wakes nobody. A Stop that files DONE
when no unread ask is left sends the set-aside ask shown least recently that waits on no
answer back to unread mail, so that wait wakes a turn whose first Stop
shows it. The first Stop of a later turn of the session, such as a typed
one, also shows that ask when no unread ask is left, but not that of the
turn that wait starts at its limit after an Interrupt. An ask waits on an
answer while an ask filed on it for its BLOCKED or QUESTION is open; that
answer makes it unread again. Each DONE brings back at most one, and one
shown again that ends without a verdict is set aside again, so set-aside
asks come back no more often than the role answers asks. When another
session of the role starts, every ask shown to the old one goes back to
unread, and its asker is told.

The role is the herdr agent name of the pane that HERDR_PANE_ID names. Its
parent is the sender of its oldest open ask, or meta. Meta files nothing
at the end of its turns and is shown all its mail at once.

With no HERDR_PANE_ID, deployment config or agent name, a hook does
nothing and exits 0. A missing store, and an agent name that is not a
role name, such as user or patrol, are faults. A fault is reported on
standard error, followed by the next action that a command prints for
it, if any, with exit 1, and Claude Code goes on. Only wait exits 2.
After a fault of the Stop hook the role stays recorded as running,
holding its ask, until a later Stop, StopFailure or Interrupt of the
session or a session start; wait does not wake it meanwhile.`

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
	{"start", "SessionStart: record the session; show replies and notes", startHook},
	{"prompt", "UserPromptSubmit / PreInvocation: start a turn; show replies and notes", promptHook},
	{"stop", "Stop: file the last message on the turn's ask, or else show mail and one ask", stopHook},
	{"stopfailure", "StopFailure: end the turn; wake its asker with the API error", stopFailureHook},
	{"interrupt", "Interrupt: end the turn; tell its asker in a quiet note", interruptHook},
	{"model-request", "PostModelRequest (Codex): note a failed request without ending the turn", modelRequestHook},
}

func newMailHookCmd(env Env) *cobra.Command {
	var host string
	cmd := newParent("hook", "Run a mail step from an agent hook (--host claude|codex|agy)", newHookWaitCmd(env, &host))
	cmd.Long = mailHookLong
	cmd.PersistentFlags().StringVar(&host, "host", hostClaude,
		"agent host format: claude, codex, or agy")
	for _, step := range hookSteps {
		cmd.AddCommand(newHookStepCmd(env, step, &host))
	}
	return cmd
}

func newHookStepCmd(env Env, step hookStep, host *string) *cobra.Command {
	return &cobra.Command{
		Use:   step.name,
		Short: step.short,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return done(runHook(cmd.Context(), env, step, *host))
		},
	}
}

func newHookWaitCmd(env Env, host *string) *cobra.Command {
	var limit time.Duration
	cmd := &cobra.Command{
		Use:   "wait [--for DURATION]",
		Short: "asyncRewake: wait for mail and restart after an executable or schema change",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if *host != hostClaude {
				return done(hookExit(env, "wait",
					fmt.Errorf("wait is only supported for --host %s (got %q)", hostClaude, *host)))
			}
			return done(runWait(cmd.Context(), env, limit))
		},
	}
	cmd.Flags().DurationVar(&limit, "for", 23*time.Hour,
		"after this long, wake an idle session once to start a new waiter, "+
			"or exit 0 while a turn runs; keep it below the hook timeout")
	return cmd
}

// hookInput holds the fields of the Claude Code, Codex, and Antigravity hook
// inputs that the hooks read.
type hookInput struct {
	SessionID            string  `json:"session_id"`
	Cwd                  string  `json:"cwd"`
	PromptID             string  `json:"prompt_id"`
	TurnID               string  `json:"turn_id"`
	Prompt               string  `json:"prompt"`
	HookEventName        string  `json:"hook_event_name"`
	LastAssistantMessage *string `json:"last_assistant_message"`
	Error                string  `json:"error"`
	ErrorDetails         any     `json:"error_details"`
	Source               string  `json:"source"`
	Reason               string  `json:"reason"`
	Model                string  `json:"model"`
	Via                  string  `json:"via"`
	Status               string  `json:"status"`
	StopHookActive       bool    `json:"stop_hook_active"`
	TranscriptPath       string  `json:"transcript_path"`
	// BackgroundTasks lists the background work of the session that still
	// runs when a Claude Code turn stops. It is read by backgroundWork.
	BackgroundTasks json.RawMessage `json:"background_tasks"`

	// Antigravity (camelCase) hook fields.
	ConversationID     string `json:"conversationId"`
	AgyTranscriptPath  string `json:"transcriptPath"`
	LastUserInput      string `json:"lastUserInput"`
	AgyHookEventName   string `json:"hookEventName"`
	InvocationNum      int    `json:"invocationNum"`
	InitialNumSteps    int    `json:"initialNumSteps"`
	TerminationReason  string `json:"terminationReason"`
	ContinuationActive bool   `json:"continuationActive"`
}

func isUserPrompt(prompt string) bool {
	s := strings.TrimSpace(prompt)
	if s == "" {
		return false
	}
	return !strings.HasPrefix(s, "<task-notification>") &&
		!strings.HasPrefix(s, "Herdarchy:") &&
		!strings.HasPrefix(s, "📥 Herdarchy:") &&
		!strings.HasPrefix(s, "Herdarchy mail:")
}

// readHookInput reads the first JSON value on r. It does not wait for the
// end of the input.
func readHookInput(r io.Reader) (hookInput, error) {
	var in hookInput
	err := json.NewDecoder(r).Decode(&in)
	if errors.Is(err, io.EOF) {
		return in, nil
	}
	if err != nil {
		return in, fmt.Errorf("the hook input is not JSON: %w", err)
	}
	if in.TranscriptPath == "" && in.AgyTranscriptPath != "" {
		in.TranscriptPath = in.AgyTranscriptPath
	}
	return in, nil
}

// hook is the role a hook runs for, its store, its resolved live pane ID,
// and its agent host adapter.
type hook struct {
	d      deployment
	role   string
	paneID string
	host   string
	warn   string
}

// errNoHook means the hook has nothing to do.
var errNoHook = errors.New("no role to run the hook for")

// errNoSession means the hook input names no session.
var errNoSession = errors.New("the hook input has no session_id")

// errNoPrompt means the input of a hook that ends a turn names no turn.
var errNoPrompt = errors.New("the hook input has no prompt_id; this build is tested with Claude Code 2.1.347")

// stopBlockLimit is the last Stop of a turn at which the Stop hook may
// block. Claude Code follows a block after at most 8 continuations in a
// row that call no tool, and ends the turn at the next block. Each Stop of
// a turn after its first is a continuation that some Stop hook asked for,
// so a block at one of the first 8 Stops is always followed.
const stopBlockLimit = 8

// stopLimit returns stopBlockLimit, or CLAUDE_CODE_STOP_HOOK_BLOCK_CAP when
// it sets a lower cap of at least 1. Claude Code reads that variable for
// its cap; a lower value is not tested.
func stopLimit(env Env) int {
	raw := env.Getenv("CLAUDE_CODE_STOP_HOOK_BLOCK_CAP")
	if n, err := strconv.Atoi(raw); err == nil && n >= 1 && n < stopBlockLimit {
		return n
	}
	return stopBlockLimit
}

// unfiledWhy is why an ask goes back to unread mail when a Stop, StopFailure
// or Interrupt of another turn finds it held.
const unfiledWhy = "the turn it was shown to ended without filing an answer"

// resolveHook returns the role and store of the hook, or errNoHook when the
// pane does not use Herdarchy: it is not a herdr pane, the machine has no
// deployment config, or herdr names no agent in the pane. If the pane is stale
// or its CWD differs from the hook input, it falls back to the session and then
// a unique CWD match. Once the deployment config names a local target, a named
// agent is a role, so a name that is not a role name is a fault.
func resolveHook(ctx context.Context, env Env, sessionID, cwd string, hosts ...string) (hook, error) {
	pane := env.Getenv("HERDR_PANE_ID")
	if pane == "" && sessionID == "" && cwd == "" {
		return hook{}, errNoHook
	}
	host := ""
	if len(hosts) > 0 {
		host = hosts[0]
	}
	d, f := loadDeployment(env)
	if f != nil {
		if f.code == "config_missing" {
			return hook{}, errNoHook
		}
		return hook{}, f
	}
	agents, err := herdr.Client{Runner: env.Runner}.AgentList(ctx)
	if err != nil {
		return hook{}, &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: err.Error(),
			next: "Retry when 'herdr agent list' answers."}
	}
	bind := func(a herdr.Agent) (hook, error) {
		if err := store.ValidRole(a.Name); err != nil {
			return hook{}, storeFailure(err)
		}
		return registeredHook(ctx, env, d, a, sessionID)
	}
	for _, a := range agents {
		if a.PaneID != pane {
			continue
		}
		if !paneCwdMismatch(a, cwd) {
			if a.Name == "" {
				return hook{}, errNoHook
			}
			return bind(a)
		}
		break
	}
	if sessionID != "" {
		if matched, ok := matchAgentBySession(ctx, d, agents, sessionID); ok {
			return bind(matched)
		}
	}
	if matched, ok := matchAgentByCwd(agents, cwd, host); ok {
		return bind(matched)
	}
	return hook{}, errNoHook
}

func paneCwdMismatch(a herdr.Agent, cwd string) bool {
	if strings.TrimSpace(cwd) == "" || strings.TrimSpace(a.CWD) == "" {
		return false
	}
	cleanCWD := filepath.Clean(cwd)
	if filepath.Clean(a.CWD) == cleanCWD {
		return false
	}
	return strings.TrimSpace(a.ForegroundCWD) == "" || filepath.Clean(a.ForegroundCWD) != cleanCWD
}

func agentMatchesCWD(a herdr.Agent, cwd string) bool {
	if strings.TrimSpace(cwd) == "" {
		return false
	}
	cleanCWD := filepath.Clean(cwd)
	return (a.CWD != "" && filepath.Clean(a.CWD) == cleanCWD) ||
		(a.ForegroundCWD != "" && filepath.Clean(a.ForegroundCWD) == cleanCWD)
}

func matchAgentByCwd(agents []herdr.Agent, cwd, host string) (herdr.Agent, bool) {
	var matches []herdr.Agent
	for _, a := range agents {
		if a.Name != "" && agentMatchesCWD(a, cwd) {
			matches = append(matches, a)
		}
	}
	if len(matches) > 1 && host != "" {
		var byHost []herdr.Agent
		for _, a := range matches {
			if a.Agent == host {
				byHost = append(byHost, a)
			}
		}
		matches = byHost
	}
	if len(matches) != 1 {
		return herdr.Agent{}, false
	}
	return matches[0], true
}

func registeredHook(ctx context.Context, env Env, d deployment, a herdr.Agent, sessionID string) (hook, error) {
	registered := false
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		_, found, err := s.Role(a.Name)
		registered = found
		return err
	}); err != nil {
		// Let the hook handler own transient store faults. In particular,
		// `wait` retries a busy store and restarts itself for a newer schema.
		if isStoreCode(err, store.CodeBusy) || isStoreCode(err, store.CodeSchemaTooNew) {
			return hook{d: d, role: a.Name, paneID: a.PaneID}, nil
		}
		return hook{}, storeFailure(err)
	}
	h := hook{d: d, role: a.Name, paneID: a.PaneID}
	if registered || a.Name == store.Meta {
		return h, nil
	}
	message := fmt.Sprintf("named agent %q is not registered as a role", a.Name)
	if d.cfg.Hierarchy.Mode != "enforce" {
		h.warn = "herdarchy: " + message
		return h, nil
	}
	newFault := false
	err := store.Write(ctx, d.root, d.seed(), env.Now(), func(tx *store.Tx) error {
		var err error
		newFault, err = tx.RecordEnforcerEventOnce(store.EnforcerEvent{
			Enforcer: "mail_hook_registration", Host: a.Agent, Role: a.Name,
			SessionID: sessionID, Decision: "error", Detail: "unregistered named agent",
		})
		return err
	})
	if err != nil {
		return hook{}, storeFailure(err)
	}
	if !newFault {
		return hook{}, errNoHook
	}
	return hook{}, &failure{code: "unregistered_role", scope: "hierarchy", exit: ExitError,
		message: message, next: "Ask meta to adopt this named agent before using mail or spawn."}
}

func matchAgentBySession(ctx context.Context, d deployment, agents []herdr.Agent, sessionID string) (herdr.Agent, bool) {
	var byHerdr []herdr.Agent
	for _, a := range agents {
		if a.AgentSession != nil && a.AgentSession.Value == sessionID {
			byHerdr = append(byHerdr, a)
		}
	}
	if len(byHerdr) == 1 && byHerdr[0].Name != "" {
		return byHerdr[0], true
	}
	if len(byHerdr) > 0 {
		return herdr.Agent{}, false
	}
	byRole := map[string][]herdr.Agent{}
	for _, a := range agents {
		if a.Name != "" {
			byRole[a.Name] = append(byRole[a.Name], a)
		}
	}
	var matches []herdr.Agent
	_ = store.Read(ctx, d.root, func(s *store.Snapshot) error {
		for role, list := range byRole {
			if len(list) != 1 {
				continue
			}
			rt, err := s.Turn(role)
			if err == nil && rt.Session == sessionID {
				matches = append(matches, list[0])
			}
		}
		return nil
	})
	if len(matches) == 1 {
		return matches[0], true
	}
	return herdr.Agent{}, false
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

// isHerdrDown reports whether err is the failure of herdr not answering.
func isHerdrDown(err error) bool {
	var f *failure
	return errors.As(err, &f) && f.code == "herdr_unavailable"
}

// runHook runs one hook step and returns its exit code: 0, or 1 on a fault.
func runHook(ctx context.Context, env Env, step hookStep, host string) int {
	if err := validHost(host); err != nil {
		return hookExit(env, step.name, err)
	}
	in, err := readHookInput(env.Stdin)
	if err == nil {
		in = normalizeHookInput(host, in)
		// Antigravity PreInvocation fires before every model call in a turn;
		// skip non-initial invocations immediately with a valid empty JSON object.
		if host == hostAgy && step.name == "prompt" && in.InvocationNum > 0 {
			writeAgyNoop(env.Stdout, step.name)
			return ExitOK
		}
		var h hook
		h, err = resolveHook(ctx, env, in.SessionID, in.Cwd, host)
		h.host = host
		switch {
		case err != nil:
			if host == hostAgy && errors.Is(err, errNoHook) {
				writeAgyNoop(env.Stdout, step.name)
			}
		case in.SessionID == "":
			err = errNoSession
		default:
			if h.warn != "" {
				fmt.Fprintln(env.Stderr, h.warn)
			}
			err = step.run(ctx, env, h, in)
			recordHookLiveness(ctx, env, h, step.name, in.SessionID, err)
			if err == nil {
				switch step.name {
				case "prompt":
					if h.host != hostAgy || in.InvocationNum == 0 {
						event := "UserPromptSubmit"
						if h.host == hostAgy {
							event = "PreInvocation"
						}
						syncTabTitleBestEffort(ctx, env, in.SessionID, event)
					}
				case "stop":
					if h.host != hostAgy || in.TerminationReason != "ERROR" {
						syncTabTitleBestEffort(ctx, env, in.SessionID, "Stop")
					}
				}
			}
			if err == nil && (step.name == "start" || step.name == "stop" || step.name == "model-request") {
				syncWorkerModelRoleNameBestEffort(ctx, env, h.d, h.role, h.paneID, h.host,
					in.Model, in.TranscriptPath, false)
			}
		}
	}
	return hookExit(env, step.name, err)
}

func recordHookLiveness(ctx context.Context, env Env, h hook, stepName, sessionID string, runErr error) {
	if runErr != nil {
		var se *store.Error
		if errors.As(runErr, &se) && (se.Code == store.CodeBusy || se.Code == store.CodeMissing || se.Code == store.CodeSchemaUnsupported) {
			return
		}
	}
	decision := "ok"
	detail := ""
	if runErr != nil {
		decision = "error"
		detail = runErr.Error()
		if r := []rune(detail); len(r) > 200 {
			detail = string(r[:200])
		}
	}
	wctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	_ = store.Write(wctx, h.d.root, h.d.seed(), env.Now(), func(tx *store.Tx) error {
		_, err := tx.RecordEnforcerEvent(store.EnforcerEvent{
			Enforcer:  "mail_hook_" + stepName,
			Host:      h.host,
			Role:      h.role,
			SessionID: sessionID,
			Decision:  decision,
			Detail:    detail,
		})
		return err
	})
}

// hookExit reports err on standard error, followed by the next action that
// a command prints for it, if any, and returns the hook's exit code.
func hookExit(env Env, step string, err error) int {
	// A missing store is a fault: the deployment config names a local
	// target, so this machine is set up for a store.
	if err == nil || errors.Is(err, errNoHook) {
		return ExitOK
	}
	fmt.Fprintf(env.Stderr, "herdarchy mail hook %s: %v\n", step, err)
	var f *failure
	var e *store.Error
	switch {
	case errors.As(err, &f):
	case errors.As(err, &e):
		f = storeFailure(e)
	}
	if f != nil && f.next != "" {
		fmt.Fprintln(env.Stderr, f.next)
	}
	return ExitError
}

// enterSession returns the role's turn record for session. When the record
// names another session, or fresh is set, that session has gone: every ask
// it was shown goes back to unread mail, and its asker is told. The record
// then names session, with no turn running.
func enterSession(tx *store.Tx, h hook, session string, fresh bool, actor string) (store.RoleTurn, error) {
	rt, err := tx.Turn(h.role)
	if err != nil || rt.Session == session && !fresh {
		return rt, err
	}
	shown, err := tx.ShownAsks(h.role)
	if err != nil {
		return rt, err
	}
	for i := range shown {
		waiting, err := tx.HasOpenForward(shown[i].ID)
		if err != nil {
			return rt, err
		}
		if waiting {
			continue
		}
		if err := requeue(tx, h.role, &shown[i], "the session it was shown to has gone", actor); err != nil {
			return rt, err
		}
	}
	rt = store.RoleTurn{Session: session, Turn: store.TurnIdle}
	return rt, tx.SetTurn(h.role, rt)
}

// requeue puts ask back as unread mail of role and tells its asker why, in
// a note that wakes nobody.
func requeue(tx *store.Tx, role string, ask *store.Message, why, actor string) error {
	if err := tx.ReturnAsk(ask, actor); err != nil {
		return err
	}
	body := fmt.Sprintf("%s: your ask %s is shown again, because %s.", role, ask.ID, why)
	_, err := tx.Send(store.Message{From: role, To: ask.From, Kind: store.KindNote, Re: &ask.ID, Body: body}, actor)
	return err
}

// backgroundTasks are the background_tasks types that the Claude Code hooks
// reference lists for the Stop input. Claude Code wakes the session when
// such work ends; an entry of any other type is not counted.
var backgroundTasks = map[string]bool{
	"shell": true, "subagent": true, "monitor": true, "workflow": true,
	"teammate": true, "cloud session": true, "MCP task": true,
}

// backgroundWork reports whether raw, the background_tasks of a Stop input,
// lists work of a known type. A value that is not such a list counts as none.
func backgroundWork(raw json.RawMessage) bool {
	var tasks []struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &tasks) != nil {
		return false
	}
	for _, t := range tasks {
		if backgroundTasks[t.Type] {
			return true
		}
	}
	return false
}

// startHook records the session of the role with no turn running and adds
// unread replies and notes to the context. A session that is resumed with
// a turn recorded as running lost that turn: its ask goes back to unread
// mail. After compaction, which can happen during a turn, it changes
// nothing and adds the ask that the turn of the compaction's prompt ID
// holds to the context again. After /clear the session starts again with
// nothing shown. A resumed session keeps the mark that an API error or an
// Interrupt left: only a Stop clears it. Any start but compaction clears the
// background mark: the background work died with the process that ran it.
func startHook(ctx context.Context, env Env, h hook, in hookInput) error {
	if in.Source == "compact" {
		return showAskAgain(ctx, env, h, in.SessionID, in.PromptID)
	}
	err := h.write(ctx, env, func(tx *store.Tx) error {
		rt, err := enterSession(tx, h, in.SessionID, in.Source == "clear", "hook:start")
		if err != nil {
			return err
		}
		const cutWhy = "the turn it was shown to ended without a Stop"
		if err := releaseHeld(tx, h.role, rt, cutWhy, "hook:start"); err != nil {
			return err
		}
		if rt.Turn != store.TurnIdle {
			idle := store.RoleTurn{
				Session:        in.SessionID,
				Turn:           store.TurnIdle,
				WakeAfterEvent: rt.WakeAfterEvent,
				APIError:       rt.APIError,
				Interrupted:    rt.Interrupted,
				RetryCount:     rt.RetryCount,
				RetryAfter:     rt.RetryAfter,
			}
			if err := tx.SetTurn(h.role, idle); err != nil {
				return err
			}
		} else if rt.Background {
			rt.Background = false
			if err := tx.SetTurn(h.role, rt); err != nil {
				return err
			}
		}
		var out strings.Builder
		if err := collectNotes(tx, &out, h, "hook:start"); err != nil {
			return err
		}
		if err := collectOpenUserAsks(tx.Snapshot, &out, h.role); err != nil {
			return err
		}
		brief, err := roleBrief(tx.Snapshot, h.role, env)
		if err != nil {
			return err
		}
		return h.writeContext(env.Stdout, appendRoleBrief(out.String(), brief))
	})
	if err == nil {
		arrangeRoleOnStart(ctx, env, h)
	}
	return err
}

// showAskAgain adds the ask that the running turn of session, with prompt
// ID prompt, was shown to the context, after compaction may have left it
// out of the summary. Compaction between turns has a prompt ID of its own
// and shows nothing.
func showAskAgain(ctx context.Context, env Env, h hook, session, prompt string) error {
	var text string
	var brief string
	err := store.Read(ctx, h.d.root, func(s *store.Snapshot) error {
		var err error
		brief, err = roleBrief(s, h.role, env)
		if err != nil {
			return err
		}
		rt, err := s.Turn(h.role)
		if err != nil || rt.Session != session || rt.Ask == "" || rt.Prompt != prompt {
			return err
		}
		ask, err := s.Message(rt.Ask)
		if err != nil || ask == nil || ask.State != store.StateDelivered {
			return err
		}
		mail, err := deliverText(h.d.root, []store.Message{*ask}, ask)
		text = compactedNotice + mail
		return err
	})
	if err != nil {
		return err
	}
	return h.writeContext(env.Stdout, appendRoleBrief(text, brief))
}

const (
	genericRoleBrief = "Herdarchy: follow your role instructions and the herdarchy skill."
	maxRoleBriefSize = 2 * 1024
)

func roleBrief(s *store.Snapshot, role string, env Env) (brief string, err error) {
	defer func() { brief = strings.TrimSuffix(appendRoleBrief(brief, leadRepoGuidance(s, role)), "\n") }()
	var tier string
	if role == store.Meta {
		tier = "meta"
	} else {
		rec, ok, err := s.Role(role)
		if err != nil {
			return "", err
		}
		if (ok && rec.Tier == store.TierLead) || (!ok && role == "lead") {
			tier = "lead"
		}
	}
	if tier == "" {
		return "", nil
	}
	configDir, err := xdg.ConfigDir(env.Getenv)
	if err != nil {
		return genericRoleBrief, nil
	}
	cfg, err := config.Load(configDir)
	if err != nil {
		return genericRoleBrief, nil
	}
	path := cfg.Briefs.MetaFile
	if tier == "lead" {
		path = cfg.Briefs.LeadFile
	}
	if path == "" {
		return genericRoleBrief, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return genericRoleBrief, nil
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRoleBriefSize))
	if err != nil {
		return genericRoleBrief, nil
	}
	brief = strings.TrimSpace(strings.ToValidUTF8(string(data), ""))
	if brief == "" {
		return genericRoleBrief, nil
	}
	return brief, nil
}

func appendRoleBrief(context, brief string) string {
	if brief == "" {
		return context
	}
	if context != "" && !strings.HasSuffix(context, "\n") {
		context += "\n"
	}
	return context + brief + "\n"
}

const compactedNotice = "Herdarchy: the conversation was compacted during this turn. " +
	"This turn was shown the ask below before that, and has not finished it.\n"

// promptHook records that a turn runs and adds unread replies and notes to
// the context. Claude Code also runs it on a turn that wait woke, and
// inside a running turn: for a message that the user types, and for a task
// notification or a wake that the turn takes in. So it changes no ask.
func promptHook(ctx context.Context, env Env, h hook, in hookInput) error {
	return h.write(ctx, env, func(tx *store.Tx) error {
		rt, err := enterSession(tx, h, in.SessionID, false, "hook:prompt")
		if err != nil {
			return err
		}
		changed := false
		limit := limitTurn(rt, in.PromptID)
		if rt.Rearm && !limit {
			rt.Rearm = false
			changed = true
		}
		isAgyContinuation := h.host == hostAgy &&
			rt.Turn == store.TurnBusy && rt.Prompt != "" && rt.TurnID == rt.Prompt
		promptID := in.PromptID
		if h.host == hostAgy && promptID == "" && rt.Turn == store.TurnIdle {
			promptID = fmt.Sprintf("agy:%s:%d", in.SessionID, in.InitialNumSteps)
		}
		if rt.Turn == store.TurnIdle || (promptID != "" && rt.TurnID != promptID) {
			rt.Turn, rt.TurnID = store.TurnBusy, promptID
			rt.UserSpoke, rt.UserAnswerBlocked = false, false
			if rt.StartEvent, err = tx.LastEvent(); err != nil {
				return err
			}
			changed = true
		}
		if rt.RetryCount > 0 && rt.RetryAfter == "" && promptID != "" &&
			(strings.HasPrefix(strings.TrimSpace(in.Prompt), transientRetryPromptPrefix) || strings.HasPrefix(strings.TrimSpace(in.LastUserInput), transientRetryPromptPrefix)) {
			rt.Ask, rt.Filed = rt.Filed, ""
			rt.Prompt, rt.Stops = promptID, 0
			changed = true
		}
		if !isAgyContinuation && h.role == store.Meta && isUserPrompt(in.Prompt) && !rt.UserSpoke {
			rt.UserSpoke = true
			changed = true
		}
		if changed {
			if err := tx.SetTurn(h.role, rt); err != nil {
				return err
			}
		}
		if limit {
			return h.writeContext(env.Stdout, "")
		}
		var out strings.Builder
		if err := collectNotes(tx, &out, h, "hook:prompt"); err != nil {
			return err
		}
		if err := collectOpenUserAsks(tx.Snapshot, &out, h.role); err != nil {
			return err
		}
		return h.writeContext(env.Stdout, out.String())
	})
}

// limitTurn reports whether the turn with ID id is the one that the waiter
// woke at its limit after an Interrupt: the turn of the last Stop once one
// has run, else the woken turn whose prompt hook recorded id, or, before
// any hook recorded it, the next turn. Its hooks show it no mail and keep
// the session's mark, so that the mail the user's Esc left unread stays
// unread and does not wake the role.
func limitTurn(rt store.RoleTurn, id string) bool {
	if !rt.Rearm {
		return false
	}
	if rt.Prompt != "" {
		return rt.Prompt == id
	}
	return rt.TurnID == "" || rt.TurnID == id
}

func collectOpenUserAsks(s *store.Snapshot, b *strings.Builder, role string) error {
	if role != store.Meta {
		return nil
	}
	asks, err := s.OpenUserAsks()
	if err != nil || len(asks) == 0 {
		return err
	}
	b.WriteString("Open asks to user (file the user's answer with `herdarchy mail reply ID \"...\"`):\n")
	for i := range asks {
		a := &asks[i]
		origin, err := s.OriginOf(a)
		if err != nil {
			return err
		}
		fmt.Fprintf(b, "  %s (from %s): %s\n", a.ID, origin, excerpt(a.Body, 120))
	}
	return nil
}

// releaseHeld returns the ask that the turn record rt holds, if it is still
// delivered, to unread mail of role, and tells its asker why.
func releaseHeld(tx *store.Tx, role string, rt store.RoleTurn, why, actor string) error {
	if rt.Ask == "" {
		return nil
	}
	ask, err := tx.Message(rt.Ask)
	if err != nil || ask.State != store.StateDelivered {
		return err
	}
	waiting, err := tx.HasOpenForward(ask.ID)
	if err != nil || waiting {
		return err
	}
	return requeue(tx, role, ask, why, actor)
}

// collectNotes appends the role's unread replies and notes to b, which the
// host adds to the context.
func collectNotes(tx *store.Tx, b *strings.Builder, h hook, actor string) error {
	msgs, err := tx.DeliverNotes(h.role, actor)
	if err != nil || len(msgs) == 0 {
		return err
	}
	text, err := deliverText(h.d.root, msgs, nil)
	if err != nil {
		return err
	}
	b.WriteString(text)
	return nil
}

// stopDecision is the Stop hook output that keeps the turn going.
type stopDecision struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason"`
}

// noText is filed when a turn ends with no text.
const noText = "(The turn ended with no text.)"

func stopHook(ctx context.Context, env Env, h hook, in hookInput) error {
	if h.host == hostAgy {
		switch in.TerminationReason {
		case "ERROR":
			if err := stopFailureHook(ctx, env, h, in); err != nil {
				return err
			}
			return h.writeStopDecision(env.Stdout, "")
		case "USER_CANCELED":
			if in.Source == "" {
				in.Source = hostAgy
			}
			if in.Reason == "" {
				in.Reason = in.TerminationReason
			}
			if err := interruptHook(ctx, env, h, in); err != nil {
				return err
			}
			return h.writeStopDecision(env.Stdout, "")
		}
		if in.LastAssistantMessage == nil && in.TranscriptPath != "" {
			if msg := lastAgyAssistantMessage(in.TranscriptPath); msg != "" {
				in.LastAssistantMessage = &msg
			}
		}
	} else if in.PromptID == "" {
		return errNoPrompt
	}
	last := ""
	if in.LastAssistantMessage != nil {
		last = *in.LastAssistantMessage
	}
	var taskStatus string
	var taskMsg *store.Message
	isImpl, headSHA := false, ""
	if verdictOf(last) == store.VerdictDone {
		var headErr error
		isImpl, headSHA, headErr = resolveRoleWorktreeHead(ctx, env, h.d.root, h.role)
		if headErr != nil {
			return headErr
		}
	}
	err := h.write(ctx, env, func(tx *store.Tx) error {
		taskStatus, taskMsg = "", nil
		rt, err := enterSession(tx, h, in.SessionID, false, "hook:stop")
		if err != nil {
			return err
		}
		promptID := in.PromptID
		if promptID == "" && h.host == hostAgy {
			promptID = agyStopPromptID(rt, in, env.Now())
		}
		stops := 1
		if rt.Prompt == promptID {
			stops = rt.Stops + 1
		}
		if limitTurn(rt, promptID) {
			if err := tx.SetTurn(h.role, store.RoleTurn{
				Session:        in.SessionID,
				Turn:           store.TurnIdle,
				Prompt:         promptID,
				Stops:          stops,
				WakeAfterEvent: rt.WakeAfterEvent,
				APIError:       rt.APIError,
				Interrupted:    true,
				Rearm:          true,
				RetryCount:     rt.RetryCount,
				RetryAfter:     rt.RetryAfter,
			}); err != nil {
				return err
			}
			return h.writeStopDecision(env.Stdout, "")
		}
		canBlock := stops <= stopLimit(env)
		// held is the ask the next Stop of this turn files on, and filed
		// the ask this turn filed its end on: a turn shows one ask.
		var held *store.Message
		filed := ""
		reason := ""
		switch {
		case rt.Prompt != promptID:
			if err := releaseHeld(tx, h.role, rt, unfiledWhy, "hook:stop"); err != nil {
				return err
			}
		case rt.Filed != "":
			if err := noteOnFiled(tx, h.role, rt.Filed, last); err != nil {
				return err
			}
			filed = rt.Filed
		case rt.Ask != "":
			ask, err := tx.Message(rt.Ask)
			if err != nil {
				return err
			}
			var evErr error
			if ask.State == store.StateDelivered && verdictOf(last) == store.VerdictDone {
				waiting, werr := tx.HasOpenForward(ask.ID)
				if werr != nil {
					return werr
				}
				if !waiting {
					evErr = gatecore.CheckDoneEvidenceInTx(tx, h.role, ask.TaskID, isImpl, headSHA)
				}
			}
			if evErr != nil {
				if !isStoreCode(evErr, store.CodeEvidenceMissing) {
					return evErr
				}
				_, _ = tx.RecordEnforcerEvent(store.EnforcerEvent{
					Enforcer: "done_evidence_gate",
					Role:     h.role,
					Decision: "block",
					Detail:   evErr.Error(),
				})
				if canBlock {
					held = ask
					reason = fmt.Sprintf(
						"%s. Run 'herdarchy evidence run|pr|render ...' (or 'herdarchy evidence waiver --reason ...') for the current HEAD before reporting DONE.",
						evErr.Error())
				} else {
					noteBody := fmt.Sprintf("%s attempted DONE on ask %s without fresh evidence (%s); ask returned to unread.",
						h.role, ask.ID, evErr.Error())
					if _, err := tx.Send(store.Message{
						From: h.role, To: ask.From, Kind: store.KindNote, Re: &ask.ID, Body: noteBody,
					}, "hook:stop"); err != nil {
						return err
					}
					if err := tx.ReturnAsk(ask, "hook:stop"); err != nil {
						return err
					}
				}
				break
			}
			again, filedMsg, err := fileTurnEnd(tx, h.role, ask, last, canBlock)
			if err != nil {
				return err
			}
			if filedMsg != nil && filedMsg.TaskID != "" {
				switch filedMsg.Kind {
				case store.KindReply:
					if taskStatus, err = taskStatusForAnswer(tx.Snapshot, ask); err != nil {
						return err
					}
					taskMsg = filedMsg
				case store.KindAsk:
					taskStatus, taskMsg = taskStatusBlocked, filedMsg
				}
			}
			if again {
				held = ask
				reason = fmt.Sprintf(
					"Your last message went to %s as a note on its ask %s, without a verdict.",
					ask.From, ask.ID)
			} else {
				filed = ask.ID
			}
		}
		var shown []store.Message
		backlog := ""
		switch {
		case !canBlock || filed != "":
		case h.role == store.Meta:
			if shown, err = deliverIfWaking(tx, h.role, tx.Deliver); err != nil {
				return err
			}
		default:
			var next *store.Message
			if held == nil {
				if next, err = tx.NextAsk(h.role); err != nil {
					return err
				}
			}
			waking, err := tx.Waking(h.role, 0)
			if err != nil {
				return err
			}
			if next != nil || waking || held != nil {
				if shown, err = tx.DeliverNotes(h.role, "hook:stop"); err != nil {
					return err
				}
			}
			if next != nil {
				if err := tx.ShowAsk(next, "hook:stop"); err != nil {
					return err
				}
				shown, held = append(shown, *next), next
				if backlog, err = backlogText(tx.Snapshot, h.role, next.ID); err != nil {
					return err
				}
			}
		}
		if len(shown) > 0 {
			text, err := deliverText(h.d.root, shown, held)
			if err != nil {
				return err
			}
			reason = strings.TrimSpace(reason + "\n\n" + text + backlog)
		} else if held != nil {
			reason += " " + filedOn(held)
		}
		next := store.RoleTurn{
			Session: in.SessionID,
			Turn:    store.TurnIdle,
			Prompt:  promptID,
			Stops:   stops,
			Filed:   filed,
		}
		if reason == "" && canBlock && h.role == store.Meta &&
			rt.TurnID == promptID && rt.UserSpoke && !rt.UserAnswerBlocked {
			openAsks, err := tx.OpenUserAsksBefore(rt.StartEvent)
			if err != nil {
				return err
			}
			if len(openAsks) > 0 {
				acted, err := tx.UserAskActedSince(rt.StartEvent)
				if err != nil {
					return err
				}
				if !acted {
					var b strings.Builder
					b.WriteString("The user spoke in this turn and open asks to user remain unfiled. " +
						"If the user answered any of them, file the answer with " +
						"`herdarchy mail reply ID \"<answer>\"` (which relays it down any forward chain); " +
						"otherwise end the turn.\n")
					for i := range openAsks {
						a := &openAsks[i]
						origin, err := tx.OriginOf(a)
						if err != nil {
							return err
						}
						fmt.Fprintf(&b, "  %s (from %s): %s\n", a.ID, origin, excerpt(a.Body, 120))
					}
					reason = strings.TrimSpace(b.String())
					next.UserAnswerBlocked = true
				}
			}
		}
		if reason != "" {
			next.Turn, next.TurnID, next.StartEvent = store.TurnBusy, promptID, rt.StartEvent
			sameTurn := rt.Turn == store.TurnBusy && rt.TurnID == promptID
			if sameTurn {
				next.UserSpoke = rt.UserSpoke
				if !next.UserAnswerBlocked {
					next.UserAnswerBlocked = rt.UserAnswerBlocked
				}
			} else if next.StartEvent, err = tx.LastEvent(); err != nil {
				return err
			}
		}
		if held != nil {
			next.Ask = held.ID
		}
		next.Background = next.Turn == store.TurnIdle && backgroundWork(in.BackgroundTasks)
		if err := tx.SetTurn(h.role, next); err != nil {
			return err
		}
		return h.writeStopDecision(env.Stdout, reason)
	})
	if err == nil {
		notifyTask(ctx, env, h.d.taskCommand, taskStatus, taskMsg)
	}
	return err
}

// deliverIfWaking delivers the unread mail of role with deliver when some
// of it wakes the role.
func deliverIfWaking(
	tx *store.Tx,
	role string,
	deliver func(role, actor string) ([]store.Message, error),
) ([]store.Message, error) {
	waking, err := tx.Waking(role, 0)
	if err != nil || !waking {
		return nil, err
	}
	return deliver(role, "hook:stop")
}

// fileTurnEnd files last, the last message of the turn, on ask, the ask the
// turn was shown. It reports whether the turn is to go on with the same
// ask, to give a verdict: the first time a turn ends without one on the
// ask, as the store records, when canBlock allows a block. When it does
// not, that first time sends the ask back to unread mail instead, so that
// wait wakes a turn that is shown it. After DONE, when role has no unread
// ask, the ask it set aside that waits on no answer and was shown least recently goes back to
// unread mail, so that wait wakes a turn that is shown it: one for each
// DONE, so a set-aside ask comes back no more often than role answers asks.
// When the ask was answered or closed during the turn, last goes to the
// asker in a note that wakes nobody.
func fileTurnEnd(
	tx *store.Tx,
	role string,
	ask *store.Message,
	last string,
	canBlock bool,
) (again bool, filed *store.Message, err error) {
	if strings.TrimSpace(last) == "" {
		last = noText
	}
	if ask.State != store.StateDelivered {
		body := fmt.Sprintf("%s's turn on your ask %s ended after the ask was %s: %s", role, ask.ID, ask.State, last)
		note := store.Message{
			From: role, To: ask.From, Kind: store.KindNote, Re: &ask.ID, Body: body,
		}
		_, err := tx.Send(note, "hook:stop")
		return false, nil, err
	}
	// If the role forwarded this ask up the chain during the turn, leave it
	// delivered waiting on that forward instead of filing or demanding a verdict.
	if waiting, err := tx.HasOpenForward(ask.ID); err != nil || waiting {
		return false, nil, err
	}
	verdict := verdictOf(last)
	filed, err = tx.FileTurnEnd(role, ask, verdict, last, "hook:stop")
	if err != nil {
		return false, nil, err
	}
	switch verdict {
	case store.VerdictDone:
		next, err := tx.NextAsk(role)
		if err != nil || next == nil || next.State != store.StateDelivered {
			return false, filed, err
		}
		return false, filed, tx.ReturnAsk(next, "hook:stop")
	case "":
	default:
		return false, filed, nil
	}
	first, err := tx.RequestVerdict(ask.ID)
	if err != nil || !first || canBlock {
		return first, filed, err
	}
	return false, filed, tx.ReturnAsk(ask, "hook:stop")
}

// noteOnFiled sends last, the last message of a Stop of a turn that went
// on after it filed its end on the ask id, to the asker in a note on that
// ask that wakes nobody.
func noteOnFiled(tx *store.Tx, role, id, last string) error {
	ask, err := tx.Message(id)
	if err != nil {
		return err
	}
	if strings.TrimSpace(last) == "" {
		last = noText
	}
	body := fmt.Sprintf(
		"%s's turn on your ask %s went on after its end was sent to you, and ended again: %s",
		role, ask.ID, last)
	note := store.Message{
		From: role, To: ask.From, Kind: store.KindNote, Re: &ask.ID, Body: body,
	}
	_, err = tx.Send(note, "hook:stop")
	return err
}

// backlogListed is the most open asks that the backlog line names, so that
// the line stays short however many asks wait.
const backlogListed = 5

// backlogText lists the open asks of role other than shown, with their
// senders, so that the agent sees what waits behind the ask of this turn.
func backlogText(s *store.Snapshot, role, shown string) (string, error) {
	open, err := s.OpenAsksForRole(role)
	if err != nil {
		return "", err
	}
	var others []string
	for i := range open {
		if open[i].ID != shown {
			others = append(others, fmt.Sprintf("%s from %s", open[i].ID, open[i].From))
		}
	}
	if len(others) == 0 {
		return "", nil
	}
	list := others
	if len(list) > backlogListed {
		list = list[:backlogListed]
	}
	text := fmt.Sprintf("\n\nOther open asks waiting (%d): %s", len(others), strings.Join(list, ", "))
	if more := len(others) - len(list); more > 0 {
		text += fmt.Sprintf(", and %d more", more)
	}
	return text + ".", nil
}

// filedOn tells the turn which ask its last message is filed on.
func filedOn(ask *store.Message) string {
	return fmt.Sprintf("The last message of this turn is filed on ask %s from %s. "+
		"Start its first or last line with DONE (finished; this answers the ask), "+
		"BLOCKED (cannot go on) or QUESTION (needs an answer).", ask.ID, ask.From)
}

func stopFailureHook(ctx context.Context, env Env, h hook, in hookInput) error {
	maxRetries := h.d.cfg.Mail.EffectiveTransientRetryMax()
	exhausted := false
	if isTransientStreamDisconnect(in) && maxRetries > 0 {
		scheduled := false
		err := h.write(ctx, env, func(tx *store.Tx) error {
			scheduled, exhausted = false, false
			rt, err := enterSession(tx, h, in.SessionID, false, "hook:stopfailure")
			if err != nil {
				return err
			}
			promptID := in.PromptID
			if promptID == "" && h.host == hostAgy {
				promptID = agyStopPromptID(rt, in, env.Now())
			}
			if rt.Interrupted || rt.RetryCount >= maxRetries {
				exhausted = rt.RetryCount >= maxRetries
				return nil
			}
			if rt.Ask != "" && rt.Prompt != promptID {
				if err := releaseHeld(tx, h.role, rt, unfiledWhy, "hook:stopfailure"); err != nil {
					return err
				}
				rt.Ask, rt.Prompt, rt.Stops, rt.Filed = "", "", 0, ""
			} else if rt.Ask != "" {
				rt.Ask, rt.Filed = "", rt.Ask
			}
			nextRetry := rt.RetryCount + 1
			rt.Turn, rt.TurnID, rt.StartEvent = store.TurnIdle, "", 0
			rt.APIError, rt.Interrupted, rt.Rearm, rt.Background = false, false, false, false
			rt.RetryCount = nextRetry
			rt.RetryAfter = env.Now().Add(h.d.cfg.Mail.EffectiveTransientRetryCooldown()).UTC().Format(time.RFC3339Nano)
			if err := tx.SetTurn(h.role, rt); err != nil {
				return err
			}
			_, err = tx.RecordEnforcerEvent(store.EnforcerEvent{
				Enforcer: "transient_api_retry", Role: h.role, SessionID: in.SessionID,
				Decision: "ok", Detail: fmt.Sprintf("scheduled %d/%d", nextRetry, maxRetries),
			})
			scheduled = err == nil
			return err
		})
		if err != nil {
			return err
		}
		if scheduled {
			return nil
		}
	}
	body := fmt.Sprintf("%s stopped on an API error: %s", h.role, orUnknown(in.Error))
	if exhausted {
		body += fmt.Sprintf("\ntransient retries exhausted (%d/%d)", maxRetries, maxRetries)
	}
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
	err := endTurn(ctx, env, h, in, body, true, "hook:stopfailure")
	if err == nil {
		syncTabTitleBestEffort(ctx, env, in.SessionID, "StopFailure")
	}
	return err
}

// silencedNote tells the asker that the mail that the role had not read at
// the mark of an API error does not wake it. The second verb says when the
// mark was taken: markAtStart or markAtEnd.
const silencedNote = "\n%s is not woken again for the mail it had not read %s, " +
	"until one of its turns ends with a Stop or a new session of it starts, " +
	"but for one wake at its waiter's limit (23 hours by default); mail sent to it since then wakes it."

// escSilencedNote is silencedNote once a turn of the session has ended on an
// Interrupt: the turn that the waiter starts at its limit is shown none of
// that mail and keeps the mark.
const escSilencedNote = "\n%s is not woken again for the mail it had not read %s, " +
	"until a new session of it starts or one of its turns ends with a Stop, " +
	"other than the turn that its waiter starts at its limit (23 hours by default), " +
	"which is shown none of that mail; mail sent to it since then wakes it."

const (
	markAtStart = "when this turn started"
	markAtEnd   = "when this turn ended"
)

func interruptHook(ctx context.Context, env Env, h hook, in hookInput) error {
	body := fmt.Sprintf("%s: the turn was interrupted (source %s, reason %s",
		h.role, orUnknown(in.Source), orUnknown(in.Reason))
	if in.Via != "" {
		body += ", via " + in.Via
	}
	return endTurn(ctx, env, h, in, body+").", false, "hook:interrupt")
}

func orUnknown(s string) string {
	if s == "" {
		return "unknown"
	}
	return s
}

// endTurn records that no turn runs and, for a role other than Meta, sends
// body in a note to the asker of the ask the turn was shown, which is set
// aside, or of the ask the turn filed its end on, or else to the role's
// parent. An ask that a turn with another prompt ID holds goes back to
// unread mail: that turn ended without filing an answer.
//
// The record marks the mail the role had, so that the waiter does not wake
// it for that mail: after an API error a woken turn would retry into the
// same error, and after an Interrupt it would undo the user's Esc. An API
// error marks the last message event at the start of its turn, so that
// mail sent while the turn ran still wakes the role; an Interrupt, or an
// API error of a turn whose start no hook recorded, marks the last message
// event now. A Stop of the session clears the mark. The note after an API error wakes
// its recipient only when it is the first since such a Stop, so that one
// episode of errors wakes the asker once.
func endTurn(ctx context.Context, env Env, h hook, in hookInput, body string, apiError bool, actor string) error {
	if in.PromptID == "" && h.host == hostClaude {
		return errNoPrompt
	}
	return h.write(ctx, env, func(tx *store.Tx) error {
		rt, err := enterSession(tx, h, in.SessionID, false, actor)
		if err != nil {
			return err
		}
		promptID := in.PromptID
		if promptID == "" {
			switch h.host {
			case hostAgy:
				promptID = agyStopPromptID(rt, in, env.Now())
			case hostCodex:
				if rt.Turn == store.TurnBusy && rt.TurnID != "" {
					promptID = rt.TurnID
				} else {
					promptID = fmt.Sprintf("codex:%s:%s:%d", in.SessionID, actor, env.Now().UnixNano())
				}
			}
		}
		if rt.Ask != "" && rt.Prompt != promptID {
			if err := releaseHeld(tx, h.role, rt, unfiledWhy, actor); err != nil {
				return err
			}
			rt.Ask = ""
		}
		next := store.RoleTurn{
			Session:     in.SessionID,
			Turn:        store.TurnIdle,
			APIError:    rt.APIError || apiError,
			Interrupted: rt.Interrupted || !apiError,
			RetryCount:  rt.RetryCount,
			RetryAfter:  "",
		}
		markedAt := markAtEnd
		if apiError && rt.Turn == store.TurnBusy && rt.TurnID == promptID {
			next.WakeAfterEvent, markedAt = rt.StartEvent, markAtStart
		} else if next.WakeAfterEvent, err = tx.LastEvent(); err != nil {
			return err
		}
		if err := tx.SetTurn(h.role, next); err != nil {
			return err
		}
		if h.role == store.Meta {
			return nil
		}
		m := store.Message{From: h.role, Kind: store.KindNote, Body: body, Wakes: apiError && !rt.APIError}
		on := rt.Ask
		if on == "" && (rt.Prompt == promptID || rt.RetryCount > 0) {
			on = rt.Filed
		}
		if on != "" {
			ask, err := tx.Message(on)
			if err != nil {
				return err
			}
			m.To, m.Re = ask.From, &ask.ID
			if on == rt.Ask {
				m.Body += fmt.Sprintf(
					"\nYour ask %s is set aside: after a DONE of this session, or at the first Stop "+
						"of a later turn, when no unread ask is left, the set-aside ask shown least recently that "+
						"does not wait on an answer to its BLOCKED or QUESTION comes back.",
					ask.ID)
			}
		} else if m.To, err = tx.ParentOf(h.role); err != nil {
			return err
		}
		silenced, err := tx.Silenced(h.role, next.WakeAfterEvent)
		if err != nil {
			return err
		}
		if silenced {
			note := silencedNote
			if next.Interrupted {
				note = escSilencedNote
			}
			m.Body += fmt.Sprintf(note, h.role, markedAt)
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
	v, _ := verdictLine(text)
	return v
}

// verdictLine is verdictOf that also returns the line the verdict came from.
func verdictLine(text string) (string, string) {
	var lines []string
	for line := range strings.Lines(text) {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return "", ""
	}
	for _, line := range []string{lines[len(lines)-1], lines[0]} {
		word := strings.TrimLeft(line, "*_`#>- \t")
		for _, v := range verdicts {
			rest, ok := strings.CutPrefix(word, v)
			if !ok {
				continue
			}
			r, _ := utf8.DecodeRuneInString(rest)
			if rest == "" || !(unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_') {
				if v == store.VerdictBlocked && negatedBlocked(rest) {
					continue
				}
				return v, line
			}
		}
	}
	return "", ""
}

func negatedBlocked(rest string) bool {
	rest = strings.TrimLeft(rest, " \t")
	lower := strings.ToLower(rest)
	for _, prefix := range []string{"is not", "was not", "not"} {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		rest := lower[len(prefix):]
		if rest == "" {
			return true
		}
		r, _ := utf8.DecodeRuneInString(rest)
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' {
			return true
		}
	}
	return strings.HasPrefix(rest, "では") || strings.HasPrefix(rest, "なし")
}

// deliverText renders msgs, oldest first, and says that the turn's last
// message is filed on held, when it is not nil. Body lines are indented, so
// that no body can pass for a message header. When the text is longer than
// mailInlineLimit characters, it is written in full to the mail directory
// of root, named after the first message, and only its start is returned.
func deliverText(root string, msgs []store.Message, held *store.Message) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b,
		"Herdarchy mail: %d message(s), oldest first. Each starts with a line "+
			"\"--- KIND ID from SENDER\"; its body lines are indented by two spaces.\n",
		len(msgs))
	if held != nil {
		b.WriteString(filedOn(held) + " Other asks are shown one at a time, after this one.\n")
	}
	for _, m := range msgs {
		fmt.Fprintf(&b, "\n--- %s %s from %s", m.Kind, m.ID, m.From)
		if m.Re != nil {
			fmt.Fprintf(&b, ", re %s", *m.Re)
		}
		if m.TaskID != "" {
			fmt.Fprintf(&b, ", task %s", m.TaskID)
		}
		if m.Due != nil {
			fmt.Fprintf(&b, ", due %s", store.Stamp(*m.Due))
		}
		fmt.Fprintf(&b, ", sent %s\n", store.Stamp(m.SentAt))
		for line := range strings.Lines(m.Body) {
			b.WriteString("  " + strings.TrimSuffix(line, "\n") + "\n")
		}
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
	if err := safefs.WritePrivateFile(path, ".mail-*", []byte(text)); err != nil {
		return "", err
	}
	shown := []rune(text)[:mailShownLimit]
	return fmt.Sprintf(
		"%s\n\n[Cut at %d of %d characters. The full mail is in %s.]\n",
		string(shown), mailShownLimit, n, path), nil
}

// wakeNotice is what wait prints when mail wakes the role. The mail itself
// is shown by the hooks of the woken turn, one ask per turn. When the turn
// that takes the wake in can show no more, because it filed its end or is
// past its 8th Stop, the next turn shows it. With several asks unread, each
// is shown in a woken turn of its own, which gets a notice of its own.
const wakeNotice = "Herdarchy: new mail for %s. It is shown by the end of this turn or of a later one.\n"

// rearmNotice is what wait prints when it wakes an idle session at its
// limit: the Stop hook of that turn starts a new waiter.
const rearmNotice = "Herdarchy: the mail waiter for %s has reached its time limit. " +
	"This turn only starts a new one: end it.\n"

// waitRestartNotice is what wait prints when the executable was replaced or
// the store schema is newer than this build.
const waitRestartNotice = "Herdarchy: the mail waiter is restarting because the herdarchy executable or store schema was updated. " +
	"This turn only restarts the mail waiter; there is no new mail. End this turn.\n"

// runWait waits until no turn of its session runs and the role has unread
// mail that wakes it, then prints wakeNotice on standard error and returns
// ExitRefused, which tells Claude Code to wake the session. On a newer store
// schema or replaced executable, it prints waitRestartNotice and returns
// ExitWaitRestart, which the plugin maps to ExitRefused. At limit it wakes an
// idle session in the same way with rearmNotice. It returns ExitOK
// at once when another waiter holds its session, and without waking on a
// signal, at limit when a turn runs, or when its session has gone: its
// parent process changed, or another session of the role started. Every
// followEvery polls it asks herdr for the pane name and follows a rename,
// as waiter.follow describes. While herdr does not answer at its start,
// it asks again every poll, and reports that fault
// with exit 1 only at limit. A store fault on the first read is reported
// with exit 1; later ones are waited out and reported with exit 1 if they
// still hold at limit.
func runWait(ctx context.Context, env Env, limit time.Duration) int {
	return runWaitWithExecutable(ctx, env, limit, executableFileInfo)
}

func runWaitWithExecutable(
	ctx context.Context,
	env Env,
	limit time.Duration,
	executableInfo func() (os.FileInfo, error),
) int {
	startedExecutable, err := executableInfo()
	if err != nil {
		return hookExit(env, "wait", fmt.Errorf("read executable identity: %w", err))
	}
	parent := parentPID()
	in, err := readHookInput(env.Stdin)
	// Drain the rest so that a write by Claude Code never blocks.
	go io.Copy(io.Discard, env.Stdin)
	if err != nil {
		return hookExit(env, "wait", err)
	}
	deadline := time.NewTimer(limit)
	defer deadline.Stop()
	// herdr names the role. A waiter that ended while herdr did not answer
	// would leave an idle session that no hook wakes, so it asks again.
	h, err := resolveHook(ctx, env, in.SessionID, in.Cwd, hostClaude)
	for isHerdrDown(err) {
		select {
		case <-ctx.Done():
			return ExitOK
		case <-deadline.C:
			return hookExit(env, "wait", err)
		case <-time.After(waitPoll):
		}
		if parentPID() != parent {
			return ExitOK
		}
		h, err = resolveHook(ctx, env, in.SessionID, in.Cwd, hostClaude)
	}
	if err == nil && in.SessionID == "" {
		err = errNoSession
	}
	if err != nil {
		return hookExit(env, "wait", err)
	}
	dir, err := store.PrivateDir(h.d.root, "waiters")
	if err != nil {
		return hookExit(env, "wait", err)
	}
	release, err := lockWaiter(filepath.Join(dir, url.PathEscape(in.SessionID)+".lock"))
	if err != nil {
		return hookExit(env, "wait", err)
	}
	if release == nil {
		return ExitOK
	}
	released := false
	releaseWaiter := func() {
		if !released {
			release()
			released = true
		}
	}
	defer releaseWaiter()
	w := waiter{h: h, session: in.SessionID, atStart: in.HookEventName == "SessionStart", started: time.Now()}
	for poll := 0; ; poll++ {
		first := poll == 0
		if parentPID() != parent {
			return ExitOK
		}
		currentExecutable, err := executableInfo()
		if err != nil || executableChanged(startedExecutable, currentExecutable) {
			return restartWaiter(env, releaseWaiter)
		}
		if !first && poll%followEvery == 0 {
			w.follow(ctx, env)
		}
		var woke bool
		if !w.unnamed {
			woke, err = w.once(ctx, env, false)
		}
		if isStoreCode(err, store.CodeSchemaTooNew) {
			return restartWaiter(env, releaseWaiter)
		}
		switch {
		case woke:
			return ExitRefused
		case w.gone:
			return ExitOK
		case err != nil && first && !isStoreCode(err, store.CodeBusy):
			return hookExit(env, "wait", err)
		}
		select {
		case <-ctx.Done():
			return ExitOK
		case <-deadline.C:
			if parentPID() != parent || w.unnamed {
				return ExitOK
			}
			woke, err := w.once(ctx, env, true)
			switch {
			case woke:
				return ExitRefused
			case isStoreCode(err, store.CodeSchemaTooNew):
				return restartWaiter(env, releaseWaiter)
			case err != nil:
				return hookExit(env, "wait", err)
			}
			return ExitOK
		case <-time.After(waitPoll):
		}
	}
}

func executableFileInfo() (os.FileInfo, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return os.Stat(path)
}

func executableChanged(started, current os.FileInfo) bool {
	return !os.SameFile(started, current) || started.Size() != current.Size() ||
		!started.ModTime().Equal(current.ModTime())
}

func restartWaiter(env Env, release func()) int {
	release()
	_, _ = fmt.Fprint(env.Stderr, waitRestartNotice)
	return ExitWaitRestart
}

// waiter is the state of one wait.
type waiter struct {
	h       hook
	session string
	// atStart: SessionStart started the waiter, at the same time as the
	// start hook that records its session.
	atStart bool
	// started is when the waiter started.
	started time.Time
	// seen: a hook of the session has recorded it.
	seen bool
	// gone: another session of the role has started since.
	gone bool
	// unnamed: herdr last listed the pane with no role name.
	unnamed bool
}

// followEvery is how many polls apart wait asks herdr for its pane's name,
// and followTimeout bounds each ask.
var (
	followEvery   = 5
	followTimeout = 3 * time.Second
)

// follow asks herdr for the agent name of the waiter's pane, so that the
// waiter waits on the role that the pane has now. A pane that herdr no
// longer lists under its ID, as after a move to another workspace, is
// found again by its session, as resolveHook does; if that fails too, the
// waiter keeps the last name. A pane listed with no role name sets
// unnamed, which wakes nobody. While herdr does not answer, or the store
// fails, the waiter keeps the last name.
//
// When the name changes, the new role's turn record names this session
// from then on, with the marks of the old record, so that an Interrupt or
// an API error still holds. It does not move while a turn of this session
// is recorded as running, since that turn's hooks record the new name. A
// record of another session, idle or not, is taken over: herdr keeps names
// unique among live agents, so that session has died or been renamed. As
// at any hook of a new session, the asks shown to it go back to unread.
func (w *waiter) follow(ctx context.Context, env Env) {
	ctx, cancel := context.WithTimeout(ctx, followTimeout)
	defer cancel()
	agents, err := herdr.Client{Runner: env.Runner}.AgentList(ctx)
	if err != nil {
		return
	}
	pane, listed := herdr.Agent{}, false
	for _, a := range agents {
		if a.PaneID == w.h.paneID {
			pane, listed = a, true
			break
		}
	}
	if !listed {
		if pane, listed = matchAgentBySession(ctx, w.h.d, agents, w.session); !listed {
			return
		}
		w.h.paneID = pane.PaneID
	}
	name := pane.Name
	w.unnamed = name == "" || store.ValidRole(name) != nil
	if w.unnamed || name == w.h.role {
		return
	}
	next := w.h
	next.role = name
	var moved bool
	err = next.write(ctx, env, func(tx *store.Tx) error {
		moved = false
		rt, err := tx.Turn(name)
		if err != nil {
			return err
		}
		if rt.Session != w.session {
			old, err := tx.Turn(w.h.role)
			if err != nil {
				return err
			}
			if old.Session == w.session && old.Turn != store.TurnIdle {
				return nil
			}
			if _, err := enterSession(tx, next, w.session, false, "hook:wait"); err != nil {
				return err
			}
			if old.Session == w.session {
				err := tx.SetTurn(name, store.RoleTurn{
					Session:        w.session,
					Turn:           store.TurnIdle,
					WakeAfterEvent: old.WakeAfterEvent,
					APIError:       old.APIError,
					Interrupted:    old.Interrupted,
					RetryCount:     old.RetryCount,
					RetryAfter:     old.RetryAfter,
				})
				if err != nil {
					return err
				}
			}
		}
		moved = true
		return nil
	})
	if err == nil && moved {
		w.h, w.seen = next, true
	}
}

// startGrace is how long a waiter that SessionStart started waits for its
// session to be recorded while the store names another session: the start
// hook records it within its own timeout.
var startGrace = 30 * time.Second

// once wakes the session when it is ready; at limit, when no turn of it
// runs. A read finds out first, so an idle wait takes no write lock.
func (w *waiter) once(ctx context.Context, env Env, limit bool) (bool, error) {
	var ready bool
	err := store.Read(ctx, w.h.d.root, func(s *store.Snapshot) error {
		if _, err := s.Enrollment(w.h.d.seed()); err != nil {
			return err
		}
		var err error
		ready, err = w.ready(s, limit)
		return err
	})
	if err != nil || !ready {
		return false, err
	}
	var woke bool
	err = w.h.write(ctx, env, func(tx *store.Tx) error {
		woke = false
		if ready, err := w.ready(tx.Snapshot, limit); err != nil || !ready {
			return err
		}
		// A wake that the running turn takes in goes on with its prompt
		// ID, so the record keeps its count of Stops.
		rt, err := tx.Turn(w.h.role)
		if err != nil {
			return err
		}
		waking, err := tx.Waking(w.h.role, rt.WakeAfterEvent)
		if err != nil {
			return err
		}
		rt.Turn, rt.TurnID = store.TurnBusy, ""
		if rt.StartEvent, err = tx.LastEvent(); err != nil {
			return err
		}
		// A wake at the limit after an Interrupt starts a turn that is shown
		// no mail; its prompt hook or first Stop records its ID.
		if rt.Rearm = !waking && rt.Interrupted; rt.Rearm {
			rt.Prompt, rt.Stops, rt.Filed = "", 0, ""
		}
		if err := tx.SetTurn(w.h.role, rt); err != nil {
			return err
		}
		notice := wakeNotice
		if !waking {
			notice = rearmNotice
		}
		if _, err := fmt.Fprintf(env.Stderr, notice, w.h.role); err != nil {
			return err
		}
		woke = true
		return nil
	})
	return woke && err == nil, err
}

// ready reports whether the role's session is this one, no turn of it
// runs, and the role has unread mail that wakes it or limit is set. After
// an API error or an Interrupt only mail that became unread after the mark
// counts. A
// record of another session means that this one has gone, since a hook of
// the session recorded it before the waiter started. A waiter that
// SessionStart started is the exception: the start hook records its
// session at the same time, so it waits for that record, up to startGrace,
// unless it has seen it already. With no record at all, the waiter waits.
func (w *waiter) ready(s *store.Snapshot, limit bool) (bool, error) {
	rt, err := s.Turn(w.h.role)
	if err != nil {
		return false, err
	}
	if rt.Session != w.session {
		if rt.Session != "" && (!w.atStart || w.seen || time.Since(w.started) > startGrace) {
			w.gone = true
		}
		return false, nil
	}
	w.seen = true
	if rt.Turn != store.TurnIdle {
		return false, nil
	}
	if limit {
		return true, nil
	}
	return s.Waking(w.h.role, rt.WakeAfterEvent)
}

// lockWaiter takes the waiter lock at path. It returns a nil release when
// another live waiter holds the lock.
// Release removes the file and drops the lock; a waiter that dies drops
// the lock with it.
func lockWaiter(path string) (func(), error) {
	for range 3 {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600)
		if err != nil {
			return nil, err
		}
		if err := flockRetry(f); err != nil {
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
		return func() {
			os.Remove(path)
			f.Close()
		}, nil
	}
	return nil, fmt.Errorf("%s keeps changing", path)
}

// flockRetry tries the waiter lock of f a few times: patrol's probe holds
// it for an instant, and a waiter that starts then must not take the probe
// for a live waiter.
func flockRetry(f *os.File) error {
	var err error
	for range 3 {
		if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			return err
		}
		time.Sleep(20 * time.Millisecond)
	}
	return err
}
