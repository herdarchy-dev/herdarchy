# Mail

Herdarchy carries mail—asks that require an answer, replies that answer them, and informational notes—between Claude Code, Codex, and Antigravity (`agy`) agents running in `herdr` panes. All mail is stored in the machine's local SQLite store, so configure the store first as described in the [Store guide](../site/content/docs/guides/store.md).

Agents send messages with `herdarchy mail send` and never poll the store directly. Instead, agent lifecycle hooks (`--host claude|codex|agy`) present incoming mail to the agent and file the final message of a turn as the answer to the ask shown to that turn, while `herdarchy mail sweep` flags unhandled mail.

Each hook delivery folds older eligible notes from the same sender and non-empty task into a one-line ID summary before the newest note; asks, forwards, replies, taskless notes, and QUESTION notes stay separate, regardless of wake state. When anything is folded, the full, unfolded delivery is saved in the private mail directory.

## Roles

A caller's role is the active local SQLite role whose `pane_id` matches `HERDR_PANE_ID`; no CLI flag overrides this identity. A blank live agent name does not affect caller resolution. When no active role is bound to the pane, Herdarchy resolves `meta` only if `herdr` lists that same pane with the exact name `meta`. A mail hook may recover only a genuinely stale pane through an exact, unique match between its hook session ID and a live agent's `agent_session.value`; collisions fail closed, and neither name nor working directory is used to guess the caller.

- Role names are 1 to 64 characters consisting of letters, digits, `.`, `_`, or `-`, starting with a letter or digit.
- `user` and `patrol` are reserved names and never represent an agent.
- `meta` is the top role. It receives all of its unread mail at once and never files turn endings on asks.
- A role's parent is the sender of its oldest open ask, or `meta` if no such ask exists. Asks filed from `BLOCKED` or `QUESTION` endings are excluded because they originate from subordinate roles.

## Messages

Herdarchy supports four message kinds, each with distinct wake behavior.

| Kind      | Means                                                                  | Wakes the recipient        |
| --------- | ---------------------------------------------------------------------- | -------------------------- |
| `ask`     | Needs an answer by its due time (no due time when addressed to `user`) | Yes                        |
| `forward` | Forwards an open ask or forward up the chain; answering it relays down | Yes                        |
| `reply`   | Answers an ask or forward                                              | Yes                        |
| `note`    | Informational message requiring no answer                              | Only listed exceptions wake |

Each message kind is created by specific commands or hook events:

- **`ask`**: Created by `mail send --ask`, or by the `Stop` hook when a turn ends with `BLOCKED` or `QUESTION`.
- **`reply`**: Created by the `Stop` hook when a turn ends with `DONE`, or by `mail send --re` on an open ask.
- **`note`**: Created by `mail send --note`, `mail send --re` on an open reply, `mail close`, and lifecycle hooks reporting turn outcomes to the asker.

Most notes are passive, but these notes wake their recipient:

- The withdrawal note sent by `mail close` when an asker closes an ask.
- The note filed when a turn ends without a verdict and sets its ask aside.
- The note filed on the first `StopFailure` since the agent's last normal `Stop` or session start.
- A note sent by `tab consult handoff`.

