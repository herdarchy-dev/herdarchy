# Commands

Every `herdarchy` command and subcommand in one view.

## Command tree

Commands marked `[internal]` are invoked by agent hooks or cross-host SSH orchestration rather than typed directly.

```text
herdarchy
├── cleanup                   Audit orphaned roles/worktrees and leftover tabs (--dry-run, --apply, --force, --include-untracked, --all)
├── decision                  Register, record, and verify user decisions and HEAD-bound approvals
│   ├── ask                   Register a question or approval ask (refuses duplicates and unverified merge asks)
│   ├── check                 Verify an approval exists and strictly matches current HEAD
│   ├── list                  List stored decisions and approvals
│   └── record                Record the user's answer or approval bound to the exact HEAD SHA
├── dep                       Add, remove, check, inspect, and evaluate dependency edges
│   ├── add                   Add a dependency edge
│   ├── check                 Check a reference's prerequisite status and recorded snapshot
│   ├── eval                  Evaluate pending external pull request dependencies
│   ├── list                  List dependency edges with optional filters
│   └── rm                    Remove a dependency edge by ID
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
│   ├── arrange-meta          Place Meta first when no other active role holds the tab and apply its tab label
│   ├── commit                Atomically rebind role to replacement pane (state=committed)
│   ├── prepare               Snapshot role state and open asks (state=preparing)
│   ├── recover               Dismiss a visible interactive quota modal in a live role pane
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
├── patrol                    Check local and remote hosts, including long-running Leads, and refresh the patrol Inbox feed
│                             (--remotes, --local-only, --dry-run, --every, --notify-meta; --local-snapshot [internal])
├── plan                      Validate and apply a task plan
│   └── apply                 Validate or atomically apply a TOML or JSON plan (--file, --dry-run, --format, --json)
├── policy                    Manage timed policy overrides on local and remote hosts
│   └── override              Set, inspect, or clear worker/review/concurrency overrides
│       ├── clear             Clear one or all overrides (--key, --all, --reason, --machine, --remotes)
│       ├── set               Set overrides (--worker-kind, --review-backend, --max-concurrent, --until, --reason, --resume-blocked, --machine, --remotes)
│       └── status            Show active overrides (--include-expired, --machine, --remotes)
├── profile                   Pause, resume, and inspect profile cooldowns
│   ├── pause                 Pause automatic profile selection
│   ├── resume                Resume automatic profile selection
│   └── status                Show active profile cooldowns
├── review                    Run isolated read-only independent reviews (agy|codex|claude) and check verdicts
│   ├── check                 Verify an ACCEPT review exists for HEAD (or carries over via range-diff)
│   ├── hook-guard            Internal PreToolUse boundary guard for isolated read-only agy reviews [internal]
│   └── list                  List recorded independent reviews
├── role                      Query and manage tracked roles
│   ├── arrange               Put active Meta and Lead tabs first in each workspace (--all, --label, --json)
│   ├── move                  Move a tracked role to another workspace and/or update its parent
│   ├── pause                 Pause nudges and unread/silent sweep alerts until an RFC3339 timestamp
│   ├── rename                Rename a tracked role and sync its herdr agent and dedicated worktree label
│   ├── resume                Clear a role's timed pause and nudge it if eligible
│   ├── tab-title             Update the owning Herdr tab label from hook stdin or --herdr-event [internal]
│   └── title                 Print an active role's name for a pane (--pane, --json)
├── service                   macOS LaunchAgent for periodic mail sweep + patrol
│   ├── install               Install and load LaunchAgent (--every, --remotes, --patrol, --auto-cleanup)
│   ├── status                Check LaunchAgent install and load state
│   └── uninstall             Unload and remove LaunchAgent
├── status                    Show store ID, machine ID, local availability, and --enforcers
├── store                     Local SQLite store setup
│   ├── init                  Initialize the local store for deployment.local_target
│   └── migrate               Back up and upgrade an existing store to the current schema version
├── tab                       Manage human-facing tabs in herdr
│   ├── consult               Open or relaunch a consultation pane with context, or mark a pane without launching
│   │   └── handoff           Send a waking ask or note from a marked consultation pane
│   └── create                Open a background non-agent shell tab in herdr
├── tree                      Inspect live agents and role state
│   ├── plan                  Compare live agents with tracked roles and print proposed fixes
│   └── show                  Show role, ask, dependency, workflow, and bottleneck state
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

- `herdarchy cleanup [--dry-run | --apply] [--force] [--include-untracked] [--all]` — Audits orphaned roles, worktrees, finished or long-idle tracked leftover tabs, and untracked `done`/`idle` `herdr` tabs by risk tier (`--dry-run` is the default).
  - **Safe tracked leftovers**: `--apply` closes tracked `done` tabs immediately when they have zero open asks and zero active children, and tracked `idle` tabs 15 minutes after their last turn change.
  - **High-risk and untracked items**: Active Workers that have never received a message or ask are classified `high` risk and kept by `cleanup --apply` and `mail sweep --auto-cleanup` (close them with `herdarchy worker collect` or `herdarchy cleanup --apply --force`). High-risk tracked items with open asks or active children require `--apply --force`. Untracked tabs are flagged `high` risk and closed only with explicit `--apply --include-untracked`.
  - **Dirty worktrees**: Never removed, even with `--force`; they are reported as `kept` (`keep_worktree`).
  - **Open pull requests and unmerged work**: Before `--dry-run` plans or `--apply` performs the removal of an implementation worktree, `cleanup` queries GitHub and the default branch. A worktree whose branch or HEAD has an open pull request is always `kept`, even with `--force`; discard it intentionally with `herdarchy worker collect`. A worktree whose merge cannot be confirmed is `kept` unless `--force` is set. A role whose checkout no longer exists skips these checks.
  - **Caller scope**: Meta and a shell outside `herdr` cover every role. A Lead covers only its descendants and the untracked tabs in its own workspace; `--all` opts into every role and workspace. A Worker cannot use `--apply` or `--all` (`hierarchy_refused`, exit `2`). A pane with no active role must pass `--all` (otherwise `mail_no_caller`, exit `2`).
  - **Resident Leads**: Active `lead` roles are resident. Neither `cleanup` (with or without `--force`) nor `mail sweep --auto-cleanup` closes their tabs, removes their worktrees, or marks them closed; they appear as `keep` with reason `lead (resident)` and must be closed explicitly with `herdarchy worker collect`.

### Decision, evidence, and gate (`decision`, `evidence`, `gate`)

- `herdarchy decision ask|record|check|list` — Registers user questions and HEAD-bound approval asks, records answers, and verifies approvals before merge or publish actions.
  - **`ask`**: Accepts repeatable `--after REF` prerequisites, refuses to re-ask an already-answered decision unless `--supersede` is set, updates an existing open decision in place, and refuses merge asks that lack passing `evidence pr` and an `ACCEPT` review for the current HEAD.
  - **`record`**: Binds the user's answer or approval to the exact HEAD SHA. For `--operation merge`, `record` exits `2` unless a prior successful `ask` left the key open for the same HEAD (denying answers are always recorded regardless). Operations whose `ask` performs no pre-checks, such as `large_diff`, may be recorded directly.
  - **`check` and `list`**: `check` verifies an exact HEAD-bound approval exists; `list` displays stored decisions and approvals.
- `herdarchy evidence run|pr|deploy|render|waiver|list` — Records verifiable execution, PR, deployment, render, or waiver proof bound to the exact repository HEAD SHA.
  - **Enforcement**: Implementation roles cannot file `DONE` via the `Stop` hook, `mail reply`, or `mail send --re` without fresh passing evidence for the current HEAD (failing closed on an unresolved or stale HEAD).
  - **Filtering (`list --head SHA`)**: Accepts a full commit SHA or a hex prefix of at least 7 characters (such as the 12-character value printed in the HEAD column); shorter or non-hex values exit `2`.
  - **Timeouts (`run` and `deploy`)**: Accept `--timeout DURATION` (default `30m`; must be greater than zero). A timed-out command records failed evidence noting the configured timeout in its summary; other commands using the shared command runner keep its 40-second limit.
- `herdarchy gate pre-push` — Runs the unified Git pre-push gate for agent pushes while passing through manual human pushes.
  - Enforces default-branch push blocking, `gitleaks`, an added-line diff budget (`[worker].diff_budget`, overridden by a positive `[lint].max_diff_lines`; deletions and binary rows are excluded), and public or unknown-visibility repository review checks.
- `herdarchy gate bash [--host claude|codex|agy]` — Enforces shell-command orchestration, hook-bypass, approval, review, and outbound text rules (formatting `PreToolUse` responses for the specified `--host`).
  - Refuses explicit `XDG_CONFIG_HOME` or `XDG_STATE_HOME` assignments immediately before `herdarchy`, including direct `env` assignments and `export KEY=value; herdarchy ...`. This pattern does not evaluate arbitrary shell code or follow wrapper commands.
  - **Hook-bypass protection**: Blocks `--no-verify` and `core.hooksPath` bypasses, allowing only exact read-only `git config` queries such as `git config --get core.hooksPath`. Allowed queries use only letters, digits, and `._=/-` separated by single spaces—with no quotes, redirects, pipes, globs, or trailing whitespace—containing only `--local`, `--global`, `--system`, `--worktree`, `--show-origin`, `--show-scope`, `--null`, `-z`, `--type=X`, or `--default=X`, followed by at most one read form and at most one key word at the end. Any other command mentioning the key is refused.
  - **PR, merge, and commit checks**: Enforces `--match-head-commit` (parsed from top-level words of the merge command), approval, and `ACCEPT` review on `gh pr merge`; verifies reviewed PR-body draft hashes on public `gh pr create`; and lints `gh pr`/`issue`/`release` writes and `git commit`.
  - **Opt-in auto-merge**: `[gate.auto_merge].repos` opts in each repository; it replaces only the manual decision while exact-HEAD `--match-head-commit`, live metadata, fresh cross-family `ACCEPT`, passing PR evidence, file denial checks, `max_changed_lines` (default 400), and code run evidence (unless disabled) remain required.
  - **Inert-text lifting**: Pattern checks govern refusals and lift a match only when the entire input parses as a single simple command from a short list that never executes its input (such as `cat`, `grep`, `echo`, or `git commit`) and the matched text sits inside a quoted-delimiter heredoc body or a single-quoted argument.
  - **Orchestration guards**: Refuses direct agent CLI launches via `herdr pane run` unless `HERDARCHY_INTERNAL=1`, directing callers to `herdarchy worker spawn` (for Workers and Leads) or `herdarchy review` (for isolated read-only reviews). Under `[hierarchy] mode = enforce`, also refuses direct `herdr pane move --workspace` / `--new-workspace` commands (unless `HERDARCHY_INTERNAL=1` or lifted as inert text) and directs callers to `herdarchy role move`.
  - **Lead git writes**: Under `[hierarchy] mode = enforce`, refuses `git commit`, `push`, `cherry-pick`, `revert`, and `am` from a Lead's pane (unless `HERDARCHY_INTERNAL=1`) and directs the Lead to `herdarchy worker spawn --implementation`. Global git options, `env` and `command` prefixes, compound commands, and literal `sh -c` payloads are inspected; other git subcommands, other tiers, and untracked shells are unaffected.
- `herdarchy dep add --consumer REF --provider REF [--json]`, `herdarchy dep check REF [--json]`, `herdarchy dep eval [--json]`, `herdarchy dep list [--consumer REF] [--provider REF] [--state pending|satisfied|failed] [--stale] [--json]`, and `herdarchy dep rm EDGE_ID [--json]` add, check, evaluate, inspect, and remove edges. `check` verifies current prerequisites and recorded decision/evidence snapshots; `list --stale` finds changed providers. Edges default to `complete`; cycles are refused with exit `2`. Refs include `ask:ID`, `task:ID`, `decision:KEY`, `evidence:ID`, `evidence:KIND:TARGET`, `pr:OWNER/REPO#N`, and provider-only `slot:claude|codex|agy` or `slot:profile:NAME`. Slot asks are released FIFO across Leads up to available concurrency capacity. Merged PRs satisfy edges and release ready asks; closed unmerged PRs fail edges and leave asks open; transient GitHub CLI errors leave edges pending and keep the last observed outcome. After `dep_stale` names a changed prerequisite, remove and add its edge to accept the new outcome.
- `herdarchy gate text` — Lints outbound PR, commit, or report text for quality and denylist violations.

