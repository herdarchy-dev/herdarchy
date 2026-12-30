package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/herdarchy-dev/herdarchy/internal/herdr"
	"github.com/herdarchy-dev/herdarchy/internal/inboxfeed"
	"github.com/herdarchy-dev/herdarchy/internal/patrol"
	"github.com/herdarchy-dev/herdarchy/internal/reconcile"
	"github.com/herdarchy-dev/herdarchy/internal/safefs"
	"github.com/herdarchy-dev/herdarchy/internal/store"
	"github.com/herdarchy-dev/herdarchy/internal/xdg"
)

const mailSweepLong = `Run one sweep pass: evaluate pending PR dependencies and flush pending relays.
Then read 'herdr agent list', find open mail that no role is acting on, and rewrite the Inbox feed file
$HOME/.local/state/inbox/feeds/herdarchy-mail.json with one line for each
message found. A line leaves the feed at the first pass in which its cause
no longer holds.

  user_ask  An open ask or forward addressed to user. Shows at once,
            also while herdr does not answer.
  gone      An open ask is to a role that herdr does not list.
            The line shows at once.
  past_due  An open message is past its due time: an ask that is not
            answered, or a reply that its recipient has not closed.
            The line shows at once, whatever herdr shows of the role.
  blocked   The recipient of a shown ask filed a BLOCKED or QUESTION note
            on it since shown; dep_failed marks waiting asks with failed prerequisites.
  unread    A role that herdr shows idle, done or blocked has unread mail
            that wakes it and is not past due, for 2 passes in a row. One
            line for each role stands for all of it; for meta it says that
            meta is not listening. The line gives the time the mail became
            unread: an ask put back as unread counts from then.
  silent    A role other than meta that herdr shows idle, done or blocked,
            and that waits on no open message of its own with a due time.
            It waits on the newest such message until it holds an ask that
            it was shown after the message was sent, whenever the ask was
            sent. The ask must be shown and still held: not answered,
            closed or put back as unread. An unread ask does not end the
            wait. With an ask shown to it and no reply or open ask on that
            ask since it was last shown, for 2 passes in a row; a note or
            an ask that its sender withdrew does not count. With no ask, 15
            minutes after its last turn changed, on the last ask it was
            sent.
  hook_failure  A waiting Codex role's pane shows a hook review screen or approval failure, in place of silent: approve the hooks and restart it.

For local blocked, leftover_tab and past_due episodes about an active Worker
under an active Lead, the Lead gets a note first: a waking one for past_due, a
quiet one for the others. If one remains open for 60 minutes, or the
Worker/Lead relationship stops qualifying, the next pass sends a waking note
to meta.

Each task message has one status line; a detected hook approval issue may add a separate restart line. herdr
can show a role working long after it stopped, so its state holds back no
past_due line. A status that herdr does not document counts as unknown, and
so does a name that herdr lists twice: that role then gets no unread or
silent line.

When 'herdr agent list' fails, the pass still writes the past_due lines,
which need no herdr. It keeps the gone, unread and silent lines that the
feed shows, and their counts, as the last pass that read herdr left them,
also when their mail is answered meanwhile, and ends partial with
herdr_unavailable. A feed that cannot be read keeps no line. The feed then
starts with a row that says the sweep cannot read herdr.

The store counts the passes in a row in which each cause holds. A pass that
fails on the config or the store changes no count. It rewrites the feed
with a row that says the sweep fails and why, followed by the rows that
the feed already shows. When another pass wrote the feed while it ran, it
leaves that feed as it is. When the store fails to commit after the pass
wrote the feed, the row that says the sweep fails goes above that pass's
lines, which are one pass ahead of the counts. A row about the sweep stays
until the feed is written again, and a pass that reads herdr writes none.
With --every D, the feed declares a liveness bound of 2*D so Inbox reports
the sweep stopped if the feed stops updating.

Exit status: 0 the pass ran, 1 error, 75 the store busy, herdr unavailable after a partial pass, or GitHub CLI errors leave PR dependencies pending with warnings.`

