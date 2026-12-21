# Herdarchy design

Sections marked _decided_ describe agreed direction; sections marked _open_ list options that have not been chosen yet.

## Purpose

Running several coding agents at once needs more than a terminal multiplexer. Someone has to hand out tasks and confirm they were received, notice an agent that stopped, collect finished work, check it independently, keep approvals tied to the exact commit they approved, and clean up afterwards. When these rules live in long prompts, ad hoc scripts and hooks, they drift apart and fail in ways that are hard to see.

Herdarchy moves the deterministic parts of that work into one CLI. Its rule is:

> **LLM decides. Herdarchy enforces. herdr executes.**

## Roles (decided)

| Role             | Responsibility                                                                                                          |
| ---------------- | ----------------------------------------------------------------------------------------------------------------------- |
| User             | Sets requirements; gives final approval for scope changes, merges, config changes, deletions and paid jobs              |
| Meta             | Oversees all projects and machines; handles symptoms patrol reports; relays messages verbatim; owns the task tree       |
| Lead (Task Lead) | Plans one project, splits it into tasks, delegates to Workers, collects and checks results, arranges independent review |
| Worker           | Researches, implements, tests or drafts in its own environment; writes to GitHub only after approval                    |
| Reviewer         | A one-shot, read-only check with no history of the work; returns `ACCEPT` or `REJECT`                                   |

The usual hierarchy is User → Meta → Lead → Worker. The User may talk to a Lead directly; a thread started that way stays between the two, and Meta does not copy or take it over.