For `chezmoi apply` commands that pass a bare source name to a wrapper taking source names, map those names under `[gate].chezmoi_sources` in `private.toml`:

```toml
[gate]
chezmoi_sources = { public = "~/sources/public", private = "~/sources/private" }
```

The map defaults to empty. A leading `~` expands to the home directory, source arguments containing a path separator continue to resolve relative to the command's working directory, and unmapped bare names do not resolve to a directory.

### Handoff (`handoff`)

Handoffs use a transactional state machine to rotate `meta` or switch a Lead's agent engine without dropping open asks. Prepare and spawn enforce the target tier's `[spawn]` allowlist, and spawn rechecks it before launch:

```text
prepare (preparing) ──► stage (staged) ──► commit (committed)
        │                     │
        └─────────► abort ◄───┘ (aborted)
```

- `herdarchy handoff abort --id ID` — Cancels a `preparing` or `staged` handoff without modifying the role.
- `herdarchy handoff arrange-meta [--pane PANE_ID] [--label LABEL]` — Arranges active local Meta and Lead tabs in the workspace, Meta first and Leads in their current order, then keeps all other tabs in order. Applies the configured or `--label` tab name and syncs `roles.tab_id`.
- `herdarchy handoff commit --id ID [--keep-old]` — Transfers the role name and store binding to the staged pane. When configured, arranges whole active local Meta and Lead tabs, counting the incoming pane for its role and excluding the outgoing pane. It then resolves the outgoing pane's current tab and closes that tab only when it contains no other pane; otherwise it closes only the outgoing pane. `--keep-old` leaves the outgoing pane open. Tab IDs and labels stay with their tabs.
  - **Caller and state guards**: Must be run by the incoming agent (after reading the bundle), the parent role, or an operator shell (no `HERDR_PANE_ID`); running from the outgoing pane exits `2` (`handoff_invalid`). Refuses while the outgoing agent is `working`, while allowing `idle`, `done`, `blocked`, `unknown`, or a gone outgoing pane.
  - **Name move and rollback**: Clears the role name from the outgoing pane (`herdr agent rename <outgoing> --clear`) when present, then assigns it to the staged pane (`herdr agent rename <staged> <role>`). If either rename fails, `commit` restores the previous names, leaves the store unchanged, and exits `75`.
  - **Store rebind and Meta layout**: Atomically rebinds the role to the staged pane and drops the role's turn tracking for every session except the staged pane's. When `[handoff]` sets `meta_first_tab = true` or `meta_tab_label`, arranges active local Meta and Lead tabs in Meta and Lead order and records the live tab.
  - **Outgoing pane verification**: A failed close or post-close check exits `75` and names any outgoing pane and tab that remain. The role binding is already committed when this cleanup error is reported.
