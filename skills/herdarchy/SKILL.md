---
name: herdarchy
description: Orchestrate hierarchical multi-agent sessions across local and remote Herdr hosts using the herdarchy CLI. Use when acting as Meta or a Lead to spawn, mail, verify evidence, record decisions, collect, clean up, patrol, or hand off Claude Code, Codex, and Antigravity agents in Herdr.
---

# Herdarchy Orchestration

Herdarchy coordinates a parent-child tree of named Herdr agents (`meta` → `lead` → `worker`) across the local coordinator and enabled remote Herdr machines over hardened SSH. Pair this skill with the `herdr` skill for low-level pane and workspace operations.

## Core Invariants

1. **Hierarchy, names and placement (D-9 in `docs/design.md`):** `meta` starts Leads and research or design Workers; a Lead starts Workers; a Worker starts nothing (`hierarchy_refused`, exit 2). Meta does not start implementation Workers and a Lead does not start another Lead. Names follow the policy (`meta`, `lead-<project>`, `worker-<engine>-<task>`); do not invent others. Configure `[naming.engines]` to map model glob patterns to engine slugs so `worker spawn --task <task>` derives `worker-<engine>-<task>` automatically (and `--engine` overrides it; leads accept `--project`). When `[hierarchy] mode = "enforce"` is set, `gate bash` refuses direct `herdr tab create`, `herdr workspace create`, `herdr workspace rename`, and `herdr agent rename`—use `herdarchy tab create`, `herdarchy worker spawn`, and `herdarchy role rename` instead.
2. **Worktree isolation & worker policy:** Implementation workers must be spawned with `--implementation --repo <path> --branch <branch>` so every code-editing worker owns a dedicated Git worktree workspace. Spawned leads (`--as lead`) require `--repo <path>` and run in that repository's main `herdr` workspace using a private state directory under `$XDG_STATE_HOME/herdarchy/leads/<project>` (creating the workspace if missing). Research and review Workers run in a new tab of their parent's workspace. `worker spawn` enforces `[worker]` policy defaults (`default_model`, `default_effort`, `default_permission_mode`) and refuses disallowed bypass flags.
3. **Mail over hooks (no polling loops, no manual nudging):** Agents communicate through `herdarchy mail`, not ad-hoc prompt injection.
   - Host plugins live symmetrically under `plugins/{claude,codex,antigravity}/hooks.json`, with this skill at `skills/herdarchy/SKILL.md`.
   - Claude Code uses the `herdarchy` plugin (`asyncRewake`); never manually nudge a Claude pane.
   - Codex and Antigravity use their native hooks plus Herdarchy's empty-input-guarded wake nudge.
   - Verified marked consultation panes receive the same mail wake and hook delivery.
   - `herdarchy role tab-title` (internal hook/event handler) manages deterministic Herdr tab labels; manual `herdr tab rename` and `herdr tab set-title` are refused by `gate bash`.
   - Ask due times (`--due`) must be in the future and at most `4h` ahead.
   - End a turn with a leading `DONE`, `BLOCKED`, or `QUESTION` line so the Stop hook files the verdict automatically.
4. **Evidence and HEAD-bound approvals over reports:**
   - Implementation roles cannot file `DONE` without passing `herdarchy evidence` bound to the current HEAD SHA (or an explicit `evidence waiver`).
   - Register user questions and approvals via `herdarchy decision ask|record|check` (refuses re-asking already-answered decisions unless `--supersede`, refuses merge asks without passing `evidence pr`, and binds approvals to the exact HEAD SHA).
   - Never run `herdr server stop` or close workspaces/tabs not created by your role.

## Human Consultation Panes

Open or relaunch a consultation pane with exactly one of `--prompt <text>`, `--prompt-file <path>`, or `--blank`. Prompt text is delivered after the agent is ready; `--blank` explicitly opens an empty pane. The same choice is required with `--pane <pane>`. `--mark` rejects all three flags. Only a user shell or Meta may open or relaunch a pane; Leads and Workers cannot.

## Spawn, Inspect, Collect, and Clean Up

