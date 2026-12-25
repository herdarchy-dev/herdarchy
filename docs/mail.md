# Mail

Herdarchy carries mail between the agents of one machine: asks that need an answer, the replies that answer them, and notes. The mail is kept in the local store, so set that up first, as the [Store guide](store.md) describes. The mail works with Claude Code, Codex, and Antigravity (`agy`) agents that run in herdr panes.

An agent sends an ask or a note with `herdarchy mail send`. It does not read its mail itself: agent hooks (`--host claude|codex|agy`) show the mail to the agent, and file the last message of a turn that was shown an ask as the answer to that ask. `herdarchy mail sweep` finds the mail that no agent acts on.

## Roles

A role is the herdr agent name of a pane. The caller's role is the name of the agent in the pane that `HERDR_PANE_ID` names, looked up in `herdr agent list`. No flag sets it.

- A role name is 1 to 64 letters, digits, `.`, `_` or `-`, and starts with a letter or a digit.
- `user` and `patrol` are reserved and name no agent.
- `meta` is the top role. It files nothing at the end of its turns, and it is shown all its mail at once.
- A role's parent is the sender of its oldest open ask, or `meta` when it has none. An ask filed on `BLOCKED` or `QUESTION` does not count, since it comes from a role below.

## Messages

| Kind | Means | Wakes the recipient |
| --- | --- | --- |
| ask | needs an answer by its due time (no due time when to `user`) | yes |
| forward | forwards an open ask or forward up the chain; answering it relays down | yes |
| reply | answers an ask or forward | yes |
| note | needs no answer | only the three notes below |

Where each kind comes from:

- **ask**: `mail send --ask`, or the Stop hook when a turn ends with `BLOCKED` or `QUESTION`.
- **reply**: the Stop hook when a turn ends with `DONE`, or `mail send --re` on an open ask.
- **note**: `mail send --note`, `mail send --re` on an open reply, `mail close`, and the hooks, which tell an asker what became of its ask.

Three notes wake their recipient:

- the note of `mail close` that withdraws an ask;
- the note of a turn that ends without a verdict and sets its ask aside;
- the note of the first StopFailure since the agent's last Stop, or since its session started.