- `herdarchy handoff prepare --role ROLE --target-kind KIND [--notes-file PATH]` — Snapshots role state and open asks to a handoff bundle file.
- `herdarchy handoff recover --role ROLE [--nudge TEXT] [--json]` — Sends Escape only when the bottom 50 nonblank visible pane lines contain both quota modal cues, confirms dismissal, and then sends an optional nudge.
- `herdarchy handoff spawn --id ID [--profile NAME] [--workspace WORKSPACE_ID] [--cwd PATH] [--timeout DURATION] [--allow-policy-override] [--fresh-session] [-- AGENT_ARGS...]` — Starts a replacement agent in a fresh tab, applies launch settings and policy, clears its temporary name, and stages the handoff.
  - `--profile NAME` replaces `[spawn.<target-kind>]` with a private `[spawn.profiles.NAME]` block, using the same kind and `[worker]` policy rules as `worker spawn --profile`. Profile launches do not inject `[worker]` defaults; caller `AGENT_ARGS` are checked against them and need `--allow-policy-override` to differ. A profile may set `launcher` to one absolute executable path; Herdarchy quotes the path and arguments for the shell, waits for the requested agent kind to become ready in the pane, then assigns the temporary name before clearing it and staging the handoff. Without a profile, `handoff spawn` applies the target kind's `pre_command`, `env`, and `extra_args`. A failed `pre_command` creates no tab, exits `75`, and leaves the handoff `preparing`.
  - Same-engine `agy` handoffs resume the outgoing conversation when a session ID is available and no resume or continue argument is supplied. `--fresh-session` starts without that automatic resume.
- `herdarchy handoff stage --id ID --pane PANE_ID` — Verifies the replacement pane is live in `herdr`, matches `--target-kind`, and does not belong to another role.
- `herdarchy handoff status [--role ROLE] [--all]` — Lists open (or all) handoff records.

### Mail (`mail`)

See the [Mail guide](../site/content/docs/guides/mail.md) for message kinds, commands, and verdicts, and [Mail Internals](mail.md) for hooks, retries, and Inbox feeds.