func newMailSweepCmd(env Env) *cobra.Command {
	var asJSON, printFeed, remotes, withPatrol, notifyMeta, autoCleanup bool
	var every time.Duration
	var source, displayName string
	cmd := &cobra.Command{
		Use:   "sweep",
		Short: "Run one sweep pass and rewrite the Inbox feed",
		Long:  mailSweepLong,
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			notifySet := cmd.Flags().Changed("notify-meta")
			opts := mailSweepOpts{
				asJSON:      asJSON,
				printFeed:   printFeed,
				remotes:     remotes,
				withPatrol:  withPatrol,
				notifyMeta:  notifyMeta || (!notifySet && withPatrol),
				autoCleanup: autoCleanup,
				every:       every,
				source:      source,
				displayName: displayName,
			}
			return done(runMailSweep(cmd.Context(), env, opts))
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "write the result as JSON")
	cmd.Flags().BoolVar(&printFeed, "print-feed", false, "write the generated Inbox feed JSON to stdout")
	cmd.Flags().BoolVar(&remotes, "remotes", false,
		"also sweep enabled remote herdr machines over SSH and mirror their Inbox feeds")
	cmd.Flags().BoolVar(&withPatrol, "with-patrol", false,
		"also run cross-host patrol and refresh the herdarchy-patrol Inbox feed")
	cmd.Flags().BoolVar(&notifyMeta, "notify-meta", false,
		"notify meta of unhandled episodes; eligible local blocked/leftover/past-due Workers go to their Lead first (enabled with --with-patrol)")
	cmd.Flags().BoolVar(&autoCleanup, "auto-cleanup", false,
		"also run safe low/medium-risk tracked-role cleanup (never touches meta, untracked tabs, dirty worktrees, open asks, or active children)")
	cmd.Flags().DurationVar(&every, "every", 0,
		"expected interval between passes; declares feed liveness (2x interval)")
	cmd.Flags().StringVar(&source, "source", "",
		"override the Inbox feed source identifier (default herdarchy-mail)")
	cmd.Flags().StringVar(&displayName, "display-name", "",
		"override the Inbox feed display name (default \"Herdarchy mail\")")
	cmd.MarkFlagsMutuallyExclusive("json", "print-feed")
	cmd.MarkFlagsMutuallyExclusive("remotes", "print-feed")
	cmd.MarkFlagsMutuallyExclusive("with-patrol", "print-feed")
	cmd.MarkFlagsMutuallyExclusive("notify-meta", "print-feed")
	cmd.MarkFlagsMutuallyExclusive("auto-cleanup", "print-feed")
	cmd.MarkFlagsMutuallyExclusive("remotes", "source")
	cmd.MarkFlagsMutuallyExclusive("remotes", "display-name")
	return writesResult(cmd)
}

type mailSweepOpts struct {
	asJSON      bool
	printFeed   bool
	remotes     bool
	withPatrol  bool
	notifyMeta  bool
	autoCleanup bool
	every       time.Duration
	source      string
	displayName string
}

// silentAfter is how long a role that holds no ask may wait for input
// after its last turn changed.
const silentAfter = 15 * time.Minute

// sweepJSON is the data of mail sweep: the feed file and its lines.
type sweepJSON struct {
	Feed  string          `json:"feed"`
	Lines []sweepLineJSON `json:"lines"`
}

type sweepLineJSON struct {
	MessageID string `json:"message_id"`
	Cause     string `json:"cause"`
	// Passes counts the passes in a row in which the cause has held.
	Passes int    `json:"passes"`
	Title  string `json:"title"`
	Detail string `json:"detail"`
}

func runMailSweep(ctx context.Context, env Env, opts mailSweepOpts) int {
	asJSON := opts.asJSON
	r := reply{command: "mail sweep", outcome: OutcomeError}
	if opts.every < 0 {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: fmt.Sprintf("--every %s must not be negative", opts.every),
			next:    "Pass a positive duration such as --every 2m, or omit --every."}
		return report(env, asJSON, r)
	}
	feedOpts := inboxfeed.Options{
		Source:      opts.source,
		DisplayName: opts.displayName,
		StaleAfter:  2 * opts.every,
	}
	if err := inboxfeed.ValidateOptions(feedOpts); err != nil {
		r.failure = &failure{code: "invalid_invocation", scope: "cli", exit: ExitError,
			message: err.Error(),
			next:    "Pass a valid --source and --display-name, or omit them for the defaults."}
		return report(env, asJSON, r)
	}
	code := runMailSweepLocal(ctx, env, opts, feedOpts)
	if opts.autoCleanup {
		autoCleanupSafeQuiet(ctx, env)
	}
	if opts.remotes || opts.withPatrol {
		unlock, err := lockRemoteSweep(env)
		if err != nil {
			fmt.Fprintf(env.Stderr, "herdarchy mail sweep: remote phases skipped: %v\n", err)
			opts.remotes, opts.withPatrol = false, false
		} else {
			defer unlock()
		}
	}
	if opts.remotes {
		sweepRemotes(ctx, env, opts.every)
	}
	if opts.withPatrol {
		patrolRemotesQuiet(ctx, env, opts.every, opts.notifyMeta)
	}
	sortWorkspacesQuiet(ctx, env, opts.remotes)
	return code
}

// lockRemoteSweep takes the lock that keeps the remote phases of two sweeps
// from overlapping. It does not wait. The lock file stays in place on release
// so that every sweep locks the same inode.
func lockRemoteSweep(env Env) (func(), error) {
	d, f := loadDeployment(env)
	root := d.root
	if f != nil {
		var err error
		if root, err = xdg.StateDir(env.Getenv); err != nil {
			return nil, err
		}
	}
	if err := safefs.PrivateDir(root); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(root, "remote-sweep.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errors.New("another remote sweep is running")
		}
		return nil, fmt.Errorf("lock %s: %w", lock.Name(), err)
	}
	return func() { lock.Close() }, nil
}

