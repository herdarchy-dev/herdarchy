# Commands

Every `herdarchy` command and subcommand in one view.

## Command tree

Commands marked `[internal]` are invoked by agent hooks or cross-host SSH orchestration rather than typed directly.

```text
herdarchy
├── store                     Local SQLite store setup (docs/store.md)
│   └── init                  Initialize the local store for deployment.local_target
├── status                    Show store ID, machine ID, and coverage (docs/store.md)
│
├── worker                    Manage the Meta -> Lead -> Worker hierarchy
│   ├── spawn                 Spawn a Worker or sub-Lead (tab or --implementation worktree)
│   ├── list                  List tracked roles and live herdr state (--tree, --all)
│   └── collect               Collect a finished role after safety checks (--close, --remove-worktree)
├── cleanup                   Audit and clean up orphaned roles and worktrees (--dry-run, --apply, --force)
│
├── mail                      Store-backed messaging between roles (docs/mail.md)
│   ├── send                  Send an ask, note, or --re reply/close (local or --machine SSH)
│   ├── forward               Forward an open ask or forward up the chain
│   ├── reply                 Reply to an open ask or forward (relays down forwarded chains)
│   ├── close                 Close an open message with a reason
│   ├── sweep                 Write unhandled mail to Inbox feeds (--remotes, --with-patrol)
│   ├── sync-remotes          Flush outbound relays and pull meta-bound mail over SSH
│   ├── hook                  Agent lifecycle hooks (--host claude|codex|agy)  [internal]
│   │   ├── start             SessionStart: record session, show replies and notes
│   │   ├── prompt            UserPromptSubmit / PreInvocation: start turn, show replies and notes
│   │   ├── stop              Stop: file turn verdict or show mail and one ask
│   │   ├── stopfailure       StopFailure: end turn, wake asker with API error
│   │   ├── interrupt         Interrupt: end turn, send quiet note to asker
│   │   ├── model-request     PostModelRequest (Codex): note a failed request
│   │   └── wait              asyncRewake (Claude): wake idle session for waking mail
│   ├── receive-relay         Ingest an inbound SSH relay payload              [internal]
│   ├── export-relay          Export unread meta-bound mail for SSH pull sync  [internal]
│   └── ack-relay             Acknowledge exported mail after coordinator sync [internal]
│
├── patrol                    Check Leads, blocked agents, and infra stops (docs/patrol.md)
│                             (--remotes, --dry-run, --every; --local-snapshot [internal])
│
├── handoff                   Transactional role handoffs (Meta rotation & Lead engine switching)
│   ├── prepare               Snapshot role state and open asks (state=preparing)
│   ├── stage                 Verify replacement pane is live with target kind (state=staged)
│   ├── commit                Atomically rebind role to replacement pane (state=committed)
│   ├── abort                 Cancel a preparing or staged handoff
│   └── status                Show open (or --all) handoff records
│
└── service                   macOS LaunchAgent for periodic mail sweep + patrol
    ├── install               Install and load LaunchAgent (--every, --remotes, --patrol)
    ├── uninstall             Unload and remove LaunchAgent
    └── status                Check LaunchAgent install and load state
```