```bash
# Lead: spawn an implementation worker (--task is required; optional NAME must match the generated worker-<engine>-<task> name via [naming.engines])
herdarchy worker spawn --kind codex --task fix-login --implementation --repo /path/to/repo --branch fix/login \
  --ask "Fix the login bug and run tests" --due +30m

# Meta only: start the Lead for a project (--repo places it in the repository's main herdr workspace; pass --project when outside the repo; supports --workspace)
herdarchy worker spawn lead-example --kind claude --as lead --project example --repo /path/to/repo

# Spawn a review Worker tab
herdarchy worker spawn --kind claude --task review-42 --ask "Review PR #42" --due +20m

# Open a background non-agent shell tab (safe under [hierarchy] mode = enforce)
herdarchy tab create --workspace w1 --cwd /path/to/repo --label helper-shell

# Adopt an already-running herdr agent (optionally renaming an idle/done role atomically; syncs tab labels and dedicated linked-worktree labels)
herdarchy worker adopt old-name --rename worker-codex-fix-login --pane w1:p2 --as worker --parent lead-example --repo /path/to/repo --worktree /path/to/wt

# Rename a live idle/done role atomically in herdr and the local store (syncs dedicated linked-worktree workspace label)
herdarchy role rename old-name worker-codex-fix-login

# Inspect the role tree, reconciliation plan (proposed adopt/rename fixes & workspace_label_mismatch), live herdr states, and enforcer/hook health
herdarchy worker list --tree
herdarchy tree plan --json
herdarchy status --enforcers

# Collect a finished role (refuses open asks, active children, or dirty worktrees unless --force)
herdarchy worker collect worker-claude-review-42 --close
herdarchy worker collect worker-codex-fix-login --remove-worktree

# Audit orphaned roles, worktrees, and leftover tabs (--dry-run is the default)
herdarchy cleanup --dry-run
# Close safe tracked leftover tabs (done, or idle >= 15m since last turn change) and low/medium orphans.
# Active leads are resident and always kept ("lead (resident)"); close one only with `herdarchy worker collect`.
# Active workers with no received message/ask are kept ("high" risk) by cleanup --apply and mail sweep --auto-cleanup; close via `worker collect` or `cleanup --apply --force`.
# Worktrees with an open PR are always kept, even with --force (discard one only with `worker collect`); worktrees not confirmed as merged need --force.
# A lead cleans only its descendants and its own workspace; --all covers every lead. Workers cannot --apply.
herdarchy cleanup --apply
# Opt in to closing untracked done/idle herdr tabs only after confirming with the user
herdarchy cleanup --apply --include-untracked
```

## Evidence, Decisions, and Gates

```bash
# Record verifiable proof bound to current HEAD (required before implementation roles file DONE)
herdarchy evidence run --timeout 30m --role worker-codex-fix-login --cwd /path/to/repo -- make test
herdarchy evidence deploy --timeout 30m --targets host-a,host-b --role worker-codex-fix-login -- ./deploy-check.sh
herdarchy evidence pr 42 --repo owner/repo --role worker-codex-fix-login
herdarchy evidence list --role worker-codex-fix-login

# Register, record, and verify user decisions and HEAD-bound approvals
herdarchy decision ask --key owner/repo:pr-42:merge --kind approval --operation merge --cwd /path/to/repo "Approve merge of PR #42?"
herdarchy decision record --key owner/repo:pr-42:merge --cwd /path/to/repo "approved"
herdarchy decision check --key owner/repo:pr-42:merge --cwd /path/to/repo

# Isolated read-only independent review (--backend agy|codex|claude; defaults to agy, and claude defaults to model opus)
# Tracked workers with an open parent ask must omit --criteria / --criteria-text (criteria lock to the parent ask).
herdarchy review --backend agy --cwd /path/to/repo --criteria-text "Verify behavior and tests"
herdarchy review check --cwd /path/to/repo

# Pre-action command and outbound text gates
# `gate pre-push` uses worker.diff_budget (overridden by positive lint.max_diff_lines) and counts additions only; deletions and binary rows do not count.
herdarchy gate bash --cwd /path/to/repo --approval-key owner/repo:pr-42:merge --command "gh pr merge 42 --squash"
herdarchy gate text --file /tmp/pr-body.md

```

`gate bash` refuses overrides of `XDG_CONFIG_HOME` or `XDG_STATE_HOME` for `herdarchy`. Use the configured policy and state directories.

`review` includes the latest findings on this repository branch by default (`--include-prior=false` omits them). After three consecutive `REJECT` verdicts, stop regardless of caller or HEAD changes. If you have a parent, end with `QUESTION:` summarizing recurring findings and a different approach. An active role can retry on a parent ask or reply newer than the latest rejection, not a note. Otherwise obtain explicit user approval after that rejection and record it for the Git common directory, branch and current HEAD: `herdarchy decision record --key KEY --kind approval --repo GIT_COMMON_DIR --operation review-retry:BRANCH --head SHA approved`. Workflow limits still apply.

`evidence run` and `evidence deploy` default to a 30-minute command timeout. Set `--timeout` to a positive duration when a different bound is needed; expiry records failed evidence with the timeout value.

## Mail and Cross-Host SSH Relay

Caller identity comes strictly from the active store role bound to `HERDR_PANE_ID`.