func runMailSweepLocal(ctx context.Context, env Env, opts mailSweepOpts, feedOpts inboxfeed.Options) int {
	asJSON := opts.asJSON
	r := reply{command: "mail sweep", outcome: OutcomeError}
	dir, dirErr := inboxfeed.Dir(env.Getenv)
	// The feed as this pass finds it, before it waits for the store: a pass
	// that fails leaves a feed that another pass wrote since.
	var seen []byte
	if dirErr == nil {
		seen = inboxfeed.Current(dir)
	}
	d, f := loadDeployment(env)
	if f != nil {
		r.failure = f
		if dirErr == nil {
			failedPass(dir, seen, env.Now(), feedOpts, f, false)
		}
		return report(env, asJSON, r)
	}
	if dirErr != nil {
		r.failure = feedFailure(dirErr)
		return report(env, asJSON, r)
	}
	depEval, _, evalErr := evaluatePendingPRs(ctx, env, d, "mail sweep")
	agents, herdrErr := herdr.Client{Runner: env.Runner}.AgentList(ctx)
	var hookFailed map[string]bool
	if herdrErr == nil {
		syncIdleWorkerModelNames(ctx, env, d, agents)
		hookFailed = hookFailures(ctx, herdr.Client{Runner: env.Runner}, agents)
	}
	if evalErr != nil {
		r.failure = storeFailure(evalErr)
		failedPass(dir, seen, env.Now(), feedOpts, r.failure, false)
		return report(env, asJSON, r)
	}
	now := env.Now()
	out := sweepJSON{Feed: filepath.Join(dir, inboxfeed.FileName)}
	var feedErr error
	var wrote bool
	caps := staticProfileCaps(d)
	err := store.Write(ctx, d.root, d.seed(), now, func(tx *store.Tx) error {
		if _, err := tx.ClearExpiredPauses(now); err != nil {
			return err
		}
		if _, err := tx.ClearExpiredPolicyOverrides(now, "sweep"); err != nil {
			return err
		}
		var lines []sweepLineJSON
		var err error
		if herdrErr == nil {
			lines, err = sweepPass(tx, herdr.RolesOf(agents), hookFailed, now)
		} else {
			lines, err = pastDuePass(tx, dir, feedOpts.EffectiveSource(), now)
		}
		if err != nil {
			return err
		}
		out.Lines = lines
		rows := make([]inboxfeed.Row, 0, len(lines)+1)
		if herdrErr != nil {
			rows = append(rows, sweepRow("herdr_unavailable",
				"The mail sweep cannot read herdr: it finds no new gone, unread or silent mail",
				fmt.Sprintf(
					"At %s, 'herdr agent list' failed: %s. The past_due rows are current. "+
						"The gone, unread and silent rows are as the last pass that read herdr "+
						"left them, also if their mail was answered since.",
					now.Format("15:04"), strings.TrimSuffix(herdrErr.Error(), "."))))
		}
		for _, l := range lines {
			rows = append(rows, inboxfeed.Row{MessageID: l.MessageID, Cause: l.Cause, Title: l.Title, Detail: l.Detail})
		}
		if opts.notifyMeta && !opts.printFeed {
			var sweepNotices []store.PatrolNoticeInput
			for _, l := range lines {
				switch l.Cause {
				case "gone", "past_due", "blocked", "hook_failure", "silent":
				default:
					continue
				}
				body := fmt.Sprintf("[sweep/%s] %s", l.Cause, l.Title)
				if l.Detail != "" {
					body += "\n" + l.Detail
				}
				subject := l.MessageID
				if msg, merr := tx.Message(l.MessageID); merr == nil && msg != nil && msg.To != "" {
					subject = msg.To
				}
				if subject == store.Meta {
					continue
				}
				sweepNotices = append(sweepNotices, store.PatrolNoticeInput{
					EpisodeKey: "sweep:" + l.MessageID + "/" + l.Cause,
					Machine:    "local",
					Kind:       l.Cause,
					Subject:    subject,
					Body:       body,
				})
			}
			// The nudge of every waiting role after the commit covers these notes.
			if _, serr := tx.SyncPatrolNotices("sweep:", sweepNotices, nil); serr != nil {
				return serr
			}
		}
		if err := tx.EvaluateSlots("mail sweep", caps); err != nil {
			return err
		}
		// The feed is written last, so that a failed write leaves the
		// counts as they were. A commit that fails after it leaves the
		// feed one pass ahead of the counts, until the next pass.
		feedErr = inboxfeed.Write(dir, now, feedOpts, rows)
		if feedErr == nil {
			// The feed now has this pass's lines: when the commit fails,
			// the failed row goes above them.
			seen, wrote = inboxfeed.Current(dir), true
		}
		return feedErr
	})
	switch {
	case feedErr != nil:
		r.failure = feedFailure(feedErr)
		return report(env, asJSON, r)
	case err != nil:
		r.failure = storeFailure(err)
		failedPass(dir, seen, now, feedOpts, r.failure, wrote)
		return report(env, asJSON, r)
	}
	flushOutboundRelays(ctx, env, d, nil)
	if herdrErr == nil {
		notifyBlockedRolesForAgentsBestEffort(ctx, env, d, agents, false)
		// Before the retries, so that a role whose retry is claimed in this
		// pass does not get a second prompt.
		nudgeClaudeNoWaiter(ctx, env, d, agents)
		dispatchTransientRetries(ctx, env, d.root, agents)
		nudgeWaiting(ctx, env, d.root, d.seed(), agents, nil)
	}
	r.outcome, r.data = OutcomeOK, out
	if len(depEval.Warnings) > 0 {
		r.outcome = OutcomePartial
		r.failure = depEvalPartial(depEval.Warnings)
	}
	if herdrErr != nil {
		message := herdrErr.Error()
		if len(depEval.Warnings) > 0 {
			message += "; GitHub dependency evaluation: " + strings.Join(depEval.Warnings, "; ")
		}
		r.outcome = OutcomePartial
		r.failure = &failure{code: "herdr_unavailable", scope: "herdr", exit: ExitTempFail, message: message,
			next: "Retry when 'herdr agent list' answers. This pass wrote the past_due lines; " +
				"the gone, unread and silent lines are as the last pass that read herdr left them."}
	}
	r.human = func(w io.Writer) error {
		if opts.printFeed {
			if _, err := w.Write(seen); err != nil {
				return err
			}
			_, err := w.Write([]byte{'\n'})
			return err
		}
		if _, err := fmt.Fprintf(w, "%d line(s) in %s\n", len(out.Lines), out.Feed); err != nil {
			return err
		}
		for _, l := range out.Lines {
			if _, err := fmt.Fprintf(w, "  %s: %s\n", l.Cause, l.Title); err != nil {
				return err
			}
		}
		return nil
	}
	return report(env, asJSON, r)
}