Idle agents wake for waking mail as described in [`wait`](#wait).

Messages can be in these states and are never deleted:
- `waiting`: A dependency-gated ask withheld until its prerequisites are satisfied. It does not wake the recipient.
- `sent`: Unread by the recipient.
- `delivered`: Shown to the recipient. An ask that was shown and is no longer held by a running turn is _set aside_.
- `answered`: An ask that has received its reply.
- `closed`: A message closed by `mail close`, or a reply closed by `mail send --re`.

An ask may transition from `delivered` back to `sent` so a later turn shows it again. The store records every state transition—along with its timestamp and trigger—in `message_events`, including each time a set-aside ask is shown again. Use `herdarchy tree show` to inspect open asks together with their dependency edges and transitive blockers; `--format mermaid` and `--format dot` render the same graph, with prerequisite-to-waiting direction and each edge's `waiting`, `stale`, `failed`, or `satisfied` state.

Every ask carries a due time (except asks addressed to `user`). A reply carries a due time 15 minutes after it is sent unless the ask it answers was itself filed from `BLOCKED` or `QUESTION`. Notes never carry a due time, and no command alters an existing due time.

## Send mail

Use `herdarchy mail send` for asks, notes, direct replies, and closures; `herdarchy plan apply` validates a full manifest and stores messages and prerequisite edges atomically.

```sh
herdarchy mail send --to worker-a --ask --due +30m "Build the parser."
herdarchy mail send --to worker-a --ask --due +30m --task task-42 "Build the parser."
herdarchy mail send --to worker-a --ask --due 2030-01-31T09:00:00Z - < brief.md
herdarchy mail send --to lead-a --note "The API moved to v2."
herdarchy mail send --re 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 "Use the main branch."
```

A marked consultation pane can hand work to `meta` or an active tracked role with `herdarchy tab consult handoff`. It derives a stable `consult-<hash>` sender from the pane ID without adding that sender to `roles`. Handoff asks and notes both wake their recipient, and an ask takes the same repeatable `--after REF` as `mail send`:

```sh
herdarchy tab consult handoff --to meta --note "Please review the plan."
herdarchy tab consult handoff --to worker-a --ask --due +30m --task task-42 - < brief.md
```

The body can also come from inline arguments or `--file PATH`. The recipient's normal hooks deliver the message.

Flags determine the message kind, deadline, and threading:

Profile cooldowns control automatic review selection only; they do not pause mail delivery or FIFO slot asks.

- `--to ROLE --ask --due T`: Sends an ask. `T` is a relative duration (`+30m`, `+2h`) or an RFC 3339 timestamp that must be in the future and at most 4 hours ahead (`MaxAskDue = 4h`; longer deadlines fail with `mail_invalid_due`). Relayed asks and forwards from remote machines enforce the same cap; if clock skew causes a temporary rejection, the sending machine keeps the relay queued and retries on the next `mail sync-remotes` until the deadline falls within 4 hours.
- `--after REF`: Repeatable on an ask to wait for dependency references before waking its recipient. The ask needs `--due`; `--note`, `--re`, and `--to user` cannot be combined with it. Valid refs include `ask:ID`, `task:ID`, `decision:KEY`, `evidence:ID`, `evidence:KIND:TARGET`, `pr:OWNER/REPO#N`, and provider-only slots `slot:claude`, `slot:codex`, `slot:agy`, or `slot:profile:NAME`. Slot asks join a shared FIFO queue and release when the matching concurrency cap has room; zero pauses the queue. A runtime profile override takes precedence over its static cap. `dep eval` and `mail sweep` evaluate PR refs, and both release eligible slots. With `--machine LABEL`, `meta` holds the ask locally and relays it over SSH when ready.
- A `waiting` ask has no active `due` timestamp. Its `--due` duration is held until every prerequisite is satisfied, then starts from the time it is unblocked.
- `--to ROLE --note`: Sends a note (no `--due` allowed).
- `--task ID`: Links the message and every reply, forward, or note in its thread to an external task ID (1–128 characters, with no whitespace or control characters). The ID appears in hook headers as `, task ID` and in `--json` output as `task_id`. A `task:ID` prerequisite waits for all root asks with that ID: it satisfies after at least one answer and no open asks remain, and fails only when all root asks are closed without an answer.
- `--re ID`: Responds to a message addressed to the caller by messaging its original sender. `--re` cannot be combined with `--to`, `--ask`, `--note`, `--due`, or `--task`.

When `[mail] task_command` is configured in `herdarchy.toml` or `private.toml`, Herdarchy invokes it best-effort after committing messages with a `task_id` using `<cmd> <status> --task ID --message ID --from ROLE --to ROLE -- <summary>`. The status is `working` when an ask is sent or a `BLOCKED`/`QUESTION` ask is answered, `blocked` when a turn files `BLOCKED` or `QUESTION`, and `done` when a task ask is answered.

Passing `--re` with an open ask files the body as a reply and answers the ask just as a `DONE` verdict would. Passing `--re` with an open reply files the body as a non-waking note and closes the reply. Any other message ID fails with `mail_invalid_re`.

The message body is taken from the remaining positional arguments joined by spaces, or read from standard input when the body argument is `-`. Leading and trailing whitespace is trimmed, and an empty body is refused.

```console
$ herdarchy mail send --to worker-a --ask --due +30m "Build the parser."
sent ask b392533f-ac72-4851-a696-f452b8599969 from lead-a to worker-a, due 2026-12-17T03:30:58.94095Z
```

With `--json`, the response `data` object contains the stored message fields: `id`, `from`, `to`, `kind`, `re`, `wakes`, `due`, `state`, and `sent_at`.

## Forward and reply

Use `herdarchy mail forward` to escalate an open ask up the chain and `herdarchy mail reply` to answer an ask or forward chain in one transaction.

```sh
herdarchy mail forward 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 --to meta
herdarchy mail forward 9a4f1b20-7d2a-4c11-9e1e-2241f3c6a801 --to user
herdarchy mail reply 3f1b9c2e-8a04-4d12-8b34-7a6c5e4d3f21 "Use option B."
```

Forwarding and replying follow three rules:

- `mail forward ID --to ROLE [BODY...|-]` forwards an open ask or forward addressed to the caller up the chain, preserving the original body verbatim when `BODY` is omitted. Only `meta` may send or forward asks to `user`; asks to `user` carry no due time and appear as `user_ask` rows in the optional local JSON feed under `$HOME/.local/state/inbox/feeds/` for an external Inbox app.
- `mail reply ID BODY...|-` answers an open ask or forward (or, for `meta`, an open ask or forward addressed to `user`). When `ID` is a `forward`, the same transaction relays the answer back down every open link in the forward chain, wakes each waiting agent, and returns any worker ask that was set aside on `BLOCKED` or `QUESTION` back to unread. `mail send --re ID` performs the same chain relay when targeting an ask or forward.
- For `meta`, `start` and `prompt` hooks list open asks addressed to `user`, and `stop` blocks once if the user spoke during the turn while open asks to `user` remain unfiled.

## Close mail

Use `herdarchy mail close` (`mail close ID REASON`) to close an open message without answering it and notify the other party with a reason.

```sh
herdarchy mail close 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 "Not needed any more."
```

Closing permissions depend on the caller's role in the message:

- Only the sender may close an ask, withdrawing it and sending a waking note to the recipient.
- The recipient cannot close an ask, not even to set it aside; the recipient must answer it via `mail send --re ID`, keeping the ask open until answered or withdrawn.
- Only the recipient may close a reply or a note. Closing a note sends a non-waking note to the sender, and closing a reply behaves like `mail send --re` with a custom body.
- A verified consultation pane may withdraw its own asks and close replies or notes addressed to its derived `consult-<hash>` identity. It cannot close asks addressed to it, other senders' asks, or replies and notes addressed elsewhere.

Any unauthorized or invalid close fails with `mail_cannot_close`. The reason is built from the remaining positional arguments or read from standard input when given `-`. With `--json`, `data` contains the created note.

## Mail between machines

`meta` communicates with roles on remote enabled `herdr` machines (`herdr machine list`) over SSH, with no remote daemons required.

- **Outbound relay**: `mail send --machine LABEL --to ROLE` delivers an ask or note over SSH immediately and queues the payload locally if SSH fails.
- **Inbound pull**: Mail addressed to `meta` on a remote machine stays in that machine's store until `mail sync-remotes` or `mail sweep --remotes` (run periodically by the `herdarchy service install` LaunchAgent) pulls it. The remote machine closes its copy once the pull succeeds.
- **Return path**: Messages sent back on pulled mail are queued for the original sender's machine and role in the same transaction. This covers replies from `mail reply`, `mail send --re`, or `DONE` turns, follow-up asks filed on `BLOCKED` or `QUESTION`, and notes closing pulled replies. Forwarding a pulled ask stays local to the coordinator, and answering the forward routes back the same way.
- **Sync semantics**: `mail sync-remotes` flushes queued outbound relays for each machine first, retaining failed deliveries for the next sync. Once a reply is delivered remotely, the coordinator closes its local copy because the recipient acts on the remote host; because the remote ask was closed when `meta` pulled it, the answer arrives on the remote host as a waking note on that ask.

## The hooks

Claude Code invokes Herdarchy lifecycle hooks as command hooks, passing JSON event payloads on standard input.

| Event                                      | Command                           | What it does                                                                      |
| ------------------------------------------ | --------------------------------- | --------------------------------------------------------------------------------- |
| `SessionStart`                             | `herdarchy mail hook start`       | Records the session; shows unread replies and notes                               |
| `UserPromptSubmit`                         | `herdarchy mail hook prompt`      | Records that a turn is running; shows unread replies and notes                    |
| `Stop`                                     | `herdarchy mail hook stop`        | Files the turn's last message on its ask, or shows mail and one ask               |
| `StopFailure`                              | `herdarchy mail hook stopfailure` | Ends the turn; sends the API error to the asker in a note                         |
| `Interrupt`                                | `herdarchy mail hook interrupt`   | Ends the turn; notifies the asker in a non-waking note                            |
| `SessionStart`, `UserPromptSubmit`, `Stop` | `herdarchy mail hook wait`        | Wakes an idle session for mail; restarts a waiter after a binary or schema change |

### Session-start briefs

Meta and Lead sessions receive a role brief at session start and after context compaction. Configure `[briefs].meta_file` or `[briefs].lead_file` in `private.toml` (these keys are private-only, and Herdarchy reads at most 2 KiB per file). If a path is unset or unreadable, Herdarchy falls back to a generic one-line role brief; Worker sessions receive no role brief.

### Enable the plugin

This repository is a Claude Code plugin marketplace. Its hook-only plugin, `herdarchy`, lives in [`plugins/claude/`](../plugins/claude/) and registers its hooks in [`hooks.json`](../plugins/claude/hooks.json) (referenced by `"hooks": "./hooks.json"`). With `herdarchy` on `PATH`, install the plugin in Claude Code:

```text
/plugin marketplace add herdarchy-dev/herdarchy
/plugin install herdarchy@herdarchy
```

Local clones work as well: pass the clone path to `/plugin marketplace add`, or launch Claude Code with `--plugin-dir <clone>/plugins/claude`. Running `/hooks` then lists all 9 hooks with the plugin as their source.

Each supported host has a symmetric hook-only plugin directory (`plugins/claude/`, `plugins/codex/`, `plugins/antigravity/`) with `hooks.json` at its plugin root. The shared `herdarchy` skill lives outside the hook plugins at [`skills/herdarchy/SKILL.md`](../skills/herdarchy/SKILL.md) so skill edits do not invalidate Codex hook approval fingerprints.

Remove any manual `herdarchy mail hook` entries from your Claude Code settings after enabling the plugin. Registering the same hook in both settings and the plugin runs it twice per event, causing duplicate `stop` executions to file a turn's last message twice.

Hooks exit `0` without taking action when a pane is not configured for Herdarchy—when `HERDR_PANE_ID` is unset, `private.toml` is missing or lacks a `[deployment]` table, or an unregistered live pane does not have the exact Meta bootstrap identity. A stale pane can fall back only through a unique exact session match; no match keeps the no-op behavior, while ambiguous or colliding sessions fail with `caller_session_collision`. A blank live agent name does not prevent an active SQLite role from running its hook. In `warn` mode, a named but unregistered agent in the exact pane can still run with a warning. An unprotected or malformed config file is still reported as a fault even without `[deployment]`.

Once `[deployment]` names a local target, the machine is enrolled for mail. A missing store or an invalid agent name (such as `user` or `patrol`) then becomes a fault: the hook exits `1` and prints the required next action as described in [Faults](#faults).

### Codex and Antigravity (`--host codex` / `--host agy`)

Non-Claude hosts invoke `herdarchy mail hook` with `--host codex` or `--host agy` and use tailored event adapters and wake strategies:

- **Codex (`--host codex`)**: Maps `SessionStart` (`start`), `UserPromptSubmit` (`prompt`), `Stop` (`stop`), `Interrupt` (`interrupt`), and `PostModelRequest` (`model-request`), mapping `turn_id` to `prompt_id`. When `PostModelRequest` reports `status == "failed"`, `model-request` files at most one non-waking note per turn without ending the turn.
  - Codex worker and handoff spawns append `--no-daemon` unless caller arguments explicitly select daemon or remote mode. Hook caller identity normally comes from the active local role bound to `HERDR_PANE_ID`; a stale pane ID can use the exact, unique live-session fallback described under [Roles](#roles).
  - The repository ships a hook-only Codex plugin in [`plugins/codex/`](../plugins/codex/), indexed by `.agents/plugins/marketplace.json`, with hooks in [`hooks.json`](../plugins/codex/hooks.json) (referenced by `"hooks": "./hooks.json"`):

    ```sh
    codex plugin marketplace add herdarchy-dev/herdarchy --ref main
    codex plugin add herdarchy@herdarchy
    ```

    Remove any manual `herdarchy mail hook` entries from `~/.codex/hooks.json` so hooks do not run twice for one event. Codex installs only `plugins/codex/` and prompts for re-approval only when those hook files change; edits to `skills/herdarchy/SKILL.md` or elsewhere in the repository leave approvals intact.

- **Antigravity (`--host agy`)**: Maps `SessionStart` (`start`), `PreInvocation` (`prompt`), and `Stop` (`stop`), reading camelCase payloads (`conversationId`, `transcriptPath`, `lastUserInput`, `invocationNum`, `initialNumSteps`, `terminationReason`, `continuationActive`). `PreInvocation` is a fast no-op when `invocationNum > 0`. `start` and `prompt` emit strict protojson `injectSteps` (or `{}`), while `stop` emits `{"decision":"continue","reason":"..."}` (or `{"decision":"allow"}`), reading the last `PLANNER_RESPONSE` from `transcriptPath` and routing `ERROR` and `USER_CANCELED` through `stopfailure` and `interrupt`.
  - The repository ships a hook-only native Antigravity plugin in [`plugins/antigravity/`](../plugins/antigravity/) (`.antigravity-plugin/plugin.json` and [`hooks.json`](../plugins/antigravity/hooks.json)):

    ```sh
    git clone https://github.com/herdarchy-dev/herdarchy
    agy plugin install ./herdarchy/plugins/antigravity
    ```

    Remove any manual `herdarchy-mail` entry from `~/.gemini/config/hooks.json` so hooks do not run twice for one event.

- **Waking idle sessions**: Neither Codex nor Antigravity supports `asyncRewake` (`wait` is Claude-only). A command or hook that commits waking mail nudges each recipient's idle or done pane, and `mail sweep` retries for mail that remains unread. A recovered-stuck-turn note wakes its recipient at the next sweep. The same oldest unread waking message can receive three nudges; a fourth is blocked and opens a circuit that sends one waking `enforcer_down` notice to `meta`. Nudging resumes when that message is collected or a newer one becomes oldest. Nudges go only to panes whose input box is empty; the `Stop` hook delivers the mail body. Claude Code panes are nudged only by the `mail sweep` fallback for a session with no live waiter, described in [No waiter](patrol.md#no-waiter).

### How the mail is shown

Hook output formats each message with a header line followed by body lines indented by two spaces so body text can never be mistaken for a header:

```text
--- ask b392533f-ac72-4851-a696-f452b8599969 from lead-a, due 2026-12-17T03:30:58.94095Z, sent 2026-12-17T03:00:58.94095Z
  Build the parser.
```

`start` and `prompt` inject unread replies and notes into the agent's context. The `Stop` hook delivers the single ask a turn will answer by blocking the stop and placing the ask in the block reason, prompting Claude Code to continue the turn. After compaction, `start` re-injects the currently held ask into context.

When formatted output exceeds 9,000 characters or notes are folded, the hook writes the complete unfolded text to `mail/ID.md` in the state root (using the first message's ID). If the displayed text fits within the inline limit, the hook shows it with the file path; otherwise, it shows the first 8,000 characters along with the path.

### One ask per turn

Each Claude Code turn holds at most one ask. The `Stop` hook presents that ask and files the turn's final message against it, or the agent can answer it directly with `mail send --re ID`. `meta` is the sole exception: its `Stop` hook presents all unread waking mail at once and never files turn endings on asks.

Turn binding follows four rules:

- When the `Stop` hook shows an ask, the store binds that ask to the active session and the turn's `prompt_id`.
- Only a subsequent `Stop` with the matching session and `prompt_id` files the turn's last message on that ask. That `Stop` never shows a second ask; it either lets the turn finish or blocks once to request a verdict.
- After the turn ends, `wait` can wake a new turn (with a new `prompt_id`) to handle any remaining unread waking mail.
- If no ask was shown to a turn—including user-started or waiter-started turns that never received an ask—its `Stop` hook files nothing.

Claude Code assigns the same `prompt_id` to every hook event inside a single turn, including events after a `Stop` block, tool call, or compaction, and generates a fresh `prompt_id` for each new turn. `SessionStart` on startup, resume, or `/clear` has no `prompt_id`, whereas `Stop`, `StopFailure`, and `Interrupt` without a `prompt_id` are treated as faults.

`prompt` never changes the ask currently held by a turn. Because Claude Code also fires `UserPromptSubmit` mid-turn for user input, task notifications, and wakes, any user input typed while a turn holds an ask joins that turn, allowing the turn's final message to address both the ask and the user's input.

If a separate `Stop` hook keeps a turn running after Herdarchy has already filed its answer, each subsequent `Stop` forwards the new final message to the asker as a non-waking note on that ask. Herdarchy shows no additional mail and does not block again during that turn.

### Verdicts

Herdarchy extracts a turn's verdict from the first word of the last or first non-empty line of the turn's final message, ignoring leading Markdown markers such as bold emphasis or heading prefixes. If both lines begin with a verdict keyword, the last line takes precedence.

| Verdict or ending       | What Herdarchy files                                                                                                                                                                                                                 |
| ----------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `DONE`                  | A reply answering the ask. The reply stays open until its recipient closes it with `mail send --re` or `mail close`.                                                                                                                 |
| `BLOCKED` or `QUESTION` | A follow-up ask to the sender of the shown ask, linked via `re`. The shown ask is set aside.                                                                                                                                         |
| Any other text          | A note to the asker. On the first verdict-less ending for an ask, the hook blocks to request a verdict and records the request in `verdict_requests`. If the turn still ends without a verdict, the ask is set aside and the note wakes the asker. |
| No text                 | The placeholder message `(The turn ended with no text.)`.                                                                                                                                                                            |

Replies and follow-up asks created by a verdict carry a 15-minute due time so the original asker responds promptly; the only exception is a reply to an ask that was itself filed on `BLOCKED` or `QUESTION`, which carries no due time. For tracked implementation roles running in a linked worktree, filing `DONE` via the `Stop` hook, `mail reply`, or `mail send --re` requires passing evidence bound to the exact current HEAD (or an explicit evidence waiver), or Herdarchy refuses the verdict. For every role, `DONE` on an ask is also refused while a prerequisite of the ask or its task is unsatisfied or has changed; an answer to an ask filed on `BLOCKED` or `QUESTION` is not.

An ask may produce a `BLOCKED` or `QUESTION` follow-up ask only once. A subsequent `BLOCKED` or `QUESTION` verdict on that same regular ask is stored as a waking note (`wakes=1`), so the asker hears the update immediately. A verdict on an ask that was itself filed on `BLOCKED` or `QUESTION` stays a non-waking note (`wakes=0`) to prevent ping-pong. In both cases, the original ask keeps its existing due time.

When a `BLOCKED` or `QUESTION` ask is answered with `DONE` or `mail send --re`, the underlying set-aside ask returns to unread unless a running turn currently holds it. The `Stop` hook then presents it alongside other open asks using the priority order in [What the Stop hook shows](#what-the-stop-hook-shows).

If the ask held by a turn is no longer open when the turn ends—for example, because the agent already answered it with `mail send --re` or the asker withdrew it—the turn's last message is filed as a non-waking note on that ask.

Three consecutive `REJECT` verdicts on one repository branch pause review for every caller. An active role with a parent sends `QUESTION:` with the recurring findings and a different approach. Only a parent ask or reply after the latest rejection counts as direction to retry, not a note. Otherwise, record explicit [user approval](commands.md#review-review) for `review-retry:BRANCH` at the current HEAD. Workflow limits still apply.

### What the Stop hook shows

Within the first 8 Stops of a turn that neither holds an ask nor has filed an outcome, the `Stop` hook blocks only when an ask is ready to show or unread waking mail is waiting. When the hook blocks, it presents three items:

- All unread replies and notes, including non-waking notes.
- At most one ask: first the least-recently-shown unread ask, or—if no unread ask exists—the least-recently-shown set-aside ask that is not waiting on a `BLOCKED`/`QUESTION` answer. Never-shown asks come first, with ties broken by oldest creation time so an older ask returned to unread cannot starve a newer ask (such as one from a child).
- A backlog summary listing the first 5 remaining open asks (with IDs and senders) plus the count of any additional open asks. Asks waiting on a `BLOCKED` or `QUESTION` answer appear in this backlog even though they are not shown until answered.

Unread non-waking notes never trigger a `Stop` block on their own; `start` or `prompt` displays them on the next turn. `meta` follows a simpler rule: whenever any unread waking mail exists, its `Stop` hook displays all unread mail—including asks—at once and files nothing on them.

### Set-aside asks

A set-aside ask remains in the `delivered` state: it is still open and unanswered, but it does not wake the role on its own. If it was set aside by a `BLOCKED` or `QUESTION` verdict, answering that follow-up ask automatically returns the original ask to unread.

A set-aside ask that is not waiting on a follow-up answer resurfaces in either of two ways:

- **After a `DONE` verdict**: If the role has no unread asks remaining after filing `DONE`, Herdarchy returns the least-recently-shown set-aside ask to unread so `wait` can wake a fresh turn for it. Each `DONE` returns at most one ask.
- **At the next turn's first `Stop`**: If a subsequent turn in the same session (triggered by user input or a task notification) reaches its first `Stop` with no unread asks left, the hook shows the least-recently-shown set-aside ask.

If a resurfaced ask again ends without a verdict, Herdarchy sets it aside once more and notifies the asker. The hook requests a verdict only if no verdict request has already been recorded for that ask.

### Sessions, interrupts and errors

Muting unread mail after an API error or a user `Esc` interrupt prevents automatic wakes from repeating the same failure or overriding the user's interruption.

Before detailing the mute rules, note the waiter lifetime: `herdarchy mail hook wait` runs for at most `--for` (default `23h`). The mute mark controls whether the turn started at that timeout limit sees the suppressed mail.

To enforce these rules across hooks, the store tracks each role's Claude Code session ID, whether a turn is currently running, the `prompt_id` of its last `Stop`, its Stop count, any ask held or filed by that turn, and its wake mute mark.

| Event                                            | Mail muted from automatic wakes                                                                | Notification note and waiter-timeout behavior                                                                                                                                                                                                                                |
| ------------------------------------------------ | ---------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `StopFailure` (API error)                        | Mail unread at the recorded start of the failed turn (or at the failure time if unrecorded)    | First `StopFailure` since the last normal `Stop` or session start sends a waking note with the API error, optional structured details, last assistant message, and retry-exhausted count if applicable. Subsequent `StopFailure` events before a normal `Stop` send non-waking notes. At the `--for` waiter limit, one turn may wake for the muted mail, and the note explains this exception. |
| `Interrupt` (user `Esc`)                         | Mail unread when the turn ended                                                                | Sends a non-waking note recording the interruption's source, reason, and `via` value when provided. At the `--for` waiter limit, the timeout-started turn sees none of the muted mail and keeps the mute mark; the note explains that only newer mail or a new session wakes the role. |
| First blocking `Stop` without a recorded start   | Sets the turn's start timestamp to that `Stop` time                                            | Establishes a start boundary so a subsequent `StopFailure` mutes the right mail window.                                                                                                                                                                                      |

Mute marks and notifications follow four rules:

- **What still wakes the role**: Only mail that becomes unread strictly after the mute mark can wake the role while the mute is active.
- **What clears the mute**: A normal `Stop` or starting a new session clears the mute mark. Every failure or interrupt notification note states that muted mail stays suppressed until a normal `Stop` or a new session and that newer mail can still wake the role.
- **Who receives the note**: A `StopFailure` or `Interrupt` note goes to the asker of the held ask if one exists; otherwise it goes to the asker of the ask already filed by that turn, or else to the role's parent. `meta` never receives these notes.
- **Interrupt between errors**: An `Interrupt` occurring between `StopFailure` events does not reset the once-per-episode waking rule for `StopFailure` notes.

Transient stream disconnects can retry automatically up to `[mail] transient_retry_max` times (default `2`; `0` disables retries), spaced by `[mail] transient_retry_cooldown_seconds` (default `5`). Retries apply only to `server_error` failures whose structured `StopFailure` details or last assistant message contain a recognized connection-loss phrase; rate limits, authentication, billing, model, and request errors are never retried.

When a retry qualifies, the hook records a due retry in SQLite and exits immediately. `mail sweep` dispatches that retry only to a unique idle or done session whose input prompt is confirmed empty, including direct conversations with no open ask. Because classification relies on structured hook input and SQLite state—using pane reads solely to avoid typing into drafted or modal input—retries stay bounded, create no hook loops, and leave regular Claude mail on `asyncRewake`.

An interrupted turn does not immediately return its set-aside ask to unread, because doing so would undo the user's `Esc`. That ask resurfaces only after a later `DONE` verdict or at the first `Stop` of a later turn, while an ask waiting on a `BLOCKED` or `QUESTION` answer returns only when that answer arrives.

If a `Stop`, `StopFailure`, or `Interrupt` arrives with a `prompt_id` different from the turn holding an ask, the earlier turn ended without answering it. Herdarchy returns the ask to unread, sends a non-waking note to the asker, and lets the new `Stop` show the ask again.

When a session starts with a new session ID, runs `/clear`, or resumes a cut-off turn, every ask shown to the previous session returns to unread and its asker receives a note. The new session then shows or wakes for those asks at its first `Stop`.
With `lead_first_tab = true` under `[handoff]`, a Lead's session-start hook puts active local Meta and Lead tabs first in the workspace, with Meta first and Leads in their current order. It resolves role tabs from stored pane IDs matched against live panes.

After context compaction inside an active turn, `start` leaves the turn state untouched and re-injects the held ask into context in case the compaction summary omitted it.

### The limit of 8 Stops

Claude Code permits at most 8 consecutive `Stop`-hook continuations that make no tool calls before ending the turn without firing another hook event; any tool call resets this counter. Continuations triggered by other `Stop` hooks count toward the same ceiling.

Herdarchy tracks every `Stop` in the turn—including Stops blocked by other hooks—and blocks only within the first 8:

- After the 8th Stop, the hook files the turn's last message on the held ask and stops blocking. The turn then ends unless another hook blocks it.
- If that ending lacks a verdict, the first resulting note does not wake the asker; instead, the hook records the verdict request and returns the ask to unread so `wait` can wake a fresh turn to present it.
- `wait` wakes the session in a new turn (with a new `prompt_id`) to deliver any remaining unread mail.

For any single ask, Herdarchy blocks at most twice within one turn: once to show the ask and once to request a verdict. A turn that has filed nothing may also block to show unread waking mail, and all blocks count toward the same cap.

Setting `CLAUDE_CODE_STOP_HOOK_BLOCK_CAP` to an integer from `1` through `7` lowers Herdarchy's cap to that value (matching Claude Code's own reading of the variable). Any other value leaves the cap at `8`.

### wait

`herdarchy mail hook wait` runs as a Claude Code `asyncRewake` hook. Whenever the session has no running turn and unread waking mail exists for its role, `wait` prints a short notice to standard error and exits `2` so Claude Code wakes the session:

```text
Herdarchy: new mail for worker-a. It is shown by the end of this turn or of a later one.
```

The notice omits message bodies so mail always enters through turn hooks, one ask per turn. If the woken turn has already filed an answer or hit the 8-Stop cap, `wait` wakes another turn for the remaining mail so every unread ask gets its own turn and notice.

#### Lock and polling

Each session maintains a single active waiter coordinated through a lock file:

- Only one waiter runs per session, holding a lock file under `waiters/` in the state root; any second waiter exits `0` immediately.
- The waiter polls the local store every 2 seconds and wakes only its own session when no turn is running.
- Patrol reports `no_waiter` when waking mail remains unread and no waiter holds the lock for that role's session; patrol only probes the lock, as [No waiter](patrol.md#no-waiter) describes.
- A waiter launched from `SessionStart` allows up to 30 seconds for the `start` hook to record the session in the store.

#### Timeout

A waiter runs until its `--for` limit (default `23h`). If the store still records a running turn when the limit expires, `wait` exits `0` because that turn's `Stop` hook will start a replacement waiter. If the session is idle, `wait` wakes the session once with a notice so the new turn launches a fresh waiter; after an `Interrupt`, that timeout-started turn is shown no muted mail.

#### Following role names

Every fifth store poll (every 10 seconds), `wait` resolves its pane's active role again with a 3-second timeout—adding 6 `herdr agent list` calls per minute per waiting session—so it automatically tracks role renames and handoffs.

After `handoff commit` rebinds the role, it closes the outgoing pane by default so only the replacement session continues to receive unread mail. Pass `--keep-old` to retain the outgoing pane.

When the pane's active role changes, `wait` switches to the new role's turn record while carrying over the previous role's `Interrupt` and API-error mute marks (preserving any active `Esc` suppression). Unread mail for the new role can wake the session immediately on that poll, while mail for the old name no longer wakes it.

If the new role's turn record belongs to a different session ID, `wait` takes over the record because a role is bound to one pane, meaning the prior session ended or was renamed. Just as with a new session, asks shown to that prior session return to unread and their askers are notified.

While the waiter's own session has a recorded running turn, `wait` does not track name changes; that turn's hooks record the updated name. A blank live agent name, or a pane that `herdr` no longer lists, does not affect a role that is still active in the store.

If the pane has no active role, `wait` keeps its lock file, wakes for no mail (including mail to the old role name), and exits `0` at its timeout limit. If the pane is later bound to an active role again, the waiter resumes watching mail for that role.

#### Faults and restarts

If `herdr` stops responding while `wait` is already running, the waiter keeps its last known role name and does not wake for the fault. During startup, `wait` retries `herdr` every 2 seconds and exits `1` only if `herdr` remains unreachable at the timeout limit; the 30-second `SessionStart` grace period starts once `herdr` answers.

A store error on the first poll exits `1`, except for `store_busy` or `schema_too_new`. Store errors on later polls retry until the timeout limit and exit `1` if they persist. When the store schema is newer than this binary supports (`schema_too_new`) or the `herdarchy` executable on disk has been replaced, `wait` prints a dedicated waiter-restart notice and exits `76`; the Claude plugin maps exit `76` to wake exit `2`, while other unsupported schema versions retain their standard error behavior.

### Faults

When a hook fails, it prints one error line to standard error followed by any required next action and exits `1`, allowing Claude Code to continue the turn. `wait` reserves exit `2` for mail wakes and exit `76` for waiter restarts.

Common hook faults include:

- A missing store or an invalid role name on a machine configured for mail.
- `herdr` not answering (`wait` reports this fault only when its `--for` limit expires).
- Hook input missing `session_id`, or `Stop`, `StopFailure`, or `Interrupt` input missing `prompt_id`.
- A store that remains locked (`store_busy`) after 3 retry attempts.

If a `Stop` hook fails, the store retains the state written by earlier hooks: the turn remains marked as running along with its held ask until a later `Stop`, `StopFailure`, `Interrupt`, or session start clears it (a session start returns the held ask to unread).

Because `wait` never wakes a session whose turn is recorded as running, an agent left idle in `herdr` after a hook failure will not auto-wake. Instead, `mail sweep` flags the held ask as `silent` and reports mail sent after the failure as `unread` on the second consecutive pass.

## The sweep: `herdarchy mail sweep`

`herdarchy mail sweep` evaluates pending PR dependencies and flushes pending outbound relays before checking `herdr agent list` and the local store. It identifies open mail that no agent is acting on and rewrites the Inbox feed file with one row per finding. A waiting ask with a failed prerequisite stays open, appears as `dep_failed`, and sends one waking note to its sender. A finding leaves the feed on the first pass where its cause no longer holds.

For local `blocked`, `leftover_tab`, and `past_due` episodes about an active Worker under an active Lead, the Lead gets a note first: a waking one for `past_due`, a quiet one for the others. If one remains open for 60 minutes, or the Worker/Lead relationship stops qualifying, the next pass sends a waking note to Meta. `lead_stale` produces one waking note to Meta when an active Lead session reaches 72 hours since role creation, re-spawn, or committed handoff; it advises a handoff or re-spawn, either of which resets the age, without acting automatically.

Each local sweep pass also best-effort clears expired policy overrides and records an `expired` event with actor `sweep`.

Nothing in this repository schedules `mail sweep` automatically. Run it periodically—for example every two minutes from a launchd agent or systemd timer—passing `--every 2m` so the feed publishes a `staleAfterMs` liveness bound equal to twice the interval.

```console
$ herdarchy mail sweep
3 line(s) in the Herdarchy mail feed
  gone: lead-b is gone, with lead-a's ask open: Review the parser.
  past_due: worker-a has not answered lead-a's ask, due 12:01: Fix the lexer.
  unread: meta is not listening: 1 message(s) unread since 12:01
```

### Causes

Each finding is assigned a cause that determines when it appears in the Inbox feed.

| Cause          | Holds when                                                                                 | Line shows                             |
| -------------- | ------------------------------------------------------------------------------------------ | -------------------------------------- |
| `user_ask`     | An open ask or forward is addressed to `user`                                              | At once, even if `herdr` does not answer |
| `gone`         | An open ask is addressed to an agent that `herdr` does not list                            | At once                                |
| `past_due`     | An open message is past its due time and its role is sweep-eligible                        | At once                                |
| `blocked`      | Recipient filed a `BLOCKED` or `QUESTION` note after the ask was shown                     | At once, quoting the verdict line      |
| `unread`       | A waiting agent has unread waking mail that is not past due                                | On the 2nd consecutive pass            |
| `hook_failure` | A waiting (`idle`, `done`, or `blocked`) Codex session shows the hook review screen or the existing plugin approval failure | At once; approve hooks and restart the session |
| `silent`       | A waiting agent has filed nothing its asker can act on                                     | As described below                     |

An agent counts as _waiting_ when `herdr` reports its state as `idle`, `done`, or `blocked`. Each task message produces at most one status row, though a detected hook approval issue can add a separate approval-and-restart finding.

- **`past_due`**: Applies to an unanswered ask or unclosed reply past its deadline while the recipient role is active. Paused, collected, or closed recipients are ineligible; a reply is also ineligible when its sender role is paused, collected, or closed. An untracked role, including `meta`, keeps the existing behavior. Because `herdr` can continue showing an agent as `working` after it has stopped, live agent state never suppresses a `past_due` row.
- **`unread`**: Covers unread waking mail that is not yet past due. One row per agent aggregates all of that agent's unread waking mail and reports the timestamp of the oldest unread message (measuring from the return time for asks returned to unread). For `meta`, the row reports that `meta` is not listening.
- **`silent`**: Applies to non-`meta` agents under the rules in [When an agent is silent](#when-an-agent-is-silent).

If `herdr` reports an undocumented status or lists the same agent name twice (making the pane ambiguous), Herdarchy treats that agent's state as `unknown`. An `unknown` agent receives no `unread` or `silent` row, while its other rows (`gone`, `past_due`, `blocked`) still appear normally.

### When an agent is silent

An agent is not considered silent while it is waiting for a response to its own newest open message that carries a due time, such as a `DONE` reply or a `BLOCKED` ask.

That wait ends as soon as the agent holds an ask shown to it after that message was sent, regardless of when the ask was originally created. To end the wait, the ask must have been shown and remain actively held (open, unanswered, not closed, and not returned to unread). Neither an unread ask nor an open reply prevents a later shown ask from ending the wait.

Recognized background work also suppresses `silent` findings while that work is active. Claude Code reports qualifying tasks in the `Stop` hook's `background_tasks` field: `shell`, `subagent`, `monitor`, `workflow`, `teammate`, `cloud session`, and `MCP task` (other task types do not qualify). Because Claude Code wakes the session when qualifying background work finishes, `silent` checks resume only after a turn ends without a listed task or a new session starts (excluding compaction). Long-running jobs that never exit—such as a dev server, `tail -f`, or a self-rearming monitor—suppress `silent` until the ask's due time expires, at which point `past_due` reports it.

When a waiting agent has no qualifying background work, `mail sweep` reports `silent` in either of two situations:

- **Holding a shown ask**: On the second consecutive pass with no reply, open follow-up ask, or qualifying `BLOCKED`/`QUESTION` note filed on that ask since it was last shown. Ordinary notes and asks withdrawn via `mail close` do not clear this condition.
- **Holding no ask and having no unread ask**: 15 minutes after its last turn state changed, attached to the most recent ask sent to that agent. Agents that have never received an ask or have never run hooks receive no `silent` row.

### When herdr does not answer

When `herdr agent list` fails, `mail sweep` still evaluates `user_ask` and `past_due` because neither requires live `herdr` state: `user_ask` rows appear immediately and eligible roles' `past_due` rows appear on the first pass after their due time. Stored role lifecycle state still determines `past_due` eligibility.

The pass also recomputes `blocked` rows from stored notes, while preserving any `gone`, `unread`, `hook_failure`, and `silent` rows already present in the previous feed (along with their pass counts), even if the underlying mail was answered in the meantime. If the existing feed cannot be read, no prior rows are retained.

Cause precedence remains unchanged: a retained `gone` row takes priority for its message, followed by `past_due` (ahead of retained `unread` or `silent` rows), followed by `blocked`.

The rewritten feed opens with a sweep-status row titled “The mail sweep cannot read herdr: it finds no new gone, unread or silent mail”. The command reports outcome `partial`, error code `herdr_unavailable`, and exit status `75`.

### The feed

`mail sweep` writes `$HOME/.local/state/inbox/feeds/herdarchy-mail.json`—the fixed directory Inbox reads even when `XDG_STATE_HOME` points elsewhere. Herdarchy creates the directory with mode `0700` if needed, refuses it if any path component is a symbolic link, not owned by you, or accessible to group or others, and atomically replaces the feed file using mode `0600`.

Inbox treats each feed file as a complete snapshot identified by stable keys of the form `mail/<message-id>/<cause>`. Any row omitted from a subsequent snapshot closes automatically in Inbox.

Sweep-status rows (`mail/sweep/herdr_unavailable` or `mail/sweep/failed`) appear first; they describe the sweep itself and are excluded from the `--json` output's `lines` array. Message rows follow with consistent formatting:

- Row titles name the roles and cause and quote the start of the message, except for `unread` titles and `silent` titles for an agent holding no ask, which omit message text.
- Timestamps in titles and details use the machine's local time. `gone` and `silent` details quote the start of the agent's last note, whereas `past_due` and `unread` details omit that note to quote more of the message body.
- Displayed text omits raw message IDs; Inbox tracks each message through its hidden feed key.

The feed header declares `displayName` `"Herdarchy mail"`, `target` `"asks"`, `noExpiry` `true`, and—when `--every` is passed—`staleAfterMs`. Herdarchy writes open findings in priority order after any sweep-status row, leaving row caps, text clipping, liveness alerts, and rejected-file notices to Inbox.

For remote hosts swept over SSH, `--source NAME` and `--display-name NAME` override the feed's `source` and `displayName`. Passing `--print-feed` (mutually exclusive with `--json`) writes the generated feed JSON to standard output so a coordinator can mirror it atomically into its own Inbox feed directory.

### Counts

The store tracks consecutive pass counts per message and cause in the `mail_watch` table.

A configuration or store failure leaves saved pass counts untouched and rewrites the feed with a sweep-status row:

- If the pass failed before writing message rows, the status row is titled “The mail sweep fails with CODE: it finds no new mail”.
- If the pass wrote message rows but the subsequent store commit failed, the status row is titled “The mail sweep fails with CODE: the store did not count the rows below”, leaving those message rows one pass ahead of the saved counts.
- Existing message rows remain below the new status row, and any earlier sweep-status row is dropped.

Feed writes also follow three concurrency and recovery rules:

- If another pass updated the feed after the current pass started, the current pass leaves the feed untouched.
- A sweep-status row stays visible until the next successful feed write; a pass that reads `herdr` successfully writes message rows with no status row.
- If the feed file itself cannot be written, only the exit status and standard error report the failure, and Inbox alerts once the `--every` liveness bound expires.

With `--json`, `data` contains `feed` (the feed path) and `lines`, where each entry holds `message_id`, `cause`, `passes`, `title`, and `detail`.

## Exit status and error codes

Mail commands use standard Herdarchy exit codes to distinguish success, errors, deterministic refusals, and temporary dependency failures.

| Code | `mail send`, `mail close`             | `mail sweep`                                                |
| ---- | ------------------------------------- | ----------------------------------------------------------- |
| 0    | Sent or closed                        | The pass completed                                          |
| 1    | Error                                 | Error, or `feed_unwritable`                                 |
| 2    | Mail refused (a `mail_*` code)        | —                                                           |
| 75   | `store_busy` or `herdr_unavailable`   | `store_busy`, or `herdr_unavailable` after a `partial` pass |

Store and configuration errors match those documented in [store.md](store.md). Unparseable command lines or disallowed flag values—including a `--due` value that is neither `+DURATION` nor an RFC 3339 timestamp—return `invalid_invocation` with exit `1`.

| Error code          | Cause                                                                                    |
| ------------------- | ---------------------------------------------------------------------------------------- |
| `mail_no_caller`    | No `HERDR_PANE_ID` or no active role is registered to that pane                       |
| `mail_invalid_role` | A role name that is malformed or reserved                                                |
| `mail_to_self`      | The recipient is the same as the sender                                                  |
| `mail_empty_body`   | The message body or close reason is empty                                                |
| `mail_invalid_due`  | The due time is not in the future, or exceeds the 4-hour maximum (`4h`)                  |
| `mail_invalid_re`   | `--re` does not match an open ask or reply addressed to the caller                       |
| `mail_cannot_close` | `mail close` does not match an open message, or the caller is not allowed to close it    |
| `mail_invalid_task` | `--task` is empty, longer than 128 characters, or contains whitespace or control chars   |
| `herdr_unavailable` | `herdr agent list` failed; for `mail sweep`, returned with a `partial` outcome           |
| `input_unreadable`  | The message body or close reason could not be read from standard input                   |
| `feed_unwritable`   | `HOME` is not an absolute path, or the feed directory or file cannot be written safely   |