- `herdarchy mail ack-relay` — Internal entry point for SSH relay acknowledgment.
- `herdarchy mail close ID REASON|-` — Withdraws your open ask, including a consultation handoff ask, or closes a reply or note sent to you.
- `herdarchy mail export-relay` — Internal entry point for exporting unread `meta`-bound mail over SSH.
- `herdarchy mail forward ID --to ROLE [BODY|-]` — Forwards an open ask or forward up the chain.
- `herdarchy mail hook ...` — Internal entry point for agent lifecycle hooks (`--host claude|codex|agy`).
- `herdarchy mail receive-relay` — Internal entry point for ingesting inbound SSH relay payloads.
- `herdarchy mail reply ID BODY|-` — Answers an open ask or forward and relays the answer down forwarded chains.
- `herdarchy mail send` — Sends an ask (`--to ROLE --ask --due T`, at most 4 hours ahead, with repeatable `--after REF` prerequisites and optional `--task ID`), a note (`--to ROLE --note`), or a direct answer/closure (`--re ID`); `--machine LABEL` uses SSH relay. A machine-bound ask with `--after` stays on the coordinator until its prerequisites are satisfied.
- `herdarchy mail sweep [--every DURATION] [--remotes] [--with-patrol] [--auto-cleanup] [--print-feed]` — Evaluates pending PR dependencies, audits unhandled mail, and writes Inbox findings. A waiting ask with a failed prerequisite appears as `dep_failed`, remains open, and sends one waking note to its sender. With `--notify-meta`, a local `past_due` episode of an active Worker under an active Lead sends a waking note to that Lead first, then to `meta` if it stays open for 60 minutes. GitHub CLI errors leave edges pending, report a warning, and exit `75`.
  - **Findings**: `BLOCKED`/`QUESTION` notes on shown asks produce a `blocked` line. A Codex hook review screen or the existing approval failure produces `hook_failure` with an approve-and-restart action instead of `silent`.
  - **Remote and patrol flags**: `--remotes` syncs relays and mirrors enabled remote `herdr` hosts over SSH; `--with-patrol` also refreshes `herdarchy-patrol.json`. Only one sweep at a time runs these phases: when another sweep holds `remote-sweep.lock` in the state root, or the lock cannot be opened, the pass prints a notice to stderr, skips them (including the patrol of the local host and the remote workspace sort), and still completes the local sweep.
  - **Auto-cleanup**: `--auto-cleanup` removes a clean implementation worktree only after confirming no open PR exists and HEAD is merged or on the default branch. It fetches GitHub's default branch once per repository and queries PR state twice per eligible branch per sweep, keeping the worktree if any GitHub query or default-branch fetch fails. It always covers every role, whichever pane runs the sweep. `cleanup` applies the same checks; explicit `worker collect` does not.
- `herdarchy mail sync-remotes [--machine LABEL]` — Flushes pending outbound SSH relays and pulls unread `meta`-bound mail from remote machines.

### Patrol (`patrol`)

See the [Patrol guide](patrol.md) for finding definitions, Inbox feed output, and `meta` wake notes.

- `herdarchy patrol [--remotes=true] [--local-only] [--dry-run] [--check-clean] [--every DURATION] [--notify-meta=true] [--json]` — Checks local and enabled remote `herdr` hosts, refreshes the `herdarchy-patrol.json` Inbox feed, and sends one waking note to `meta` per active episode.
  - **Finding categories**: Classifies transport/SSH errors, sign-in/auth expiration, API-error/quota failures, enforcer liveness, Lead health (including placement drift with `herdarchy role move` hints), blocked agents, empty-shell workspaces and tabs, and leftover tabs.
  - **Dropped names**: A normal patrol pass restores an unnamed live agent only when one active local role matches its pane and agent kind, no live agent holds that role name, and no open handoff references the role or pane. `--dry-run`, `--check-clean`, and `--local-snapshot --dry-run` report `name_dropped` without restoring the name.
  - **Home workspace exemption**: The home `~` workspace is exempt from `empty_shell_workspace`; patrol preserves one idle bare-shell tab there as an anchor and reports additional ones as `empty_shell_tab`.
  - **Read-only check mode**: `--check-clean` runs read-only, prints per-host finding counts, and exits non-zero if any finding exists or any host check fails.
- `herdarchy patrol --local-snapshot` — Internal helper invoked over SSH by `patrol --remotes`; a normal snapshot may restore a safely matched dropped name, while `--dry-run` keeps it read-only.

### Policy overrides (`policy override`)

Use `--max-concurrent profile:NAME=N` to set a timed profile cap. It overrides `[spawn.profiles.NAME].max_concurrent`, while the engine and profile caps are both enforced at spawn.

- `set [--worker-kind KIND] [--review-backend KIND] [--max-concurrent KIND=N|profile:NAME=N ...] --until T --reason TEXT [--json]`, `status [--include-expired] [--json]`, and `clear (--key KEY | --all) --reason TEXT [--json]` manage timed overrides and their audit events.
  - **Hosts**: Each command acts on the local host. `--machine LABEL` acts only on that enabled remote `herdr` machine, and `--remotes` acts on the local host and every enabled remote machine, as in `patrol` and `mail sweep`. Both use SSH and exclude each other. `set` resolves a relative `--until` once, so every host gets the same UTC expiry.
  - **Results**: With a host flag, `--json` reports `data.hosts`, with `machine`, `ok`, and either `data` or `error_code` and `error` for each host. A failed host does not stop the others; the command then exits `75` with outcome `partial` and can be rerun safely.
  - **Blocked Leads**: `set --resume-blocked` also sends one waking note to each active local Lead with an unresolved `api_quota_limit` patrol episode. It never replays a failed command, does not notify Leads on remote hosts, and cannot be combined with `--machine`.

### Review (`review`)