func syncIdleWorkerModelNames(ctx context.Context, env Env, d deployment, agents []herdr.Agent) {
	if len(d.cfg.Naming.Engines) == 0 {
		return
	}
	roles := map[string]store.RoleRecord{}
	if err := store.Read(ctx, d.root, func(s *store.Snapshot) error {
		list, err := s.Roles()
		now := env.Now()
		for _, role := range list {
			if reconcile.NormalizeRoleState(role, now) == reconcile.RoleActive && role.Tier == store.TierWorker && role.Machine == d.local.MachineID {
				roles[role.Role] = role
			}
		}
		return err
	}); err != nil {
		return
	}
	for i := range agents {
		a := &agents[i]
		if a.Name == "" || a.AgentSession == nil || strings.TrimSpace(a.AgentSession.Value) == "" ||
			(a.Status != "idle" && a.Status != "done") {
			continue
		}
		role, ok := roles[a.Name]
		if !ok || role.PaneID != a.PaneID {
			continue
		}
		transcript := findSessionTranscript(env.Getenv, a.Agent, a.AgentSession.Value)
		if renamed := syncWorkerModelRoleNameBestEffort(ctx, env, d, role.Role, role.PaneID, a.Agent, "", transcript, true); renamed != "" {
			a.Name = renamed
		}
	}
}

// sweepRow is a feed row about the sweep itself. It goes first, so that it
// is never folded into the row that counts the rows not shown.
func sweepRow(kind, title, detail string) inboxfeed.Row {
	return inboxfeed.Row{MessageID: inboxfeed.SweepID, Cause: kind, Title: title, Detail: detail}
}

// failedPass rewrites the feed in dir after a pass that failed on the
// config or the store and changed no count: a row that says the sweep fails
// and why, then the rows that the feed already shows, the row that counts
// the rest included. A feed that cannot be read leaves that row alone. When
// the feed is no longer seen, as the pass found it, another pass wrote it
// since, and it stays as it is. When the feed cannot be written either, the
// exit status and standard error of f are all there is. wrote says that the
// pass wrote its lines to the feed before its commit failed: the row then
// says that the store did not count them.
func failedPass(dir string, seen []byte, now time.Time, opts inboxfeed.Options, f *failure, wrote bool) {
	detail := fmt.Sprintf("At %s: %s.", now.Format("15:04"), strings.TrimSuffix(f.message, "."))
	if f.next != "" {
		detail += " " + f.next
	}
	title := "The mail sweep fails with " + f.code + ": it finds no new mail"
	rest := " The other rows are as the feed showed them before this pass."
	if wrote {
		title = "The mail sweep fails with " + f.code + ": the store did not count the rows below"
		rest = " The other rows are this pass's lines, one pass ahead of the counts in the store."
	}
	row := sweepRow("failed", title, detail+rest)
	_ = inboxfeed.Prepend(dir, now, opts, row, seen)
}

func feedFailure(err error) *failure {
	return &failure{code: "feed_unwritable", scope: "feed", exit: ExitError, message: err.Error(),
		next: "Make $HOME/.local/state/inbox/feeds a directory owned by you " +
			"with mode 0700, with no symbolic link on the path."}
}

// sweepPass runs a pass on the agent list roles: it finds every cause,
// counts the findings and returns the lines of those that have held long
// enough, in the order of the causes.
func sweepPass(tx *store.Tx, roles herdr.Roles, hookFailed map[string]bool, now time.Time) ([]sweepLineJSON, error) {
	found, err := sweepFindings(tx.Snapshot, roles, hookFailed, now)
	if err != nil {
		return nil, err
	}
	return watch(tx, store.Causes, found)
}