An idle agent is woken for the mail that wakes it, as [`wait`](#wait) describes.

A message is in one of these states:

- `sent`: unread.
- `delivered`: shown to the recipient. An ask that was shown and that no running turn holds is *set aside*.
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

With `--re` on an open ask, the body is the reply, and the ask is answered as a `DONE` would answer it. With `--re` on an open reply, the body is a note that wakes nobody, and the reply is closed. Any other ID is refused with `mail_invalid_re`.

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

- `mail forward ID --to ROLE [BODY...|-]` forwards an open ask or forward addressed to the caller up the chain. When `BODY` is omitted, the original body is kept verbatim. Only `meta` may send or forward asks to `user` (which have no due time and show immediately in `mail sweep`'s Inbox feed as `user_ask`).
- `mail reply ID BODY...|-` answers an open ask or forward (or, for `meta`, an open ask or forward to `user`). When `ID` is a `forward`, the same transaction relays the answer back down every open link in the forward chain and wakes each waiting agent (returning any worker ask that was set aside on `BLOCKED`/`QUESTION` back to unread). `mail send --re ID` performs the same relay when `ID` is an ask or forward.
- For `meta`, `start` and `prompt` list open asks to `user`, and `stop` blocks once if the user spoke in the turn while open asks to `user` remain unfiled.

## Close mail

```sh
herdarchy mail close 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 "Not needed any more."
```

`mail close ID REASON` closes an open message without an answer. It sends the reason to the other role in a note on the message.

- Only the sender closes an ask, which withdraws it. The note wakes the recipient.
- The recipient of an ask cannot close it, not even to set it aside. It answers it with `mail send --re ID`. So an ask stays open until it is answered or withdrawn.
- Only the recipient closes a reply or a note. The note wakes nobody. On a reply, `mail send --re` does the same with a body of its own.

Anything else is refused with `mail_cannot_close`. The reason is the remaining arguments, or standard input for a single `-`. With `--json` the result data is the note.

## Mail between machines

`meta` reaches roles on other machines over SSH. A remote machine is an enabled herdr machine (`herdr machine list`), and it runs no daemon.

- `mail send --machine LABEL --to ROLE` sends an ask or a note to a role on that machine. It delivers the message over SSH at once, and queues it when SSH fails.
- Mail to `meta` on a remote machine waits there until `mail sync-remotes` or `mail sweep --remotes` pulls it. The LaunchAgent that `herdarchy service install` sets up runs `mail sweep --remotes`. The remote machine closes its copy once the mail is pulled.
- Mail that goes back to the sender of pulled mail, on that mail, is queued for the sender's machine and role in the same transaction. This covers the reply to a pulled ask, from `mail reply`, `mail send --re` or a `DONE` turn. It also covers the ask a `BLOCKED` or `QUESTION` turn files on it, and the note that closes a pulled reply. A forward of a pulled ask stays on this machine, and the answer to the forward goes back the same way.
- `mail sync-remotes` first delivers what is queued for each machine. A message whose delivery fails stays queued for the next sync. A reply is closed here once it is delivered, because its recipient acts on it on the other machine. The ask it answers was closed there when `meta` pulled it, so the answer arrives as a note on that ask, and the note wakes the asker.

## The hooks

Claude Code runs these steps as command hooks. Each reads the hook input that Claude Code passes as JSON on standard input.

| Event | Command | What it does |
| --- | --- | --- |
| `SessionStart` | `herdarchy mail hook start` | records the session; shows unread replies and notes |
| `UserPromptSubmit` | `herdarchy mail hook prompt` | records that a turn runs; shows unread replies and notes |
| `Stop` | `herdarchy mail hook stop` | files the turn's last message on its ask, or shows mail and one ask |
| `StopFailure` | `herdarchy mail hook stopfailure` | ends the turn; sends the API error to the asker in a note |
| `Interrupt` | `herdarchy mail hook interrupt` | ends the turn; tells the asker in a note that wakes nobody |
| `SessionStart`, `UserPromptSubmit`, `Stop` | `herdarchy mail hook wait` | wakes an idle session for mail; restarts a waiter after a binary or schema change |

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

`start` and `prompt` show unread replies and notes, which Claude Code adds to the context. Only the Stop hook shows a turn its ask: it blocks the stop and puts the ask in the reason of the block, and Claude Code goes on with the turn on that reason. After compaction, `start` shows that ask again.

When the output is longer than 9,000 characters, the hook writes it in full to `mail/ID.md` in the state root, where ID is the first message's. It then shows the first 8,000 characters and the path.

### One ask per turn

The Stop hook shows a turn one ask, and files the end of that turn on it. Meta's turns are the exception, as [What the Stop hook shows](#what-the-stop-hook-shows) describes. `mail send --re` also answers an ask.

- The Stop hook shows the ask, and the store records it with the session and the turn's `prompt_id`.
- Only a later Stop of the same session and `prompt_id` files the turn's last message on that ask. That Stop shows no other ask: it lets the turn end, or blocks once to ask for a verdict.
- After the turn ends, when more mail that wakes the agent is unread, `wait` wakes a new turn, with a new `prompt_id`, whose first Stop shows the next ask.
- A turn that was shown no ask files nothing, such as one the user typed or one that `wait` woke.

Claude Code gives every hook inside a turn that turn's `prompt_id`, also after a Stop block, a tool call or compaction, and gives a new turn a new one. `SessionStart` at startup, resume and `/clear` has none. A Stop, StopFailure or Interrupt input without a `prompt_id` is a fault.

Within a session, `prompt` changes no ask. Claude Code also runs `UserPromptSubmit` inside a running turn, with that turn's `prompt_id`, for a message that the user types and for a task notification or a wake that the turn takes in. A message that the user types while a turn holds an ask is taken into that turn. The turn's last message, filed on the ask, may answer the typed message as well.

When another Stop hook keeps a turn going after it filed its end, as hooks that make the agent check or rewrite its reply do, the last message of each later Stop goes to the asker in a note on the ask that wakes nobody. Those Stops show no mail and do not block.

### Verdicts

The verdict is the word that starts the last or the first non-empty line of the turn's last message, after any Markdown markers such as `**` or `#`. When both lines start with one, the last line's counts.

- **`DONE`**: the message is the reply, and it answers the ask. The reply stays open until its recipient closes it, with `mail send --re` or `mail close`.
- **`BLOCKED` or `QUESTION`**: the message is an ask to the asker, with `re` naming the ask the turn was shown, and that ask is set aside.
- **Other text**: the message goes to the asker in a note. The first time on an ask, the note wakes nobody, the hook blocks the stop once to ask for one of the three words, and the store records that request in `verdict_requests`. After that, the ask is set aside, and the note wakes the asker.

A reply filed on `DONE` and an ask filed on `BLOCKED` or `QUESTION` are both due 15 minutes after the turn ends: the asker is to act on them by then. For implementation roles (tracked with a linked worktree), filing `DONE` via the Stop hook, `mail reply`, or `mail send --re` requires passing `evidence` bound to the exact current HEAD SHA (or an explicit waiver); otherwise the verdict is refused fail-closed. A reply has no due time when the ask it answers was itself filed on `BLOCKED` or `QUESTION`. A turn that ends with no text files "(The turn ended with no text.)".

`BLOCKED` or `QUESTION` files an ask once for each ask. A later `BLOCKED` or `QUESTION` on the same ask, or one on an ask that was itself filed on `BLOCKED` or `QUESTION`, is filed as a note that wakes nobody. The ask stays open with its due time.

When an ask filed on `BLOCKED` or `QUESTION` is answered, by `DONE` or by `mail send --re`, the ask it was filed on becomes unread again, unless a running turn holds it. It is then shown with the agent's other open asks, in the order that [What the Stop hook shows](#what-the-stop-hook-shows) gives.

When the ask that a turn holds is no longer open at the turn's Stop, the last message goes to the asker in a note on the ask that wakes nobody. This happens when the agent answered the ask with `mail send --re` during the turn, or when its asker withdrew it.

### What the Stop hook shows

At one of the first 8 Stops of a turn that holds no ask and has filed nothing, the Stop hook blocks only when there is an ask to show or unread mail that wakes the agent. Its block shows:

- all unread replies and notes, also those that wake nobody;
- one ask: the unread ask shown least recently, or else the set-aside ask that waits on no answer shown least recently. An ask never shown goes first, and ties go to the oldest. So an old ask that goes back to unread mail cannot keep a newer unread one, such as one from a child, from a turn;
- a line that lists the first 5 other open asks, with their IDs and senders, and how many more there are, so that the agent sees the backlog. It includes open asks that wait on an answer to a `BLOCKED` or `QUESTION`, though those are not shown until that answer comes.

Unread notes that wake nobody do not make it block on their own: `start` or `prompt` shows them at the next turn. Meta's Stop is different: when some of meta's unread mail wakes it, the block shows all of it, asks included, and meta files nothing on them.

### Set-aside asks

A set-aside ask stays `delivered`, is not answered, and wakes nobody. It waits on an answer while the ask that its `BLOCKED` or `QUESTION` filed is open, and that answer makes it unread again.

A set-aside ask that waits on no answer comes back in these ways:

- When a Stop files `DONE` and the agent has no unread ask left, the one of them shown least recently goes back to unread. `wait` then wakes a new turn whose first Stop shows it. Each `DONE` brings back at most one.
- The first Stop of any later turn of the same session shows it when no unread ask is left, such as a turn the user types or one that a task notification starts.

A set-aside ask that is shown again and ends without a verdict is set aside again, and the note wakes its asker. The hook asks for a verdict on it only when it has not asked before.

### Sessions, interrupts and errors

The store keeps, for each role, its Claude Code session and whether a turn of it runs. It also keeps the `prompt_id` of the turn of the last Stop, how many Stops that turn has had, the ask that the turn holds or filed its end on, and the mark that a StopFailure or an Interrupt sets.

- `prompt` and `wait` record that a turn runs, and so does a Stop that blocks, which also records the ask its block showed.
- A Stop that does not block, `stopfailure`, `interrupt` and `start` record that no turn runs.

An Interrupt or a StopFailure ends the turn and sends a note. The note after a StopFailure says that the agent stopped on an API error. The note after an Interrupt wakes nobody.

- When the turn holds an ask, the ask is set aside, and the note goes to its asker and names it.
- When the turn had filed its end already, the note goes to the asker of that ask and sets nothing aside.
- Otherwise the note goes to the role's parent.
- Meta's own Interrupt or StopFailure sends no note.

Each StopFailure or Interrupt also marks the agent's unread mail. A StopFailure marks the mail that was unread when its turn started, and an Interrupt the mail that is unread when the turn ends; so does a StopFailure of a turn whose start no hook recorded. In a turn whose start no hook recorded, the first Stop that blocks records its own time as the start. That mail no longer wakes the agent: `wait` wakes it only for mail that becomes unread after the mark, such as mail sent while the failed turn ran. A Stop of the agent clears the mark, and so does a new session. After an Interrupt, the turn that the waiter starts at its limit is the exception: it is shown no mail, and its Stop keeps the mark, so the user's Esc holds past the limit. A turn that the user starts is shown the mail, and its Stop clears the mark. When the agent has marked mail that wakes it, the note says that this mail no longer wakes the agent until one of its turns ends with a Stop or a new session starts, and that mail sent since the mark does. After an API error alone it adds that the waiter's limit wakes it once for that mail; once a turn has ended on an Interrupt, it says instead that the turn that the waiter starts at its limit is shown none of that mail.

Only the first StopFailure since the agent's last Stop, or since its session started, sends a note that wakes its recipient. Later ones send notes that wake nobody. An Interrupt between them does not change this.

Transient stream disconnects may be retried up to `[mail] transient_retry_max` times (default `2`; `0` disables retries), with `[mail] transient_retry_cooldown_seconds` between attempts (default `5`). A retry requires `server_error` and a listed connection-loss phrase in structured StopFailure details or the last assistant message; rate limits, authentication, billing, model and request errors are not retried. The hook records a due retry in SQLite and exits; `mail sweep` sends it only to a unique idle or done session with a recognized empty input prompt. This also covers direct conversations with no open ask. Classification uses structured hook input and SQLite state, never visible screen text; pane reads only guard dispatch against typed or modal input. The bounded retry does not add a hook loop and leaves regular Claude mail on `asyncRewake`, consistent with the design non-goal against unbounded hooks and screen-text-driven decisions.

A set-aside ask is not made unread at once, which would wake the session and undo the user's Esc. It comes back as the previous section describes: after a later `DONE`, or at the first Stop of a later turn. One that waits on an answer comes back only with that answer.

A Stop, StopFailure or Interrupt with another `prompt_id` than the turn that holds an ask means that the turn ended without filing an answer. The ask goes back to unread, and its asker gets a note that wakes nobody. A Stop then shows it again.

When a new session of the agent starts, with a new session ID or after `/clear`, every ask that the old session was shown goes back to unread, and its asker gets a note. The same happens to the ask of a turn that was cut, such as by a kill, when its session is resumed. The new session is shown these asks at its first Stop, or is woken for them.

After compaction within a turn, `start` changes nothing. It adds the ask that the turn holds to the context again, since the summary may have left it out.

### The limit of 8 Stops

Claude Code follows a Stop block after at most 8 continuations in a row that call no tool, and ends the turn at the next block with no hook event. A tool call resets that count. Each continuation follows a Stop that some Stop hook blocked.

So the Stop hook counts every Stop of a turn, also one that only another Stop hook blocked, and it blocks only at the first 8.

- At a later Stop it files the turn's last message on the ask the turn holds and blocks no more. The turn ends, or goes on only for another hook.
- There, the first ending without a verdict sends its note, which wakes nobody, records the request for a verdict, and sends the ask back to unread, so that `wait` wakes a new turn that is shown it.
- `wait` wakes the session for the mail left, in a turn with a new `prompt_id`.

For asks the hook blocks at most twice in a turn: to show one, and to ask once for a verdict. In a turn that has filed nothing it also blocks to show mail that wakes the agent. The limit of 8 Stops holds for all of these blocks.

When `CLAUDE_CODE_STOP_HOOK_BLOCK_CAP` is set to a whole number from 1 to 7, the hook blocks only at that many Stops. Other values leave the limit at 8. Claude Code reads that variable for its own cap.

### `wait`

`herdarchy mail hook wait` runs as an `asyncRewake` hook. When no turn of its session runs and unread mail wakes the role, it prints a short notice on standard error and exits 2, which wakes the session:

```text
Herdarchy: new mail for worker-a. It is shown by the end of this turn or of a later one.
```

The notice shows no mail: the hooks of the woken turn show it, one ask per turn. When the turn that takes the wake in can show no more, because it filed its end or is past its 8th Stop, the next turn shows it, and `wait` wakes that turn too. With several asks unread, each is shown in a woken turn of its own, which gets a notice of its own.

If the running executable has been replaced or the store schema is newer than the build supports, `wait` prints a dedicated waiter-restart notice and exits 76. The notice says that this turn only restarts the waiter and that there is no new mail. The plugin maps that status to 2, which wakes the session and starts a fresh waiter with the installed binary. Schema errors use the store's `schema_too_new` code; other unsupported schema versions keep their existing error behavior.

- It keeps one waiter per session, with a lock file in `waiters/` of the state root. A second one exits 0 at once.
- `herdarchy patrol` reports `no_waiter` when waking mail stays unread and no waiter holds the lock of the role's session. It only tries the lock, as the [Patrol guide](patrol.md#no-waiter) describes.
- It reads the store every 2 seconds, and wakes only a session of its own that has no turn running.
- After a StopFailure or an Interrupt, it wakes the role only for mail that became unread after the mark that these set, as [Sessions, interrupts and errors](#sessions-interrupts-and-errors) describes.
- It exits 0 when its parent process changes, or when the store names another session of the role. A waiter that `SessionStart` started first waits up to 30 seconds for the start hook to record its session.
- After `--for` (default 23h), it exits 0 while a turn runs, since that turn's Stop starts a new waiter. Otherwise it wakes the session once with a notice, so that the Stop of that turn starts one. After an Interrupt, that turn is shown no mail.
- Every 5th read of the store (every 10 seconds), it first asks herdr for the agent name of its pane, with a 3-second bound on the call. So it follows a rename, or a handoff that moves a role name onto the pane. That adds 6 `herdr agent list` calls per minute for each waiting session.
- When the name changes, it waits on the new name from then on. The new role's turn record names its session and keeps the Interrupt and API-error marks of the old record, so an Esc still holds. The new role's unread mail wakes the session at that read, and mail to the old name no longer wakes it. If the new role's record named another session, idle or mid-turn, it takes the record over: herdr keeps agent names unique among live agents, so that session has died or been renamed. The asks shown to that session go back to unread and their askers are told, as at any hook of a new session.
- It does not move while a turn of its own session is recorded as running, since that turn's hooks record the new name.
- When herdr no longer lists the pane under its ID, as after a move to another workspace, it finds the pane again by its session, as the other hooks do. If that fails too, it keeps the last name.
- While the pane is listed with no role name, it keeps waiting, with its lock, and wakes for no mail, not even the old name's. At its limit it then exits 0. Once the pane has a name again, it waits on that name.
- When herdr does not answer while it waits, it keeps the last name it knew and does not wake for that fault.
- While herdr does not answer at its start, it tries again every 2 seconds. It reports that fault with exit 1 only at its limit. The 30 seconds of a waiter that `SessionStart` started count from when herdr answers.
- While herdr does not answer, it tries again every 2 seconds. It reports that fault with exit 1 only at its limit. The 30 seconds of a waiter that `SessionStart` started count from when herdr answers.
- A store fault on its first read, other than a busy store or a newer schema, is reported with exit 1. Later faults are waited out and reported with exit 1 if they still hold at its limit.
- A newer store schema and a replaced executable end the waiter with exit 76 and the dedicated waiter-restart notice; the Claude plugin maps that status to wake exit 2.

### Faults

A fault is reported on standard error as one line, followed by the next action that a command prints for it, if any, and the hook exits 1. Claude Code goes on. Only `wait` exits 2. Faults include:

- a missing store, or an agent name that is not a role name, on a machine set up for mail;
- herdr not answering, which `wait` reports only at its limit;
- hook input with no `session_id`, or a Stop, StopFailure or Interrupt input with no `prompt_id`;
- a store still busy after 3 attempts.

When the Stop hook fails, the store keeps what the hooks before it wrote: a running turn, and the ask that the turn holds, if any. That record stays until a Stop, StopFailure or Interrupt of a later turn of the session, or a session start, which sends the ask back to unread.

`wait` does not wake a session while a turn of it runs, so it does not wake the role meanwhile. While herdr shows the agent idle, `mail sweep` shows the held ask as a `silent` line, and mail sent after the failure as an `unread` line, at the second pass.

## The sweep: `herdarchy mail sweep`

`herdarchy mail sweep` runs one pass. It reads `herdr agent list`, finds the open mail that no agent acts on, and rewrites the Inbox feed file with one line for each message it finds. A line leaves the feed at the first pass in which its cause no longer holds.

On macOS, `herdarchy service install` runs `mail sweep` on a schedule, every two minutes by default. On Linux, run it from a systemd timer or cron, and pass its interval, such as `--every 2m`, so the feed declares its liveness bound (`staleAfterMs`: 2× the interval) to Inbox.

```console
$ herdarchy mail sweep
3 line(s) in /home/me/.local/state/inbox/feeds/herdarchy-mail.json
  gone: lead-b is gone, with lead-a's ask open: Review the parser.
  past_due: worker-a has not answered lead-a's ask, due 12:01: Fix the lexer.
  unread: meta is not listening: 1 message(s) unread since 12:01
```

### Causes

| Cause | Holds when | Line shows |
| --- | --- | --- |
| `gone` | an open ask is to an agent that herdr does not list | at once |
| `past_due` | an open message is past its due time | at once |
| `blocked` | recipient filed a BLOCKED or QUESTION note after the ask was shown | at once, quoting the verdict line |
| `unread` | a waiting agent has unread mail that wakes it | at the 2nd pass in a row |
| `hook_failure` | waiting (idle, done or blocked) Codex session shows the exact plugin hook approval failure | at once; restart the session |
| `silent` | a waiting agent has filed nothing that its asker can act on | as below |

An agent is *waiting* when herdr shows it `idle`, `done` or `blocked`. Each task message has one status line; an exact hook failure can add a restart finding.

- **`past_due`**: an ask that is not answered, or a reply that its recipient has not closed. herdr can show an agent working long after it stopped, so the agent's state holds back no `past_due` line.
- **`unread`**: the mail is not past due. One line for each agent stands for all its unread mail that wakes it, and gives the time since which the oldest of it is unread. An ask that went back to unread counts from then. For meta the line says that meta is not listening.
- **`silent`**: for an agent other than meta, as the next section describes.

A status that herdr does not document counts as `unknown`, and so does a name that herdr lists twice, since the list then cannot tell which agent it is. Such an agent gets no `unread` or `silent` line. Its other lines show as usual.

### When an agent is silent

An agent that waits on a message of its own gets no `silent` line. It waits on the newest open message with a due time that it sent, such as a `DONE` reply or a `BLOCKED` ask.

- The wait ends when the agent holds an ask that it was shown after that message was sent, whenever the ask itself was sent. An example is the next ask of a batch, or a set-aside ask that comes back. A reply left open does not hide the asks the agent is shown next.
- The ask must be shown and still held: not answered, closed or put back as unread. An ask that the agent has not read does not end the wait.

An agent whose last turn ended with background work of its session still running, such as a test run it started in the background, also gets no `silent` line. The Claude Code Stop input lists that work in `background_tasks`, and Claude Code wakes the session when it ends. Only the types that the Claude Code hooks reference lists count: `shell`, `subagent`, `monitor`, `workflow`, `teammate`, `cloud session` and `MCP task`. The rules below apply again once a turn ends with none of them listed, or once the session starts again other than by compaction, since the work ends with the process that ran it.

- A job that never ends, such as a dev server, `tail -f` or a Monitor that is armed again each time, keeps an agent that holds an ask off the `silent` line until the ask is due. The `past_due` line then reports it.

An agent that does not wait is silent in one of two ways:

- **It holds an ask that it was shown**: at the second pass in a row with no reply, open ask or qualifying BLOCKED/QUESTION note on the ask it was shown last. Other notes do not count, nor does an ask on it that its sender withdrew with `mail close`.
- **It holds no ask and has no unread ask**: 15 minutes after its last turn changed, on the last ask it was sent. The line shows at once. An agent that was never sent an ask, or whose hooks have never run, gets no line.

### When herdr does not answer

When `herdr agent list` fails, the pass still writes the `past_due` lines, which need no herdr. A `past_due` line shows at the first pass after the due time, also while herdr does not answer.

The pass recomputes `blocked` from stored notes; it keeps the `gone`, `unread`, `hook_failure` and `silent` lines the feed shows, and their counts, even when their mail is answered meanwhile.

- The causes keep their order: a kept `gone` line keeps its message, and a `past_due` line takes the message of a kept `unread` or `silent` line.
- A feed that cannot be read keeps no line.

The feed then starts with a row that says that the sweep cannot read herdr, titled "The mail sweep cannot read herdr: it finds no new gone, unread or silent mail". The result is `partial`, with the error code `herdr_unavailable`, and the command exits 75.

### The feed

The feed file is `$HOME/.local/state/inbox/feeds/herdarchy-mail.json`. Inbox reads that directory, not one under `XDG_STATE_HOME`. A pass creates the directory with mode `0700` when it is missing, and refuses one that has a symbolic link on its path, is not owned by you, or is open to other users. It replaces the file, with mode `0600`, by a rename.

Inbox reads the file as a whole snapshot, and matches its rows by key. Each line's key is `mail/<message-id>/<cause>`.

Rows about the sweep itself come first, keyed `mail/sweep/herdr_unavailable` and `mail/sweep/failed`. They are not about a message, and they are not in the `lines` of the JSON result. The lines about messages follow them:

- The title names the agents and the cause, and quotes the start of the message. The `unread` title, and the `silent` title of an agent that holds no ask, quote none.
- The title or the detail gives the times, in the machine's local time. A `gone` or `silent` detail also quotes the start of the agent's last note. A `past_due` or `unread` detail quotes no note, and more of the message instead.
- A line shows no message ID: IDs are taken out of the text it quotes, and only the key, which Inbox does not show, names the message.

The feed declares `displayName: "Herdarchy mail"`, `target: "asks"`, `noExpiry: true`, and (when `--every` is set) `staleAfterMs`. Herdarchy writes all open findings in order with any sweep status row first, and leaves row caps, text clipping, liveness checks, and rejected-file alerts to Inbox.

For remote hosts swept over SSH, `--source NAME` and `--display-name NAME` override the feed's `source` and `displayName` fields, and `--print-feed` (mutually exclusive with `--json`) writes the generated feed JSON document to standard output so a collector can atomically mirror it into another machine's Inbox feed directory.

### Counts

The store counts, in the table `mail_watch`, the passes in a row in which each cause holds for a message.

A pass that fails on the config or the store changes no count. It rewrites the feed with a row that says that the sweep fails and why, titled "The mail sweep fails with CODE: it finds no new mail", or "The mail sweep fails with CODE: the store did not count the rows below" when its commit failed after it wrote its lines. The rows about messages that the feed already shows follow it. An earlier row about the sweep is dropped.

- When another pass wrote the feed after this pass began, this pass leaves the feed as it is.
- When the store fails to commit after the pass wrote its lines to the feed, the row that says the sweep fails goes above those lines, which are one pass ahead of the counts.
- A row about the sweep stays until the feed is written again. A pass that reads herdr writes its lines with no such row.
- When the feed cannot be written, the exit status and standard error are all there is. When `--every` was declared, Inbox reports the sweep stopped once the liveness bound passes.

With `--json` the result data is the feed path, `feed`, and its lines, `lines`. Each line has `message_id`, `cause`, `passes`, `title` and `detail`.

## Exit status and error codes

| Code | `mail send`, `mail close` | `mail sweep` |
| --- | --- | --- |
| 0 | sent, or closed | the pass ran |
| 1 | an error | an error, or `feed_unwritable` |
| 2 | the mail is refused (a `mail_*` code) | — |
| 75 | `store_busy` or `herdr_unavailable` | `store_busy`, or `herdr_unavailable` after a `partial` pass |

The store and config errors are those of the store commands, listed in the [Store guide](store.md#exit-status-and-error-codes). A command line that cannot be parsed, or a flag value that is not allowed, is `invalid_invocation`, with exit 1. That includes a `--due` that is neither `+DURATION` nor an RFC 3339 time.

| Error code | Cause |
| --- | --- |
| `mail_no_caller` | no `HERDR_PANE_ID`, no agent in that pane, or an agent with no name |
| `mail_invalid_role` | a role name that is malformed or reserved |
| `mail_to_self` | the recipient is the sender |
| `mail_empty_body` | the body or the reason is empty |
| `mail_invalid_due` | the due time is not in the future, or exceeds the 4-hour maximum (`4h`) |
| `mail_invalid_re` | `--re` names no open ask or reply to the caller |
| `mail_cannot_close` | `mail close` names no open message, or one that the caller may not close |
| `mail_invalid_task` | `--task` is empty, longer than 128 characters, or holds whitespace or control characters |
| `herdr_unavailable` | `herdr agent list` failed; for `mail sweep`, on a `partial` result |
| `input_unreadable` | the body or the reason could not be read from standard input |
| `feed_unwritable` | `HOME` is not an absolute path, or the feed directory or file cannot be written safely |