```bash
# Local ask (due <= 4h) or note
herdarchy mail send --to worker-codex-fix-login --ask --due +30m --task T-1 "Investigate flaky test"
herdarchy mail send --to worker-codex-fix-login --note "Heads up: main was updated"

# Forward a child's question up the chain (meta may forward to user)
herdarchy mail forward <message-id> --to meta

# Reply to an open ask or forward (relays down any forward chain atomically)
herdarchy mail reply <message-id> "Approved; proceed with option A."

# Withdraw an ask you sent, or close a reply addressed to you
herdarchy mail close <message-id> "Superseded by new plan"

# Cross-host ask from meta to a role on an enabled remote herdr machine (SSH relay)
herdarchy mail send --machine <machine-label> --to lead-remote --ask --due +30m "Run benchmark"

# Pull meta-bound replies/asks from remotes and retry any pending outbound deliveries
herdarchy mail sync-remotes
herdarchy mail sync-remotes --machine <machine-label>
```

A verified consultation pane may withdraw its own handoff ask or close replies and notes addressed to its derived identity.
It cannot close asks addressed to it or other senders' asks.

Remote hosts require zero background daemons. `herdarchy mail send --machine` delivers over hardened SSH (`BatchMode=yes`, `ControlMaster=no`, `ClearAllForwardings=yes`) and queues locally on transient failures for automatic idempotent retry on `mail sync-remotes`.

## Patrol and Background Service

```bash
# Inspect local + all enabled remote herdr hosts, update herdarchy-patrol.json, and wake meta once per episode
herdarchy patrol --remotes --every 2m --json

# Inspect local host only without SSH or side effects
herdarchy patrol --local-only --dry-run

# Install/check the single macOS LaunchAgent (runs local sweep, SSH relay sync, remote feed mirroring, and cross-host patrol)
herdarchy service install --every 2m --remotes
herdarchy service status
```

`patrol` writes `herdarchy-patrol.json` with generic classifications (`ssh_cert_expired`, `ssh_auth_failed`, `ssh_timeout`, `remote_command_timeout`, `ssh_unreachable`, `herdr_unavailable`, `api_auth_expired`, `api_rate_limit`, `api_quota_limit`, `api_reconnecting`, `api_error`, `enforcer_down`, `due_passed`, `invalid_due`, `stalled`, `blocked`, `leftover_tab`, `untracked_tabs`) and wakes `meta` once per episode via `patrol_notices`. When an infrastructure error occurs (expired SSH cert, network/VPN outage, sign-in expiration, or API quota limit), report it once to the user and pause affected retries until connectivity, auth, or quota recovers.

`patrol` reports a Codex hook review screen when its title and `Trust all and continue` option are visible together, as well as the existing two-line hook approval failure, as `enforcer_down`; approve the hooks and restart the session. `mail sweep` reports BLOCKED/QUESTION notes on shown asks as `blocked` (quoting the verdict line) and either hook condition as `hook_failure`, not `silent`. If `worker spawn --kind codex` encounters the review screen at startup, it stops before registering the role; approve the hooks in a separate Codex session, then retry the spawn to start a fresh session. Periodic `mail sweep --auto-cleanup` checks that implementation worktrees have no open PR and their HEAD is merged or on the fetched default branch. It reads the default branch once per repository and checks PR state twice per eligible branch per sweep; GitHub or fetch failures keep the worktree. `cleanup` applies the same checks; explicit `worker collect` does not.

## Transactional Handoffs (Meta Rotation & Lead Engine Switching)

Use the handoff state machine (`preparing` → `staged` → `committed` | `aborted`) whenever rotating `meta` or switching a Lead between `claude`, `codex`, and `agy`:

```bash
# 1. Snapshot open asks, active children, and optional notes into a 0600 bundle
herdarchy handoff prepare --role meta --target-kind codex --notes-file /path/to/notes.md --json

# 2. Start the replacement agent in a fresh tab; startup stages the handoff
herdarchy handoff spawn --id <handoff-id>
# Do not run raw `herdr agent start`; handoff spawn applies policy and clears its temporary name.

# 3. The outgoing agent ends its turn. The incoming agent (after it reads the
#    bundle), the parent, or an operator shell rebinds; the outgoing agent cannot commit its own
#    handoff. Refused (exit 2) while the outgoing agent is working (unknown
#    passes); moves the herdr agent name from the outgoing pane to the staged
#    pane, then rebinds the store (exit 75 with names restored and the store
#    unchanged if a rename fails)
herdarchy handoff commit --id <handoff-id>    # run from the incoming pane

# Cancel an uncommitted handoff without touching the active role
herdarchy handoff abort --id <handoff-id>

# Inspect open or historical handoffs
herdarchy handoff status --all
```