// pastDuePass runs a pass with no agent list. It finds past_due, which needs
// none, and keeps the lines of the other causes that the feed in dir shows
// and the store still counts, with their counts, as the last pass that read
// the list left them. The causes keep their order: a kept gone line takes
// its message before past_due does, and past_due takes its message before
// blocked and a kept unread or silent line. A feed that cannot be read keeps no line.
func pastDuePass(tx *store.Tx, dir, source string, now time.Time) ([]sweepLineJSON, error) {
	counts, err := tx.Watching(store.Causes)
	if err != nil {
		return nil, err
	}
	rows, _ := inboxfeed.ReadSource(dir, source)
	kept := map[store.Cause][]sweepLineJSON{}
	taken := map[string]bool{}
	for _, row := range rows {
		f := store.Finding{MessageID: row.MessageID, Cause: store.Cause(row.Cause)}
		n, ok := counts[f]
		if !ok || f.Cause == store.CausePastDue || f.Cause == store.CauseUserAsk || f.Cause == store.CauseBlocked {
			continue
		}
		kept[f.Cause] = append(kept[f.Cause], sweepLineJSON{MessageID: row.MessageID, Cause: row.Cause, Passes: n,
			Title: row.Title, Detail: row.Detail})
		if f.Cause == store.CauseGone {
			taken[f.MessageID] = true
		}
	}
	msgs, err := tx.SweepMessages()
	if err != nil {
		return nil, err
	}
	p := &sweeper{s: tx.Snapshot, now: now, taken: taken}
	if err := p.userAsk(msgs); err != nil {
		return nil, err
	}
	if err := p.pastDue(msgs); err != nil {
		return nil, err
	}
	if err := p.blocked(msgs); err != nil {
		return nil, err
	}
	if err := p.depFailed(nil); err != nil {
		return nil, err
	}
	fresh, err := watch(tx, []store.Cause{store.CauseUserAsk, store.CausePastDue, store.CauseBlocked, store.CauseDepFailed}, p.found)
	if err != nil {
		return nil, err
	}
	var userLines, blockedLines, pastDueLines, depLines []sweepLineJSON
	for _, l := range fresh {
		switch l.Cause {
		case string(store.CauseUserAsk):
			userLines = append(userLines, l)
		case string(store.CauseBlocked):
			blockedLines = append(blockedLines, l)
		case string(store.CauseDepFailed):
			depLines = append(depLines, l)
		default:
			pastDueLines = append(pastDueLines, l)
		}
	}
	lines := append(userLines, kept[store.CauseGone]...)
	lines = append(lines, pastDueLines...)
	lines = append(lines, blockedLines...)
	for _, c := range []store.Cause{store.CauseUnread, store.CauseHookFailure, store.CauseSilent} {
		for _, l := range kept[c] {
			if c == store.CauseHookFailure || !p.taken[l.MessageID] {
				lines = append(lines, l)
			}
		}
	}
	lines = append(lines, depLines...)
	return lines, nil
}

// watch counts the findings of a pass that decided the causes in decided,
// and returns the lines of those that have held for their passes.
func watch(tx *store.Tx, decided []store.Cause, found []sweepFinding) ([]sweepLineJSON, error) {
	holding := make([]store.Finding, len(found))
	for i, f := range found {
		holding[i] = f.Finding
	}
	watched, err := tx.Watch(decided, holding)
	if err != nil {
		return nil, err
	}
	lines := []sweepLineJSON{}
	for i, w := range watched {
		if f := found[i]; w.Passes >= f.after {
			lines = append(lines, sweepLineJSON{MessageID: f.MessageID, Cause: string(f.Cause),
				Passes: w.Passes, Title: f.title, Detail: f.detail})
		}
	}
	return lines, nil
}

// sweepFinding is a cause that holds for a message in a pass, and the line
// that shows it once it has held for after passes in a row.
type sweepFinding struct {
	store.Finding
	after         int
	title, detail string
}

// sweeper applies the sweep rules to one snapshot.
type sweeper struct {
	s          *store.Snapshot
	roles      herdr.Roles
	roleStates map[string]reconcile.RoleState
	// hookFailed: roles whose panes, read before the pass, show the hook failure.
	hookFailed map[string]bool
	now        time.Time
	outbound   map[string]string
	// taken prevents task-status findings from reusing a message.
	taken map[string]bool
	found []sweepFinding
}

func (p *sweeper) roleState(role string) (reconcile.RoleState, error) {
	if state, ok := p.roleStates[role]; ok {
		return state, nil
	}
	record, ok, err := p.s.Role(role)
	if err != nil {
		return "", err
	}
	state := reconcile.RoleActive
	if ok {
		state = reconcile.NormalizeRoleState(record, p.now)
	}
	if p.roleStates == nil {
		p.roleStates = make(map[string]reconcile.RoleState)
	}
	p.roleStates[role] = state
	return state, nil
}

func (p *sweeper) liveState(role string) reconcile.LiveState {
	status, present := p.roles[role]
	return reconcile.NormalizeLiveState(string(status), present, false)
}

