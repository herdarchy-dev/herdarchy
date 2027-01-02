# Herdarchy Design

## Purpose

Running several coding agents at once requires more than a terminal multiplexer. An orchestration layer must assign tasks, verify delivery, detect stalled agents, collect finished work, arrange independent review, bind approvals to exact commit SHAs, and clean up afterward. When these rules live in long prompts, ad hoc scripts, and scattered hooks, they drift apart and fail silently.

Herdarchy moves the deterministic parts of multi-agent orchestration into a single CLI. Its architecture follows one separation of concerns:

> **LLM decides. Herdarchy enforces. herdr executes.**

## Roles

Herdarchy organizes every session into a five-role hierarchy with distinct responsibilities.

| Role             | Responsibility                                                                                                          |
| ---------------- | ----------------------------------------------------------------------------------------------------------------------- |
| User             | Sets requirements; gives final approval for scope changes, merges, config changes, deletions, and paid jobs             |
| Meta             | Oversees all projects and machines; handles symptoms reported by patrol; relays messages verbatim; owns the task tree   |
| Lead (Task Lead) | Plans one project, splits it into tasks, delegates to Workers, collects and checks results, arranges independent review |
| Worker           | Researches, implements, tests, or drafts in its own environment; writes to GitHub only after approval                   |
| Reviewer         | Performs a one-shot, read-only check with no history of the work; returns `ACCEPT` or `REJECT`                          |

Communication normally flows through `User → Meta → Lead → Worker`. The User may also talk to a Lead directly; a direct thread stays between the two, and Meta neither copies nor takes over that conversation.