- `herdarchy review [--criteria FILE | --criteria-text TEXT] [--pr NUM|URL] [--base REF] [--pr-body FILE] [--backend agy|codex|claude] [--profile NAME] [--cwd DIR] [--include-prior=true]` — Runs an isolated, read-only independent review and persists `(git_common_dir, head_sha)` verdicts in the `reviews` table.
  - **Prior findings**: When the latest review on this repository branch has findings, check only their resolution and concrete regressions introduced by the fixes. `--include-prior=false` requests a fresh review without resetting the rejection count.
  - **Repeated REJECTs**: After three consecutive `REJECT` verdicts on one repository branch, every caller stops, including Meta and standalone shells. An active role with a parent ends its turn with `QUESTION:`, summarizing repeated findings and proposing another approach. A parent ask or reply (not a note) after the latest rejection permits that role to retry. Otherwise, obtain explicit user approval after the latest rejection and record it for the Git common directory, branch and current HEAD: `herdarchy decision record --key KEY --kind approval --repo GIT_COMMON_DIR --operation review-retry:BRANCH --head SHA approved`. Workflow limits still apply independently.
  - **Isolation and backends**: Locks review criteria to the parent SQLite `ask` for tracked Workers, attaches HEAD `evidence`, enforces repository-boundary `PreToolUse` `read_file` isolation for `agy`, and runs `claude` in read-only plan/safe mode (default model `opus`).
  - **Named profiles**: `[review.profiles.<name>]` is accepted only in `private.toml`. It requires `backend = "agy"`, `"codex"`, or `"claude"` and replaces that backend's `[review.<backend>]` settings completely. If `--backend` is omitted, Herdarchy uses the profile's backend; if supplied, it must match or the command exits `2`. Review-wide settings such as `timeout_seconds` and `max_packet_bytes` still apply. `unset_env` removes caller variables from both an `agy` `pre_command` and the reviewer process; a variable cannot appear in both `env` and `unset_env`, and locked isolation variables cannot be removed.
  - **Explicit-only profiles**: Set `require_explicit = true` on a review profile to skip it during automatic `profile_order` selection; `--profile NAME` still selects it. If no automatic profile remains, pass `--profile NAME`, resume a paused profile, or add an eligible profile to `profile_order`.
  - **Signed-in `agy` profiles**: `use_host_auth` defaults to `false`. Set it to `true` on an `agy` profile to link only `.gemini/antigravity-unified-session` and `Library/Keychains` from the caller's `HOME` into the temporary reviewer `HOME`. `HOME`, `XDG_CONFIG_HOME`, and `XDG_STATE_HOME` remain temporary, so global rules and skills stay hidden. This option is supported only on macOS and fails before the reviewer starts if either source path is unavailable. It is not a field of `[review.agy]`.
  - **Codex profile distinction**: `herdarchy review --profile example-alt` selects a Herdarchy configuration in `private.toml`. `[review.codex].profile` selects a native Codex configuration profile and remains available when no Herdarchy profile is selected.
  - **Cross-family review and order**: In `private.toml`, `[review].require_different_family = true` (false by default) refuses a reviewer from a family that implemented the change. Families combine active roles whose resolved worktree matches the reviewed worktree (or the caller Worker if no active role owns it) and exact-address `Co-authored-by` trailers since the target merge base (`noreply@openai.com` = `codex`, `noreply@anthropic.com` = `claude`, `noreply@google.com` or `antigravity@google.com` = `agy`). If neither source identifies a family, or the role store or Git range cannot be read, review is refused; add a recognized trailer or run from the active tracked Worker worktree. A missing trailer does not block when another source identifies a family. A false or missing trailer can only be caught while the implementing role is active. `agy` is one family regardless of model. When enabled, `review check`, `gate pre-push`, public PR creation and merge gates, and merge `decision ask` recheck stored reviews against the current HEAD families, including range-diff carry-over. A missing or unrecognized reviewer backend is refused. No flag or environment variable bypasses this setting. `[review].profile_order` is an optional ordered list of names from `[review.profiles]`. When neither `--backend` nor `--profile` is supplied, Herdarchy chooses the first listed profile outside the implementer families when cross-family review is required; with that rule off, it chooses the first listed profile. The selected profile follows normal `--profile` behavior. Classified usage-limit failures advance to the next eligible profile only when neither `--backend` nor `--profile` was supplied; other failures stop. `profile_order` names must be configured and unique.
  - **Subcommands**: `review check` verifies an exact HEAD `ACCEPT` verdict (or linear `git range-diff` rebase carry-over); `review list` lists recorded reviews.
  - **Filtered diff hunks**: Review packets list every changed path in `changed_files` but omit diff hunks for binary files, lockfiles (`go.sum`, `uv.lock`, `package-lock.json`, `pnpm-lock.yaml`, `yarn.lock`, `cargo.lock`, `poetry.lock`, `gemfile.lock`, `composer.lock`, `flake.lock`, `bun.lock`, `bun.lockb`), and generated files ending in `.pb.go`, `_generated.go`, `.gen.go`, `.min.js`, `.min.css`, `.svg`, or `.snap`. Hunks are also omitted for paths marked `linguist-generated=true` (or set without a value) in the reviewed HEAD's `.gitattributes`; explicit unset or `false` attributes and attribute lookup failures retain the hunks.

### Service (`service`)

Commands under `service` manage a macOS LaunchAgent wrapper around `herdarchy mail sweep`:

- `herdarchy service install [--every 2m] [--remotes] [--patrol] [--auto-cleanup] [--bin PATH] [--label LABEL] [--no-load]` — Installs and loads the LaunchAgent (by default running `--remotes --with-patrol --auto-cleanup` every 2 minutes).
- `herdarchy service status [--label LABEL]` — Reports whether the LaunchAgent is installed and loaded.
- `herdarchy service uninstall [--label LABEL]` — Unloads and removes the LaunchAgent.

### Shell tabs (`tab`)

Commands under `tab` open non-agent shell tabs and manage human consultation panes:

- `herdarchy tab create [--workspace ID] [--cwd PATH] [--label LABEL] [--json]` — Opens a background non-agent shell tab via `herdr tab create --no-focus` without starting an agent or registering a store role. Safe under `[hierarchy] mode = enforce`; defaults `--workspace` to `HERDR_WORKSPACE_ID` and returns `workspace_id`, `tab_id`, and `pane_id`.
- `herdarchy tab consult --workspace ID|LABEL --cwd DIR --kind agy|claude|codex (--prompt TEXT | --prompt-file PATH | --blank) [--label TITLE] [--launcher PATH] [-- AGENT_ARGS...]` — Opens and marks a consultation pane, delivering prompt text after the agent is ready unless `--blank` is selected. Prompt text may span lines. Workspace labels resolve when unique, defaulting to `HERDR_WORKSPACE_ID` when omitted; `[spawn.<kind>]` settings apply unless `--launcher` is passed, in which case that path runs directly with the supplied arguments.
- `herdarchy tab consult --pane PANE_ID --kind agy|claude|codex (--prompt TEXT | --prompt-file PATH | --blank) [--launcher PATH] [-- AGENT_ARGS...]` — Marks and relaunches an existing shell pane as a consultation pane, delivering prompt text after the agent is ready unless `--blank` is selected.
- `herdarchy tab consult --mark PANE_ID [--label TITLE] [--clear]` — Sets or clears the consultation mark without launching an agent; `--label` updates the managed consultation title and cannot be combined with `--clear`. Only an operator shell (no tracked role) or `meta` may call `consult`; `lead-*` and `worker-*` callers are refused.
- `herdarchy tab consult handoff --to ROLE (--ask --due T [--after REF...] | --note) [--file PATH | BODY...|-] [--task ID] [--json]` — Sends a message from the `HERDR_PANE_ID` pane only when it has `herdarchy-consult=1`; its sender is `consult-<hash>` derived from the pane ID and is not tracked as a role. `--to` must be `meta` or an active tracked role. Handoff asks use the mail due-time limit; both asks and notes wake the recipient. Repeatable `--after REF` holds an ask in `waiting` until its prerequisites are satisfied; only then does its due time start and its recipient wake. The body comes from inline arguments, standard input (`-`), or `--file` (exclusive with inline body).

Patrol and cleanup skip panes marked with `herdarchy-consult=1`, including untracked tabs targeted by `cleanup --include-untracked`.

### Status, store & tree

Inspect live-versus-tracked role alignment and manage the local SQLite store (see the [Store guide](../site/content/docs/guides/store.md) for `private.toml` setup):

- `herdarchy tree plan [--json]` — Compares live `herdr` agents against tracked roles and prints proposed adopt, rename, or `herdarchy role move` placement-drift fix commands while leaving empty shell workspaces untouched.
- `herdarchy tree show [--format text|mermaid|dot] [--all] [--json]` — Shows the role hierarchy, open asks, dependency edge states, derived workflow stage and rework count, and transitive `blocks=N` counts. Text is the default; Mermaid and DOT render the same graph. `--json` cannot be combined with a diagram format. Live status falls back to store data when `herdr` is unavailable; `--all` includes collected and closed roles.
- `herdarchy status [--enforcers]` — Reads the local store without calling `herdr` or the network, and lists active policy overrides. With `--enforcers`, also prints recent hook/gate liveness events, Codex plugin hook trust, and Meta/Lead engine policy drift, using live `herdr` agents when available and recorded engines otherwise.
- `herdarchy store init --target TARGET` — Initializes the local SQLite store at the current schema version for the target named in `deployment.local_target`.
- `herdarchy store migrate` — Creates a mode-`0600` backup of an older enrolled store and upgrades it in place to the current schema version.

### Roles (`role`)

- `herdarchy role arrange [ROLE | --all] [--label LABEL] [--json]` — Orders the whole tabs of active local Meta and Lead roles first in their workspace, Meta first and Leads in current order, then leaves every other tab in order without changing focus. With no role, it uses the tracked role in `HERDR_PANE_ID`; `--all` arranges all active local roles and accepts roles sharing a workspace. Meta uses `handoff.meta_tab_label` unless `--label` overrides it. Lead labels stay managed (`🤖 ...`), so `--label` is refused for a Lead. The command updates `roles.tab_id`; `handoff arrange-meta` uses the same placement helper.
- `herdarchy role move ROLE [--workspace WS_ID | --new-workspace [--label TEXT]] [--parent ROLE] [--json]` — Moves a live tracked role pane to an existing `herdr` workspace (`--new-tab --no-focus`, closing a sole idle bare-shell tab there after verifying the move) or into a new background workspace (`--new-workspace --no-focus`, without creating a spare shell tab), projects the role name and current status onto its tab label, and/or updates `parent_role` atomically in the local store.
- `herdarchy role pause [--role R] --until RFC3339 [--reason TEXT] [--json]` — Pauses nudges and `unread`/`silent` sweep alerts for an active role (defaulting to `HERDR_PANE_ID`) until a future UTC timestamp; expired pauses clear automatically on the next `mail sweep` or `mail send`.
- `herdarchy role rename OLD NEW` — Atomically renames a live idle or done role in `herdr` and the local store, sends a quiet rename note, and syncs a dedicated linked worktree workspace label.
- `herdarchy role resume [--role R] [--json]` — Clears a role's timed pause immediately and nudges it if eligible.
- `herdarchy role tab-title [--herdr-event]` — Internal hook and event entry point that projects current Herdr and store state onto active tracked role and marked consultation tabs. It leaves unmanaged tabs unchanged and derives role labels from the role name alone. Prefixes are `🤖` for Meta and Leads, `💬` for consultations, and none for Workers. Status priority is collected (`🏁`, unless working), blocked (`✋`), waiting on a user question (`❓`), error (`🚨`), working (`🚧`), done (`✅`), then idle (`💤`). `PreToolUse` and `PostToolUse` of a question tool (`ask_question`, `AskUserQuestion`, `request_user_input`) set and clear the pane token `herdarchy-question=1`; a later mail hook that starts or ends a turn clears a leftover token. `worker collect --keep-open` applies `🏁` once; later syncs leave that pane's label unchanged. Configured `handoff.meta_tab_label` and `--label` values from `handoff arrange-meta` or `role arrange` are temporary; the next projection sync replaces them with the managed role label.
- `herdarchy role title [--pane PANE_ID] [--json]` — Prints the name of an active tracked role. JSON includes `tier`, `title` (the same role name), and `ask_id` (empty); `--pane` defaults to `HERDR_PANE_ID`, and missing, inactive, unsupported, or unreadable stores or untracked panes print empty output and exit `0`.