func (p *sweeper) sweepDecision(role string, live reconcile.LiveState) (reconcile.Decision, error) {
	state, err := p.roleState(role)
	if err != nil {
		return reconcile.Decision{}, err
	}
	return reconcile.Decide(state, live, reconcile.WorktreeNone, reconcile.RoleFacts{}), nil
}

func (p *sweeper) sweepEligible(role string) (bool, error) {
	decision, err := p.sweepDecision(role, p.liveState(role))
	return decision.Sweep.Eligible, err
}

func (p *sweeper) rolePaused(role string) (bool, error) {
	state, err := p.roleState(role)
	return state == reconcile.RolePaused, err
}

// sweepFindings returns the findings of a pass at now, in the order of the
// causes in mailSweepLong, each in the order of its messages or roles.
func sweepFindings(s *store.Snapshot, roles herdr.Roles, hookFailed map[string]bool, now time.Time) ([]sweepFinding, error) {
	msgs, err := s.SweepMessages()
	if err != nil {
		return nil, err
	}
	outbound, err := s.OutboundRelayMessageIDs()
	if err != nil {
		return nil, err
	}
	rolesRec, err := s.Roles()
	if err != nil {
		return nil, err
	}
	roleStates := make(map[string]reconcile.RoleState, len(rolesRec))
	for _, r := range rolesRec {
		roleStates[r.Role] = reconcile.NormalizeRoleState(r, now)
	}
	p := &sweeper{s: s, roles: roles, roleStates: roleStates, hookFailed: hookFailed, now: now, outbound: outbound, taken: map[string]bool{}}
	for _, step := range []func([]store.Message) error{p.userAsk, p.gone, p.pastDue, p.blocked, p.depFailed, p.unread, p.silent} {
		if err := step(msgs); err != nil {
			return nil, err
		}
	}
	return p.found, nil
}

func (p *sweeper) depFailed(_ []store.Message) error {
	edges, err := p.s.ListDepEdges()
	if err != nil {
		return err
	}
	for _, e := range edges {
		if e.Consumer.Kind != "ask" || e.State != "failed" || p.taken[e.Consumer.Value] {
			continue
		}
		m, err := p.s.Message(e.Consumer.Value)
		if err != nil {
			return err
		}
		if m != nil && m.State == store.StateWaiting {
			p.add(m, store.CauseDepFailed, 1, "Failed prerequisite: "+e.Provider.String(), "Ask "+m.ID+" remains open in waiting state.")
		}
	}
	return nil
}

func (p *sweeper) add(m *store.Message, cause store.Cause, after int, title, detail string) {
	p.taken[m.ID] = true
	p.found = append(p.found, sweepFinding{
		Finding: store.Finding{MessageID: m.ID, Cause: cause},
		after:   after,
		title:   title,
		detail:  detail,
	})
}

func (p *sweeper) userAsk(msgs []store.Message) error {
	for i := range msgs {
		m := &msgs[i]
		if m.To != store.User || (m.Kind != store.KindAsk && m.Kind != store.KindForward) {
			continue
		}
		origin, err := p.s.OriginOf(m)
		if err != nil {
			return err
		}
		who := origin
		if origin != m.From {
			who = fmt.Sprintf("%s (via %s)", origin, m.From)
		}
		p.add(m, store.CauseUserAsk, 1,
			fmt.Sprintf("Question for you from %s: %s", who, excerpt(m.Body, 80)),
			fmt.Sprintf("Sent at %s. Answer in %s's chat: %s", p.clock(m.SentAt), store.Meta, excerpt(m.Body, 400)))
	}
	return nil
}

func (p *sweeper) blocked(msgs []store.Message) error {
	for i := range msgs {
		ask := &msgs[i]
		if p.taken[ask.ID] || p.outbound[ask.ID] != "" || (ask.Kind != store.KindAsk && ask.Kind != store.KindForward) || ask.State != store.StateDelivered {
			continue
		}
		// The latest note from the recipient since the ask was shown whose
		// verdict is BLOCKED or QUESTION; the line quotes the verdict line.
		notes, err := p.s.NotesOnShownAsk(ask.ID)
		if err != nil {
			return err
		}
		for j := len(notes) - 1; j >= 0; j-- {
			v, line := verdictLine(notes[j].Body)
			if notes[j].From != ask.To || (v != store.VerdictBlocked && v != store.VerdictQuestion) {
				continue
			}
			p.add(ask, store.CauseBlocked, 1,
				fmt.Sprintf("%s is blocked on %s's ask: %s", ask.To, ask.From, excerpt(line, 200)),
				fmt.Sprintf("The ask was shown to %s. Its latest qualifying note was sent at %s: %s",
					ask.To, p.clock(notes[j].SentAt), excerpt(line, 200)))
			break
		}
	}
	return nil
}