Who may start whom, where each tier runs, and how roles are named are defined in [Tiers, names, placement, and lead lifetime](#d-9-tiers-names-placement-and-lead-lifetime). Each tier has a default terminal placement:

| Tier                      | Placement                                                                                     |
| ------------------------- | --------------------------------------------------------------------------------------------- |
| Meta                      | First role tab in its workspace, outside any Git checkout      |
| Lead                      | After Meta and earlier Leads, in its main workspace and Lead directory outside the checkout  |
| Implementation Worker     | Its own linked Git worktree workspace                                                         |
| Research or review Worker | A new tab in its parent's workspace                                                           |

## Layers

Responsibilities are divided across four layers so terminal mechanics, deterministic enforcement, short operational instructions, and judgment never overlap.

| Layer     | Owns                                                                                                                                                                 | Does not own                                                                         |
| --------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------ |
| herdr     | Terminals, workspaces, tabs, panes; starting agents; agent state; sending prompts; Git worktrees                                                                     | Hierarchy, receipt checks, review gates, handoff, any judgment                       |
| Herdarchy | Parent-child hierarchy, delegation with receipt checks, messaging contracts, handoff, lifecycle, review and SHA checks, cross-machine patrol, recovery, safe cleanup | Re-implementing terminals or worktrees; judging task content                         |
| Skills    | Short instructions: a few working principles and how to call `herdarchy`                                                                                             | Scripts, hooks, accumulated exceptions                                               |
| LLM       | Splitting tasks, writing briefs, design decisions, judging results and reviews, explaining to the User                                                               | Waiting for empty input, retrying receipts, comparing SHAs, checking deletion safety |

## Non-goals

Past operation showed that the following mechanisms caused more harm than they prevented, so Herdarchy deliberately excludes them:

- **Unbounded turn-continuation hooks.** The mail `Stop` hook blocks a turn only within its first 8 Stops, which Claude Code always honors. For a single ask, the hook blocks a non-Meta role at most twice: once to show the ask and once to request a verdict. Meta's turn blocks at each Stop with unread waking mail, showing all of it at once, up to the same 8-Stop ceiling.
- **Synchronous LLM calls inside hooks.** Gates are fast, deterministic checks.
- **Idle-screen alerts for Leads.** Patrol reports actionable symptoms only: a passed or invalid `due`, a Lead that is idle, done, or blocked with nothing to wait for, a Lead name with no live agent, blocked agents, and unreachable hosts.
- **Screen-scraping for restarts or safety checks.** Role ownership, lifecycle state, and tab labels come from structured APIs and explicit state machines, never from screen text or tab titles.
- **Silent background garbage collection.** Cleanup is an explicit command protected by safety checks.
- **Custom shell-parsing or length-limit hooks.** Preflight checks live in the CLI and in standard tools.
- **An external UI as the source of truth.** An external UI may display Herdarchy's state through an optional one-way adapter, never own it.

The mail `Stop` hook blocks at all only so Herdarchy can deliver mail without typing into the agent's input box and can file the turn's final message on the ask shown to that turn. Non-waking mail waits until the agent's next turn. See the [Mail guide](../site/content/docs/guides/mail.md) for the user workflow and [Mail Internals](mail.md) for the hook state machine.

## State and configuration

Configuration files live under `$XDG_CONFIG_HOME/herdarchy/` and split shared defaults from machine-specific values:

- `herdarchy.toml` holds general settings, such as patrol's `due_token` and `no_waiter_after`.
- `private.toml` overrides `herdarchy.toml` with environment-specific values, including agent names and deployment tables. The public codebase contains no defaults for environment-specific values.
- Deployment tables, which select the machine's local store, are read only from `private.toml`.
- Named review profiles are also private: `[review.profiles.<name>]` selects a complete `agy`, `codex`, or `claude` configuration for `herdarchy review --profile <name>`. It replaces the matching `[review.<backend>]` block; review-wide limits still apply. Codex's `[review.codex].profile` selects a native Codex config profile when no Herdarchy profile is selected.
- An `agy` review profile can set `use_host_auth = true` (default `false`) to link only `.gemini/antigravity-unified-session` and `Library/Keychains` from the caller's `HOME` into the temporary reviewer `HOME`. `HOME` and both XDG directories stay temporary, keeping global rules and skills hidden. This opt-in works only on macOS and fails before launching `agy` if either path is unavailable; `[review.agy]` does not accept this field.

Runtime state lives under `$XDG_STATE_HOME/herdarchy/`, with one authoritative source of truth for each class of data:

| Information                                                                                                                                                           | Source of truth                                                                                                                 |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| Workspaces, tabs, panes, agent state                                                                                                                                  | `herdr` on each machine; patrol, the mail commands, and the mail sweep read it live                                             |
| A Lead's next due time                                                                                                                                                | The Lead's pane metadata (`due` token)                                                                                          |
| Task tree, open blockers, parent-child links with machine ID, handoff transactions, evidence, HEAD-bound decisions/approvals, enforcer events, patrol episode notices | Herdarchy's SQLite store (WAL mode)                                                                                             |
| Mail between roles, and each role's agent session and turn                                                                                                            | Herdarchy's SQLite store                                                                                                        |
| Active patrol findings for human visibility                                                                                                                           | Optional local JSON feed under `$HOME/.local/state/inbox/feeds/` for an external Inbox app to display (`herdarchy-patrol.json`) |

The SQLite store is `state.sqlite3` inside the local target's state root, created exclusively by `herdarchy store init` under an exclusive lock. The store uses schema version 22 (`SchemaVersion = 22`), with explicit migrations, `STRICT` tables, and `CHECK` constraints. Ordinary commands reject an older store with `schema_unsupported` until `herdarchy store migrate` backs it up and upgrades it, and they reject a newer store with `schema_too_new`. Dependency-gated asks remain `waiting` until each prerequisite is satisfied; only then are they sent and their recipients eligible for a wake. Slot providers release eligible asks in message order across Leads, subject to active engine or profile capacity.

`mail sweep` also prunes expired local policy overrides and records each expiry in the store's append-only policy override event ledger.

Before opening `state.sqlite3` read-write, every store command validates file permissions, SQLite header integrity, and WAL mode through a read-only check. See the [Store guide](../site/content/docs/guides/store.md) for setup and recovery steps, and [Store Internals](store.md) for the exact protection, corruption, and WAL checks.

## Patrol

`herdarchy patrol` is a non-LLM, single-pass health check designed to run on a schedule via `herdarchy service install --every 2m --remotes` or `herdarchy mail sweep --remotes --with-patrol`. By default (`--remotes=true`), patrol inspects the local host and all enabled remote `herdr` hosts over SSH for transport and SSH errors, sign-in expiration (`api_auth_expired`), API rate/quota/non-retrying errors (`api_error`), enforcer liveness (`enforcer_down`), Lead health (`due_passed`, `stalled`, `invalid_due`, `lead_stale`), `blocked` agents, and leftover tabs (`leftover_tab`, `untracked_tabs`).

Active findings, with exact codes, are written to `herdarchy-patrol.json` for human visibility. Patrol resolves rows only after a full inspection finds the problem gone, or a successful listing shows the remote machine was removed. Newly opened SSH connection episodes share one waking note per pass while retaining one `patrol_notices` row per machine; other episodes wake `meta` once each. See the [Patrol guide](patrol.md) for finding definitions and wake behavior.

## Enforcers and verification gates

Herdarchy enforces operational rules through deterministic CLI gates backed by SQLite rather than relying on prompt compliance:

- **Evidence gate (`evidence`)**: Implementation roles cannot file `DONE`—via the `Stop` hook, `mail reply`, or `mail send --re`—without passing execution, PR, deploy, or render evidence bound to the exact current HEAD SHA (or an explicit waiver).
- **Cross-family review (`review`)**: Private `[review].require_different_family` (false by default) refuses `herdarchy review` when an active role on the resolved worktree (or the caller Worker if none owns it) or an exact-address `Co-authored-by` trailer since the merge base identifies the same reviewer family (`noreply@openai.com` = `codex`, `noreply@anthropic.com` = `claude`, `noreply@google.com` and `antigravity@google.com` = `agy`). When enabled, `review check`, pre-push, public PR creation and merge gates, and merge `decision ask` apply the same check to stored reviews, including range-diff carry-over, using the current HEAD's target merge base. Missing or unrecognized reviewer/implementer families and unreadable store or Git ranges refuse the review. A missing trailer is tolerated when another source identifies a family; a false or missing trailer is caught only while the implementing role is active. `agy` is one family across models. Private `[review].profile_order` selects the first eligible named profile when no backend or profile is supplied. Active cooldowns skip automatic selection; a classified usage limit adds a 30-minute cooldown before review tries remaining profiles. Explicit `--profile` runs even while paused with a stderr note; other failures and explicit flags stop fallback.
- **Review rejection pause (`review`)**: After three consecutive `REJECT` reviews on one branch, an active role with a parent cannot review again until that parent sends it an ask or reply. The role ends its turn with `QUESTION:` to the parent, summarizing repeated findings and another approach. Workflow roles remain subject to their configured limit too; whichever limit is reached first stops review.
- **Derived workflow gate (`workflow`)**: `worker spawn --workflow` opts a role into implementation and review stages derived from current-HEAD evidence, the latest valid review, PR checks, and merge approval. A bounded run of `REJECT` reviews wakes the parent for direction; `tree show` displays the stage, rework count, dependencies, asks, and bottlenecks in text or as Mermaid and DOT graphs. Dependency edges point from prerequisites to waiting items and show `waiting`, `stale`, `failed`, or `satisfied`; graph labels include downstream `blocks=N` counts. Stages are not persisted, so a new HEAD rewinds the workflow automatically.
- **Decision and approval gate (`decision`)**: Question and approval asks refuse to re-ask already-answered decisions unless `--supersede` is set, require passing PR evidence before merge asks, and bind approvals to the exact HEAD SHA (`decision check`). Merge approvals can be recorded only after a successful ask for the same HEAD.
- **Prerequisite gate (`dep`)**: `DONE`, a worker's review checks (`review check`, `gate pre-push`, `gh pr create`), and `decision ask|record|check` exit `2` with `dep_unsatisfied` while an upstream prerequisite is unsatisfied, and with `dep_stale` when one changed after the evidence, review, or decision recorded its fingerprint. `decision ask --after` binds prerequisite edges in the same transaction; `dep check` and `dep list --stale` inspect current validity. `evidence run` still succeeds while a prerequisite is pending, but that evidence must be recorded again once it is satisfied. A denial is always recorded, and ordinary commands in `gate bash` never read dependencies.
- **Pre-action and lint gates (`gate bash`, `gate text`, `gate pre-push`)**: Check shell commands against orchestration and approval rules, refuse long foreground sleep waits for Meta and Lead roles, enforce diff budgets including the pre-push added-line budget, and lint outbound text for quality and denylist violations.
- **Auto-merge gate (`[gate.auto_merge]`)**: Disabled unless `repos` opts repositories in; `deny_paths` uses repo-relative slash paths with Go `path.Match` syntax per segment and a complete `**` segment matching zero or more segments; `max_changed_lines` defaults to 400 (`0` disables it), and code files require passing exact-HEAD run evidence by default.
- **Worker policy (`worker spawn`, `handoff spawn`)**: Enforces `[worker]` model, effort, and permission defaults. Profile launch values are not checked against these defaults, and profiles do not inject defaults into the launched arguments. Caller-supplied `AGENT_ARGS` are checked against the defaults and need `--allow-policy-override` to differ.
- **Named launch profiles (`worker spawn`, `handoff spawn`)**: Private `[spawn.profiles.<name>]` entries require an agent kind and replace the matching `[spawn.<kind>]` launch settings. `require_explicit` prevents automatic selection while preserving explicit `--profile` use. With neither `--profile` nor `--kind`, `worker_profile_order` and `lead_profile_order` choose the first tier-eligible profile that is not explicit-only or paused; Lead order entries must use an allowed Lead kind. For `worker spawn`, an explicitly selected paused profile runs with a stderr notice, and an order with no eligible profiles refuses before launch side effects. An optional absolute executable `launcher` is shell-quoted and receives the same ordered arguments as a normal start. Herdarchy checks that it is executable before launch side effects, waits for the expected kind to become ready in that pane, and assigns the role or temporary handoff name before recording role state. Because Herdr can set but not remove variables on a new tab, a profile's `unset_env` is applied with `unset` in the ready pane shell before the agent starts. Profile kind inference precedes `lead_default_kind`; explicit kind mismatches and unknown profile names are refused before launch side effects. `skip_tier_args` opts a profile out of Lead/meta arguments.
- **Tier launch arguments (`spawn.tier_args`)**: Lead and meta launches receive kind-specific arguments between launch `extra_args` and caller arguments; `{role}` expands to the role name. Workers do not receive them. Patrol `launch_drift` ignores `tier_args`, so model and effort values belong in `extra_args`.
- **Workspace pre-trust (`spawn.trusted_roots`)**: When a launch CWD is within an opt-in private root, Herdarchy pre-trusts that project for Agy and Claude, or adds a per-session trust override for Codex. It applies to consultation, worker, and handoff launches; empty roots and paths outside them cause no trust-setting changes. Hook and MCP trust remains under each agent's normal controls.
- **Tier, name, and placement rules (`internal/policy`)**: Pure functions validate role names (`lead-<project>` and `worker-<engine>-<task>`, up to 32 characters matching `[a-z][a-z0-9_-]`), derive the project slug (from the origin repository name, falling back to the directory name or `--project`), and compute each tier's workspace, tab, and working directory. Two config keys drive these rules: `[naming.engines]` maps a model name or glob to an engine name (for example `"model-c-*" = "gamma"`, refusing unmatched models), and `[hierarchy] mode` selects `"warn"` (default) or `"enforce"`. `worker spawn` applies these rules to name and place every new role.

## CLI shape

Commands follow `herdarchy <resource> <action>` and accept `--json`; `plan apply` validates the DAG first and stores messages and edges in one transaction without a schema migration. Help and argument errors never write files, databases, or queues.

| Exit code | Meaning                                                               | Caller's response                                             |
| --------- | --------------------------------------------------------------------- | ------------------------------------------------------------- |
| 0         | Success                                                               | Read the output and continue                                  |
| 1         | Invocation, configuration, store, or output error                     | Read the error and stop                                       |
| 2         | Deterministic gate refusal                                            | Fix the cause, then run again                                 |
| 75        | Temporary dependency failure or partial completion                    | Check state, then retry                                       |
| 76        | Mail waiter must restart after its executable or store schema changes | Let the Claude hook wake the session and start a fresh waiter |

`herdarchy mail hook wait` also exits with code `2` when waking an idle Claude Code session for unread mail.

## Decisions

The sections below record the architectural decisions that shape Herdarchy's hierarchy, messaging, lifecycle commands, handoffs, storage, execution model, and naming policy.

### D-1: Who may start more agents

The store models roles as a general parent-child tree in the `roles` table, while policy restricts which tier may spawn which. Meta may start Leads and research or design Workers, but not implementation Workers; a Lead may start Workers, but not another Lead; and a Worker may start nothing (`hierarchy_refused`, exit `2`). See [Tiers, names, placement, and lead lifetime](#d-9-tiers-names-placement-and-lead-lifetime) for the complete rule set and staged enforcement model.

### D-2: Messaging and completion

Local messaging between roles lives in the SQLite `messages` table and reaches agents strictly through lifecycle hooks rather than pasted input text (see the [Mail guide](../site/content/docs/guides/mail.md)):

- **Claude Code**: Woken by its `wait` (`asyncRewake`) hook without touching the terminal input box. If the session has lost its waiter, `mail sweep` falls back to the nudge below.
- **Codex and Antigravity**: Because neither host supports `asyncRewake` and `herdr` itself is unmodified, idle or done sessions are woken with a short nudge that makes room for the `Stop`-hook mail and tells the agent to carry it out normally, using tools as needed. Herdarchy sends the nudge only when the input box is confirmed empty; message bodies still travel strictly through `--host codex` and `--host agy` hooks.
- **Consultation handoffs**: A pane marked with `herdarchy-consult=1` can send asks and notes to `meta` or an active tracked role with `tab consult handoff`. Its stable `consult-<hash>` sender is derived from the pane ID, remains outside `roles`, and both message kinds wake the recipient.
  Untracked panes marked `herdarchy-consult=1` with their derived `consult-<hash>` name receive waking mail through the nudge and hook paths and can close replies or notes addressed to them.
- **Cross-machine messaging (SSH relay)**: Remote hosts run zero daemons, keeping Herdarchy compatible with systemd-less Docker containers. `mail send --machine <host>` relays asks over hardened SSH to the target host's local store; `--after` asks stay on the coordinator until ready. Stop hooks leave newly released asks queued for SSH; `dep eval` and `mail sweep` evaluate PR state and flush queued relays, and `mail sweep --remotes` idempotently pulls replies and `meta`-bound asks back to the coordinator.

`plan apply` expands reusable presets before validating the resulting DAG, then compiles the normalized steps into existing messages and dependency edges in one store transaction. The `pr-rollout` preset can include an optional rollout step; dependencies on its base ID resolve to the terminal expanded step. A step's optional `resource` adds a `slot:<resource>` prerequisite. JSON input rejects unknown fields and trailing values; `body_file` paths resolve relative to the manifest and cannot escape its directory. Text, Mermaid, and JSON output share the expanded, normalized steps, and reapplying an unchanged `plan_id` is a no-op. Preset expansion adds no schema or migration.

### D-3: Command set

Herdarchy exposes a small set of atomic lifecycle commands instead of low-level plumbing. `worker spawn` rejects spawns from Workers, applies tier placement rules (`--implementation --repo --branch` creates a dedicated Git worktree workspace, a Lead opens in its repository's main workspace, and any other Worker opens a tab in its parent's workspace; see [Tiers, names, placement, and lead lifetime](#d-9-tiers-names-placement-and-lead-lifetime)), starts the agent, records the parent-child link, and optionally files the initial ask via `--ask` or `--prompt-file`.

Inspection and teardown follow the same atomic design. `worker list --tree` displays the live hierarchy, and `worker collect` verifies task completion and worktree cleanliness before closing a role.

### D-4: Handoff

A single `prepare → stage → commit | abort` state machine in the `handoffs` table handles both Lead engine switches and Meta's periodic rotation.

Because `herdr` addresses a role by its agent name while Herdarchy resolves callers by the store's pane binding, `handoff commit` transfers that name from the outgoing pane to the staged pane before rebinding the store record. Commit refuses to run while `herdr` reports the outgoing agent as `working`, preventing an in-progress turn from splitting across two agents, while permitting `unknown` so failover is not blocked when `herdr` cannot classify the outgoing agent. The outgoing agent cannot commit its own handoff; the incoming agent, the parent role, or an operator shell must run `commit`.

After the store rebind and role-tab arrangement, commit re-queries Herdr for the outgoing pane's current tab. It closes the tab only when that tab contains only the outgoing pane; otherwise it closes just that pane. `--keep-old` preserves the outgoing pane. A failed close verification returns an error after the role binding has committed.
Arrangement matches active local Meta and Lead `pane_id` values against live panes, then moves whole tabs to put Meta and Leads first while preserving their current order and every other tab's order. A handoff counts its incoming pane and excludes its outgoing pane. Stored `tab_id` values do not determine role placement.

### D-5: Collect and cleanup

Normal teardown and orphan recovery are split into two explicit commands with strict safety guards:

- **Normal completion (`worker collect`)**: Verifies that no open asks, active children, or uncommitted worktree changes remain before closing a finished role.
- **Orphan and leftover audit (`cleanup`)**: `cleanup --dry-run` (the default) classifies orphaned roles and leftover tabs into `low`, `medium`, and `high` risk tiers. `cleanup --apply` closes safe tracked leftover tabs and `low`/`medium` orphans, `--include-untracked` opts into closing untracked `done`/`idle` tabs, and `high`-risk tracked items (open asks or active children) require `--force`.
- **Dirty-worktree invariant**: Neither `worker collect --force` nor `cleanup --apply --force` ever removes a worktree with uncommitted changes.
- **Open-PR invariant**: `cleanup` never removes an implementation worktree with a confirmed open pull request, even with `--force`, and needs `--force` when it cannot confirm the merge. Only an explicit `worker collect` discards such a worktree.
- **Caller scope**: A Lead's `cleanup` covers only its descendants and its own workspace unless it passes `--all`. Workers cannot apply cleanup. Meta, a shell outside `herdr`, and `mail sweep --auto-cleanup` cover every role.

### D-6: Where state lives

Configuration and runtime state follow XDG directories. `herdr` remains the source of truth for terminal state, while Herdarchy's SQLite store owns logical state, mail, evidence, decisions, enforcer events, and patrol notice episodes, and active findings are exported to local Inbox feeds. See [State and configuration](#state-and-configuration) for exact paths and ownership.

### D-7: How it runs

Herdarchy runs as a standalone CLI with no long-lived daemon. Agent lifecycle hooks (including `wait`) and a scheduled macOS LaunchAgent (`herdarchy service install --every 2m --remotes`) drive all background work. An optional Herdr plugin forwards lifecycle events to Herdarchy for tab labels, blocked-agent notices, and workspace ordering.

### D-8: Lead failover (planned; not implemented)

This section describes the planned design for recovering a Lead stopped by a long-lived external limit, such as a multi-hour budget or rate limit. `herdarchy failover start` and `herdarchy failover return` are not implemented. If built, a temporary Lead running a different engine kind would assume the role until the limit clears. Because `herdr` addresses a role by its agent name and callers resolve through the store's pane binding, taking over requires moving both.

The planned design uses a manual swap-and-return workflow with a pilot-light standby started only when needed:

- **Start**: Patrol and a configured probe report the stop, its cause, and its expected clear time, and the User approves each failover once. `failover start` first removes the role name from the stopped Lead's pane (acting as a fence), splits that pane, starts the temporary Lead under the role name, and commits a [Handoff](#d-4-handoff) whose bundle carries open asks, children, and the stopped Lead's screen history. The stopped Lead stays open but unnamed, preventing it from sending mail or spawning under the role.
- **Return**: Once the probe reports the limit clear across consecutive patrol passes, the temporary Lead writes return notes and the User approves the return. `failover return` passes the notes to the original Lead, transfers the role name back only after the original Lead replies `READY`, and closes the temporary pane. If the original Lead does not respond, the handoff aborts and the temporary Lead keeps the role.
- **Scope limits**: Neither direction switches automatically. Failover does not lift the limit for child Workers that depend on the same blocked provider; the temporary Lead keeps coordination and decisions moving without replacing those Workers.

Rejected alternatives:

- **Deputy child under the stopped Lead**: Because the role name does not move, child replies and Meta's asks still route to the stopped Lead, preventing the deputy from performing core Lead coordination.
- **Always-on warm standby per Lead**: A warm standby maintains fresh context, but every Lead on every machine pays continuously for an idle standby and per-turn synchronization, and health-check-triggered switching acts on false positives.
- **Replace the engine in the same pane**: Replacing the process in place avoids moving the role name, but stopping the original process discards its running state and part of its context on return, and prevents viewing both Leads side by side. Restarting the original Lead from its saved conversation is retained inside the planned design as a recovery path when the original pane has closed.

Precedents:

- Patroni [switchover and failover](https://patroni.github.io/latest/rest_api.html): failover replaces an unhealthy leader; switchover requires a healthy one. Start is a failover, return is a switchover.
- AWS [Disaster recovery options in the cloud](https://docs.aws.amazon.com/whitepapers/latest/disaster-recovery-workloads-on-aws/disaster-recovery-options-in-the-cloud.html): pilot light versus warm standby, and caution with automatic failover on health checks.
- Martin Kleppmann, [How to do distributed locking](https://martin.kleppmann.com/2016/02/08/how-to-do-distributed-locking.html): a paused holder may act after its lease expires; the resource must check a fencing token.
- ClusterLabs [Pacemaker Explained: Resources](https://clusterlabs.org/projects/pacemaker/doc/2.1/Pacemaker_Explained/html/resources.html): `requires=fencing` before starting a resource elsewhere, and `resource-stickiness` against moving it back automatically.
- Google SRE book, [Managing Incidents](https://sre.google/sre-book/managing-incidents/): explicit handover of command, confirmed by the incoming owner.
- kubernetes/client-go [leaderelection.go](https://github.com/kubernetes/client-go/blob/master/tools/leaderelection/leaderelection.go): leader election alone does not guarantee a single acting leader.

### D-9: Tiers, names, placement, and lead lifetime

**Status: built, with three gaps.** `worker adopt` keeps the agent's existing name and does not check it against the pattern for its tier; `role rename` checks only the name grammar; and Lead uniqueness is checked only on the machine that runs the command.

Historically, rules governing which tier could start which, where each tier ran, and how roles were named were split across Herdarchy code, external shell guards, and prose. Each layer encoded only its local view, so the rules diverged: a Lead could be placed like a non-implementation Worker, cleaned up like one, and rejected by a guard written for Workers.

Herdarchy is now the single authority for hierarchy, naming, and placement. All rules live in one policy package (`internal/policy`), tracked role membership lives exclusively in the SQLite store, and `herdr` only executes terminal operations. Herdarchy generates role names instead of accepting arbitrary caller-supplied names, and every entry point that starts, renames, audits, or gates a role consults the same policy.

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
| Lead                                    | Where the project is worked on; one Lead per project across all machines | The repository's main workspace (`worktree.repo_root` matches, `is_linked_worktree` is false); created if missing; refused with a request for `--workspace` if there are several | After Meta; active Leads retain order                          | `$XDG_STATE_HOME/herdarchy/leads/<project>` (outside Git, mode 0700)   |
| Planned Lead stand-in during a failover | Same as the Lead                                                         | Same                                                                                                                                                                             | Splits the Lead's tab                                          | Same as the Lead, taken from the policy                                |
| Implementation Worker                   | Same as its Lead                                                         | Its own linked Git worktree workspace                                                                                                                                            | First                                                          | That worktree                                                          |
| Research or review Worker               | Same as its parent                                                       | The parent's workspace                                                                                                                                                           | New tab                                                        | The parent's directory; a `--cwd` inside a Git working tree is refused |
A Lead never runs inside the main Git checkout. Placing its working directory outside the repository preserves the invariant that any agent inside a Git working tree runs in a linked worktree, and forces edits to the main checkout to use explicit absolute paths. Per-engine edit-deny rules cannot provide the same guarantee because they do not restrict writes performed through shell commands.

Role naming rules:

| Tier   | Name                                                           | How it is formed                                                                                                                                                                                   |
| ------ | -------------------------------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Meta   | `meta`                                                         | Reserved; never changes                                                                                                                                                                            |
| Lead   | `lead-<project>`, for example `lead-example`                   | `<project>` is the origin repository name, lowercased, with characters outside `[a-z0-9-]` replaced by `-`, at most 27 characters. Without an origin, the directory name. `--project` overrides it |
| Worker | `worker-<engine>-<task>`, for example `worker-codex-fix-login` | `<engine>` comes from the model through `[naming.engines]` in configuration; `<task>` is a short name passed with `--task`. At most 32 characters in all                                           |

Additional naming constraints apply across tiers:

- Every generated name matches `herdr`'s grammar `[a-z][a-z0-9_-]{0,31}`. The store accepts a wider grammar so older names remain readable in history.
- Lead names omit the engine, so switching a Lead's engine preserves its role name. Worker names include the engine; if a Worker's model maps to a different engine, the next hook or mail sweep renames the role automatically unless the target name is already taken or the role has an open handoff.
- If the engine cannot be determined from the model, `worker spawn` refuses and asks for `--engine` rather than guessing.
- Lead names are unique per project across all machines; Worker names are unique per machine, matching `herdr`.

A Lead is long-lived. Neither `cleanup` nor `mail sweep --auto-cleanup` closes a Lead, and patrol never reports one as `leftover_tab`; only an explicit `worker collect` ends it. Existing agents receive policy-compliant names through `herdarchy role rename`, which updates the `herdr` agent name and store records atomically; renames run with approval per machine.

Meta and Lead engines use tier-specific allowlists in private `[spawn]` config. Both lists default to `agy` and `claude`, so `codex` requires an explicit addition. Config loading rejects empty lists, unknown engine names, and a `lead_default_kind` that is not allowed for Leads. `worker spawn --as lead`, `handoff prepare`, and `handoff spawn` refuse a disallowed engine with exit `2` (`policy_refused`); `handoff spawn` rechecks the allowlist in case it changed after prepare. Patrol reports live engine drift as `disallowed_engine`, and `status --enforcers` applies the same live check, falling back to the recorded engine of pane-bound roles when `herdr` is unavailable.

`worker spawn` checks active `max_concurrent:<kind>` overrides and, for a named spawn profile, its effective profile cap before creating a pane or worktree. A runtime `max_concurrent:profile:<name>` override takes precedence over `[spawn.profiles.<name>].max_concurrent`; both engine and profile limits apply, and zero refuses every matching spawn. Engine limits count active local Worker roles of that kind. Profile limits count all active local roles recorded with that spawn profile. Slot queues use the same limits and counts; mail and policy writes, dependency evaluation, plan apply, sweep, and collect re-evaluate eligible asks transactionally.

Patrol's `launch_drift` check accepts the configured per-kind launch policy or any `spawn.profiles` entry of the same kind whose model and effort match the live process. Unset profile values match only when the process has no corresponding argument. A per-kind launch with neither model nor effort retains the existing no-finding behavior.

Five enforcement points apply the policy:

- `worker spawn` generates the role name and validates tier, engine, and placement rules before creating anything in `herdr`, refusing violations with exit `2` (`name_policy`, `hierarchy_refused`, `placement_refused`, `policy_refused`). `role rename` validates name grammar the same way.
- Handoff prepare and spawn check the replacement engine against the target role's tier allowlist and refuse violations with exit `2` (`policy_refused`).
- `handoff recover --role ROLE` sends Escape only when the bottom 50 nonblank visible pane lines contain both quota modal cues, confirms dismissal before an optional `--nudge`, and `handoff spawn` resumes same-engine `agy` sessions unless `--fresh-session` or an explicit resume/continue argument is supplied.
- Mail hooks detect named agents that lack a store role record and refuse them in `enforce` mode with `unregistered_role`.
- `gate bash` blocks direct `herdr agent start` calls and points callers to the corresponding Herdarchy command. In `enforce` mode, `gate bash` also blocks `herdr agent rename`, `tab create`, `workspace create`, `workspace rename`, and `pane move` across workspaces, and refuses commit-creating git commands and `git push` from Leads.
- Patrol reports `misnamed`, `misplaced`, `unregistered`, and `disallowed_engine` roles. `status --enforcers` exposes the same engine policy drift.

Rollout is staged through `[hierarchy] mode = "warn" | "enforce"` in `herdarchy.toml` (default `"warn"`). Newly spawned roles always receive policy names in both modes, while the mode governs what happens when Meta starts an implementation Worker, a Lead starts another Lead, a Lead is adopted inside Meta's workspace, or an unregistered agent runs a mail hook: `warn` logs a warning and continues, whereas `enforce` refuses. Running agents are never moved or restarted to satisfy policy; patrol flags them so they are corrected at their next handoff (for Leads) or collect (for Workers). Switch to `enforce` once every machine reports zero misnamed or unregistered roles.

Rejected alternatives:

- **Extend the shell guards**: Adding tier and naming rules to the shell-command guard misses placements performed directly by Herdarchy (spawn, handoff, failover) and still requires querying the Herdarchy store for tier data.
- **Declarative tree file**: Declaring each project's machine, repository, and engine in a file fails because Workers are short-lived, splits authority between the file and the SQLite store, and would require restarting running agents to reconcile drift—violating the non-goals. Declaring Leads alone remains a possible future extension.
- **Rules in prose**: Documenting placement and naming rules in prose and skills is how the layers originally drifted apart.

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
