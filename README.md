# herdarchy

*Herd your herds.*

Hierarchical multi-agent orchestration powered by [herdr](https://github.com/herdrdev/herdr).

Herdarchy coordinates teams of coding agents that run in herdr panes: a Meta orchestrator, the Task Leads it oversees, and the Workers each Lead delegates to. Its rule is **LLM decides. Herdarchy enforces. herdr executes.** Agents make the judgment calls; Herdarchy runs the deterministic checks around them; herdr owns the terminals and agent processes. See [docs/design.md](docs/design.md).

## Status

Pre-alpha. `herdarchy patrol` watches local Leads. `herdarchy store init` creates the local store, and `herdarchy status`, `herdarchy lead list` and `herdarchy worker list` show what it records. `herdarchy mail send` and the `herdarchy mail hook` steps carry asks and their answers between Claude Code agents on one machine. `herdarchy mail close` withdraws an ask, and `herdarchy mail sweep` writes the Inbox feed file of the mail that no agent acts on. Nothing runs `mail sweep` yet, and Inbox does not show its rows yet, so no person sees that mail yet. No command records roles, tasks or observations yet. The command line, config keys and file formats may change without notice.

## Build

You need Go (the version in `go.mod`), and `herdr` on `PATH` at run time. Herdarchy runs on macOS and Linux.

```sh
make build   # writes bin/herdarchy
make check   # gofmt, go vet, go test -race
```

## Development

CI runs `make check` on Ubuntu. macOS is checked on a Mac with `make signoff`, which needs the [gh-signoff](https://github.com/basecamp/gh-signoff) extension (`gh extension install basecamp/gh-signoff`). It refuses a dirty worktree or a HEAD that is not the pushed head of its upstream branch on `origin`, runs `make check`, stops if HEAD or any file changed meanwhile, and records the result as the `signoff/local` commit status of that commit. A pull request is ready to merge when CI passes and `signoff/local` is success, both on its exact head commit.

## `herdarchy patrol`

See [docs/patrol.md](docs/patrol.md).

## The local store

Each machine keeps one SQLite store, `state.sqlite3`, in the state root of its local target. Only `herdarchy store init` creates it. `status`, `lead list` and `worker list` read one consistent snapshot of it and nothing else: they make no herdr call, no network access and no change to the store. When they are missing, a reader creates the two files SQLite uses to share a WAL database, an empty `state.sqlite3-wal` and a 32 KiB `state.sqlite3-shm`, both with mode `0600`, and leaves them; it changes nothing else. The `mail` commands write mail into it.

### Deployment config

The local target is set in `private.toml`, and only there:

```toml
[deployment]
local_target = "lab"                  # the entry of [targets] this host runs

[targets.lab]
machine_id = "local"                  # the enrolled machine name, or "local" on a standalone host
# state_root = "/var/lib/herdarchy/lab"   # optional absolute path
expected_peer_routes = ["route-1"]    # routes this target expects evidence from; default []

[peer_routes.route-1]
machine_id = "host-b"
store_id = "00000000-0000-4000-8000-000000000002"   # the peer store's ID
coverage = ["reports"]                # any of "inventory", "reports", "observations"
```

The store commands refuse a `private.toml` that is not a regular file owned by you with mode `0600`, sits in a directory that others can write, or has a symbolic link on its path. The state root is `state_root` when set, otherwise `$XDG_STATE_HOME/herdarchy` (default `~/.local/state/herdarchy`). It must be a directory owned by you with mode `0700`, and the store files must have mode `0600`, with no symbolic link on the path.

### `herdarchy store init --target TARGET`

TARGET must be the target that `deployment.local_target` names. The command creates the state root with mode `0700` if needed, builds the store with a new store ID, the target's machine ID and its expected peer routes, and makes it visible only once it is complete. Running it again for the same config prints the same store ID. It refuses to create a store while `state.sqlite3-wal`, `state.sqlite3-shm` or `state.sqlite3-journal` of a removed store remains in the state root, because SQLite would apply that journal to the new database. A store enrolled for another machine, target or set of routes is refused, and the next action is to stop and report it to the user, not to change `private.toml` or the state root.

```sh
herdarchy store init --target lab
herdarchy store init --target lab --json
```

### Reading the store

```sh
herdarchy status            # the store ID, machine ID and coverage
herdarchy status --tree     # the same, plus the role tree
herdarchy lead list         # Leads and sub-Leads
herdarchy worker list       # Workers; --task TASK keeps one task's Workers
```

Every command takes `--json` and then writes one JSON document, as below. A command line that cannot be parsed, or a flag value that is not allowed, gives the error code `invalid_invocation`. Flags are read from left to right, so when `--json` itself cannot be parsed (as in `--json=maybe`) or a flag before it cannot (as in `status --bogus --json` or `status --tree=maybe --json`), `--json` is never read and the error goes to stderr only.

```json
{"schema_version":1,"command":"lead list","outcome":"empty","data":{"store_id":"…","machine_id":"local","coverage":{"local":{"status":"available","kinds":["inventory","reports","observations"]},"sources":{}},"leads":[]},"operation_id":null,"error":null}
```

`outcome` is `ok`, `empty` (no rows in the view), `partial` or `error`. Each expected peer route appears under `coverage.sources` with the status recorded for it, `missing` when none is. A route without usable evidence makes the result `partial`. Bindings and observations are shown as stored: `binding_state` is `verified` only with a recorded proof, and `observation_state` is `absent` until an observation is recorded.

`status` shows only what a command records today: the store ID, the machine ID and the coverage, which `store init` records. No command records Leads, Workers or tasks yet, so `status` has no counts; they come back, with open blockers, unread entries and health, with the commands that record them.

### Exit status and error codes

| Code | Meaning |
| --- | --- |
| 0 | `ok` or `empty` |
| 1 | an error below other than `store_busy`, an invalid invocation, a failed write of the output, or a `partial` result with a route recorded as `incompatible` |
| 75 | `store_busy`, or a `partial` result whose routes are `missing` or `unusable`; run again later |

| Error code | Cause |
| --- | --- |
| `invalid_invocation` | the command line cannot be parsed or a flag value is not allowed: an unknown command, flag or argument, a flag value of the wrong type, an empty or missing `--target` for `store init`, or a `--task` that is not a task UUID in canonical form |
| `config_missing` | no `private.toml` or no `[deployment]` table |
| `config_invalid` | malformed TOML, an unknown key or an invalid value |
| `config_unprotected` | `private.toml` fails the ownership, mode or symbolic link checks, or cannot be read |
| `config_target_mismatch` | `store init --target` names a target other than `deployment.local_target` |
| `store_missing` | no store in the state root. The next action is to stop and report it to the user, and to run `store init` only when the user confirms that the machine has no store yet: with another `HOME`, `XDG_STATE_HOME` or `state_root`, a new store would hide the one in use |
| `store_unenrolled` | the store has no local enrollment |
| `store_enrollment_mismatch` | the store is enrolled for another machine, target or set of routes |
| `schema_unsupported` | the store has a schema version this build does not support; an older store is not migrated. The next action is to stop and report it to the user, without moving the store files or running `store init` |
| `store_corrupt` | the store cannot be read as a valid store; or `state.sqlite3` is empty, is not a SQLite database, or has header bytes 18 and 19 other than 1 and 1 or 2 and 2, the only values SQLite writes. Readers check this first, even with a journal beside the store, because opening such a file read-write lets SQLite delete the `-wal` and the `-journal` beside it |
| `store_busy` | the store stayed locked past the command's lock deadline |
| `store_unsafe_path` | the state root or a store file is not owned by you, gives any access to group or others, is not a directory or regular file, or has a symbolic link on its path; or `store init` found SQLite files of a removed store; or a reader found the store out of WAL mode: its header says rollback journal mode, or a hot `state.sqlite3-journal` is beside it, the journal of an interrupted write that a read-only open cannot roll back. As in SQLite, a journal is hot when its first byte is not zero; an empty or zeroed journal is ignored. Do not move or delete the journal, since the store needs it to undo that write. The next action is one `sqlite3` call, `PRAGMA quick_check` then `PRAGMA journal_mode=WAL`, which rolls the write back and puts the store back in WAL mode |
| `store_access_denied` | the state root or a store file is owned by you and gives no access to group or others, but its mode is not exactly `0700` (state root) or `0600` (store file); or the operating system refused access to the store |
| `coverage_incomplete` | on a `partial` result: an expected peer route has no usable evidence |

## Mail

Mail goes between roles in the local store. A role is the herdr agent name of a pane: the sender is the agent in the pane that `HERDR_PANE_ID` names, looked up in `herdr agent list`. Role names are 1 to 64 letters, digits, `.`, `_` or `-`; `user` and `patrol` are reserved.

| Kind | Sent by | Wakes the recipient |
| --- | --- | --- |
| ask | `mail send --ask`; the Stop hook, on BLOCKED or QUESTION, to the asker of the ask the turn was shown. It needs an answer by its due time | yes |
| reply | the Stop hook, on DONE; `mail send --re` on an open ask. It answers the ask | yes |
| note | `mail send --note`; `mail send --re` on an open reply, which it closes; `mail close`; the Stop hook, on other text or on an ask that was answered or closed during the turn; the StopFailure and Interrupt hooks; the hooks that show an ask again | when sent after a StopFailure, or by `mail close` on an ask or a forward |

### `herdarchy mail send`

```sh
herdarchy mail send --to worker-a --ask --due +30m "Build the parser."
herdarchy mail send --to worker-a --ask --due 2030-01-31T09:00:00Z - < brief.md
herdarchy mail send --to lead-a --note "The API moved to v2."
herdarchy mail send --re 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 "Use the main branch."
```

`--re ID` sends on a message to the caller, to that message's sender. On an open ask, the body is the reply and the ask is answered, with the same due time as a reply filed on `DONE`. On an open reply, the body is a note that wakes nobody, and the reply is closed. Any other ID is refused with `mail_invalid_re`. `--re` takes no `--to`, `--ask`, `--note` or `--due`, and no command moves a due time. `--due` is `+DURATION` or an RFC 3339 time in the future. The body is the remaining arguments, or standard input for a single `-`. With `--json` the result data is the stored message: `id`, `from`, `to`, `kind`, `re`, `wakes`, `due`, `state` and `sent_at`.

### `herdarchy mail close`

```sh
herdarchy mail close 0c8042d8-9497-45f7-b7b9-b112a9edf6c2 "Not needed any more."
```

`mail close ID REASON` closes an open message without an answer and sends the reason to the other agent in a note on it. Only the sender closes an ask or a forward, which withdraws it, and the note wakes the recipient. The recipient of an ask cannot close it, also not to set it aside: it answers it with `mail send --re ID`. So an ask stays open, and keeps its `past_due` line in the feed once it is past due, until it is answered or withdrawn. Only the recipient closes a reply or a note, and the note wakes nobody; on a reply this is what `mail send --re` does. Anything else is refused with `mail_cannot_close`. The reason is the remaining arguments, or standard input for a single `-`. With `--json` the result data is the note.

### Hooks

Agents do not read mail or send reports themselves. Claude Code runs these steps as command hooks:

| Event | Command | Effect |
| --- | --- | --- |
| `SessionStart` | `herdarchy mail hook start` | records the session with no turn running; adds unread replies and notes to the context. After compaction within a turn it changes nothing and adds the ask that turn holds to the context again |
| `UserPromptSubmit` | `herdarchy mail hook prompt` | records that a turn runs; adds unread replies and notes to the context. It changes no ask |
| `Stop` | `herdarchy mail hook stop` | returns an ask that another turn holds to unread; files the last message on the ask the turn was shown, and then blocks only to ask once for a verdict; after `DONE`, when no unread ask is left, sends the oldest set-aside ask that waits on no answer back to unread; sends the last message of a later Stop of that turn to the asker in a note; in a turn that filed nothing, blocks at the first 8 Stops of the turn with unread replies and notes and one ask |
| `StopFailure` | `herdarchy mail hook stopfailure` | records that no turn runs and sets the turn's ask aside; sends the API error to its asker, or to the asker of the ask the turn filed on, in a note that wakes it |
| `Interrupt` | `herdarchy mail hook interrupt` | records that no turn runs and sets the turn's ask aside; tells its asker, or the asker of the ask the turn filed on, in a note that wakes nobody |
| `SessionStart`, `UserPromptSubmit`, `Stop` | `herdarchy mail hook wait`, with `"asyncRewake": true` | when no turn runs and unread mail wakes the agent, exits 2 with a short notice on standard error, which wakes the session |

Run each command directly, not through a shell such as `cd dir && herdarchy …`: `wait` exits when its parent process, the session, changes. Install each hook once: the same hook under two command strings, such as two paths to the binary, runs twice for one event, and two `stop` runs both count the Stop and file the turn's last message twice.

An ask is answered only by the end of the turn it was shown to, and a turn is shown one ask. Only the Stop hook shows asks, and the block names the ask that the turn's last message is filed on. The store records that ask with the session and the turn's `prompt_id`. Claude Code 2.1.347, the tested version, gives every hook that runs inside a turn that turn's `prompt_id`, also after a Stop block, a tool call or compaction, and gives a new turn a new one; `SessionStart` at startup, resume and `/clear` has none. Only a later Stop of the same session and `prompt_id` files the turn's last message on that ask. That Stop shows no other ask: it blocks only to ask once for a verdict, and otherwise lets the turn end, and `wait` wakes a new turn, with a new `prompt_id`, whose first Stop shows the next ask. When another Stop hook keeps the turn going, as hooks that make the agent check or rewrite its reply do, the last message of each later Stop of that turn goes to the asker in a note on the ask that wakes nobody; it is never filed on another ask. A Stop with another `prompt_id` forgets the ask that the earlier turn filed on, and compaction never shows it again. `stop_hook_active` does not tell a continuation from a new turn, since it is also set at the first Stop of a turn that `wait` woke, and the hooks do not read it. A turn that was shown no ask, such as one the user typed or one that `wait` woke, files nothing. Stop, StopFailure and Interrupt input without a `prompt_id` is a fault. `start` and `prompt` show replies and notes only, and `wait` shows no mail at all: it wakes an idle session with a notice, and the hooks of that turn show the mail. When the wake is taken into a turn that already filed its end, because another Stop hook keeps it going, the mail is shown in the next turn, which `wait` wakes again. No ask reaches a turn while it runs, so the outcome does not depend on which hook process writes first.

The store keeps each role's Claude Code session, whether a turn of it runs, the ask that turn was shown or the ask it filed its end on, and the `prompt_id` and the number of Stops of the turn of the last Stop. `prompt` and `wait` record that a turn runs. `UserPromptSubmit` does not mark where a turn starts: Claude Code also runs it inside a running turn, with that turn's `prompt_id`, for a message that the user types while the turn runs and for a task notification or a wake that the turn takes in. A message typed during a continuation can even run later as a turn of its own, with no `UserPromptSubmit`. So `prompt` changes no ask. A message that the user types while a turn holds an ask is taken into that turn, and the turn's last message, filed on the ask, may answer the typed message as well. A Stop that blocks records the turn as still running, with the ask the block showed. A Stop that does not block, `stopfailure`, `interrupt` and `start` record that no turn runs. `wait` wakes only a session of its own that has no turn running.

A Stop, StopFailure or Interrupt with another `prompt_id` than the turn that holds an ask means that turn ended without filing an answer: the ask goes back to unread, and its asker gets a note that wakes nobody. A Stop then shows it again. When the ask a turn holds is no longer open at that turn's Stop, because the agent answered it with `mail send --re` or its asker closed it, the last message goes to the asker in a note on the ask that wakes nobody.

Claude Code follows a Stop block after at most 8 continuations in a row that call no tool, and ends the turn at the next block with no hook event; a tool call resets that count. Each continuation follows a Stop that some Stop hook blocked, so the Stop hook counts every Stop of a turn, also one that only another Stop hook blocked, and blocks only at the first 8. At a later Stop it files the last message on the ask the turn holds and blocks no more: the turn ends, or goes on only for another hook, and `wait` wakes the session for the mail left, in a turn with a new `prompt_id`. Claude Code therefore follows every block of this hook. For asks the hook blocks at most twice in a turn: to show one, and to ask once for a verdict. In a turn that has filed nothing it also blocks to show replies and notes that wake the agent, and meta's Stop blocks whenever mail that wakes meta is unread. The limit of 8 Stops holds for all of these blocks. When `CLAUDE_CODE_STOP_HOOK_BLOCK_CAP` is set below 8, the hook blocks only at that many Stops; Claude Code reads that variable for its cap, and lower values are not tested.

When the Stop hook fails, such as on a store that stays busy, the store keeps what the hook before it wrote: a running turn that holds an ask. The role stays recorded as running, holding the ask, until the Stop of a later turn, which returns the ask to unread and shows it again, or a session start. `wait` does not wake a session while a turn of it runs, so nothing wakes the role meanwhile. The hook's error shows in the pane; the only other signs are the ask's due time passing and the role's unread mail, which a later patrol sweep is to report.

When the last message's first or last line starts with `DONE`, it is the reply and answers the ask. With `BLOCKED` or `QUESTION`, it is an ask to the asker, with `re` naming the ask the turn was shown, and the ask is set aside. Both are due 15 minutes after the turn ends: the asker is to act on them by then. A reply has no due time when the ask it answers was itself filed on `BLOCKED` or `QUESTION`, since its asker is the agent that waits for it. A reply stays open until its recipient closes it, with `mail send --re` or `mail close`. `BLOCKED` or `QUESTION` files an ask once for each ask. A later `BLOCKED` or `QUESTION` on the same ask, or one on an ask that was itself filed on `BLOCKED` or `QUESTION`, is filed as a note that wakes nobody, so two agents cannot trade asks and replies without end. The ask stays open with its due time. When an ask filed on `BLOCKED` or `QUESTION` is answered, by `DONE` or by `mail send --re`, the ask it was filed on becomes unread again, unless a running turn holds it, so the agent that asked is shown it next, after the answer, and not an older ask that was set aside. Other text goes to the asker as a note that wakes nobody: the first time on an ask, the hook blocks the stop to ask for one of these words, and the store records that request; after that, the ask is set aside. At a Stop where the hook blocks no more, past the first 8 of the turn, that first time records the request and sends the ask back to unread instead, so that `wait` wakes a new turn that is shown it.

A set-aside ask stays delivered, is not answered, and wakes nobody. When a Stop files `DONE` and the agent has no unread ask left, it sends the oldest set-aside ask that waits on no answer back to unread, so that `wait` wakes a new turn whose first Stop shows it. The first Stop of any later turn of the same session, such as one the user types or one a task notification starts, also shows that ask when no unread ask is left. A set-aside ask waits on an answer while the ask its `BLOCKED` or `QUESTION` filed is open: shown again, it could only be refused again, and the answer brings it back by itself. Each `DONE` brings back at most one set-aside ask. Shown again, a set-aside ask that ends without a verdict is set aside again, after a block that asks for a verdict only when none was asked for before. So set-aside asks come back no more often than the agent answers asks, and never take turns without end. An Interrupt or a StopFailure also sets the turn's ask aside, and its asker gets a note that names the ask. The note after a StopFailure says that the agent stopped on an error, and it wakes the asker. After a turn filed its end, the note goes to the asker of that ask and sets nothing aside. A set-aside ask is not made unread at once, which would wake the session and undo the user's Esc: it comes back after a later `DONE`, after the older set-aside asks that wait on no answer, or at the first Stop of a later turn.

When a new session of the agent starts (a new session ID, or `/clear`), every ask the old session was shown goes back to unread, and its asker gets a note. The same happens to the ask of a turn that was cut, such as by a kill, when its session is resumed. The new session is shown these asks at its first Stop, or is woken for them. A role's parent is the sender of its oldest open ask, other than one filed on `BLOCKED` or `QUESTION`, or `meta`. Meta files nothing at the end of its turns and is shown all its mail at once.

Claude Code runs `UserPromptSubmit` on a typed turn and on one that `wait` woke, so a waiter starts with the turn and outlives a turn that ends without a Stop, on an Interrupt or a StopFailure. Do not run `wait` at `Interrupt`: Claude Code waits for that hook to finish and does not wake the session when it exits 2.

`wait` keeps one waiter per session, with a lock file in `waiters/` of the state root; a second one exits 0 at once. It reads the store every 2 seconds and exits 0 when the store names another session of the agent. A waiter that SessionStart started first waits up to 30 seconds for the start hook to record its session. After `--for` (default 23h) it exits 0 while a turn runs, since that turn's Stop starts a new waiter, and otherwise wakes the session once with a notice, so that the Stop of that turn starts one. Give the hook a longer `timeout`, such as `86400`. A store fault on its first read is reported with exit 1; later faults are waited out.

Each message in a hook's output starts with a line `--- KIND ID from SENDER`, and its body lines are indented by two spaces, so a body cannot pass for a header. Mail longer than 9,000 characters is written in full to `mail/ID.md` in the state root, and the hook shows its first 8,000 characters and the path. Each delivery, answer, note and return to unread is recorded in `message_events` with the step that made it, and so is each time a set-aside ask is shown again.

With no `HERDR_PANE_ID`, deployment config, store or agent name, a hook does nothing and exits 0. A fault, such as herdr not answering, a hook input with no `session_id`, a Stop, StopFailure or Interrupt input with no `prompt_id`, or the store still busy after 3 attempts, is one line on standard error and exit 1, and Claude Code goes on. Only `wait` exits 2.

### `herdarchy mail sweep`

`herdarchy mail sweep` runs one pass. It reads `herdr agent list`, finds the open mail that no agent acts on, and rewrites the Inbox feed file `$HOME/.local/state/inbox/feeds/herdarchy-mail.json` as a whole, with mode `0600` in a directory of mode `0700`. Inbox reads that directory, not one under `XDG_STATE_HOME`. Each line of the feed is keyed by the message and the cause. A line leaves the feed at the first pass in which its cause no longer holds.

No person sees these lines yet. Nothing in this repository runs `mail sweep`: it is meant to run every 120 seconds, such as from a launchd agent. And Inbox reads a feed's rows as findings that it keeps out of its Asks tab and its count of what waits on the user, so it shows none of them there.

| Cause | The line shows |
| --- | --- |
| `gone` | at once, when an open ask or forward is to an agent that herdr does not list |
| `past_due` | at once, when an open message is past its due time: an ask or a forward that is not answered, or a reply that its recipient has not closed. herdr can show an agent working long after it stopped, so its state holds back no `past_due` line |
| `unread` | at the second pass in a row in which an agent that herdr shows idle, done or blocked has unread mail that wakes it and is not past due. One line for each agent stands for all of it; for meta it says that meta is not listening |
| `silent` | for an agent other than meta that herdr shows idle, done or blocked, and that waits on no open message of its own with a due time, such as a `DONE` reply. It stops waiting on that message once it is shown an ask after the message was sent, whenever that ask was sent, such as the next ask of a batch or a set-aside ask that comes back: a reply left open does not hide the asks it is shown next. An ask it has not read does not end the wait. When it holds an ask it was shown, at the second pass in a row with no reply or open ask on that ask since it was last shown: a note, such as a status report or the note after a StopFailure, does not count, nor does an ask that its sender withdrew with `mail close`. When it holds no ask, 15 minutes after its last turn changed, on the last ask it was sent; an agent that was never sent an ask gets no line |

A status that herdr does not document counts as `unknown`, and so does a name that herdr lists twice, since the list then cannot tell which agent it is. That agent gets no `unread` or `silent` line, and every other line shows as usual.

When `herdr agent list` fails, the pass still writes the `past_due` lines, which need no herdr: a `past_due` line shows at the first pass after the due also while herdr does not answer. It keeps the `gone`, `unread` and `silent` lines, and their counts in `mail_watch`, as the last pass that read herdr left them, also when their mail is answered meanwhile. The causes keep their order: a kept `gone` line keeps its message, and a `past_due` line takes the message of a kept `unread` or `silent` line. The result is `partial`, with `herdr_unavailable`.

Each message has at most one line: the first cause in the table that holds. The title names the agents and the cause, and quotes the start of the message, except for the `unread` title and the `silent` title of an agent that holds no ask, which quote none. The detail adds the times, in the machine's local time. A `gone` or `silent` detail also quotes the start of the agent's last note; a `past_due` or `unread` detail quotes no note, and more of the message instead. A line shows no message ID: IDs are taken out of the text it quotes, and only the row's key, which Inbox does not show, names the message. Every line is in the state `blocked`, and every line carries the time of the pass, so that Inbox does not drop a line that holds for more than 6 hours. Over 40 lines, the 40th line counts the lines that are not shown.

The store counts in `mail_watch` the passes in a row in which each cause holds. A pass writes the counts and the feed together: when the store is busy or the feed cannot be written, it changes neither. The feed's `writtenAt` is therefore the time of the last pass that wrote it, and the store records no other time of a pass. With `--json` the result data is the feed path and its lines: `message_id`, `cause`, `passes`, `title` and `detail`.

### Exit status of the `mail` commands

`mail send` exits 0 when sent and `mail close` exits 0 when closed; both exit 1 on the errors of the store commands, 2 when the mail is refused, and 75 for `store_busy` or `herdr_unavailable`. `mail sweep` exits 0 when the pass ran, 1 on the errors of the store commands and on `feed_unwritable`, and 75 for `store_busy`, or for `herdr_unavailable` after a `partial` pass.

| Error code | Cause |
| --- | --- |
| `mail_no_caller` | no `HERDR_PANE_ID`, no agent in that pane, or an agent with no name |
| `mail_invalid_role` | a role name that is malformed or reserved |
| `mail_to_self` | the recipient is the sender |
| `mail_empty_body` | the body is empty |
| `mail_invalid_due` | the due time is not in the future |
| `mail_invalid_re` | `--re` names no open ask or reply to the caller |
| `mail_cannot_close` | `mail close` names no open message, or one that the caller may not close |
| `herdr_unavailable` | `herdr agent list` failed; for `mail sweep`, on a `partial` result |
| `feed_unwritable` | `HOME` is not an absolute path, or the feed directory or file cannot be written safely |

## License

[Apache License 2.0](LICENSE)