func (p *sweeper) gone(msgs []store.Message) error {
	for i := range msgs {
		m := &msgs[i]
		if p.outbound[m.ID] != "" {
			continue
		}
		if (m.Kind != store.KindAsk && m.Kind != store.KindForward) || m.To == store.User ||
			p.liveState(m.To) != reconcile.LiveAbsent {
			continue
		}
		note, err := p.lastNote(m.To)
		if err != nil {
			return err
		}
		due := ""
		if m.Due != nil {
			due = fmt.Sprintf(" and is due at %s", p.clock(*m.Due))
		}
		p.add(m, store.CauseGone, 1,
			fmt.Sprintf("%s is gone, with %s's ask open: %s", m.To, m.From, excerpt(m.Body, 60)),
			fmt.Sprintf("herdr does not list %s. The ask was sent at %s%s.%s",
				m.To, p.clock(m.SentAt), due, note))
	}
	return nil
}

func (p *sweeper) unread(msgs []store.Message) error {
	var order []string
	byRole := map[string][]*store.Message{}
	for i := range msgs {
		m := &msgs[i]
		if p.outbound[m.ID] != "" || m.State != store.StateSent || !m.Wakes || p.taken[m.ID] {
			continue
		}
		if byRole[m.To] == nil {
			order = append(order, m.To)
		}
		byRole[m.To] = append(byRole[m.To], m)
	}
	for _, role := range order {
		live := p.liveState(role)
		if live != reconcile.LiveIdle && live != reconcile.LiveDone && live != reconcile.LiveBlocked {
			continue
		}
		paused, err := p.rolePaused(role)
		if err != nil {
			return err
		}
		if paused {
			continue
		}
		state := herdr.State(live.String())
		// The line is about the message unread the longest. A message put
		// back as unread counts from then.
		unread := byRole[role]
		var m *store.Message
		var since time.Time
		for _, u := range unread {
			at, err := p.s.UnreadSince(u.ID)
			if err != nil {
				return err
			}
			if m == nil || at.Before(since) {
				m, since = u, at
			}
		}
		title := fmt.Sprintf("%s has not read %d message(s) since %s", role, len(unread), p.clock(since))
		if role == store.Meta {
			title = fmt.Sprintf("meta is not listening: %d message(s) unread since %s", len(unread), p.clock(since))
		}
		p.add(m, store.CauseUnread, 2, title,
			fmt.Sprintf("herdr shows %s %s, and its unread mail wakes it. The oldest is from %s: %s",
				role, state, m.From, excerpt(m.Body, 200)))
		// The line stands for all of them.
		for _, u := range unread {
			p.taken[u.ID] = true
		}
	}
	return nil
}