### Worker (`worker`)

Only `meta` or an active `lead` may spawn children; `worker` callers are refused (`hierarchy_refused`, exit `2`).

- `herdarchy worker adopt NAME [--pane PANE_ID] [--as lead|worker|meta] [--parent ROLE] [--kind claude|codex|agy] [--repo PATH] [--worktree PATH]` — Registers an already-running `herdr` agent into the local SQLite `roles` table so mail hooks, `worker list`, `patrol`, and `cleanup` track it.
  - **Pane sync and idempotency**: Renames an unnamed pane via `herdr agent rename` when `--pane` is passed, refreshes tab and workspace metadata idempotently on same-pane re-adoption, and refuses duplicate pane ownership or conflicting active panes.
  - **Lead adoption rules**: New `--as lead` roles default `parent_role` to `meta` (same-pane re-adoption preserves stored values, including legacy empty `parent_role`), explicit empty `--parent ""` is refused, and adopting a Lead inside `meta`'s active workspace (resolved from live `herdr agent list`, falling back to the active `meta` store row) is refused under `[hierarchy] mode = enforce` and warned about otherwise.
- `herdarchy worker collect NAME [--keep-open] [--close] [--remove-worktree] [--force]` — Collects a finished role and, by default, closes its tab or removes its clean linked worktree (pass `--keep-open` to leave the pane and worktree intact).
  - **Safety guards**: Refuses when open asks or active children remain unless `--force` is given, and exits `2` when the linked worktree has uncommitted changes (tracked, staged, or untracked non-ignored files) or its `git status` check fails.
  - **Dirty worktrees and fallback**: `--force` never removes a dirty worktree—commit or stash first, or pass `--keep-open --force` to collect the role while keeping the worktree. Herdarchy never passes `--force` to `herdr` or `git` during worktree removal, and falls back to `git -C <repo_root> worktree remove` if `herdr` returns `workspace_not_found` while the directory still exists on disk.
- `herdarchy worker list [--tree] [--all]` — Lists active (or all) tracked roles alongside their live `herdr` status and open-ask counts.
- `herdarchy worker spawn [NAME] [--kind claude|codex|agy] [--profile NAME] [--as worker|lead] [--workflow impl-review|impl-review-pr [--max-rework N]] [--ask TEXT|--prompt-file FILE --after REF...]` — Creates a pane or linked worktree, starts the agent under policy defaults, records the hierarchy, and optionally files an initial ask gated by repeatable prerequisites. A workflow defaults to three rework reviews; `--max-rework` requires `--workflow` and must be non-negative.

  - **Placement**: Non-implementation roles open a background `herdr` tab (`--cwd`); implementation roles pass `--implementation --repo PATH --branch NAME [--base REF]` to run in a dedicated Git worktree workspace.
  - **Policy defaults**: Enforces `[worker]` defaults (`default_model`, `default_effort`, `default_permission_mode`) and refuses disallowed bypass flags.
  - **Per-kind launch settings**: Without `--profile`, applies optional `[spawn.claude]`, `[spawn.codex]`, and `[spawn.agy]` blocks (accepted only in `private.toml`, like `[review]`):

    ```toml
    [spawn.agy]
    pre_command = ["/path/to/launcher", "--ensure-only"]  # argv run before the pane is created
    env = { EXAMPLE_VAR = "value" }                        # set in the new pane's shell
    extra_args = ["--settings", "/path/to/settings.json"]  # agent args placed before AGENT_ARGS

    [spawn.claude]
    extra_args = ["--remote-control"]
    ```

    `pre_command` runs after policy checks and must succeed; failure creates no pane and exits `75` (`spawn_pre_command_failed`). `env` passes through `herdr tab create --env` (for `--implementation`, where `herdr worktree create` takes no environment, Herdarchy starts the agent in a new tab of the worktree workspace with `env` applied and closes the initial tab). `extra_args` appear before `AGENT_ARGS` in `herdr agent start`, and `[worker]` policy checks validate both—refusing conflicts with exit `2`. If a launch argument list ends with a bare flag (no `=value`) and the next list begins with a positional value, `spawn` refuses so the flag cannot consume that value; start the next list with a flag or use `--flag=value`.

  - **Named launch profiles**: `--profile NAME` selects a `[spawn.profiles.NAME]` block from `private.toml`. The block requires `kind = "claude"`, `"codex"`, or `"agy"` and may set `launcher`, `pre_command`, `env`, `unset_env`, and `extra_args`. `require_explicit = true` excludes the profile from automatic selection while allowing `--profile NAME`. When both `--kind` and `--profile` are omitted, `worker_profile_order` or `lead_profile_order` selects the first profile for that tier that is not explicit-only or paused; the profile supplies its own kind. If no profile remains, `worker spawn` exits `2` and suggests resuming a paused profile or passing `--profile` explicitly. An explicitly selected paused profile still runs with a stderr notice. Order entries must be non-empty, unique, configured profiles, and Lead order entries must use a kind in `lead_allowed_kinds`. `launcher`, when present, must be one absolute executable path; it is shell-quoted and invoked with the same ordered agent arguments as a normal start. Herdarchy waits for that kind to be ready in the new pane before assigning the role name. The profile replaces the matching `[spawn.<kind>]` block completely. When `--kind` is omitted, the profile supplies the kind ahead of `lead_default_kind`; a conflicting `--kind` or unknown profile exits `2` before launch side effects. A missing or non-executable launcher exits `2` before launch side effects. A profile's launch arguments and environment are not checked against `[worker]` defaults. With a profile, defaults are not injected into the launched arguments; caller `AGENT_ARGS` are checked against them and need `--allow-policy-override` to differ. A profile may set `skip_tier_args = true` to omit Lead/meta arguments.

    ```toml
    [spawn.profiles.example-alt]
    kind = "codex"
    launcher = "/opt/example/bin/agent-wrapper" # optional executable path
    pre_command = ["example-prepare"]
    env = { EXAMPLE_MODE = "alternate" }
    unset_env = ["EXAMPLE_PROXY_URL"] # removed before the agent starts
    extra_args = ["--model", "model-example"]
    skip_tier_args = true # omit Lead/meta arguments for this launch
    ```

    `unset_env` removes variables from the new pane's shell after its startup files run and before the agent or `launcher` starts, including in `--implementation` worktrees and `handoff spawn`. It needs a Bourne-style shell such as `sh`, `bash`, or `zsh`, and does not affect `pre_command`. Names use letters, digits, and underscores, and cannot also appear in `env`. It is accepted only in named profiles.

  - **Lead and meta launch arguments**: `[spawn.tier_args.lead]` and `[spawn.tier_args.meta]` map agent kinds to argument lists. They are inserted between launch `extra_args` and caller `AGENT_ARGS` for Lead and meta launches, including handoffs. `{role}` becomes the role name; Workers never receive these arguments. Keep model and effort in launch `extra_args`, because Patrol `launch_drift` does not read `tier_args`.

  - **Initial ask and startup readiness**: Optionally accepts `--ask BODY` (or `--prompt-file PATH`) with `--due` (at most 4 hours ahead, validated before opening the tab) and `--task`. Before running `herdr agent start`, `spawn` waits up to `--timeout` (default `60s`) until the new pane's shell owns the terminal foreground alone (`herdr pane process-info`), retrying `agent_pane_busy` within that window and cleaning up the created tab or worktree workspace on timeout. After a Codex agent starts, `spawn` reads its pane once: a hook review screen or hook approval failure (`codex_hook_approval_required`), or an unreadable pane (`codex_startup_inspection_failed`), cleans up the same way, registers no role, and exits `75`.