Global flags: `-v, --version`, `-h, --help`. Most commands accept `--json` for structured output (see [Exit codes and `--json`](#exit-codes-and---json)).

---

## Command groups

### Store & status

See [store.md](store.md) for configuration (`private.toml`) and standalone / multi-machine setup.

- `herdarchy store init --target TARGET` — creates the local SQLite store for the target named in `deployment.local_target`.
- `herdarchy status` — reads the local store without calling `herdr` or the network.

### Hierarchy & lifecycle (`worker`, `cleanup`)

Only `meta` or an active `lead` may spawn children; `worker` roles are refused (`hierarchy_refused`, exit 2).

- `herdarchy worker spawn NAME --kind claude|codex|agy [--as worker|lead]`
  - Non-implementation roles open a background `herdr` tab (`--cwd`).
  - Implementation roles pass `--implementation --repo PATH --branch NAME [--base REF]` to isolate work in a dedicated Git worktree workspace.
  - Optionally pass `--ask BODY` (or `--prompt-file PATH`) with `--due` (default `+30m`, at most 4 hours away) and `--task` to file the initial ask immediately after startup.
  - Before `herdr agent start`, it waits up to `--timeout` (default 60s) until the new pane's shell owns the terminal foreground alone, as `herdr pane process-info` reports it. `herdr agent start` refuses any other pane with `agent_pane_busy`. A start that herdr still refuses that way is retried within the same wait. If the shell is not available in time, the new tab or worktree workspace is removed.
- `herdarchy worker list [--tree] [--all]` — lists active (or all) tracked roles alongside their live `herdr` status and open-ask counts.
- `herdarchy worker collect NAME [--close] [--remove-worktree] [--force]` — collects a finished role; refuses when open asks, active children, or a dirty linked worktree remain unless `--force` is given.
- `herdarchy cleanup [--dry-run | --apply] [--force]` — audits orphaned roles and worktrees across risk tiers (`--dry-run` is the default; high-risk items require `--apply --force`).

### Mail (`mail`)

See [mail.md](mail.md) for message kinds, turn verdicts (`DONE`, `BLOCKED`, `QUESTION`), hooks, and Inbox feeds.

- `herdarchy mail send` — send `--to ROLE --ask --due T` (T at most 4 hours away; optional `--task ID`, `--machine LABEL` for SSH relay), `--to ROLE --note`, or `--re ID` to answer an open ask / close an open reply.
- `herdarchy mail forward ID --to ROLE [BODY|-]` — forward an open ask or forward up the chain.
- `herdarchy mail reply ID BODY|-` — answer an open ask or forward (relays down forwarded chains).
- `herdarchy mail close ID REASON|-` — withdraw or close an open message.
- `herdarchy mail sweep [--every DURATION] [--remotes] [--with-patrol] [--print-feed]` — write unhandled mail to Inbox feed JSON (`--remotes` syncs relays and mirrors enabled remote `herdr` hosts over SSH; `--with-patrol` also refreshes `herdarchy-patrol.json`).
- `herdarchy mail sync-remotes [--machine LABEL]` — flush pending outbound SSH relays and pull unread `meta`-bound mail from remote machines.
- `herdarchy mail hook ...` / `receive-relay` / `export-relay` / `ack-relay` — internal entry points for agent hooks and SSH relay transport.

### Patrol (`patrol`)

See [patrol.md](patrol.md) for Lead due tokens, episodes, and notification config.

- `herdarchy patrol [--dry-run] [--json]` — single local pass checking configured Leads and any blocked agent.
- `herdarchy patrol --remotes [--every DURATION] [--json]` — checks local and enabled remote `herdr` hosts over SSH, classifies transport/SSH and API-quota stops, and writes the `herdarchy-patrol` Inbox feed.
- `herdarchy patrol --local-snapshot` — internal helper invoked over SSH by `patrol --remotes`.

### Handoff (`handoff`)

Transactional state machine for rotating `meta` or switching a Lead's agent engine (`claude` / `codex` / `agy`) without dropping open asks:

```text
prepare (preparing) ──► stage (staged) ──► commit (committed)
        │                     │
        └─────────► abort ◄───┘ (aborted)
```

- `herdarchy handoff prepare --role ROLE --target-kind KIND [--notes-file PATH]` — snapshots role state and open asks to a bundle file.
- `herdarchy handoff stage --id ID --pane PANE_ID` — verifies the replacement pane is live in `herdr`, matches `--target-kind`, and does not belong to another role.
- `herdarchy handoff commit --id ID` — atomically rebinds the role to the staged pane.
- `herdarchy handoff abort --id ID` — cancels a `preparing` or `staged` handoff without changing the role.
- `herdarchy handoff status [--role ROLE] [--all]` — shows open (or all) handoffs.

### Background service (`service`)

macOS LaunchAgent wrapper around `herdarchy mail sweep`:

- `herdarchy service install [--every 2m] [--remotes] [--patrol] [--bin PATH] [--label LABEL] [--no-load]` — installs and loads the LaunchAgent (default runs `--remotes --with-patrol` every 2 minutes).
- `herdarchy service status [--label LABEL]` — reports whether the LaunchAgent is installed and loaded.
- `herdarchy service uninstall [--label LABEL]` — unloads and removes the LaunchAgent.

---

## Exit codes and `--json`

| Exit code | Meaning |
| --- | --- |
| `0` | Success (`outcome: "ok"`). |
| `1` | Invocation, configuration, store, or output error (`outcome: "error"`). |
| `2` | Refused by a deterministic safety gate — e.g. `hierarchy_refused`, dirty worktree/open asks on `worker collect`, invalid handoff transition (`outcome: "error"`). |
| `75` | Temporary dependency failure — e.g. `herdr` unavailable or partial coverage (`outcome: "error"` or `"partial"`). Retry later. |

Commands that support `--json` emit a `schema_version: 1` envelope with `command`, `outcome`, `data`, `operation_id`, and `error` (`code`, `message`, `scope`, `next_action`).

## Further reading

- [Design](design.md) — architecture, roles, and design decisions
- [Store](store.md) — local store setup and deployment config
- [Mail](mail.md) — messaging semantics, hooks, and Inbox feeds
- [Patrol](patrol.md) — Lead checks, episodes, and scheduling
- [Agent Skill](../skills/herdarchy/SKILL.md) — operational guide for agents running under Herdarchy
