# Mail

Herdarchy carries mail between the agents of one machine: asks that need an answer, the replies that answer them, and notes. The mail is kept in the local store, so set that up first, as the [Store guide](/docs/guides/store/) describes. The mail works with Claude Code, Codex, and Antigravity (`agy`) agents that run in herdr panes.

An agent sends an ask or a note with `herdarchy mail send`. It does not read its mail itself: agent hooks (`--host claude|codex|agy`) show the mail to the agent, and file the last message of a turn that was shown an ask as the answer to that ask. `herdarchy mail sweep` finds the mail that no agent acts on.

## Roles

A role is the herdr agent name of a pane. The caller's role is the name of the agent in the pane that `HERDR_PANE_ID` names, looked up in `herdr agent list`. No flag sets it.

- A role name is 1 to 64 letters, digits, `.`, `_` or `-`, and starts with a letter or a digit.
- `user` and `patrol` are reserved and name no agent.
- `meta` is the top role. It files nothing at the end of its turns, and it is shown all its mail at once.
- A role's parent is the sender of its oldest open ask, or `meta` when it has none. An ask filed on `BLOCKED` or `QUESTION` does not count, since it comes from a role below.

## Messages

| Kind    | Means                                                                  | Wakes the recipient        |
| ------- | ---------------------------------------------------------------------- | -------------------------- |
| ask     | needs an answer by its due time (no due time when to `user`)           | yes                        |
| forward | forwards an open ask or forward up the chain; answering it relays down | yes                        |
| reply   | answers an ask or forward                                              | yes                        |
| note    | needs no answer                                                        | only the three notes below |

Where each kind comes from:

- **ask**: `mail send --ask`, or the Stop hook when a turn ends with `BLOCKED` or `QUESTION`.
- **reply**: the Stop hook when a turn ends with `DONE`, or `mail send --re` on an open ask.
- **note**: `mail send --note`, `mail send --re` on an open reply, `mail close`, and the hooks, which tell an asker what became of its ask.

Three kinds of notes wake their recipient:

- the note of `mail close` that withdraws an ask;
- the note of a turn that ends without a verdict and sets its ask aside;
- the note of the first StopFailure since the agent's last Stop, or since its session started.