### Workspaces

- `herdarchy workspace sort [--dry-run] [--remotes | --local-only] [--machines=false] [--herdr-event] [--json]` — Pins the active `meta` workspace and its linked worktrees first, followed by other home workspaces labeled `~` and their linked worktrees (deduplicating a `~` workspace that contains `meta`), and then remaining top-level workspaces sorted by label. Also sorts saved SSH machines; Herdr workspace events sort local workspaces only.

Install the Herdr plugin for automatic tab labels and workspace sorting with `herdr plugin install herdarchy-dev/herdarchy/plugins/herdr`, or link a local clone with `herdr plugin link ./plugins/herdr`.

### Task plans

`plan apply` accepts TOML or JSON manifests. A step may use `preset = "pr-rollout"` to expand into implementation, merge-approval, merge-and-collection, and optional rollout asks before validation and preview. Set `decision` to a key, optionally prefixed with `decision:`; `gate_to` defaults to `meta`, and `rollout_to` adds the final rollout ask. Later steps may depend on the preset step ID, which resolves to its terminal expanded step.

---

## Exit codes and `--json`

Herdarchy uses five exit codes consistently across CLI commands to distinguish success, errors, deterministic refusals, temporary dependency failures, and waiter restarts:

| Exit code | Meaning                                                                                                                                                                                                       |
| --------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `0`       | Success (`outcome: "ok"`).                                                                                                                                                                                    |
| `1`       | Invocation, configuration, store, or output error (`outcome: "error"`).                                                                                                                                       |
| `2`       | Refused by a deterministic safety gate — e.g. `hierarchy_refused`, missing DONE evidence, stale approval HEAD, dirty worktree/open asks on `worker collect`, invalid handoff transition (`outcome: "error"`). |
| `75`      | Temporary dependency failure or partial completion — e.g. `herdr` unavailable, `store_busy`, partial cleanup, or pending SSH relay delivery (`outcome: "error"` or `"partial"`). Retry later.                 |
| `76`      | A mail waiter must restart after its executable or supported store schema changes. The Claude hook wakes the session to start a fresh waiter.                                                                 |

Commands that support `--json` emit a `schema_version: 1` envelope containing `command`, `outcome`, `data`, `operation_id`, and `error` (`code`, `message`, `scope`, `next_action`).

## Further reading

- [Plugins and Hooks](../site/content/docs/guides/plugins-and-hooks.md) — plugins for agent CLIs and Herdr events
- [Gates and Evidence](../site/content/docs/guides/gates-and-evidence.md) — evidence, reviews, approvals, and deterministic gates
- [Handoffs](../site/content/docs/guides/handoffs.md) — moving Meta or a Lead to a new session or engine
- [Multiple Machines](../site/content/docs/guides/multiple-machines.md) — remote hosts, mail relay, and workspace order
- [Mail](mail.md) — messaging semantics, hooks, retries, and Inbox feeds
- [Patrol](patrol.md) — host health, findings, and Meta wake notifications
- [Store](store.md) — local store setup, migration, and deployment config
- [Design](design.md) — architecture, roles, and design decisions
- [Agent Skill](../skills/herdarchy/SKILL.md) — operational guide for agents running under Herdarchy
