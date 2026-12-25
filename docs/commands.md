# Commands

Every `herdarchy` command and subcommand in one view.

## Command tree

Commands marked `[internal]` are invoked by agent hooks or cross-host SSH orchestration rather than typed directly.

```text
herdarchy
├── cleanup                   Audit orphaned roles/worktrees and leftover tabs (--dry-run, --apply, --force, --include-untracked)
├── decision                  Register, record, and verify user decisions and HEAD-bound approvals
│   ├── ask                   Register a question or approval ask (refuses duplicates and unverified merge asks)
│   ├── check                 Verify an approval exists and strictly matches current HEAD
│   ├── list                  List stored decisions and approvals
│   └── record                Record the user's answer or approval bound to the exact HEAD SHA
├── evidence                  Record and inspect verifiable execution/PR/deploy/render/waiver evidence
│   ├── deploy                Run a deployment verification command across targets
│   ├── list                  List recorded evidence rows
│   ├── pr                    Verify a PR's live GitHub checks and bind evidence to its HEAD SHA
│   ├── render                Verify a rendered artifact exists, is non-empty, and is fresh vs HEAD
│   ├── run                   Run a verification command and bind its result to current HEAD
│   └── waiver                Record an explicit waiver when no runnable target exists
├── gate                      Deterministic pre-action command, pre-push, and outbound text enforcers
│   ├── bash                  Enforce orchestration, hook-bypass, approval, review, and outbound lint rules
│   ├── pre-push              Unified git pre-push gate (default branch, gitleaks, added-line budget, public review)
│   └── text                  Lint outbound PR, commit, or report text for quality and denylist violations
├── handoff                   Transactional role handoffs (Meta rotation & Lead engine switching)
│   ├── abort                 Cancel a preparing or staged handoff
│   ├── arrange-meta          Place Meta alone in the first tab of its workspace and apply its tab label
│   ├── commit                Atomically rebind role to replacement pane (state=committed)
│   ├── prepare               Snapshot role state and open asks (state=preparing)
│   ├── spawn                 Start a replacement agent and stage a preparing handoff
│   ├── stage                 Verify replacement pane is live with target kind (state=staged)
│   └── status                Show open (or --all) handoff records
├── mail                      Store-backed messaging between roles
│   ├── ack-relay             Acknowledge exported mail after coordinator sync [internal]
│   ├── close                 Close an open message with a reason
│   ├── export-relay          Export unread meta-bound mail for SSH pull sync  [internal]
│   ├── forward               Forward an open ask or forward up the chain
│   ├── hook                  Agent lifecycle hooks (--host claude|codex|agy)  [internal]
│   │   ├── interrupt         Interrupt: end turn, send quiet note to asker
│   │   ├── model-request     PostModelRequest (Codex): note a failed request
│   │   ├── prompt            UserPromptSubmit / PreInvocation: start turn, show replies and notes
│   │   ├── start             SessionStart: record session, show replies and notes
│   │   ├── stop              Stop: file turn verdict (enforces DONE evidence) or show mail and one ask
│   │   ├── stopfailure       StopFailure: end turn, wake asker with API error
│   │   └── wait              asyncRewake (Claude): wake idle session for waking mail
│   ├── receive-relay         Ingest an inbound SSH relay payload              [internal]
│   ├── reply                 Reply to an open ask or forward (relays down forwarded chains)
│   ├── send                  Send an ask (--due <= 4h), note, or --re reply/close (local or --machine SSH)
│   ├── sweep                 Write unhandled mail to Inbox feeds (--remotes, --with-patrol, --auto-cleanup)
│   └── sync-remotes          Flush outbound relays and pull meta-bound mail over SSH
├── patrol                    Check local and remote hosts and refresh the patrol Inbox feed
│                             (--remotes, --local-only, --dry-run, --every, --notify-meta; --local-snapshot [internal])
├── review                    Run isolated read-only independent reviews (agy|codex|claude) and check verdicts
│   ├── check                 Verify an ACCEPT review exists for HEAD (or carries over via range-diff)
│   ├── hook-guard            Internal PreToolUse boundary guard for isolated read-only agy reviews [internal]
│   └── list                  List recorded independent reviews
├── role                      Query and manage tracked roles
│   ├── move                  Move a tracked role to another workspace and/or update its parent
│   ├── pause                 Pause nudges and unread/silent sweep alerts until an RFC3339 timestamp
│   ├── rename                Rename a tracked role and sync its herdr agent and dedicated worktree label
│   ├── resume                Clear a role's timed pause and nudge it if eligible
│   ├── tab-title             Update the owning Herdr tab label from hook stdin or --herdr-event [internal]
│   └── title                 Print the role name and current open ask or forward for a pane (--pane, --json)
├── service                   macOS LaunchAgent for periodic mail sweep + patrol
│   ├── install               Install and load LaunchAgent (--every, --remotes, --patrol, --auto-cleanup)
│   ├── status                Check LaunchAgent install and load state
│   └── uninstall             Unload and remove LaunchAgent
├── status                    Show store ID, machine ID, local availability, and --enforcers
├── store                     Local SQLite store setup
│   ├── init                  Initialize the local store for deployment.local_target
│   └── migrate               Back up and upgrade an existing store to the current schema version
├── tab                       Manage human-facing tabs in herdr
│   ├── consult               Open, relaunch, mark, or clear a consultation pane
│   └── create                Open a background non-agent shell tab in herdr
├── tree                      Inspect live agents and planned fixes
│   └── plan                  Compare live agents with tracked roles and print proposed fixes
├── worker                    Manage the Meta -> Lead -> Worker hierarchy
│   ├── adopt                 Register an already-running herdr agent into the local store
│   ├── collect               Collect a finished role and close its tab or clean worktree (--keep-open, --close, --remove-worktree)
│   ├── list                  List tracked roles and live herdr state (--tree, --all)
│   └── spawn                 Spawn a Worker or sub-Lead (tab or --implementation worktree)
└── workspace                 Sort Herdr sidebar workspaces and saved SSH machines
    └── sort                  Sort local and remote workspace order (--dry-run, --remotes)
```