An idle agent is woken for the mail that wakes it, as [`wait`](#wait) describes.

A message is in one of these states:

- `sent`: unread.
- `delivered`: shown to the recipient. An ask that was shown and that no running turn holds is _set aside_.
- `answered`: an ask that has its reply.
- `closed`: closed by `mail close`, or a reply closed by `mail send --re`.

An ask can go from `delivered` back to `sent`, so that it is shown again. A message is never deleted. The store records each change of state, with its time and the step that made it, in `message_events`, and also each time a set-aside ask is shown again.

An ask always has a due time. A reply has one, 15 minutes after it is sent, unless the ask it answers was itself filed on `BLOCKED` or `QUESTION`. A note never has one. No command moves a due time.

## Send mail

```sh
herdarchy mail send --to worker-a --ask --due +30m "Build the parser."
herdarchy mail send --to worker-a --ask --due +30m --task task-42 "Build the parser."
herdarchy mail send --to worker-a --ask --due 2030-01-31T09:00:00Z - < brief.md
herdarchy mail send --to lead-a --note "The API moved to v2."
herdarchy mail send --re 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 "Use the main branch."
```

- `--to ROLE --ask --due T` sends an ask. T is `+DURATION`, such as `+30m` or `+2h`, or an RFC 3339 time, and must be in the future and at most 4 hours from now (`MaxAskDue = 4h`; longer due times are refused with `mail_invalid_due`). An ask or a forward relayed from another machine is refused in the same way. The sending machine keeps it pending and relays it again at its next `mail sync-remotes`, so a due time that is over the cap only by clock skew is stored once it is within 4 hours.
- `--to ROLE --note` sends a note, which takes no `--due`.
- `--task ID` optionally links the message (and every reply, forward or note in its thread) to an external task ID (1–128 characters, no whitespace or control characters). Shown in hook headers as `, task ID` and in `--json` as `task_id`.
- `--re ID` sends on a message to the caller, to that message's sender. It takes no `--to`, `--ask`, `--note`, `--due` or `--task`.

When `[mail] task_command` is set in `herdarchy.toml` or `private.toml`, Herdarchy notifies it best-effort after commits on messages with a `task_id` (`<cmd> <status> --task ID --message ID --from ROLE --to ROLE -- <summary>`): `working` when an ask is sent or a `BLOCKED`/`QUESTION` is answered, `blocked` when a turn files `BLOCKED` or `QUESTION`, and `done` when a task ask is answered.

With `--re` on an open ask, the body is the reply, and the ask is answered as a `DONE` would answer it. With `--re` on an open reply, the body is a note that does not wake its recipient, and the reply is closed. Any other ID is refused with `mail_invalid_re`.

The body is the remaining arguments joined by spaces, or standard input when it is a single `-`. Leading and trailing white space is removed, and an empty body is refused.

```console
$ herdarchy mail send --to worker-a --ask --due +30m "Build the parser."
sent ask b392533f-ac72-4851-a696-f452b8599969 from lead-a to worker-a, due 2026-12-17T03:30:58.94095Z
```

With `--json` the result data is the stored message: `id`, `from`, `to`, `kind`, `re`, `wakes`, `due`, `state` and `sent_at`.

## Forward and reply

```sh
herdarchy mail forward 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 --to meta
herdarchy mail forward 9a4f1b20-7d2a-4c11-9e1e-2241f3c6a801 --to user
herdarchy mail reply 3f1b9c2e-8a04-4d12-8b34-7a6c5e4d3f21 "Use option B."
```

- `mail forward ID --to ROLE [BODY...|-]` forwards an open ask or forward addressed to the caller up the chain. When `BODY` is omitted, the original body is kept verbatim. Only `meta` may send or forward asks to `user` (which have no due time and appear as `user_ask` in the optional local JSON feed under `$HOME/.local/state/inbox/feeds/`, where an external Inbox app can display them).
- `mail reply ID BODY...|-` answers an open ask or forward (or, for `meta`, an open ask or forward to `user`). When `ID` is a `forward`, the same transaction relays the answer back down every open link in the forward chain and wakes each waiting agent (returning any worker ask that was set aside on `BLOCKED`/`QUESTION` back to unread). `mail send --re ID` performs the same relay when `ID` is an ask or forward.
- For `meta`, `start` and `prompt` list open asks to `user`, and `stop` blocks once if the user spoke in the turn while open asks to `user` remain unfiled.

## Close mail

```sh
herdarchy mail close 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 "Not needed any more."
```

`mail close ID REASON` closes an open message without an answer. It sends the reason to the other role in a note on the message.

- Only the sender closes an ask, which withdraws it. The note wakes the recipient.
- The recipient of an ask cannot close it, not even to set it aside. It answers it with `mail send --re ID`. So an ask stays open until it is answered or withdrawn.
- Only the recipient closes a reply or a note. Closing a note does not wake its sender. On a reply, `mail send --re` does the same with a body of its own.

Anything else is refused with `mail_cannot_close`. The reason is the remaining arguments, or standard input for a single `-`. With `--json` the result data is the note.

## Mail between machines

`meta` reaches roles on other machines over SSH. A remote machine is an enabled herdr machine (`herdr machine list`), and it runs no daemon.

- `mail send --machine LABEL --to ROLE` sends an ask or a note to a role on that machine. It delivers the message over SSH at once, and queues it when SSH fails.
- Mail to `meta` on a remote machine waits there until `mail sync-remotes` or `mail sweep --remotes` pulls it. The LaunchAgent that `herdarchy service install` sets up runs `mail sweep --remotes`. The remote machine closes its copy once the mail is pulled.
- Mail that goes back to the sender of pulled mail, on that mail, is queued for the sender's machine and role in the same transaction. This covers the reply to a pulled ask, from `mail reply`, `mail send --re` or a `DONE` turn. It also covers the ask a `BLOCKED` or `QUESTION` turn files on it, and the note that closes a pulled reply. A forward of a pulled ask stays on this machine, and the answer to the forward goes back the same way.
- `mail sync-remotes` first delivers what is queued for each machine. A message whose delivery fails stays queued for the next sync. A reply is closed here once it is delivered, because its recipient acts on it on the other machine. The ask it answers was closed there when `meta` pulled it, so the answer arrives as a note on that ask, and the note wakes the asker.

## The hooks

Claude Code runs these steps as command hooks. Each reads the hook input that Claude Code passes as JSON on standard input.

| Event                                      | Command                           | What it does                                                                      |
| ------------------------------------------ | --------------------------------- | --------------------------------------------------------------------------------- |
| `SessionStart`                             | `herdarchy mail hook start`       | records the session; shows unread replies and notes                               |
| `UserPromptSubmit`                         | `herdarchy mail hook prompt`      | records that a turn runs; shows unread replies and notes                          |
| `Stop`                                     | `herdarchy mail hook stop`        | files the turn's last message on its ask, or shows mail and one ask               |
| `StopFailure`                              | `herdarchy mail hook stopfailure` | ends the turn; sends the API error to the asker in a note                         |
| `Interrupt`                                | `herdarchy mail hook interrupt`   | ends the turn; tells the asker in a note that does not wake them                  |
| `SessionStart`, `UserPromptSubmit`, `Stop` | `herdarchy mail hook wait`        | wakes an idle session for mail; restarts a waiter after a binary or schema change |

### Session-start briefs

Meta and lead sessions receive a brief from a configured file at session start and after compaction. Set `[briefs].meta_file` or `[briefs].lead_file` in `private.toml`; these keys are private-only, and Herdarchy reads at most 2 KiB from each file. An unset or unreadable path uses the generic one-line role brief. Worker sessions receive no role brief.

### Enable the plugin

This repository is a Claude Code plugin marketplace. Its hook-only plugin, `herdarchy`, lives in [`plugins/claude/`](../plugins/claude/) and holds the hooks in [`hooks.json`](../plugins/claude/hooks.json) (referenced by `"hooks": "./hooks.json"`). In Claude Code, with `herdarchy` on `PATH`:

```text
/plugin marketplace add herdarchy-dev/herdarchy
/plugin install herdarchy@herdarchy
```

A local clone works too: give its path to `/plugin marketplace add`, or start Claude Code with `--plugin-dir <clone>/plugins/claude`. `/hooks` then lists the 9 hooks with the plugin as their source.

Each host has its own symmetric hook-only plugin directory (`plugins/claude/`, `plugins/codex/`, `plugins/antigravity/`), each keeping `hooks.json` at its plugin root. The shared `herdarchy` skill lives at [`skills/herdarchy/SKILL.md`](../skills/herdarchy/SKILL.md), outside the hook plugins, so editing the skill does not invalidate Codex hook approval fingerprints.

Remove any `herdarchy mail hook` entries from your Claude Code settings. A hook in both the settings and the plugin runs twice for one event, and two `stop` runs file the turn's last message twice.

A hook does nothing and exits 0 when the pane does not use Herdarchy: there is no `HERDR_PANE_ID`, no `private.toml`, a `private.toml` with no `[deployment]` table, or no named agent in the pane. A config file that is not protected or not valid is a fault, also with no `[deployment]` table.

Once `[deployment]` names a local target, the machine is set up for mail. Then a missing store, and an agent name that is not a role name, such as `user` or `patrol`, are faults: the hook exits 1 and prints the next action, as [Faults](#faults) describes.

### Codex and Antigravity (`--host codex` / `--host agy`)

Pass `--host codex` or `--host agy` to `herdarchy mail hook` for non-Claude hosts:

- **Codex (`--host codex`)**: uses `SessionStart` (`start`), `UserPromptSubmit` (`prompt`), `Stop` (`stop`), `Interrupt` (`interrupt`), and `PostModelRequest` (`model-request`). `turn_id` maps to `prompt_id`. When `PostModelRequest` reports `status == "failed"`, `model-request` files at most one non-waking note per turn without ending the turn.

  - Codex worker and handoff spawns add `--no-daemon` unless caller arguments explicitly select daemon or remote behavior. Hooks use the input `cwd` to recover a role by unique live-agent CWD when the pane ID is stale or points to a different CWD; ambiguous CWD matches are ignored, with the host used to disambiguate shared directories.
  - This repository also ships a hook-only Codex plugin in [`plugins/codex/`](../plugins/codex/), listed by `.agents/plugins/marketplace.json`. It holds the hooks in [`hooks.json`](../plugins/codex/hooks.json) (referenced by `"hooks": "./hooks.json"`):

    ```sh
    codex plugin marketplace add herdarchy-dev/herdarchy --ref main
    codex plugin add herdarchy@herdarchy
    ```

    Remove any manual `herdarchy mail hook` entries from `~/.codex/hooks.json` when using the Codex plugin so hooks do not run twice for one event.

    Codex installs only `plugins/codex/` and asks you to approve the plugin's hooks again when those hook files change. Changes to `skills/herdarchy/SKILL.md` or elsewhere in the repository leave them as they are.

- **Antigravity (`--host agy`)**: uses `SessionStart` (`start`), `PreInvocation` (`prompt`), and `Stop` (`stop`). Inputs use camelCase (`conversationId`, `transcriptPath`, `lastUserInput`, `invocationNum`, `initialNumSteps`, `terminationReason`, `continuationActive`). `PreInvocation` is a fast no-op when `invocationNum > 0`. `start` and `prompt` emit strict protojson `injectSteps` (or `{}`), and `stop` emits `{"decision":"continue","reason":"..."}` (or `{"decision":"allow"}`), reading the last `PLANNER_RESPONSE` from `transcriptPath` and routing `ERROR` / `USER_CANCELED` through `stopfailure` / `interrupt`.

  - This repository also ships a hook-only native Antigravity plugin in [`plugins/antigravity/`](../plugins/antigravity/) (`.antigravity-plugin/plugin.json` and [`hooks.json`](../plugins/antigravity/hooks.json)):

    ```sh
    git clone https://github.com/herdarchy-dev/herdarchy
    agy plugin install ./herdarchy/plugins/antigravity
    ```

    Remove any manual `herdarchy-mail` entry from `~/.gemini/config/hooks.json` when using the Antigravity plugin so hooks do not run twice for one event.

- **Waking idle sessions**: Neither Codex nor Antigravity has `asyncRewake` (`wait` is Claude-only). Instead, `mail send`, `mail forward`, `mail reply`, `mail close`, and `mail sweep` wake an idle or done `codex` or `agy` pane with a short fixed nudge (`"📥 Herdarchy: new mail is waiting; this prompt only makes room for it. The Stop hook will show the mail next; carry it out normally, using tools as needed."`) **only** when `herdr pane read` confirms the input box is empty (no typed text, no multiline draft, no picker/dialog). The mail shown by the Stop hook is the instruction to carry out, and its body still travels strictly through hooks. Claude Code panes are never nudged.

### How the mail is shown

Each message in a hook's output starts with a header line, and its body lines are indented by two spaces, so that a body cannot pass for a header:

```text
--- ask b392533f-ac72-4851-a696-f452b8599969 from lead-a, due 2026-12-17T03:30:58.94095Z, sent 2026-12-17T03:00:58.94095Z
  Build the parser.
```

`start` and `prompt` add unread replies and notes to the Claude Code context. The Stop hook shows a turn the one ask it will answer: it blocks the stop and puts the ask in the reason, then Claude Code continues the turn with that reason. After compaction, `start` adds the held ask to the context again.

When the output is longer than 9,000 characters, the hook writes it in full to `mail/ID.md` in the state root, where ID is the first message's. It then shows the first 8,000 characters and the path.

### One ask per turn

A Claude Code turn is associated with at most one ask. The Stop hook shows that ask and files the turn's last message on it; mail send --re ID can answer it directly. Meta is the exception: its Stop hook can show all of its mail and files nothing on it.

- When the hook shows an ask, the store records the session and that turn's prompt_id.
- Only a later Stop from the same session and prompt_id files the turn's last message on that ask. That Stop does not show another ask; it either lets the turn end or blocks once to request a verdict.
- After the turn ends, wait can wake a new turn for more unread mail that wakes the role. The new turn has a new prompt_id and can be shown the next ask.
- If a turn is shown no ask, its Stop cannot file a message on an ask. This includes user-started or waiter-started turns when no ask was shown.

Claude Code gives every hook inside a turn the same prompt_id, including hooks after a Stop block, tool call or compaction. Each new turn gets a new ID. SessionStart at startup, resume or /clear has no prompt_id; Stop, StopFailure and Interrupt without one are faults.

prompt does not change the ask a turn holds. Claude Code also runs UserPromptSubmit inside a running turn for user input, task notifications and wakes. If the user types while a turn holds an ask, that input joins the turn, and its last message can answer the ask and address the user's input.

If another Stop hook keeps a turn running after its answer was filed, each later Stop sends the last message to the asker as a note on the ask. That note does not wake the asker. The Stop hook shows no mail and does not block again.

### Verdicts

A verdict is the word at the start of the last or first non-empty line of the turn's last message, after Markdown markers such as bold emphasis or a heading marker. If both lines start with a verdict, the last line takes precedence.

| Verdict or ending   | What Herdarchy files                                                                                                                                                                                                       |
| ------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| DONE                | A reply that answers the ask. The reply remains open until its recipient closes it with mail send --re or mail close.                                                                                                      |
| BLOCKED or QUESTION | An ask to the sender of the shown ask, linked to it with re. The shown ask is set aside.                                                                                                                                   |
| Any other text      | A note to the asker. On the first such ending for an ask, the hook requests a verdict and records that request in verdict_requests. If the turn still ends without one, the ask is set aside and the note wakes the asker. |
| No text             | The message (The turn ended with no text.).                                                                                                                                                                                |

The reply or follow-up ask created by a verdict is due 15 minutes after the turn ends, so the original asker is expected to act by then. For tracked implementation roles (those using a linked worktree), filing DONE through the Stop hook, mail reply or mail send --re requires passing evidence bound to the exact current HEAD, or an explicit evidence waiver. Without it, Herdarchy refuses the verdict. A reply has no due time when the ask it answers was itself filed on BLOCKED or QUESTION.

An ask can be filed on BLOCKED or QUESTION only once. A later such verdict on the same ask, or on an ask that was itself filed on BLOCKED or QUESTION, becomes a note that does not wake the asker; the original ask keeps its due time.

When a BLOCKED or QUESTION ask is answered with DONE or mail send --re, the ask it was filed on becomes unread again unless a running turn holds it. The hook then shows it with the agent's other open asks, following the order in [What the Stop hook shows](#what-the-stop-hook-shows).

If the ask held by a turn is no longer open when that turn stops, its last message goes to the asker as a note on that ask that does not wake them. This can happen when the agent answered with mail send --re during the turn or the asker withdrew the ask.

### What the Stop hook shows

During the first 8 Stops of a turn that holds no ask and has filed nothing, the Stop hook blocks only if there is an ask to show or unread mail that wakes the role. When it blocks, it shows:

- Every unread reply and note, including notes that do not wake the role.
- One ask: first the unread ask shown least recently; if there is none, the set-aside ask waiting on no answer that was shown least recently. An ask never shown comes first, and ties go to the oldest. This prevents an old ask returned to unread from hiding a newer ask, such as one from a child.
- The first 5 other open asks, with their IDs and senders, plus the count of any remaining asks. This backlog includes asks waiting for an answer to a BLOCKED or QUESTION, though those asks are not shown until that answer arrives.

Unread notes that do not wake the role do not block a Stop by themselves; start or prompt shows them at the next turn. Meta is different: when any unread mail wakes it, the Stop hook shows all of it, including asks, and files nothing on it.

### Set-aside asks

A set-aside ask stays delivered: it has not been answered and does not wake the role. If it is waiting for an answer to an ask filed as BLOCKED or QUESTION, that answer makes it unread again.

A set-aside ask that is waiting on no answer can return in either of these ways:

- After a Stop files DONE, if the agent has no unread ask, the least-recently-shown set-aside ask returns to unread. wait can then wake a new turn to show it. Each DONE returns at most one ask.
- The first Stop of a later turn in the same session shows it when no unread ask is left. The later turn may have started from user input or a task notification.

If the ask is shown again and the turn still ends without a verdict, it is set aside again and a note goes to its asker. The hook requests a verdict only if it has not already asked for one on that ask.

### Sessions, interrupts and errors

Muting mail after an API error or a user `Esc` interrupt prevents an automatic wake from repeating the same failure or undoing the user's interruption.

A waiter runs for at most `--for` (default `23h`). After a `StopFailure`, an API error permits one wake at that limit. After an `Interrupt`, the timeout-started turn does not see the muted mail.

The store tracks each role's Claude Code session, whether a turn is running, the `prompt_id` of its last `Stop`, its Stop count, any ask held or filed by that turn, and the wake mark.

| Event                                          | Mail muted from automatic wakes                                                                                                  | Notification and timeout behavior                                                                                                                                                                                                                                                                                                                                                                                                       |
| ---------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| StopFailure                                    | Mail unread at the recorded start of the failed turn. If no hook recorded its start, the failure event itself supplies the mark. | The first StopFailure since the last Stop or session start sends a waking note saying the agent stopped on an API error. The note includes the error, optional structured details and last assistant message, and a retry-exhausted count when applicable. At the waiter's limit, one turn may wake for the muted mail; the note explains that exception. Further StopFailures before a Stop send notes that do not wake the recipient. |
| Interrupt                                      | Mail unread when the turn ended.                                                                                                 | The note records the interruption's source and reason, and its via value when provided; it does not wake the recipient. At the waiter's limit, its new turn sees none of the muted mail, and its Stop keeps the mark. The note explains that only new mail or a new session wakes it.                                                                                                                                                   |
| First blocking Stop when no start was recorded | The first blocking Stop records its own time as the turn's start.                                                                | This gives later failure handling a start boundary.                                                                                                                                                                                                                                                                                                                                                                                     |

Only mail that becomes unread after the mark can wake the role while the mute is in effect. The notification note says the muted mail stays suppressed until a normal Stop or a new session, and that newer mail can still wake the role. A normal Stop or a new session clears the mark.

A StopFailure or Interrupt note goes to the asker of the held ask, if there is one; otherwise it goes to the asker of the ask the turn already filed, or to the role's parent. Meta receives no such note. An Interrupt between StopFailures does not reset which StopFailure sends the waking note.

Transient stream disconnects can be retried up to [mail] transient_retry_max times (default 2; 0 disables retries), with [mail] transient_retry_cooldown_seconds between attempts (default 5). A retry requires server_error and a listed connection-loss phrase in structured StopFailure details or the last assistant message. Rate limits, authentication, billing, model and request errors are not retried.

The hook records a due retry in SQLite and exits. mail sweep dispatches it only to a unique idle or done session whose input prompt is recognized as empty. This also covers direct conversations with no open ask. Classification uses structured hook input and SQLite state; pane reads only prevent dispatch into typed or modal input. Retries are bounded, add no hook loop and leave regular Claude mail on asyncRewake, consistent with the design non-goal of unbounded hooks and screen-text-driven decisions.

If a turn is interrupted, its set-aside ask is not made unread immediately; doing so would undo the user's Esc. It returns after a later DONE or at the first Stop of a later turn. An ask waiting on a BLOCKED or QUESTION answer returns only when that answer arrives.

A Stop, StopFailure or Interrupt with a different prompt_id from the turn holding an ask means that turn ended without answering it. The ask returns to unread, and its asker receives a note that does not wake them. A Stop then shows the ask again.

When a new session starts with a new session ID or after /clear, every ask shown to the old session returns to unread and its asker receives a note. The same happens when a cut-off turn is resumed. The new session shows or wakes for these asks at its first Stop.

After compaction within a turn, start leaves the turn state unchanged and adds its held ask to the context again, in case the summary omitted it.

### The limit of 8 Stops

Claude Code continues after a Stop block for at most 8 consecutive continuations that call no tool; at the next block, it ends the turn without another hook event. A tool call resets this counter. Each continuation follows a Stop block, including a block from another Stop hook.

The Herdarchy Stop hook counts every Stop in the turn, including Stops blocked by another hook, and blocks only at the first 8:

- At a later Stop, it files the turn's last message on the held ask and does not block again. The turn ends, or continues only because another hook blocks it.
- If that ending has no verdict, the first such note does not wake the asker. The hook records the verdict request and returns the ask to unread so wait can wake a new turn to show it.
- wait wakes the session for any remaining mail in a turn with a new prompt_id.

For an ask, the hook blocks at most twice in one turn: once to show the ask and once to request a verdict. A turn that has filed nothing can also block to show mail that wakes the role. All of these blocks count toward the same limit.

If CLAUDE_CODE_STOP_HOOK_BLOCK_CAP is set to a whole number from 1 through 7, the hook uses that smaller limit. Other values leave it at 8. Claude Code also reads this variable for its own cap.

### wait

herdarchy mail hook wait runs as a Claude Code asyncRewake hook. When the session has no turn running and unread mail can wake its role, wait prints a short notice to standard error and exits 2 so Claude Code wakes the session:

    Herdarchy: new mail for worker-a. It is shown by the end of this turn or of a later one.

The notice contains no mail. The woken turn's hooks show the mail, one ask per turn. If that turn has already filed its answer or passed the 8-Stop limit, wait wakes another turn to show what remains. Each unread ask gets its own turn and notice.

#### Lock and polling

- There is one waiter per session. It holds a lock file under waiters/ in the state root; a second waiter exits 0 immediately.
- It reads the store every 2 seconds and wakes only its own session when no turn is running.
- Patrol reports no_waiter when waking mail stays unread and no waiter holds the lock for the role's session. Patrol only probes the lock, as [No waiter](patrol.md#no-waiter) describes.
- A waiter started by SessionStart allows up to 30 seconds for that hook to record its session.

#### Timeout

The waiter stops at --for, which defaults to 23h. If the store still records a running turn, wait exits 0 because that turn's Stop starts a new waiter. If the session is idle, wait wakes it once with a notice so a new turn can start another waiter. After an Interrupt, the timeout-started turn is shown no mail.

#### Following role names

Every fifth store read (every 10 seconds), wait asks herdr for the pane's agent name with a 3-second call limit. This lets the waiter follow a role rename or a handoff that moves the role name to its pane; it adds 6 herdr agent list calls per minute for each waiting session.

When the name changes, the waiter follows the new name and uses that role's turn record. The record keeps the old role's Interrupt and API-error marks, so an Esc still holds. New unread mail for the new role can wake the session at that read; mail for the old name no longer can.

If the new role's record names a different session, the waiter takes over that record. Herdr keeps names unique among live agents, so the other session has ended or been renamed. As with any new session, asks shown to that old session return to unread and their askers are notified.

The waiter does not follow a name change while its own session has a recorded running turn; that turn's hooks record the new name. If herdr no longer lists the pane by its ID, wait searches by session as the other hooks do. If that search also fails, it keeps the last role name it knew.

If herdr lists the pane without a role name, the waiter keeps its lock but does not wake for mail, including mail for the old role name. It exits 0 at its limit. When the pane gets a role name again, it waits for mail to that role.

#### Faults and restarts

If herdr stops answering while wait is running, the waiter keeps the last name it knew and does not wake for that fault. At startup, it retries herdr every 2 seconds and reports the fault with exit 1 only at its limit; the 30-second SessionStart grace period begins when herdr answers.

A store fault on the first read exits 1, except for a busy store or a newer schema. Later store faults are retried until the limit and exit 1 if they persist. If the schema is newer than this build supports, or the executable has been replaced, wait prints the dedicated waiter-restart notice and exits 76. The Claude plugin maps 76 to wake exit 2. A newer schema uses store error code schema_too_new; other unsupported schema versions keep their existing error behavior.

### Faults

A hook fault prints one line to standard error, followed by any next action, and exits 1. Claude Code continues the turn. The waiter has separate wake and restart exits: 2 for new mail and 76 for a waiter restart.

Faults include:

- A missing store or an invalid role name on a machine configured for mail.
- herdr not answering. The wait hook reports this only when it reaches its time limit.
- Hook input without session_id, or Stop, StopFailure or Interrupt input without prompt_id.
- A store that remains busy after 3 attempts.

If a Stop hook command fails, the store keeps the state written by earlier hooks: the turn is still recorded as running, with its held ask if it had one. That state stays until a later Stop, StopFailure, Interrupt or session start for that role. The session start returns the held ask to unread.

wait never wakes a session while its turn is recorded as running. If herdr shows that agent as idle after a hook failure, mail sweep reports the held ask as silent and mail sent after the failure as unread on the second pass.

## The sweep: `herdarchy mail sweep`

`herdarchy mail sweep` runs one pass. It reads `herdr agent list`, finds the open mail that no agent acts on, and rewrites the Inbox feed file with one line for each message it finds. A line leaves the feed at the first pass in which its cause no longer holds.

Nothing in this repository runs `mail sweep`. Run it on a schedule, such as every two minutes from a launchd agent or a systemd timer, passing `--every 2m` so the feed declares its liveness bound (`staleAfterMs`: 2× the interval) to Inbox.

```console
$ herdarchy mail sweep
3 line(s) in the Herdarchy mail feed
  gone: lead-b is gone, with lead-a's ask open: Review the parser.
  past_due: worker-a has not answered lead-a's ask, due 12:01: Fix the lexer.
  unread: meta is not listening: 1 message(s) unread since 12:01
```

### Causes

| Cause          | Holds when                                                                                 | Line shows                             |
| -------------- | ------------------------------------------------------------------------------------------ | -------------------------------------- |
| user_ask       | An open ask or forward is addressed to user.                                               | at once, even if herdr does not answer |
| `gone`         | an open ask is to an agent that herdr does not list                                        | at once                                |
| `past_due`     | an open message is past its due time                                                       | at once                                |
| `blocked`      | recipient filed a BLOCKED or QUESTION note after the ask was shown                         | at once, quoting the verdict line      |
| `unread`       | a waiting agent has unread mail that wakes it and is not past due                          | at the 2nd pass in a row               |
| `hook_failure` | waiting (idle, done or blocked) Codex session shows the exact plugin hook approval failure | at once; restart the session           |
| `silent`       | a waiting agent has filed nothing that its asker can act on                                | as below                               |

An agent is _waiting_ when herdr shows it `idle`, `done` or `blocked`. Each task message has one status line; an exact hook failure can add a restart finding.

- **`past_due`**: an ask that is not answered, or a reply that its recipient has not closed. herdr can show an agent working long after it stopped, so the agent's state holds back no `past_due` line.
- **`unread`**: the mail is not past due. One line for each agent stands for all its unread mail that wakes it, and gives the time since which the oldest of it is unread. An ask that went back to unread counts from then. For meta the line says that meta is not listening.
- **`silent`**: for an agent other than meta, as the next section describes.

A status that herdr does not document counts as `unknown`, and so does a name that herdr lists twice, since the list then cannot tell which agent it is. Such an agent gets no `unread` or `silent` line. Its other lines show as usual.

### When an agent is silent

An agent is not reported as silent while it is waiting on one of its own open messages with a due time. It waits on the newest such message, such as a DONE reply or a BLOCKED ask.

That wait ends when the agent holds an ask it was shown after the message was sent, regardless of when the ask itself was sent. The ask must have been shown and still be held: an unanswered, open ask that has not been closed or returned to unread. An unread ask does not end the wait, and an open reply does not prevent later asks from ending it.

A turn with recognized background work also prevents a silent finding while that work runs. Claude Code lists these tasks in the Stop input's background_tasks field: shell, subagent, monitor, workflow, teammate, cloud session and MCP task. Claude Code wakes the session when such work ends. Other task types do not count. These rules apply again when a turn ends without a listed task or a session starts, except after compaction. A job that never ends, such as a dev server, tail -f or a Monitor that rearms itself, keeps a held ask off the silent line until its due time; past_due then reports it.

For an agent with no qualifying background task, mail sweep reports silent in either of these cases:

- **It holds an ask it was shown:** on the second consecutive pass with no reply, open ask or qualifying BLOCKED/QUESTION note on that ask since it was last shown. Other notes do not count. An ask withdrawn by its sender with mail close does not count.
- **It holds no ask and has no unread ask:** 15 minutes after its last turn changed, attached to the last ask sent to it. An agent never sent an ask, or one whose hooks have never run, gets no silent line.

### When herdr does not answer

If herdr agent list fails, the pass can still find user_ask and past_due because neither cause needs herdr data. A user_ask line appears at once; a past_due line appears on the first pass after the due time.

The pass recomputes blocked from stored notes. It keeps the gone, unread, hook_failure and silent lines already shown in the feed, with their existing counts, even if the related mail has since been answered. A feed that cannot be read keeps no lines.

The causes retain their order. A kept gone line takes its message first. A past_due line takes a message before a kept unread or silent line; blocked follows past_due.

The feed starts with a sweep row titled “The mail sweep cannot read herdr: it finds no new gone, unread or silent mail”. The result has outcome partial and error code herdr_unavailable, and the command exits 75.

### The feed

The feed file is $HOME/.local/state/inbox/feeds/herdarchy-mail.json. Inbox reads this directory even when XDG_STATE_HOME points elsewhere. A pass creates the directory with mode 0700 if needed and refuses it if a path component is a symbolic link, it is not owned by you, or other users can access it. Herdarchy writes a replacement feed file with mode 0600 and renames it into place.

Inbox treats the file as a complete snapshot. Each row has a stable key: mail/<message-id>/<cause>. A row left out of a later snapshot closes.

Rows about the sweep itself come first, keyed mail/sweep/herdr_unavailable or mail/sweep/failed. They do not describe a message and are not included in the JSON result's lines. Message rows follow:

- Titles name the roles and cause, and quote the start of the message. Unread titles and silent titles for an agent holding no ask quote no message text.
- Titles or details give times in the machine's local time. Gone and silent details also quote the start of the agent's last note. Past_due and unread details omit that note and quote more of the message instead.
- Displayed text contains no message ID. The feed key, which Inbox does not show, identifies the message.

The feed declares displayName “Herdarchy mail”, target “asks” and noExpiry true. When --every is set, it also declares staleAfterMs. Herdarchy writes open findings in order, with any sweep-status row first. Inbox handles row caps, text clipping, liveness checks and rejected-file alerts.

For remote hosts swept over SSH, --source NAME and --display-name NAME override the feed's source and displayName. --print-feed, which cannot be combined with --json, prints the generated feed JSON to standard output so a collector can mirror it atomically into another machine's Inbox feed directory.

### Counts

The store records consecutive passes for each cause in mail_watch.

A configuration or store failure changes no count. The command rewrites the feed with a sweep-status row titled “The mail sweep fails with CODE: it finds no new mail”. If the pass wrote its message rows but the store commit then failed, the title says “The mail sweep fails with CODE: the store did not count the rows below”. Existing message rows follow the status row, and any earlier sweep-status row is dropped.

- If another pass wrote the feed after this pass began, the current pass leaves the feed unchanged.
- If the store commit fails after this pass wrote message rows, those rows are one pass ahead of the saved counts.
- A sweep-status row remains until the next feed write. A pass that reads herdr writes its message rows without a sweep-status row.
- If the feed cannot be written, only the exit status and standard error report the failure. When --every is set, Inbox reports when the declared liveness bound passes.

With --json, the result data has feed (the feed path) and lines. Each line has message_id, cause, passes, title and detail.

## Exit status and error codes

| Code | `mail send`, `mail close`             | `mail sweep`                                                |
| ---- | ------------------------------------- | ----------------------------------------------------------- |
| 0    | sent, or closed                       | the pass ran                                                |
| 1    | an error                              | an error, or `feed_unwritable`                              |
| 2    | the mail is refused (a `mail_*` code) | —                                                           |
| 75   | `store_busy` or `herdr_unavailable`   | `store_busy`, or `herdr_unavailable` after a `partial` pass |

The store and config errors are those of the store commands, listed in [store.md](store.md). A command line that cannot be parsed, or a flag value that is not allowed, is `invalid_invocation`, with exit 1. That includes a `--due` that is neither `+DURATION` nor an RFC 3339 time.

| Error code          | Cause                                                                                    |
| ------------------- | ---------------------------------------------------------------------------------------- |
| `mail_no_caller`    | no `HERDR_PANE_ID`, no agent in that pane, or an agent with no name                      |
| `mail_invalid_role` | a role name that is malformed or reserved                                                |
| `mail_to_self`      | the recipient is the sender                                                              |
| `mail_empty_body`   | the body or the reason is empty                                                          |
| `mail_invalid_due`  | the due time is not in the future, or exceeds the 4-hour maximum (`4h`)                  |
| `mail_invalid_re`   | `--re` names no open ask or reply to the caller                                          |
| `mail_cannot_close` | `mail close` names no open message, or one that the caller may not close                 |
| `mail_invalid_task` | `--task` is empty, longer than 128 characters, or holds whitespace or control characters |
| `herdr_unavailable` | `herdr agent list` failed; for `mail sweep`, on a `partial` result                       |
| `input_unreadable`  | the body or the reason could not be read from standard input                             |
| `feed_unwritable`   | `HOME` is not an absolute path, or the feed directory or file cannot be written safely   |
