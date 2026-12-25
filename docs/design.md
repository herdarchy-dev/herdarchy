# Herdarchy Design

Sections marked _decided_ describe agreed direction; sections marked _open_ list options that have not been chosen yet.

## Purpose

Running several coding agents at once needs more than a terminal multiplexer. Someone has to hand out tasks and confirm they were received, notice an agent that stopped, collect finished work, check it independently, keep approvals tied to the exact commit they approved, and clean up afterwards. When these rules live in long prompts, ad hoc scripts and hooks, they drift apart and fail in ways that are hard to see.

Herdarchy moves the deterministic parts of that work into one CLI. Its rule is:

> **LLM decides. Herdarchy enforces. herdr executes.**

## Roles (decided)

| Role             | Responsibility                                                                                                          |
| ---------------- | ----------------------------------------------------------------------------------------------------------------------- |
| User             | Sets requirements; gives final approval for scope changes, merges, config changes, deletions and paid jobs              |
| Meta             | Oversees all projects and machines; handles symptoms reported by patrol; relays messages verbatim; owns the task tree   |
| Lead (Task Lead) | Plans one project, splits it into tasks, delegates to Workers, collects and checks results, arranges independent review |
| Worker           | Researches, implements, tests or drafts in its own environment; writes to GitHub only after approval                    |
| Reviewer         | A one-shot, read-only check with no history of the work; returns `ACCEPT` or `REJECT`                                   |

The usual hierarchy is User → Meta → Lead → Worker. The User may talk to a Lead directly; a thread started that way stays between the two, and Meta does not copy or take it over.

