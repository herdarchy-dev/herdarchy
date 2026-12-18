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
- `private.toml` overrides it with environment-specific values (such as agent names and deployment tables). The public code carries no defaults for environment-specific values.
- The deployment tables, which select the machine's store, are read only from `private.toml`.

State lives in `$XDG_STATE_HOME/herdarchy/`. Each kind of information has one source of truth:

| Information | Source of truth |
| --- | --- |
| Workspaces, tabs, panes, agent state | herdr on each machine; patrol, the mail commands and the mail sweep read it live |
| A Lead's next due time | The Lead's pane metadata (`due` token) |
| Task tree, open blockers, parent-child links with machine ID, handoff transactions, approved SHAs | Herdarchy's SQLite store (WAL mode) |
| Mail between roles, and each role's agent session and turn | Herdarchy's SQLite store |
| Patrol episodes and cursors | The patrol state file, `patrol.json`, a single JSON document |

The SQLite store is `state.sqlite3` in the state root of the machine's local target, created only by `herdarchy store init` under an exclusive lock. Its schema is versioned with migrations (`STRICT` tables and `CHECK` constraints) and older stores are refused as `schema_unsupported` rather than migrated. Every store command checks file protection, SQLite header validity, and WAL mode through a read-only snapshot before opening read-write. See [store.md](store.md) for the exact protection, corruption, and WAL-recovery rules.

## Patrol

`herdarchy patrol` is a non-LLM, one-pass check intended to run on a schedule. Locally it checks configured Leads (`due_passed`, `stalled`, `invalid_due`) and any `blocked` agent, tracking open episodes in `patrol.json` under `patrol.lock`. With `--remotes` (and when enabled via `mail sweep --remotes --with-patrol`), it also probes enabled remote `herdr` hosts over SSH, classifies transport/SSH and API-quota stops, and writes the `herdarchy-patrol` Inbox feed. See [patrol.md](patrol.md) for findings, episode lifecycle, notifications, and exit codes.

Later versions may add connectivity probes, uncollected finished Workers, handoff reminders, and remote `herdr` version checks.

## CLI shape (proposed)

Commands take the form `herdarchy <resource> <action>` and accept `--json`. `--help` and argument errors never write files, databases or queues.

| Exit code | Meaning | Caller's response |
| --- | --- | --- |
| 0 | Done | Read the output and continue |
| 1 | General error: bad arguments, unexpected failure | Read the error and stop |
| 2 | Gate refused: not approved, SHA mismatch, unsafe deletion | Fix the cause, then run again |
| 3 | Stopped at a dialog: untrusted repository, unreviewed hooks | Ask a human or the parent |
| 75 | Temporarily unavailable: input busy, machine unreachable | Check state, then retry |

`herdarchy mail hook wait` exits 2 for another reason: on that code, Claude Code wakes the session that runs the hook.

## Decisions

### D-1: Who may start more agents (decided: A)

- **A (decided)**: the data model is a general parent-child tree (`roles`), and only Meta or an active Lead may spawn children (`worker spawn --as worker|lead`). Workers cannot spawn sub-agents (`hierarchy_refused`, exit 2).

### D-2: Messaging and completion (decided)

Local messaging between roles is stored in SQLite (`messages`) and delivered through agent hooks, never by typing message bodies into input boxes (see [mail.md](mail.md)):

- **Claude Code**: woken by its `wait` (`asyncRewake`) hook without touching the input box.
- **Codex and Antigravity**: neither supports `asyncRewake` and `herdr` itself is not modified, so idle or done sessions are woken with a short empty-input-guarded nudge (`"Herdarchy: new mail. End this turn without running tools so the Stop hook can show it."`) while message bodies still travel strictly through `--host codex` / `--host agy` hooks.
- **Cross-machine messaging (decided: SSH relay)**: zero remote daemons (compatible with systemd-less Docker containers). `mail send --machine <host>` relays asks over hardened SSH to the target host's local store, and `mail sweep --remotes` pulls replies/asks addressed to `meta` back to Mac idempotently.

### D-3: Command set (decided: A)

- **A (decided)**: few, atomic commands. `worker spawn` enforces D-1 and workspace placement (`--implementation --repo --branch` creates a dedicated Git worktree workspace; non-implementation opens a tab in the parent workspace), starts the agent, records the hierarchy, and optionally files the initial ask (`--ask` / `--prompt-file`). `worker list --tree` shows the tree; `worker collect` verifies completion and cleanliness.

### D-4: Handoff (decided: A)

- **A (decided)**: one `prepare → stage → commit | abort` state machine (`handoffs` table) for both a Lead changing agent engines and Meta's periodic rotation.

### D-5: Collect and cleanup (decided: A)

- **A (decided)**: `worker collect` handles normal completion with open-ask, active-child, and dirty-worktree guards; `cleanup --dry-run` (default) audits orphans by risk tier (`low`, `medium`, `high`), and `cleanup --apply` executes safe cleanups while high-risk items (dirty worktrees or open asks) require `--force`.

### D-6: Where state lives (decided: A)

Settings and state follow XDG; herdr is the source of truth for terminal state; Herdarchy's SQLite store holds the logical state and the patrol state file holds patrol's episodes. See [State and configuration](#state-and-configuration-decided-d-6-option-a).

### D-7: How it runs (decided: A)

- **A (decided)**: standalone CLI with no herdr plugin. `wait` hooks and a scheduled LaunchAgent (`herdarchy service install --every 2m --remotes`).