Global flags: `-v, --version`, `-h, --help`. Most commands accept `--json` for structured output (see [Exit codes and `--json`](#exit-codes-and---json)).

---

## Command groups

### Cleanup (`cleanup`)

- `herdarchy cleanup [--dry-run | --apply] [--force] [--include-untracked]` — audits orphaned roles, worktrees, finished/long-idle tracked leftover tabs, and untracked `done`/`idle` `herdr` tabs across risk tiers (`--dry-run` is the default). Safe tracked leftover tabs (`done` immediately with 0 open asks and 0 active children; `idle` after 15 minutes since last turn change) are closed by `--apply`. Active workers that have never received a message/ask are classified `high` risk and kept by `cleanup --apply` and `mail sweep --auto-cleanup` (close via `herdarchy worker collect` or `herdarchy cleanup --apply --force`). Untracked tabs are flagged `high` risk and closed only with explicit `--apply --include-untracked`. High-risk tracked items (open asks, active children) require `--apply --force`. Dirty worktrees are never removed, even with `--force`, and are reported as `kept` (`keep_worktree`). Active `lead` roles are resident: `cleanup` (with or without `--force`) and `mail sweep --auto-cleanup` never close their tabs, remove their worktrees, or mark them closed; they are listed as `keep` with reason `lead (resident)`. Close a lead only with `herdarchy worker collect`.

### Decision, evidence, and gate (`decision`, `evidence`, `gate`)

- `herdarchy decision ask|record|check|list` — registers user questions and approval asks (`ask` refuses re-asking an already-answered decision unless `--supersede` is supplied, updates an existing open decision in place, and refuses merge asks without passing `evidence pr` and an `ACCEPT` review for current HEAD), records answers/approvals bound to HEAD (`record`; for `--operation merge` it is refused with exit 2 unless a successful `ask` left the key open for the same HEAD, so run `ask` first, except that a denying answer is always recorded; operations whose `ask` checks nothing, such as `large_diff`, can be recorded directly), and verifies HEAD-exact approval before merge/publish actions (`check`).
- `herdarchy evidence run|pr|deploy|render|waiver|list` — records verifiable proof bound to the exact repository HEAD SHA (or an explicit waiver). Implementation roles cannot file `DONE` via the Stop hook, `mail reply`, or `mail send --re` without fresh passing evidence for the current HEAD (fail-closed on unresolved or stale HEAD).
- `herdarchy evidence list --head SHA` filters by a full commit SHA or by a hex prefix of at least 7 characters, such as the 12-character value that the HEAD column prints. A shorter or non-hex value is refused with exit 2.
- `herdarchy evidence run` and `herdarchy evidence deploy` accept `--timeout DURATION` for the verification command. The default is `30m`; values must be greater than zero. A timed-out command records failed evidence with the configured timeout in its summary. Other commands that use the shared command runner retain its 40-second limit.
- `herdarchy gate bash|pre-push|text` — deterministic enforcers: `gate pre-push` enforces default-branch push blocking, gitleaks, an added-line budget (`[worker].diff_budget`, overridden by positive `[lint].max_diff_lines`; deletions and binary rows do not count), and public/unknown-visibility repo review checks on agent pushes (passing through human manual pushes). `gate bash [--host claude|codex|agy]` blocks `--no-verify`/`core.hooksPath` bypasses except for an exact read-only `git config` query such as `git config --get core.hooksPath`. Such a query uses only letters, digits and `._=/-` with single spaces, no quotes, redirects, pipes, globs or trailing whitespace; allowed flags are `--local --global --system --worktree --show-origin --show-scope --null -z --type=X --default=X`, followed by at most one read form and at most one key word, which must come last. Other commands naming the key are refused. The gate enforces `--match-head-commit` + approval + `ACCEPT` review on `gh pr merge`, checks reviewed PR-body draft hashes on public `gh pr create`, and lints `gh pr/issue/release` writes and `git commit` (formatting PreToolUse responses per host when `--host` is set); `gate text` lints outbound text and denylists.
- The pattern checks on the command text decide what `gate bash` refuses; a refusal is lifted only when the whole text parses as one simple command from a short list of commands that never run their input (such as `cat`, `grep`, `echo` or `git commit`) and the matched text sits in a quoted-delimiter heredoc body or a single-quoted argument. `--match-head-commit` is read from the top-level words of the merge command. `gate bash` refuses direct agent CLI launches through `herdr pane run` unless `HERDARCHY_INTERNAL=1`; use `herdarchy worker spawn` for workers and leads, or `herdarchy review` for isolated read-only reviews. When `[hierarchy] mode = enforce`, `gate bash` also refuses direct `herdr pane move --workspace` / `--new-workspace` commands (unless `HERDARCHY_INTERNAL=1` or lifted as inert text) and directs callers to `herdarchy role move`.

For `chezmoi apply` commands that pass a bare source name to a wrapper that takes source names, configure `[gate].chezmoi_sources` in `private.toml`:

```toml
[gate]
chezmoi_sources = { public = "~/sources/public", private = "~/sources/private" }
```

The table is empty by default. A leading `~` in a mapped directory expands to the home directory. Source values containing a path separator continue to resolve relative to the command's working directory; an unmapped bare name does not resolve to a directory.

### Handoff (`handoff`)

Transactional state machine for rotating `meta` or switching a Lead's agent engine (`claude` / `codex` / `agy`) without dropping open asks:

```text
prepare (preparing) ──► stage (staged) ──► commit (committed)
        │                     │
        └─────────► abort ◄───┘ (aborted)
```

- `herdarchy handoff abort --id ID` — cancels a `preparing` or `staged` handoff without changing the role.
- `herdarchy handoff arrange-meta [--pane PANE_ID] [--label LABEL]` — places Meta alone in the first tab of its `herdr` workspace (moving any other panes in that tab to new tabs without closing them), applies the configured or `--label` tab name, and syncs `roles.tab_id`.
- `herdarchy handoff commit --id ID` — run by the incoming agent (after it reads the bundle), by the parent, or from an operator shell (no `HERDR_PANE_ID`), never by the outgoing agent: run from the outgoing pane it refuses (exit 2, `handoff_invalid`). It also refuses while the outgoing pane's agent is `working`; `idle`, `done`, `blocked`, `unknown`, or a gone outgoing pane pass. It then moves the role's `herdr` agent name: `herdr agent rename <outgoing> --clear` when the outgoing pane carries it, then `herdr agent rename <staged> <role>`. If a rename fails, it restores the names, leaves the store unchanged, and exits 75. Last, it atomically rebinds the role to the staged pane and drops the role's turn tracking from every session except the staged pane's. When `[handoff]` configures `meta_first_tab = true` or `meta_tab_label`, also arranges Meta alone in its workspace's first tab and renames that tab before recording `roles.tab_id`.
- `herdarchy handoff prepare --role ROLE --target-kind KIND [--notes-file PATH]` — snapshots role state and open asks to a bundle file.
- `herdarchy handoff spawn --id ID [--workspace WORKSPACE_ID] [--cwd PATH] [--timeout DURATION] [--allow-policy-override] [-- AGENT_ARGS...]` — starts a replacement agent in a fresh tab and stages the handoff. Applies `[worker]` defaults and clears its temporary name before staging.
- `herdarchy handoff stage --id ID --pane PANE_ID` — verifies the replacement pane is live in `herdr`, matches `--target-kind`, and does not belong to another role.
- `herdarchy handoff status [--role ROLE] [--all]` — shows open (or all) handoffs.

### Mail (`mail`)

See the [Mail guide](/docs/guides/mail/) for message kinds, commands and verdicts. [Mail Internals](/docs/architecture/mail-internals/) explains hooks and Inbox feeds.

- `herdarchy mail ack-relay` — internal entry point for agent hooks and SSH relay transport.
- `herdarchy mail close ID REASON|-` — withdraw or close an open message.
- `herdarchy mail export-relay` — internal entry point for agent hooks and SSH relay transport.
- `herdarchy mail forward ID --to ROLE [BODY|-]` — forward an open ask or forward up the chain.
- `herdarchy mail hook ...` — internal entry point for agent hooks and SSH relay transport.
- `herdarchy mail receive-relay` — internal entry point for agent hooks and SSH relay transport.
- `herdarchy mail reply ID BODY|-` — answer an open ask or forward (relays down forwarded chains).
- `herdarchy mail send` — send `--to ROLE --ask --due T` (at most 4 hours ahead; optional `--task ID`, `--machine LABEL` for SSH relay), `--to ROLE --note`, or `--re ID` to answer an open ask / close an open reply.
- `herdarchy mail sweep [--every DURATION] [--remotes] [--with-patrol] [--auto-cleanup] [--print-feed]` — write unhandled mail to Inbox feed JSON; BLOCKED/QUESTION notes on shown asks get a `blocked` line, and the exact Codex hook approval failure gets a restart finding instead of `silent`. `--remotes` syncs relays and mirrors enabled remote `herdr` hosts over SSH; `--with-patrol` also refreshes `herdarchy-patrol.json`. `--auto-cleanup` removes a clean implementation worktree only after confirming no open PR and that its HEAD is merged or on the default branch. It reads GitHub's default branch once per repository and queries PR state twice per eligible branch per sweep; a failed GitHub query or default-branch fetch keeps the worktree. Explicit `worker collect` and `cleanup --apply` keep their existing behavior.
- `herdarchy mail sync-remotes [--machine LABEL]` — flush pending outbound SSH relays and pull unread `meta`-bound mail from remote machines.

### Patrol (`patrol`)

See the [Patrol guide](patrol.md) for findings, Inbox feed output, and `meta` wake notes.

- `herdarchy patrol [--remotes=true] [--local-only] [--dry-run] [--check-clean] [--every DURATION] [--notify-meta=true] [--json]` — checks local (and enabled remote) `herdr` hosts, classifies transport/SSH, sign-in/auth, API-error/quota, enforcer, Lead (including placement drift with `herdarchy role move` hints), blocked-agent, empty-shell workspace/tab, and leftover-tab findings, writes the `herdarchy-patrol.json` Inbox feed, and sends one waking note to `meta` per active episode. The home `~` workspace is exempt from `empty_shell_workspace`; patrol keeps one idle bare-shell tab there as an anchor and reports later ones as `empty_shell_tab`. `--check-clean` runs read-only, prints per-host finding counts, and exits non-zero if any finding exists or any host check fails.
- `herdarchy patrol --local-snapshot` — internal helper invoked over SSH by `patrol --remotes`.

### Review (`review`)

- `herdarchy review [--criteria FILE | --criteria-text TEXT] [--pr NUM|URL] [--base REF] [--pr-body FILE] [--backend agy|codex|claude] [--cwd DIR] [--include-prior]` — runs an isolated, read-only independent review (locking criteria to the parent SQLite `ask` for tracked Workers, attaching HEAD `evidence`, enforcing repo-boundary `PreToolUse` `read_file` isolation for `agy`, using read-only plan/safe mode for `claude` defaulting to model `opus`, and persisting `(git_common_dir, head_sha)` verdicts in `reviews`). `review check` verifies exact HEAD `ACCEPT` or linear `git range-diff` rebase carry-over; `review list` lists recorded reviews. Review packets keep every changed path in `changed_files`, but omit diff hunks for binary files, lockfiles (`go.sum`, `uv.lock`, `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `cargo.lock`, `poetry.lock`, `gemfile.lock`, `composer.lock`, `flake.lock`, `bun.lock`, `bun.lockb`), and generated artifacts ending in `.pb.go`, `_generated.go`, `.gen.go`, `.min.js`, `.min.css`, `.svg`, or `.snap`. They also omit hunks for paths marked `linguist-generated=true` or set without a value by the reviewed HEAD's `.gitattributes`; explicit unset/false attributes keep the hunks, and an attribute lookup failure keeps them too.

### Service (`service`)

macOS LaunchAgent wrapper around `herdarchy mail sweep`:

- `herdarchy service install [--every 2m] [--remotes] [--patrol] [--auto-cleanup] [--bin PATH] [--label LABEL] [--no-load]` — installs and loads the LaunchAgent (default runs `--remotes --with-patrol --auto-cleanup` every 2 minutes).
- `herdarchy service status [--label LABEL]` — reports whether the LaunchAgent is installed and loaded.
- `herdarchy service uninstall [--label LABEL]` — unloads and removes the LaunchAgent.

### Shell tabs (`tab`)

- `herdarchy tab create [--workspace ID] [--cwd PATH] [--label LABEL] [--json]` — opens a background non-agent shell tab via `herdr tab create --no-focus` without starting a coding agent or registering a role in the store. Safe to use under `[hierarchy] mode = enforce`; defaults `--workspace` to `HERDR_WORKSPACE_ID` when omitted and returns `workspace_id`, `tab_id`, and `pane_id`.
- `herdarchy tab consult --workspace ID|LABEL --cwd DIR --kind agy|claude|codex [--label TITLE] [--launcher PATH] [-- AGENT_ARGS...]` — opens and marks a consultation pane. Workspace labels resolve when unique; an omitted workspace uses `HERDR_WORKSPACE_ID`. Without `--launcher`, it applies `[spawn.<kind>]` settings. An explicit `--launcher` skips those settings and runs that path with the supplied arguments.
- `herdarchy tab consult --pane PANE_ID --kind agy|claude|codex [--launcher PATH] [-- AGENT_ARGS...]` — marks and relaunches an existing shell pane.
- `herdarchy tab consult --mark PANE_ID [--clear]` — sets or clears the consultation mark without launching an agent. An operator shell with no tracked role, or `meta`, may use `consult`; `lead-*` and `worker-*` callers are refused.

Patrol and cleanup skip marked consultation panes (`herdarchy-consult=1`), including untracked tabs selected by `cleanup --include-untracked`.

### Status, store & tree

- `herdarchy tree plan [--json]` — compares live `herdr` agents with tracked roles and prints proposed adopt, rename, or `herdarchy role move` placement-drift fix commands (leaving empty shell workspaces untouched).

See the [Store guide](/docs/guides/store/) for configuration (`private.toml`) and standalone setup.

- `herdarchy status [--enforcers]` — reads the local store without calling `herdr` or the network. With `--enforcers`, also reports recent hook/gate liveness events (`enforcer_events`) and Codex plugin hook trust status.
- `herdarchy store init --target TARGET` — creates the local SQLite store at the current schema version for the target named in `deployment.local_target`.
- `herdarchy store migrate` — takes a mode-`0600` backup of an older enrolled store and upgrades it in place to the current schema version.

### Roles (`role`)

- `herdarchy role move ROLE [--workspace WS_ID | --new-workspace [--label TEXT]] [--parent ROLE] [--json]` — moves a live tracked role pane to an existing `herdr` workspace (`--new-tab --no-focus`, closing a sole idle bare-shell tab there after verifying the move) or directly into a new background workspace (`--new-workspace --no-focus` without creating a spare shell tab), restores the moved tab's title if still generic, and/or updates `parent_role` atomically in the local store.
- `herdarchy role pause [--role R] --until RFC3339 [--reason TEXT] [--json]` — pauses nudges and `unread`/`silent` sweep alerts for an active role (defaulting to `HERDR_PANE_ID`) until a future UTC timestamp; expired pauses clear automatically on the next `mail sweep` or `mail send`.
- `herdarchy role rename OLD NEW` — atomically renames a live idle/done role in `herdr` and the local store, sends a quiet rename note, and syncs a dedicated linked worktree workspace label.
- `herdarchy role resume [--role R] [--json]` — clears a role's timed pause immediately and nudges it if eligible.
- `herdarchy role tab-title [--herdr-event]` — internal hook/event entry point that updates the owning Herdr tab label for tracked (`meta`, `lead`, `worker`) and untracked sessions with per-session locked caching and manual-rename protection. A label starts with 🤖 for `meta` and Leads or 💬 for consultation panes, followed by the status: 🚧 working, ✋ blocked, ✅ turn ended, 💤 idle, 🚨 API error, or 🏁 collected or closed.
- `herdarchy role title [--pane PANE_ID] [--json]` — reads the local store to print the role name and the open ask or forward most recently shown to that role. If no open message has been shown, it uses the oldest open ask or forward. `--json` includes the role's `tier` (`meta`, `lead`, or `worker`). `--pane` defaults to `HERDR_PANE_ID`; missing, unsupported, or unreadable stores and untracked panes produce empty output with exit status 0.

### Worker (`worker`)

Only `meta` or an active `lead` may spawn children; `worker` roles are refused (`hierarchy_refused`, exit 2).

- `herdarchy worker adopt NAME [--pane PANE_ID] [--as lead|worker|meta] [--parent ROLE] [--kind claude|codex|agy] [--repo PATH] [--worktree PATH]` — registers an already-running `herdr` agent (such as a manually started root orchestrator or pre-existing worker) into the local SQLite `roles` table so mail hooks, `worker list`, `patrol`, and `cleanup` track it. Renames an unnamed pane in `herdr` via `herdr agent rename` when `--pane` is given, refreshes tab/workspace metadata idempotently when re-adopted on the same pane, and refuses duplicate pane ownership or conflicting active panes. For `--as lead`, new leads default `parent_role` to `meta` (idempotent same-pane re-adopt preserves stored values, including legacy empty `parent_role`), an explicit empty `--parent ""` is refused, and adopting a lead in `meta`'s active workspace (preferring live `herdr agent list`, falling back to the active `meta` store row) is refused when `[hierarchy] mode = enforce` and warned about otherwise.
- `herdarchy worker collect NAME [--keep-open] [--close] [--remove-worktree] [--force]` — collects a finished role and by default closes its tab or removes its clean linked worktree (pass `--keep-open` to leave the pane/worktree open); refuses when open asks or active children remain unless `--force` is given, and refuses (exit 2) when the linked worktree has uncommitted changes (tracked, staged, or untracked non-ignored files) or its `git status` check fails. `--force` never removes such a worktree: commit or stash first, or pass `--keep-open --force` to collect the role and keep the worktree. Worktree removal never passes `--force` to `herdr` or `git`, so they also refuse a dirty worktree. If `herdr` reports `workspace_not_found` for a worktree role whose directory still exists on disk, falls back to `git -C <repo_root> worktree remove`.
- `herdarchy worker list [--tree] [--all]` — lists active (or all) tracked roles alongside their live `herdr` status and open-ask counts.
- `herdarchy worker spawn [NAME] --kind claude|codex|agy [--as worker|lead]`

  - Non-implementation roles open a background `herdr` tab (`--cwd`).
  - Implementation roles pass `--implementation --repo PATH --branch NAME [--base REF]` to isolate work in a dedicated Git worktree workspace.
  - Enforces `[worker]` policy defaults (`default_model`, `default_effort`, `default_permission_mode`) and refuses disallowed bypass flags.
  - Applies the optional `[spawn.claude]`, `[spawn.codex]` and `[spawn.agy]` launch settings for the chosen `--kind` (accepted only in `private.toml`, like `[review]`):

    ```toml
    [spawn.agy]
    pre_command = ["/path/to/launcher", "--ensure-only"]  # argv run before the pane is created
    env = { EXAMPLE_VAR = "value" }                        # set in the new pane's shell
    extra_args = ["--settings", "/path/to/settings.json"]  # agent args placed before AGENT_ARGS

    [spawn.claude]
    extra_args = ["--remote-control"]
    ```

    `pre_command` runs after the policy checks and must succeed; if it fails, no pane is created and spawn exits 75 (`spawn_pre_command_failed`). `env` is passed to `herdr tab create --env`; for `--implementation`, where `herdr worktree create` takes no environment, the agent starts in a new tab of the worktree workspace that has it, and the workspace's first tab is closed. `extra_args` come right after `--` of `herdr agent start`, ahead of AGENT_ARGS, and the `[worker]` policy checks see both: a conflict in `extra_args` is refused with exit 2, as in AGENT_ARGS. When `extra_args` ends with a flag that has no `=value` and AGENT_ARGS starts with a value (for example `--remote-control` then `hello`), spawn refuses, because the flag could take that value as its own; start AGENT_ARGS with a flag or write `--flag=value`.

  - Optionally pass `--ask BODY` (or `--prompt-file PATH`) with `--due` (at most 4 hours from now, checked before the tab opens) and `--task` to file the initial ask immediately after startup.
  - Before `herdr agent start`, waits up to `--timeout` (default 60s) until the new pane's shell owns the terminal foreground alone (`herdr pane process-info`). `agent_pane_busy` retries within the same wait; on timeout, the new tab or worktree workspace is removed.

### Workspaces

- `herdarchy workspace sort [--dry-run] [--remotes | --local-only] [--machines=false] [--herdr-event] [--json]` — pins the active meta workspace and its linked worktrees first, then other home workspaces labeled `~` and their linked worktrees, followed by remaining top-level workspaces sorted by label. A `~` workspace that contains meta appears only once. It also sorts saved SSH machines; Herdr workspace events trigger local workspace sorting only.

Install the Herdr plugin for automatic tab labels and workspace sorting with `herdr plugin install herdarchy-dev/herdarchy/plugins/herdr`. For a local clone, use `herdr plugin link ./plugins/herdr`.

---

## Exit codes and `--json`

| Exit code | Meaning                                                                                                                                                                                                       |
| --------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `0`       | Success (`outcome: "ok"`).                                                                                                                                                                                    |
| `1`       | Invocation, configuration, store, or output error (`outcome: "error"`).                                                                                                                                       |
| `2`       | Refused by a deterministic safety gate — e.g. `hierarchy_refused`, missing DONE evidence, stale approval HEAD, dirty worktree/open asks on `worker collect`, invalid handoff transition (`outcome: "error"`). |
| `75`      | Temporary dependency failure or partial completion — e.g. `herdr` unavailable, `store_busy`, partial cleanup, or pending SSH relay delivery (`outcome: "error"` or `"partial"`). Retry later.                 |
| `76`      | A mail waiter must restart after its executable or supported store schema changes. The Claude hook wakes the session to start a fresh waiter.                                                                 |

Commands that support `--json` emit a `schema_version: 1` envelope with `command`, `outcome`, `data`, `operation_id`, and `error` (`code`, `message`, `scope`, `next_action`).

## Further reading

- [Plugins and Hooks](../site/content/docs/guides/plugins-and-hooks.md) — plugins for agent CLIs and Herdr events
- [Gates and Evidence](../site/content/docs/guides/gates-and-evidence.md) — evidence, reviews, approvals and deterministic gates
- [Handoffs](../site/content/docs/guides/handoffs.md) — moving Meta or a Lead to a new session or engine
- [Multiple Machines](../site/content/docs/guides/multiple-machines.md) — remote hosts, mail relay and workspace order
- [Mail](mail.md) — messaging semantics, hooks, retries and Inbox feeds
- [Patrol](patrol.md) — host health, findings and Meta wake notifications
- [Store](store.md) — local store setup, migration and deployment config
- [Design](design.md) — architecture, roles and design decisions
- [Agent Skill](../skills/herdarchy/SKILL.md) — operational guide for agents running under Herdarchy