Who may start whom, where each tier runs and how roles are named are fixed in [D-9](#d-9-tiers-names-placement-and-lead-lifetime-decided-a), which is decided but not yet built. Today an implementation Worker gets its own Git worktree workspace and every other role, a Lead included, opens as a tab in its parent's workspace. The target placement:

| Tier                      | Target placement (summary)                                                                    |
| ------------------------- | --------------------------------------------------------------------------------------------- |
| Meta                      | First tab of its own workspace, alone, outside any Git checkout                               |
| Lead                      | First tab of its repository's main workspace, alone, in a Lead directory outside the checkout |
| Implementation Worker     | Its own linked Git worktree workspace                                                         |
| Research or review Worker | A new tab in its parent's workspace                                                           |

## Layers (decided)

| Layer     | Owns                                                                                                                                                                 | Does not own                                                                         |
| --------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------ |
| herdr     | Terminals, workspaces, tabs, panes; starting agents; agent state; sending prompts; Git worktrees                                                                     | Hierarchy, receipt checks, review gates, handoff, any judgment                       |
| Herdarchy | Parent-child hierarchy, delegation with receipt checks, messaging contracts, handoff, lifecycle, review and SHA checks, cross-machine patrol, recovery, safe cleanup | Re-implementing terminals or worktrees; judging task content                         |
| Skills    | Short instructions: a few working principles and how to call `herdarchy`                                                                                             | Scripts, hooks, accumulated exceptions                                               |
| LLM       | Splitting tasks, writing briefs, design decisions, judging results and reviews, explaining to the User                                                               | Waiting for empty input, retrying receipts, comparing SHAs, checking deletion safety |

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

| Information                                                                                                                                                           | Source of truth                                                                  |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------------------------- |
| Workspaces, tabs, panes, agent state                                                                                                                                  | herdr on each machine; patrol, the mail commands and the mail sweep read it live |
| A Lead's next due time                                                                                                                                                | The Lead's pane metadata (`due` token)                                           |
| Task tree, open blockers, parent-child links with machine ID, handoff transactions, evidence, HEAD-bound decisions/approvals, enforcer events, patrol episode notices | Herdarchy's SQLite store (WAL mode, Schema v8)                                   |
| Mail between roles, and each role's agent session and turn                                                                                                            | Herdarchy's SQLite store                                                         |
| Active patrol findings for human visibility                                                                                                                           | Inbox feed (`$HOME/.local/state/inbox/feeds/herdarchy-patrol.json`)              |

The SQLite store is `state.sqlite3` in the state root of the machine's local target, created only by `herdarchy store init` under an exclusive lock. Its schema is versioned with migrations (`STRICT` tables and `CHECK` constraints); older stores are refused as `schema_unsupported`, and newer stores as `schema_too_new`, rather than migrated. Every store command checks file protection, SQLite header validity, and WAL mode through a read-only snapshot before opening read-write. See [store.md](store.md) for the exact protection, corruption, and WAL-recovery rules.

## Patrol

`herdarchy patrol` is a non-LLM, one-pass check intended to run on a schedule (via `herdarchy service install --every 2m --remotes` or `herdarchy mail sweep --remotes --with-patrol`). It checks the local host and (by default, `--remotes=true`) enabled remote `herdr` hosts over SSH for transport/SSH errors, sign-in/auth expiration (`api_auth_expired`), API rate/quota/non-retrying errors (`api_error`), enforcer liveness (`enforcer_down`), configured Leads (`due_passed`, `stalled`, `invalid_due`), `blocked` agents, and leftover tabs (`leftover_tab`, `untracked_tabs`). Active findings are written to `herdarchy-patrol.json` and wake `meta` once per episode via `patrol_notices`. See [patrol.md](patrol.md).

## Enforcers and verification gates

Schema v8 adds deterministic CLI gates backed by SQLite so operational rules are enforced instead of left to prompts:

- **Evidence gate (`evidence`)**: Implementation roles cannot file `DONE` (in the Stop hook, `mail reply`, or `mail send --re`) without passing execution/PR/deploy/render evidence bound to the exact current HEAD SHA (or an explicit waiver).
- **Decision & approval gate (`decision`)**: User questions and approval asks refuse re-asking already-answered decisions unless `--supersede` is set, require passing PR evidence before merge asks, and bind approvals to the exact HEAD SHA (`decision check`). Merge approvals can only be recorded after a successful ask for the same HEAD.
- **Pre-action & lint gates (`gate bash`, `gate text`, `gate pre-push`)**: Check shell commands against orchestration and approval rules, enforce diff budgets including the pre-push added-line budget, and lint outbound text quality/denylists.
- **Worker policy (`worker spawn`)**: Enforce `[worker]` model/effort/permission defaults.
- **Tier, name and placement rules (`internal/policy`)**: Pure functions for role names (`lead-<project>`, `worker-<engine>-<task>`, at most 32 characters of `[a-z][a-z0-9_-]`), the project slug (from the origin repository name, else the directory name, or `--project`), and the workspace, tab and working directory of each tier. Two config keys feed them: `[naming.engines]` maps a model name or glob to an engine name (for example `"model-c-*" = "gamma"`; a model that matches nothing is refused), and `[hierarchy] mode` is `"warn"` (default) or `"enforce"`. No command calls these rules yet.

## CLI shape (proposed)

Commands take the form `herdarchy <resource> <action>` and accept `--json`. `--help` and argument errors never write files, databases or queues.

| Exit code | Meaning                                                               | Caller's response                                             |
| --------- | --------------------------------------------------------------------- | ------------------------------------------------------------- |
| 0         | Done                                                                  | Read the output and continue                                  |
| 1         | General error: bad arguments, unexpected failure                      | Read the error and stop                                       |
| 2         | Gate refused: not approved, SHA mismatch, unsafe deletion             | Fix the cause, then run again                                 |
| 3         | Stopped at a dialog: untrusted repository, unreviewed hooks           | Ask a human or the parent                                     |
| 75        | Temporarily unavailable: input busy, machine unreachable              | Check state, then retry                                       |
| 76        | Mail waiter must restart after its executable or store schema changes | Let the Claude hook wake the session and start a fresh waiter |

`herdarchy mail hook wait` exits 2 for another reason: on that code, Claude Code wakes the session that runs the hook.

## Decisions

### D-1: Who may start more agents (decided: A)

- **A (decided)**: the data model is a general parent-child tree (`roles`). Meta starts Leads and research or design Workers; a Lead starts Workers; a Worker starts nothing (`hierarchy_refused`, exit 2). Meta does not start implementation Workers and a Lead does not start another Lead. The full rule, its staged enforcement and the current state are in [D-9](#d-9-tiers-names-placement-and-lead-lifetime-decided-a).

### D-2: Messaging and completion (decided)

Local messaging between roles is stored in SQLite (`messages`) and delivered through agent hooks, never by typing message bodies into input boxes (see [mail.md](mail.md)):

- **Claude Code**: woken by its `wait` (`asyncRewake`) hook without touching the input box.
- **Codex and Antigravity**: neither supports `asyncRewake` and `herdr` itself is not modified, so idle or done sessions are woken with a short nudge that makes room for the Stop-hook mail and tells the agent to carry it out normally, using tools as needed. The nudge is sent only when the input is empty; message bodies still travel strictly through `--host codex` / `--host agy` hooks.
- **Cross-machine messaging (decided: SSH relay)**: zero remote daemons (compatible with systemd-less Docker containers). `mail send --machine <host>` relays asks over hardened SSH to the target host's local store, and `mail sweep --remotes` pulls replies/asks addressed to `meta` back to Mac idempotently.

### D-3: Command set (decided: A)

- **A (decided)**: few, atomic commands. `worker spawn` refuses spawns by Workers and places the role (`--implementation --repo --branch` creates a dedicated Git worktree workspace; any other role, a Lead included, opens a tab in the parent workspace; D-9 sets the target rules, not yet built), starts the agent, records the hierarchy, and optionally files the initial ask (`--ask` / `--prompt-file`). `worker list --tree` shows the tree; `worker collect` verifies completion and cleanliness.

### D-4: Handoff (decided: A)

- **A (decided)**: one `prepare → stage → commit | abort` state machine (`handoffs` table) for both a Lead changing agent engines and Meta's periodic rotation.
- Since a role is its `herdr` agent name, `commit` moves that name from the outgoing pane to the staged pane before the store rebind, and refuses while herdr reports the outgoing agent `working`, so a turn in progress is not split between two agents. An outgoing agent in state `unknown` passes, so a failover is not blocked by an agent herdr cannot classify. The outgoing agent cannot run `commit` itself: the incoming agent, the parent, or an operator shell does.

### D-5: Collect and cleanup (decided: A)

- **A (decided)**: `worker collect` handles normal completion with open-ask, active-child, and dirty-worktree guards; `cleanup --dry-run` (default) audits orphans and leftover tabs by risk tier (`low`, `medium`, `high`), `cleanup --apply` closes safe tracked leftover tabs and low/medium orphans, `--include-untracked` opts into closing untracked `done`/`idle` tabs, and high-risk tracked items (open asks, active children) require `--force`. `--force` never removes a worktree with uncommitted changes, in `worker collect` or `cleanup`.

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

### D-9: Tiers, names, placement and lead lifetime (decided: A)

**Status: decided, not yet built.** Everything below is the target. Until later changes ship: `worker spawn` takes the name from the caller, refuses spawns by Workers but not Meta starting an implementation Worker or a Lead starting a Lead, and places a Lead like any non-implementation Worker; `cleanup`, `mail sweep --auto-cleanup` and patrol's `leftover_tab` treat a tracked Lead like a Worker ([patrol.md](patrol.md)); the store accepts any name `store.ValidRole` allows; once a deployment is configured, the mail hooks treat any named agent as a role; `gate bash` refuses a direct `herdr agent start` and `git worktree add`, but not `herdr agent rename`, `tab create` or `workspace create`; `internal/policy`, `role rename`, `--engine`, `[naming.engines]` and `[hierarchy]` do not exist yet.

The rules for which tier may start which, where each tier runs and what it is called used to live in several places at once: Herdarchy's code, shell guards outside it, and prose. Each layer added the rule it could see from where it stood, so the rules disagreed. A Lead was placed like a non-implementation Worker, cleaned up like one, and refused by a guard written for Workers.

- **A (decided)**: Herdarchy is the single authority. The rules live in one policy package (`internal/policy`); which roles exist lives only in the store; herdr only executes. Herdarchy generates role names instead of taking them from the caller, and every place that starts, adopts, renames, audits or gates a role asks the same policy.

Who may start whom:

| Parent | May start                                                                                                  |
| ------ | ---------------------------------------------------------------------------------------------------------- |
| User   | Meta (started by hand, then `worker adopt meta`)                                                           |
| Meta   | Leads; research or design Workers (no `--implementation`, in Meta's workspace). Not implementation Workers |
| Lead   | Workers (implementation, research, review). Not Leads                                                      |
| Worker | Nothing                                                                                                    |

Placement per tier:

| Tier                            | Machine                                                                  | Workspace                                                                                                                                                                        | Tab                                                            | Working directory                                                      |
| ------------------------------- | ------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------- | ---------------------------------------------------------------------- |
| Meta                            | The coordinator                                                          | Meta's workspace                                                                                                                                                                 | First, alone                                                   | Meta's state directory, outside any Git checkout                       |
| Lead                            | Where the project is worked on; one Lead per project across all machines | The repository's main workspace (`worktree.repo_root` matches, `is_linked_worktree` is false); created if missing; refused with a request for `--workspace` if there are several | First, alone; other panes move to a new tab and are not closed | `$XDG_STATE_HOME/herdarchy/leads/<project>` (outside Git, mode 0700)   |
| Lead stand-in during a failover | Same as the Lead                                                         | Same                                                                                                                                                                             | Splits the Lead's tab                                          | Same as the Lead, taken from the policy                                |
| Implementation Worker           | Same as its Lead                                                         | Its own linked Git worktree workspace                                                                                                                                            | First                                                          | That worktree                                                          |
| Research or review Worker       | Same as its parent                                                       | The parent's workspace                                                                                                                                                           | New tab                                                        | The parent's directory; a `--cwd` inside a Git working tree is refused |

A Lead does not run in the main checkout. With its directory outside the repository, the rule "an agent inside a Git working tree runs in a linked worktree" holds with no exception for Leads, and editing the main checkout needs an explicit absolute path. Per-engine deny rules cannot give the same guarantee, because they do not bound writes made through a shell.

Names:

| Tier   | Name                                                           | How it is formed                                                                                                                                                                                   |
| ------ | -------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Meta   | `meta`                                                         | Reserved; never changes                                                                                                                                                                            |
| Lead   | `lead-<project>`, for example `lead-example`                   | `<project>` is the origin repository name, lowercased, with characters outside `[a-z0-9-]` replaced by `-`, at most 27 characters. Without an origin, the directory name. `--project` overrides it |
| Worker | `worker-<engine>-<task>`, for example `worker-codex-fix-login` | `<engine>` comes from the model through `[naming.engines]` in configuration; `<task>` is a short name passed with `--task`. At most 32 characters in all                                           |

- Every name fits herdr's grammar `[a-z][a-z0-9_-]{0,31}`. The store uses the same grammar for new names; older names stay readable as history.
- A Lead name carries no engine, so switching a Lead's engine keeps its name. A Worker name carries its engine, because a Worker never switches engines.
- If the engine cannot be determined, spawn refuses and asks for `--engine` instead of guessing.
- Lead names are unique per project across all machines; Worker names are unique per machine, like herdr's.

Lead lifetime: a Lead is long-lived. `cleanup`, `mail sweep --auto-cleanup` and patrol's `leftover_tab` will no longer close it (today they do); only an explicit `worker collect` ends it. An existing agent gets its policy name through `herdarchy role rename`, which changes the herdr name and the store records in one step; renames run with approval for each machine.

Where the policy is enforced:

- `worker spawn`, `worker adopt` and `role rename` check the name, the tier rule, Lead uniqueness and placement before touching herdr, and refuse with exit 2 (`name_policy`, `hierarchy_refused`, `placement_refused`).
- The mail hooks treat a named agent as a role only if it is registered for that pane.
- `gate bash` denies an agent's direct `herdr agent start`, `herdr agent rename`, and `tab create` or `workspace create` with a `--cwd` inside a Git working tree, and names the Herdarchy command to use instead.
- Patrol reports `misnamed`, `misplaced` and `unregistered` agents.

Enforcement is staged through `[hierarchy] mode = "warn" | "enforce"` in `herdarchy.toml`, starting with `warn`. In both modes a newly started role gets its policy name. The mode changes only how existing named agents and Meta starting an implementation Worker are handled: `warn` prints a warning and proceeds, `enforce` refuses. Agents already running are never moved or restarted to fit the rules. Patrol reports them, and they are fixed at their next handoff (a Lead) or collect (a Worker). `enforce` is turned on once every machine reports no misnamed or unregistered roles.

Options not chosen:

- **B: extend the shell guards.** Add tier and name rules to the guard that inspects agents' shell commands. Dropped: most placements are made by Herdarchy itself (spawn, handoff, failover) without passing through a shell command, and the guard would have to ask Herdarchy's store for tiers anyway.
- **C: a declarative tree file.** Declare each project's machine, repository and engine, and have a command start, rename and move agents to match. Dropped: Workers are short-lived and cannot be declared ahead of time, the file and the store would both claim to be the source of truth, and reconciling by restarting agents breaks running conversations, which the non-goals rule out. Declaring Leads only can be added later.
- **D: rules in prose.** Write the rules in this document and the skill and rely on agents to follow them. Dropped: that is how the rules drifted apart.

Precedents:

- [Erlang/OTP Supervisor Behaviour](https://www.erlang.org/doc/system/sup_princ.html): the parent declares each child and whether it is a worker or a supervisor, so the tree's shape is set by the parent's code.
- [Kubernetes Admission Controllers](https://kubernetes.io/docs/reference/access-authn-authz/admission-controllers/): requests are mutated, then validated, before anything persists; one refusal refuses the whole request.
- [Open Policy Agent](https://www.openpolicyagent.org/docs/latest/): policy decisions are separated from enforcement points that query them.
- [Kubernetes Pod Security Admission](https://kubernetes.io/docs/concepts/security/pod-security-admission/): `enforce`, `audit` and `warn` modes allow staged rollout.
- [Kubernetes Assigning Pods to Nodes](https://kubernetes.io/docs/concepts/scheduling-eviction/assign-pod-node/): `IgnoredDuringExecution` applies placement rules at start and leaves running workloads in place.
- [Kubernetes Object Names and IDs](https://kubernetes.io/docs/concepts/overview/working-with-objects/names/) and [apimachinery validation.go](https://github.com/kubernetes/apimachinery/blob/master/pkg/util/validation/validation.go): one function checks the name grammar and returns the reasons.
- [Terraform refactoring with `moved` blocks](https://developer.hashicorp.com/terraform/language/modules/develop/refactoring): a rename moves the recorded state instead of recreating the resource, and keeps the history.
- [GitHub: Renaming a repository](https://docs.github.com/en/repositories/creating-and-managing-repositories/renaming-a-repository): the old name redirects to the new one until it is reused.
- [Claude Code permissions](https://code.claude.com/docs/en/permissions): Edit deny rules do not bound writes made through Bash, which is why a Lead is kept out of the checkout rather than fenced inside it.
