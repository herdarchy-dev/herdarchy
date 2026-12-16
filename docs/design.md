# Herdarchy design

This document describes what Herdarchy is for, how it divides work with herdr and with the agents it coordinates, and which design questions are still open. Sections marked *decided* describe agreed direction; sections marked *open* list options that have not been chosen yet.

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

- Hooks that block an agent from ending its turn. Pending items are shown on the next turn instead.
- Hooks that call an LLM synchronously. Gates are fast deterministic checks.
- Alerts for an idle Lead whose screen has not changed. Patrol reports actionable symptoms only: `blocked`, unreachable machines, a passed `due`, and a Lead that is idle with nothing to wait for.
- Driving restarts or safety decisions from screen text or tab titles. State comes from structured APIs and explicit state machines.
- A background garbage collector that deletes without asking. Cleanup is an explicit command with safety checks.
- Custom shell-parsing or length-limit hooks. Preflight checks live in the CLI and in standard tools.
- An external UI as the source of truth. An external UI may show Herdarchy's state through an optional one-way adapter.

## State and configuration (decided: D-6 option A)

Configuration lives in `$XDG_CONFIG_HOME/herdarchy/`:

- `herdarchy.toml` holds general values such as timeouts.
- `private.toml` overrides it with environment-specific values: agent names, model and budget settings, machine lists, probe commands and scanner configuration. The public code carries no defaults for any of these.

State lives in `$XDG_STATE_HOME/herdarchy/`. Each kind of information has one source of truth:

| Information | Source of truth |
| --- | --- |
| Workspaces, tabs, panes, agent state | herdr on each machine; patrol reads it live, while `status`, `lead list` and `worker list` show only what the store recorded and when |
| A Lead's next due time | The Lead's pane metadata (`due` token) |
| Task tree, open blockers, parent-child links with machine ID, handoff transactions, approved SHAs | Herdarchy's SQLite store (WAL mode) |
| Patrol episodes and cursors | The patrol state file, `patrol.json`, a single JSON document |

There is no migration from earlier tools.

The SQLite store is `state.sqlite3` in the state root of the machine's local target, which `private.toml` selects. `herdarchy store init` alone creates it, under an exclusive lock, and publishes it only once its schema and enrollment are written. It refuses to create a store next to `-wal`, `-shm` or `-journal` files of a removed one, which SQLite would apply to the new database. The schema is versioned with migrations; every enumerated state column has a `CHECK` constraint, and later workflows add their states in their own migrations. Readers open one read-only snapshot, refuse a store whose schema version, enrollment or file permissions they do not accept, and never change the store or create one. Before opening, they refuse as `store_corrupt` an empty `state.sqlite3`, which SQLite would treat as a new database and whose `-wal` it would delete, a file that is not a SQLite database, and header bytes 18 and 19 other than 1 and 1 or 2 and 2, the only values SQLite writes. This check comes first, so that a journal beside such a file never leads to a read-write open, which would delete the `-wal` and the `-journal`. Then they refuse a store that is not in WAL mode. The store runs only in WAL mode: a database header whose bytes 18 and 19 are 1, or a hot `-journal` beside the store, means another program opened it in rollback journal mode. As in SQLite, a journal is hot when its first byte is not zero; it holds the pages that undo an interrupted write; a read-only open cannot roll it back, and removing it would leave the write half done. Every such refusal has one next action, a single `sqlite3` call that runs `PRAGMA quick_check` and then `PRAGMA journal_mode=WAL`: SQLite rolls back a hot journal when the connection first uses the database, and only then does the switch put the store back in WAL mode. An empty or zeroed `-journal` is not hot, and readers ignore it and leave it, as SQLite does. Opening a WAL database creates its `-wal` and `-shm` files when they are missing; readers leave them.

## Patrol

`herdarchy patrol` is a non-LLM check that runs on a schedule. The current version covers Leads on the local machine:

- **`due_passed`**: the Lead's `due` token holds a UTC time that has passed.
- **`stalled`**: the Lead is `idle`, `done` or `blocked` and has no `due`, or no live agent has its name. A Lead that waits sets a `due`; there is no other way to mark it as waiting.
- **`invalid_due`**: the `due` token is not in the strict `YYYY-MM-DDTHH:MM:SSZ` form. It is reported, never treated as a time.

Each finding belongs to an episode:

- The key is machine, Lead and kind, plus the due value for due findings and `missing` for a missing Lead.
- An episode is notified once: a stalled Lead after a configurable number of passes, the other kinds on the first pass.
- The episode closes on the first successful pass that sees the Lead without the condition, so a Lead that stalls again is notified again.
- A configured Lead that no live agent has the name of is stalled with status `missing` and needs the same passes. A Lead that lost its name, stopped or finished is not working. The notification lists the panes of agents with no name, so that a Lead that lost its name can be found.
- A pass that finds the Lead missing keeps its other episodes open. Closing them would notify the same stall or due again when the Lead comes back.
- The episodes of a Lead removed from the configured Leads close on the next successful pass.

If herdr cannot be read, the pass leaves the patrol state file unchanged and exits with status 75; it only creates the state directory and `patrol.lock` when they are missing. An episode is marked notified only after delivery succeeds, so a failed notification is retried on the next pass instead of being lost or repeated. Passes hold a lock on the patrol state file and never interleave.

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

## Open decisions

### D-1: Who may start more agents (open)

- **A**: the data model is a general parent-child tree, but only a parent may start a sub-Lead, explicitly. Workers cannot start children.
- **B**: a Worker may promote itself and start children.
- **C**: fixed three levels, Meta → Lead → Worker, with no sub-Leads.

### D-2: Messaging and completion (open)

- **A**: only downward prompts go into panes, through an empty-input guard. Upward results are collected from transcripts or result files by `wait` or an event queue.
- **B**: as A, plus a report command that puts progress and urgent questions on a queue.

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