func (p *sweeper) silent(msgs []store.Message) error {
	// msgs are in the order they were sent: own is the newest open message
	// with a due time that each role sent.
	own := map[string]string{}
	unreadAsk := map[string]bool{}
	shown := map[string][]*store.Message{}
	for i := range msgs {
		m := &msgs[i]
		if m.Due != nil {
			own[m.From] = m.ID
		}
		if p.outbound[m.ID] != "" {
			continue
		}
		switch {
		case (m.Kind == store.KindAsk || m.Kind == store.KindForward) && m.State == store.StateSent:
			unreadAsk[m.To] = true
		case (m.Kind == store.KindAsk || m.Kind == store.KindForward) && m.State == store.StateDelivered:
			shown[m.To] = append(shown[m.To], m)
		}
	}
	// A role waits on its own message, such as a BLOCKED ask or a DONE
	// reply, until it holds an ask that it was shown after that message was
	// sent, whenever the ask was sent: a reply left open does not hide the
	// asks the role is shown next. The ask must be shown and still held, so
	// an ask it has not read, or one answered, closed or put back as unread,
	// does not end the wait.
	waits := func(role string) (bool, error) {
		id, ok := own[role]
		if !ok {
			return false, nil
		}
		shownSince, err := p.s.ShownSince(role, id)
		return !shownSince, err
	}
	names := make([]string, 0, len(p.roles))
	for role := range p.roles {
		names = append(names, role)
	}
	slices.Sort(names)
	for _, role := range names {
		live := p.liveState(role)
		if role == store.Meta || store.ValidRole(role) != nil ||
			(live != reconcile.LiveIdle && live != reconcile.LiveDone && live != reconcile.LiveBlocked) {
			continue
		}
		paused, err := p.rolePaused(role)
		if err != nil {
			return err
		}
		if paused {
			continue
		}
		state := herdr.State(live.String())
		wait, err := waits(role)
		if err != nil {
			return err
		}
		if wait {
			continue
		}
		// A turn that ended with background work still running is woken
		// by Claude Code when that work ends: the role waits on it.
		if rt, err := p.s.Turn(role); err != nil {
			return err
		} else if rt.Turn == store.TurnIdle && rt.Background {
			continue
		}
		if asks := shown[role]; len(asks) > 0 {
			err = p.silentOnAsk(role, state, asks)
		} else if !unreadAsk[role] {
			err = p.silentWithNoAsk(role, state)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// silentOnAsk finds role silent when nothing is filed on the ask it was
// shown last since it was shown.
func (p *sweeper) silentOnAsk(role string, state herdr.State, asks []*store.Message) error {
	var last *store.Message
	var lastAt time.Time
	var filed bool
	for _, a := range asks {
		at, f, err := p.s.Shown(a.ID)
		if err != nil {
			return err
		}
		if last == nil || !at.Before(lastAt) {
			last, lastAt, filed = a, at, f
		}
	}
	if filed || p.hookFailure(role, last) || p.taken[last.ID] {
		return nil
	}
	turn, err := p.lastTurn(role)
	if err != nil {
		return err
	}
	p.add(last, store.CauseSilent, 2,
		fmt.Sprintf("%s is %s and has filed nothing on %s's ask: %s", role, state, last.From, excerpt(last.Body, 60)),
		fmt.Sprintf("The ask was shown at %s, and no reply or open ask on it was sent since.%s", p.clock(lastAt), turn))
	return nil
}

// silentWithNoAsk finds role silent silentAfter after its last turn
// changed, on the last ask it was sent.
func (p *sweeper) silentWithNoAsk(role string, state herdr.State) error {
	changed, _, err := p.s.TurnChange(role)
	if err != nil || changed == nil || p.now.Before(changed.Add(silentAfter)) {
		return err
	}
	last, err := p.s.LastAsk(role)
	if err != nil || last == nil || p.hookFailure(role, last) || p.taken[last.ID] {
		return err
	}
	turn, err := p.lastTurn(role)
	if err != nil {
		return err
	}
	p.add(last, store.CauseSilent, 1,
		fmt.Sprintf("%s is %s and holds no ask", role, state),
		fmt.Sprintf("Its last ask, from %s, is %s: %s.%s", last.From, last.State, excerpt(last.Body, 200), turn))
	return nil
}

// hookFailures says which waiting Codex roles show a hook-approval issue, read before the store is locked.
func hookFailures(ctx context.Context, c herdr.Client, agents []herdr.Agent) map[string]bool {
	roles, failed := herdr.RolesOf(agents), map[string]bool{}
	for _, a := range agents {
		if a.Agent != "codex" || a.PaneID == "" || a.Name == store.Meta || store.ValidRole(a.Name) != nil || !roles.State(a.Name).Waiting() {
			continue
		}
		raw, err := c.PaneRead(ctx, a.PaneID)
		failed[a.Name] = err == nil && patrol.DetectCodexHookApprovalFailure(raw)
	}
	return failed
}

func (p *sweeper) hookFailure(role string, ask *store.Message) bool {
	if p.hookFailed[role] {
		p.add(ask, store.CauseHookFailure, 1, fmt.Sprintf("%s's Codex hooks need approval; approve them and restart the session", role),
			"Codex showed its hook review screen or an approval failure. Approve the hooks and restart this session so they can run.")
	}
	return p.hookFailed[role]
}

func (p *sweeper) pastDue(msgs []store.Message) error {
	for i := range msgs {
		m := &msgs[i]
		if m.Due == nil || p.now.Before(*m.Due) || p.taken[m.ID] {
			continue
		}
		recipientEligible, err := p.sweepEligible(m.To)
		if err != nil {
			return err
		}
		if !recipientEligible {
			continue
		}
		if m.Kind == store.KindReply {
			senderEligible, err := p.sweepEligible(m.From)
			if err != nil {
				return err
			}
			if !senderEligible {
				continue
			}
		}
		title := fmt.Sprintf("%s has not answered %s's ask, due %s: %s",
			m.To, m.From, p.clock(*m.Due), excerpt(m.Body, 60))
		if m.Kind == store.KindReply {
			title = fmt.Sprintf("%s has not acted on %s's DONE, due %s: %s",
				m.To, m.From, p.clock(*m.Due), excerpt(m.Body, 60))
		}
		p.add(m, store.CausePastDue, 1, title, fmt.Sprintf("Sent at %s: %s", p.clock(m.SentAt), excerpt(m.Body, 400)))
	}
	return nil
}

// lastTurn says when the last turn of role ended, when its hooks recorded
// that, and quotes the start of the last note that role sent.
func (p *sweeper) lastTurn(role string) (string, error) {
	at, idle, err := p.s.TurnChange(role)
	if err != nil {
		return "", err
	}
	end := ""
	if at != nil && idle {
		end = fmt.Sprintf(" Its last turn ended at %s.", p.clock(*at))
	}
	note, err := p.lastNote(role)
	return end + note, err
}

// lastNote quotes the start of the last note that role sent.
func (p *sweeper) lastNote(role string) (string, error) {
	n, err := p.s.LastNote(role)
	if err != nil || n == nil {
		return "", err
	}
	return fmt.Sprintf(" Last note from %s, at %s: %s", role, p.clock(n.SentAt), excerpt(n.Body, 200)), nil
}

// clock shows t as a time of day where the pass runs.
func (p *sweeper) clock(t time.Time) string { return t.In(p.now.Location()).Format("15:04") }

// messageID matches a message ID, as the store makes them, with the space
// before it.
var messageID = regexp.MustCompile(`\s*\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)

// excerpt returns s on one line, with no message IDs, cut to n characters.
// A line names roles and shows no IDs: the hooks' notes name the ask they
// are on.
func excerpt(s string, n int) string {
	s = strings.Join(strings.Fields(messageID.ReplaceAllString(s, "")), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}
