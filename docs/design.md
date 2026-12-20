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
| Task tree, open blockers, parent-child links with machine ID, handoff transactions, evidence, HEAD-bound decisions/approvals, enforcer events, patrol episode notices | Herdarchy's SQLite store (WAL mode, Schema v8) |
| Mail between roles, and each role's agent session and turn | Herdarchy's SQLite store |
| Active patrol findings for human visibility | Inbox feed (`$HOME/.local/state/inbox/feeds/herdarchy-patrol.json`) |

The SQLite store is `state.sqlite3` in the state root of the machine's local target, created only by `herdarchy store init` under an exclusive lock. Its schema is versioned with migrations (`STRICT` tables and `CHECK` constraints) and older stores are refused as `schema_unsupported` rather than migrated. Every store command checks file protection, SQLite header validity, and WAL mode through a read-only snapshot before opening read-write. See [store.md](store.md) for the exact protection, corruption, and WAL-recovery rules.

## Patrol

`herdarchy patrol` is a non-LLM, one-pass check intended to run on a schedule (via `herdarchy service install --every 2m --remotes` or `herdarchy mail sweep --remotes --with-patrol`). It checks the local host and (by default, `--remotes=true`) enabled remote `herdr` hosts over SSH for transport/SSH errors, sign-in/auth expiration (`api_auth_expired`), API rate/quota/non-retrying errors (`api_error`), enforcer liveness (`enforcer_down`), configured Leads (`due_passed`, `stalled`, `invalid_due`), `blocked` agents, and leftover tabs (`leftover_tab`, `untracked_tabs`). Active findings are written to `herdarchy-patrol.json` and wake `meta` once per episode via `patrol_notices`. See [patrol.md](patrol.md).

## Enforcers and verification gates

Schema v8 adds deterministic CLI gates backed by SQLite so operational rules are enforced instead of left to prompts:

- **Evidence gate (`evidence`)**: Implementation roles cannot file `DONE` (in the Stop hook, `mail reply`, or `mail send --re`) without passing execution/PR/deploy/render evidence bound to the exact current HEAD SHA (or an explicit waiver).
- **Decision & approval gate (`decision`)**: User questions and approval asks refuse re-asking already-answered decisions unless `--supersede` is set, require passing PR evidence before merge asks, and bind approvals to the exact HEAD SHA (`decision check`).
- **Pre-action & lint gates (`gate bash`, `gate text`)**: Check shell commands against orchestration rules, approval gates, diff budgets, and outbound text quality/denylists.
- **Worker policy (`worker spawn`)**: Enforce `[worker]` model/effort/permission defaults.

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

- **A (decided)**: `worker collect` handles normal completion with open-ask, active-child, and dirty-worktree guards; `cleanup --dry-run` (default) audits orphans and leftover tabs by risk tier (`low`, `medium`, `high`), `cleanup --apply` closes safe tracked leftover tabs and low/medium orphans, `--include-untracked` opts into closing untracked `done`/`idle` tabs, and high-risk tracked items (dirty worktrees, open asks, active children) require `--force`.

### D-6: Where state lives (decided: A)

Settings and state follow XDG; herdr is the source of truth for terminal state; Herdarchy's SQLite store (Schema v9) holds logical state, mail, evidence, decisions, enforcer events, and patrol notice episodes, while active findings are published to Inbox feeds. See [State and configuration](#state-and-configuration-decided-d-6-option-a).

### D-7: How it runs (decided: A)

- **A (decided)**: standalone CLI with no herdr plugin. `wait` hooks and a scheduled LaunchAgent (`herdarchy service install --every 2m --remotes`).

### D-8: Lead failover (decided: A)

When a Lead stops on a limit it cannot clear by itself (for example a budget or rate limit that lasts hours), a temporary Lead running a different engine kind takes over the role until the limit clears. Agents and commands identify a role by the herdr agent name of the caller's pane, so taking over means moving that name, not only the store binding.

- **A (decided): swap, started and returned manually.** A pilot-light standby, started only when needed.
  - **Start**: patrol and a configured probe report the stop, its cause, and when it should clear. The user approves each failover once. `failover start` removes the name from the stopped Lead's pane first (the fence), splits that pane, starts the temporary Lead under the role name, and commits a D-4 handoff whose bundle carries open asks, children, and the stopped Lead's screen history. The stopped Lead stays open but unnamed, so it can no longer send mail or spawn as the role.
  - **Return**: once the probe reports the limit clear on consecutive patrol passes, the temporary Lead writes return notes and the user approves the return. `failover return` hands the notes to the original Lead, moves the name back only after the original Lead replies READY, and closes the pane it created. If the original Lead does not answer, the handoff is aborted and the temporary Lead keeps the role.
  - Nothing switches automatically in either direction. A failover does not lift the limit for children that use the same blocked provider; the temporary Lead keeps conversation and decisions moving, and does not replace those workers.
- **B (dropped): a deputy child under the stopped Lead.** The role does not move, so child replies and Meta's asks still go to the stopped Lead. The deputy cannot do the core Lead work of handling mail and children.
- **C (dropped): an always-on warm standby per Lead.** It has the freshest context, but every Lead on every machine pays for an idle standby and per-turn sync, and switching on a health check alone acts on false positives.
- **D (dropped): replace the engine in the same pane.** No name move is needed, but stopping the original process loses its running state and part of its context on return, and the two Leads cannot be seen side by side. Restarting the original from its saved conversation is kept inside A as a recovery path for when the original pane has closed.

Precedents:

- Patroni [switchover and failover](https://patroni.github.io/latest/rest_api.html): failover replaces an unhealthy leader; switchover requires a healthy one. Start is a failover, return is a switchover.
- AWS [Disaster recovery options in the cloud](https://docs.aws.amazon.com/whitepapers/latest/disaster-recovery-workloads-on-aws/disaster-recovery-options-in-the-cloud.html): pilot light versus warm standby, and caution with automatic failover on health checks.
- Martin Kleppmann, [How to do distributed locking](https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html): a paused holder may act after its lease expires; the resource must check a fencing token.
- ClusterLabs [Pacemaker Explained: Resources](https://clusterlabs.org/projects/pacemaker/doc/2.1/Pacemaker_Explained/html/resources.html): `requires=fencing` before starting a resource elsewhere, and `resource-stickiness` against moving it back automatically.
- Google SRE book, [Managing Incidents](https://sre.google/sre-book/managing-incidents/): explicit handover of command, confirmed by the incoming owner.
- kubernetes/client-go [leaderelection.go](https://github.com/kubernetes/client-go/blob/master/tools/leaderelection/leaderelection.go): leader election alone does not guarantee a single acting leader.