Who may start whom, where each tier runs and how roles are named are fixed in [D-9](#d-9-tiers-names-placement-and-lead-lifetime-decided-a). In short:

| Tier                      | Placement                                                                                     |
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
- Alerts for an idle Lead whose screen has not changed. Patrol reports actionable symptoms only: a passed or invalid `due`, a Lead that is idle, done or blocked with nothing to wait for, a Lead that no live agent has the name of, blocked agents and unreachable hosts.
- Driving restarts or safety decisions from screen text or tab titles. State comes from structured APIs and explicit state machines.
- A background garbage collector that deletes without asking. Cleanup is an explicit command with safety checks.
- Custom shell-parsing or length-limit hooks. Preflight checks live in the CLI and in standard tools.
- An external UI as the source of truth. An external UI may show Herdarchy's state through an optional one-way adapter.

The mail Stop hook blocks at all because the end of the turn that an ask was shown to is filed on that ask, and nothing is typed into the agent's input box. Mail that does not wake the agent waits for its next turn. See the [Mail guide](/docs/guides/mail/) for the user workflow and [Mail Internals](/docs/architecture/mail-internals/) for the hook state machine.

## State and configuration (decided: D-6 option A)

Configuration lives in `$XDG_CONFIG_HOME/herdarchy/`:

- `herdarchy.toml` holds general values, such as patrol's `confirm_passes`.
- `private.toml` overrides it with environment-specific values (such as agent names and deployment tables). The public code carries no defaults for environment-specific values.
- The deployment tables, which select the machine's store, are read only from `private.toml`.

State lives in `$XDG_STATE_HOME/herdarchy/`. Each kind of information has one source of truth:

| Information                                                                                                                                                           | Source of truth                                                                                                                 |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| Workspaces, tabs, panes, agent state                                                                                                                                  | herdr on each machine; patrol, the mail commands and the mail sweep read it live                                                |
| A Lead's next due time                                                                                                                                                | The Lead's pane metadata (`due` token)                                                                                          |
| Task tree, open blockers, parent-child links with machine ID, handoff transactions, evidence, HEAD-bound decisions/approvals, enforcer events, patrol episode notices | Herdarchy's SQLite store (WAL mode)                                                                                             |
| Mail between roles, and each role's agent session and turn                                                                                                            | Herdarchy's SQLite store                                                                                                        |
| Active patrol findings for human visibility                                                                                                                           | Optional local JSON feed under `$HOME/.local/state/inbox/feeds/` for an external Inbox app to display (`herdarchy-patrol.json`) |

The SQLite store is `state.sqlite3` in the state root of the machine's local target, created only by `herdarchy store init` under an exclusive lock. Its current schema is version 16 (`SchemaVersion = 16`) and uses migrations, `STRICT` tables and `CHECK` constraints. Ordinary commands refuse an older store as `schema_unsupported`; `herdarchy store migrate` backs up an older enrolled store before upgrading it. A newer store is refused as `schema_too_new`. Every store command checks file protection, SQLite header validity, and WAL mode through a read-only snapshot before opening read-write. See the [Store guide](/docs/guides/store/) for setup and recovery steps, and [Store Internals](/docs/architecture/store-internals/) for the exact protection, corruption and WAL checks.

## Patrol

`herdarchy patrol` is a non-LLM, one-pass check intended to run on a schedule (via `herdarchy service install --every 2m --remotes` or `herdarchy mail sweep --remotes --with-patrol`). It checks the local host and (by default, `--remotes=true`) enabled remote `herdr` hosts over SSH for transport/SSH errors, sign-in/auth expiration (`api_auth_expired`), API rate/quota/non-retrying errors (`api_error`), enforcer liveness (`enforcer_down`), configured Leads (`due_passed`, `stalled`, `invalid_due`), `blocked` agents, and leftover tabs (`leftover_tab`, `untracked_tabs`). Active findings are written to `herdarchy-patrol.json` and wake `meta` once per episode via `patrol_notices`. See the [Patrol guide](patrol.md).

## Enforcers and verification gates

Deterministic CLI gates backed by SQLite enforce operational rules instead of leaving them to prompts:

- **Evidence gate (`evidence`)**: Implementation roles cannot file `DONE` (in the Stop hook, `mail reply`, or `mail send --re`) without passing execution/PR/deploy/render evidence bound to the exact current HEAD SHA (or an explicit waiver).
- **Decision & approval gate (`decision`)**: User questions and approval asks refuse re-asking already-answered decisions unless `--supersede` is set, require passing PR evidence before merge asks, and bind approvals to the exact HEAD SHA (`decision check`). Merge approvals can only be recorded after a successful ask for the same HEAD.
- **Pre-action & lint gates (`gate bash`, `gate text`, `gate pre-push`)**: Check shell commands against orchestration and approval rules, enforce diff budgets including the pre-push added-line budget, and lint outbound text quality/denylists.
- **Worker policy (`worker spawn`)**: Enforce `[worker]` model/effort/permission defaults.
- **Tier, name and placement rules (`internal/policy`)**: Pure functions for role names (`lead-<project>`, `worker-<engine>-<task>`, at most 32 characters of `[a-z][a-z0-9_-]`), the project slug (from the origin repository name, else the directory name, or `--project`), and the workspace, tab and working directory of each tier. Two config keys feed them: `[naming.engines]` maps a model name or glob to an engine name (for example `"model-c-*" = "gamma"`; a model that matches nothing is refused), and `[hierarchy] mode` is `"warn"` (default) or `"enforce"`. `worker spawn` names and places roles with these rules.

## CLI shape (decided)

Commands take the form `herdarchy <resource> <action>` and accept `--json`. `--help` and argument errors never write files, databases or queues.

| Exit code | Meaning                                                               | Caller's response                                             |
| --------- | --------------------------------------------------------------------- | ------------------------------------------------------------- |
| 0         | Success                                                               | Read the output and continue                                  |
| 1         | Invocation, configuration, store or output error                      | Read the error and stop                                       |
| 2         | Deterministic gate refusal                                            | Fix the cause, then run again                                 |
| 75        | Temporary dependency failure or partial completion                    | Check state, then retry                                       |
| 76        | Mail waiter must restart after its executable or store schema changes | Let the Claude hook wake the session and start a fresh waiter |

`herdarchy mail hook wait` also exits 2 when it wakes an idle Claude Code session for unread mail.

## Decisions

### D-1: Who may start more agents (decided: A)

- **A (decided)**: the data model is a general parent-child tree (`roles`). Meta starts Leads and research or design Workers; a Lead starts Workers; a Worker starts nothing (`hierarchy_refused`, exit 2). Meta does not start implementation Workers and a Lead does not start another Lead. The full rule, its staged enforcement and the current state are in [D-9](#d-9-tiers-names-placement-and-lead-lifetime-decided-a).

### D-2: Messaging and completion (decided)

Local messaging between roles is stored in SQLite (`messages`) and delivered through agent hooks, never by typing message bodies into input boxes (see the [Mail guide](/docs/guides/mail/)):

- **Claude Code**: woken by its `wait` (`asyncRewake`) hook without touching the input box.
- **Codex and Antigravity**: neither supports `asyncRewake` and `herdr` itself is not modified, so idle or done sessions are woken with a short nudge that makes room for the Stop-hook mail and tells the agent to carry it out normally, using tools as needed. The nudge is sent only when the input is empty; message bodies still travel strictly through `--host codex` / `--host agy` hooks.
- **Cross-machine messaging (decided: SSH relay)**: zero remote daemons (compatible with systemd-less Docker containers). `mail send --machine <host>` relays asks over hardened SSH to the target host's local store, and `mail sweep --remotes` pulls replies and asks addressed to `meta` back to the coordinator idempotently.

### D-3: Command set (decided: A)

- **A (decided)**: few, atomic commands. `worker spawn` refuses spawns by Workers and places the role (`--implementation --repo --branch` creates a dedicated Git worktree workspace; a Lead opens in its repository's main workspace; any other Worker opens a tab in its parent's workspace; see [D-9](#d-9-tiers-names-placement-and-lead-lifetime-decided-a)), starts the agent, records the hierarchy, and optionally files the initial ask (`--ask` / `--prompt-file`). `worker list --tree` shows the tree; `worker collect` verifies completion and cleanliness.

### D-4: Handoff (decided: A)

- **A (decided)**: one `prepare → stage → commit | abort` state machine (`handoffs` table) for both a Lead changing agent engines and Meta's periodic rotation.
- Since a role is its `herdr` agent name, `commit` moves that name from the outgoing pane to the staged pane before the store rebind, and refuses while herdr reports the outgoing agent `working`, so a turn in progress is not split between two agents. An outgoing agent in state `unknown` passes, so a failover is not blocked by an agent herdr cannot classify. The outgoing agent cannot run `commit` itself: the incoming agent, the parent, or an operator shell does.

### D-5: Collect and cleanup (decided: A)

- **A (decided)**: `worker collect` handles normal completion with open-ask, active-child, and dirty-worktree guards; `cleanup --dry-run` (default) audits orphans and leftover tabs by risk tier (`low`, `medium`, `high`), `cleanup --apply` closes safe tracked leftover tabs and low/medium orphans, `--include-untracked` opts into closing untracked `done`/`idle` tabs, and high-risk tracked items (open asks, active children) require `--force`. `--force` never removes a worktree with uncommitted changes, in `worker collect` or `cleanup`.

### D-6: Where state lives (decided: A)

Settings and state follow XDG; herdr is the source of truth for terminal state; Herdarchy's SQLite store holds logical state, mail, evidence, decisions, enforcer events, and patrol notice episodes, while active findings are published to Inbox feeds. See [State and configuration](#state-and-configuration-decided-d-6-option-a).

### D-7: How it runs (decided: A)

- **A (decided)**: standalone CLI with no daemon. Agent hooks, including `wait`, and a scheduled LaunchAgent (`herdarchy service install --every 2m --remotes`) run it. An optional Herdr plugin forwards lifecycle events to it for tab labels, blocked-agent notices and workspace order.

### D-8: Lead failover (planned; not implemented)

This is the planned design for a Lead stopped by a limit it cannot clear by itself (for example a budget or rate limit that lasts hours). `herdarchy failover start` and `herdarchy failover return` are not implemented. If built, a temporary Lead running a different engine kind would take over the role until the limit clears. Agents and commands identify a role by the herdr agent name of the caller's pane, so taking over means moving that name, not only the store binding.

- **A (planned): a manual swap and return.** The approach uses a pilot-light standby, started only when needed.
  - **Start**: patrol and a configured probe would report the stop, its cause, and when it should clear. The user would approve each failover once. `failover start` would remove the name from the stopped Lead's pane first (the fence), split that pane, start the temporary Lead under the role name, and commit a D-4 handoff whose bundle carries open asks, children, and the stopped Lead's screen history. The stopped Lead would stay open but unnamed, so it could no longer send mail or spawn as the role.
  - **Return**: once the probe reports the limit clear on consecutive patrol passes, the temporary Lead would write return notes and the user would approve the return. `failover return` would hand the notes to the original Lead, move the name back only after the original Lead replies READY, and close the pane it created. If the original Lead does not answer, the handoff would be aborted and the temporary Lead would keep the role.
  - Nothing would switch automatically in either direction. A failover would not lift the limit for children that use the same blocked provider; the temporary Lead would keep conversation and decisions moving without replacing those workers.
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

**Status: built, with three gaps.** `worker adopt` keeps the agent's existing name and does not check it against the pattern for its tier; `role rename` checks only the name grammar; and Lead uniqueness is checked only on the machine that runs the command.

The rules for which tier may start which, where each tier runs and what it is called used to live in several places at once: Herdarchy's code, shell guards outside it, and prose. Each layer added the rule it could see from where it stood, so the rules disagreed. A Lead used to be placed like a non-implementation Worker, cleaned up like one, and refused by a guard written for Workers.

- **A (decided)**: Herdarchy is the single authority. The rules live in one policy package (`internal/policy`); which roles exist lives only in the store; herdr only executes. Herdarchy generates role names instead of taking them from the caller, and the places that start, rename, audit or gate a role follow the same policy.

Who may start whom:

| Parent | May start                                                                                                  |
| ------ | ---------------------------------------------------------------------------------------------------------- |
| User   | Meta (started by hand, then `worker adopt meta`)                                                           |
| Meta   | Leads; research or design Workers (no `--implementation`, in Meta's workspace). Not implementation Workers |
| Lead   | Workers (implementation, research, review). Not Leads                                                      |
| Worker | Nothing                                                                                                    |

Placement per tier:

| Tier                                    | Machine                                                                  | Workspace                                                                                                                                                                        | Tab                                                            | Working directory                                                      |
| --------------------------------------- | ------------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | -------------------------------------------------------------- | ---------------------------------------------------------------------- |
| Meta                                    | The coordinator                                                          | Meta's workspace                                                                                                                                                                 | First, alone                                                   | Meta's state directory, outside any Git checkout                       |
| Lead                                    | Where the project is worked on; one Lead per project across all machines | The repository's main workspace (`worktree.repo_root` matches, `is_linked_worktree` is false); created if missing; refused with a request for `--workspace` if there are several | First, alone; other panes move to a new tab and are not closed | `$XDG_STATE_HOME/herdarchy/leads/<project>` (outside Git, mode 0700)   |
| Planned Lead stand-in during a failover | Same as the Lead                                                         | Same                                                                                                                                                                             | Splits the Lead's tab                                          | Same as the Lead, taken from the policy                                |
| Implementation Worker                   | Same as its Lead                                                         | Its own linked Git worktree workspace                                                                                                                                            | First                                                          | That worktree                                                          |
| Research or review Worker               | Same as its parent                                                       | The parent's workspace                                                                                                                                                           | New tab                                                        | The parent's directory; a `--cwd` inside a Git working tree is refused |

A Lead does not run in the main checkout. With its directory outside the repository, the rule "an agent inside a Git working tree runs in a linked worktree" holds with no exception for Leads, and editing the main checkout needs an explicit absolute path. Per-engine deny rules cannot give the same guarantee, because they do not bound writes made through a shell.

Names:

| Tier   | Name                                                           | How it is formed                                                                                                                                                                                   |
| ------ | -------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Meta   | `meta`                                                         | Reserved; never changes                                                                                                                                                                            |
| Lead   | `lead-<project>`, for example `lead-example`                   | `<project>` is the origin repository name, lowercased, with characters outside `[a-z0-9-]` replaced by `-`, at most 27 characters. Without an origin, the directory name. `--project` overrides it |
| Worker | `worker-<engine>-<task>`, for example `worker-codex-fix-login` | `<engine>` comes from the model through `[naming.engines]` in configuration; `<task>` is a short name passed with `--task`. At most 32 characters in all                                           |

- Every name fits herdr's grammar `[a-z][a-z0-9_-]{0,31}`. The store accepts a wider grammar, so older names stay readable as history.
- A Lead name carries no engine, so switching a Lead's engine keeps its name. A Worker name carries its engine; when its model maps to a different engine, the next hook or mail sweep renames the role automatically, unless the target name is already taken or the role has an open handoff.
- If the engine cannot be determined, spawn refuses and asks for `--engine` instead of guessing.
- Lead names are unique per project across all machines; Worker names are unique per machine, like herdr's.

Lead lifetime: a Lead is long-lived. `cleanup` and `mail sweep --auto-cleanup` do not close it, and patrol does not report it as `leftover_tab`; only an explicit `worker collect` ends it. An existing agent gets its policy name through `herdarchy role rename`, which changes the herdr name and the store records in one step; renames run with approval for each machine.

Where the policy is enforced:

- `worker spawn` generates the name, and checks the tier rule and placement before it creates anything in herdr. It refuses with exit 2 (`name_policy`, `hierarchy_refused`, `placement_refused`). `role rename` refuses a name outside the grammar in the same way.
- The mail hooks report a named agent that has no role record. In `enforce` mode they refuse it as `unregistered_role`.
- `gate bash` refuses an agent's direct `herdr agent start` and names the Herdarchy command to use instead. In `enforce` mode it also refuses `herdr agent rename`, `tab create`, `workspace create`, `workspace rename` and `pane move` to another workspace.
- Patrol reports `misnamed`, `misplaced` and `unregistered` agents.

Enforcement is staged through `[hierarchy] mode = "warn" | "enforce"` in `herdarchy.toml`; the default is `warn`. In both modes a newly spawned role gets its policy name. The mode decides what happens when Meta starts an implementation Worker, a Lead starts a Lead, a Lead is adopted in Meta's workspace, or an unregistered agent runs a mail hook: `warn` prints a warning and proceeds, `enforce` refuses. Agents already running are never moved or restarted to fit the rules. Patrol reports them, and they are fixed at their next handoff (a Lead) or collect (a Worker). Turn on `enforce` once every machine reports no misnamed or unregistered roles.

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
