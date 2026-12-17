# Herdarchy design

Sections marked *decided* describe agreed direction; sections marked *open* list options that have not been chosen yet.

## Purpose

Running several coding agents at once needs more than a terminal multiplexer. Someone has to hand out tasks and confirm they were received, notice an agent that stopped, collect finished work, check it independently, keep approvals tied to the exact commit they approved, and clean up afterwards. When these rules live in long prompts, ad hoc scripts and hooks, they drift apart and fail in ways that are hard to see.

Herdarchy moves the deterministic parts of that work into one CLI. Its rule is:

> **LLM decides. Herdarchy enforces. herdr executes.**

## Roles (decided)

| Role | Responsibility |
| --- | --- |
| User | Sets requirements; gives final approval for scope changes, merges, config changes, deletions and paid jobs |
| Meta | Oversees all projects and machines; handles symptoms patrol reports; relays messages verbatim; owns the task tree |
| Lead (Task Lead) | Plans one project, splits it into tasks, delegates to Workers, collects and checks results, arranges independent review |
| Worker | Researches, implements, tests or drafts in its own environment; writes to GitHub only after approval |
| Reviewer | A one-shot, read-only check with no history of the work; returns `ACCEPT` or `REJECT` |

The usual hierarchy is User → Meta → Lead → Worker. The User may talk to a Lead directly; a thread started that way stays between the two, and Meta does not copy or take it over.

Non-implementation Workers open as tabs in their parent's workspace. Implementation Workers that open pull requests get their own Git worktree workspace under the repository.

## Layers (decided)

| Layer | Owns | Does not own |
| --- | --- | --- |
| herdr | Terminals, workspaces, tabs, panes; starting agents; agent state; sending prompts; Git worktrees | Hierarchy, receipt checks, review gates, handoff, any judgment |
| Herdarchy | Parent-child hierarchy, delegation with receipt checks, messaging contracts, handoff, lifecycle, review and SHA checks, cross-machine patrol, recovery, safe cleanup | Re-implementing terminals or worktrees; judging task content |
| Skills | Short instructions: a few working principles and how to call `herdarchy` | Scripts, hooks, accumulated exceptions |
| LLM | Splitting tasks, writing briefs, design decisions, judging results and reviews, explaining to the User | Waiting for empty input, retrying receipts, comparing SHAs, checking deletion safety |

## Non-goals (decided)

Past operation showed these mechanisms caused more harm than they prevented, so Herdarchy does not provide them:

- Hooks that keep an agent's turn going without a bound. The mail Stop hook blocks a turn only at its first 8 Stops, which Claude Code always follows. For one ask it blocks another role's turn at most twice: to show it, and to ask once for a verdict. Meta's turn is blocked at each Stop at which it has unread mail that wakes it, which is shown all at once, so up to the 8 Stops.
- Hooks that call an LLM synchronously. Gates are fast deterministic checks.
- Alerts for an idle Lead whose screen has not changed. Patrol reports actionable symptoms only: a passed or invalid `due`, a Lead that is idle, done or blocked with nothing to wait for, a Lead that no live agent has the name of, and any agent on the machine whose status is `blocked`. Later versions add unreachable machines.
- Driving restarts or safety decisions from screen text or tab titles. State comes from structured APIs and explicit state machines.
- A background garbage collector that deletes without asking. Cleanup is an explicit command with safety checks.
- Custom shell-parsing or length-limit hooks. Preflight checks live in the CLI and in standard tools.
- An external UI as the source of truth. An external UI may show Herdarchy's state through an optional one-way adapter.

The mail Stop hook blocks at all because the end of the turn that an ask was shown to is filed on that ask, and nothing is typed into the agent's input box. Mail that does not wake the agent waits for its next turn. See [mail.md](mail.md).

## State and configuration (decided: D-6 option A)

Configuration lives in `$XDG_CONFIG_HOME/herdarchy/`:

- `herdarchy.toml` holds general values, such as patrol's `confirm_passes`.
- `private.toml` overrides it with environment-specific values: agent names, model and budget settings, machine lists, probe commands and scanner configuration. The public code carries no defaults for any of these.
- The deployment tables, which select the machine's store, are read only from `private.toml`.

State lives in `$XDG_STATE_HOME/herdarchy/`. Each kind of information has one source of truth:

| Information | Source of truth |
| --- | --- |
| Workspaces, tabs, panes, agent state | herdr on each machine; patrol, the mail commands and the mail sweep read it live |
| A Lead's next due time | The Lead's pane metadata (`due` token) |
| Task tree, open blockers, parent-child links with machine ID, handoff transactions, approved SHAs | Herdarchy's SQLite store (WAL mode) |
| Mail between roles, and each role's Claude Code session and turn | Herdarchy's SQLite store |
| Patrol episodes and cursors | The patrol state file, `patrol.json`, a single JSON document |

There is no migration from earlier tools.

The SQLite store is `state.sqlite3` in the state root of the machine's local target, which `private.toml` selects.

- `herdarchy store init` alone creates it. It holds an exclusive lock while it builds the store in a private file, and publishes the store only once its schema and enrollment are written.
- It refuses to create a store next to the `-wal`, `-shm` or `-journal` file of a removed one, which SQLite would apply to the new database.
- The schema is versioned with migrations. Every Herdarchy table is `STRICT`, every enumerated column has a `CHECK` constraint, and later workflows add their tables in migrations of their own.
- A store at another schema version is refused as `schema_unsupported`. This build does not migrate an older store.

Every command that uses the store first reads it through one read-only snapshot, and refuses a store whose schema version, enrollment or file permissions it does not accept. `status` stops there and never changes the store. The `mail` commands and hooks then write in one transaction each.

Before a command opens the store, it refuses as `store_corrupt` a file that SQLite would mishandle:

- an empty `state.sqlite3`, which SQLite would treat as a new database, deleting its `-wal`;
- a file shorter than the 100-byte header, or one that is not a SQLite database;
- header bytes 18 and 19 other than 1 and 1 or 2 and 2, the only values SQLite writes, a page size that SQLite does not write, or a size that is not a whole number of pages.

This check comes first, so that a journal beside such a file never leads to a read-write open, which would delete the `-wal` and the `-journal`.

Then the command refuses a store that is not in WAL mode, as `store_unsafe_path`. The store runs only in WAL mode, so either of these means that another program opened it in rollback journal mode:

- header bytes 18 and 19 are 1;
- a hot `-journal` is beside the store.

As in SQLite, a journal is hot when it is not empty and its first byte is not zero. It holds the pages that undo an interrupted write. A read-only open cannot roll it back, and removing it would leave the write half done. An empty journal, or one whose first byte is zero, is not hot: the commands ignore it and leave it, as SQLite does.

Every such refusal has one next action, a single call of the `sqlite3` command-line shell, which has to be installed for it:

```sh
sqlite3 PATH 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL'
```

SQLite rolls back a hot journal when the connection first uses the database, and only then does the switch put the store back in WAL mode. The call prints `ok` and then `wal`.

The next action works only on a store that is whole once the journal is rolled back. So a store that would get it, but has fewer pages than its header counts, is refused as `store_corrupt` instead. The exception is a header in rollback journal mode with a hot journal, whose rollback restores that count.

A command that only reads the store creates its `-wal` and `-shm` files when they are missing, and leaves them. A command that writes puts its changes in the `-wal` file. When it closes the store and no other command has the store open, SQLite copies those changes into the database and removes both files. Otherwise the changes stay in the `-wal`, which SQLite reads with the database, and both files stay.

## Patrol

`herdarchy patrol` is a non-LLM check. Each run is one pass, meant to be run on a schedule. The current version covers the Leads that the config names on the local machine, and any agent there that is blocked:

- **`due_passed`**: the Lead's `due` token holds a UTC time that has passed.
- **`stalled`**: the Lead is `idle`, `done` or `blocked` and has no `due`, or no live agent has its name. A Lead that waits sets a `due`; there is no other way to mark it as waiting.
- **`invalid_due`**: the `due` token is not in the strict `YYYY-MM-DDTHH:MM:SSZ` form. It is reported, never treated as a time.
- **`blocked`**: an agent, Lead or not, is `blocked` and has none of the findings above: it waits for someone at its pane, such as at a prompt of its own. So a blocked Lead is `stalled` with no `due`, and `blocked` while its `due` is ahead.

Each finding belongs to an episode:

- The key is machine, Lead or agent, and kind, plus the due value for due findings and `missing` for a missing Lead. An agent with no name stands as `pane:` and its pane ID; a herdr agent name cannot hold a colon.
- An episode is notified once, while the patrol state file can be written: a stalled Lead or a blocked agent after a configurable number of passes, the other kinds on the first pass.
- The episode closes on the first successful pass that sees the Lead or agent without the condition, so a Lead that stalls again, or an agent that blocks again, is notified again.
- A configured Lead that no live agent has the name of is stalled with status `missing` and needs the same passes. A Lead that lost its name, stopped or finished is not working. The notification lists the panes of agents with no name, so that a Lead that lost its name can be found.
- A pass that finds the Lead missing keeps its other episodes open. Closing them would notify the same stall or due again when the Lead comes back.
- When a Lead is removed from the configured Leads, its episodes other than `blocked` close on the next successful pass.

If herdr cannot be read, the pass leaves the patrol state file unchanged and exits with status 75; it only creates the state directory and `patrol.lock` when they are missing. An episode is marked notified only after delivery succeeds, so a failed notification is retried on the next pass instead of being lost or repeated. Passes hold a lock on `patrol.lock` and never interleave.

Later versions are expected to add the other symptoms the design calls for: budget or API limit stops, unreachable machines, warnings from registered connectivity probes, finished Workers that nobody collected, long-running sessions due for a handoff, and incompatible herdr versions on remote machines.

## CLI shape (proposed)

Commands take the form `herdarchy <resource> <action>` and accept `--json`. `--help` and argument errors never write files, databases or queues. Help (`help`, `-h` or `--help`) prints to standard output and exits 0, also when other words that are not flags follow it: asking for help is not an error, and the extra words change nothing. Without a help request, an unknown command, flag or argument exits 1.

| Exit code | Meaning | Caller's response |
| --- | --- | --- |
| 0 | Done | Read the output and continue |
| 1 | General error: bad arguments, unexpected failure | Read the error and stop |
| 2 | Gate refused: not approved, SHA mismatch, unsafe deletion | Fix the cause, then run again |
| 3 | Stopped at a dialog: untrusted repository, unreviewed hooks | Ask a human or the parent |
| 75 | Temporarily unavailable: input busy, machine unreachable | Check state, then retry |

`herdarchy mail hook wait` exits 2 for another reason: on that code, Claude Code wakes the session that runs the hook.

## Open decisions

### D-1: Who may start more agents (open)

- **A**: the data model is a general parent-child tree, but only a parent may start a sub-Lead, explicitly. Workers cannot start children.
- **B**: a Worker may promote itself and start children.
- **C**: fixed three levels, Meta → Lead → Worker, with no sub-Leads.

### D-2: Messaging and completion (open)

- **A**: only downward prompts go into panes, through an empty-input guard. Upward results are collected from transcripts or result files by `wait` or an event queue.
- **B**: as A, plus a report command that puts progress and urgent questions on a queue.

The `mail` commands and hooks already carry asks, replies and notes between Claude Code agents on one machine. They type nothing into a pane: the hooks show the mail, and file the last message of a turn on the ask it was shown. That message is the reply on `DONE`, an ask back on `BLOCKED` or `QUESTION`, and otherwise a note. See [mail.md](mail.md). Messaging across machines, and how the completion of a task is collected, are still open.

### D-3: Command set (open)

- **A**: few, atomic commands. `worker spawn --prompt-file` creates the pane, waits for the shell, starts the agent, sends the first prompt and confirms receipt. `send` covers follow-up prompts; `status --tree` shows the tree.
- **B**: separate commands for starting, first dispatch and follow-up.

### D-4: Handoff (open)

- **A**: one `prepare → stage → commit → abort` state machine for both a Lead changing agent engines and Meta's periodic rotation.
- **B**: a strict handoff for Leads and a lighter one for Meta.

### D-5: Collect and cleanup (open)

- **A**: `collect` handles normal completion; `audit` finds orphaned resources; `cleanup --dry-run` shows them before an explicit cleanup, with low, medium and high risk tiers. High-risk items need a force flag or the User's approval.
- **B**: one `collect --all` that also removes orphans.

### D-6: Where state lives (decided: A)

Settings and state follow XDG; herdr is the source of truth for terminal state; Herdarchy's SQLite store holds the logical state and the patrol state file holds patrol's episodes. See [State and configuration](#state-and-configuration-decided-d-6-option-a).

### D-7: How it runs (open)

Herdarchy is a standalone CLI in both options.

- **A**: no herdr plugin. `wait` and a scheduled `patrol` only.
- **B**: as A, plus an optional local herdr plugin that runs Herdarchy once when an agent's state changes. Remote machines are still polled.
