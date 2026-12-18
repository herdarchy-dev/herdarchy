---
name: herdarchy
description: Orchestrate hierarchical multi-agent sessions across local and remote Herdr hosts using the herdarchy CLI. Use when acting as Meta or a Lead to spawn, mail, collect, clean up, patrol, or hand off Claude Code, Codex, and Antigravity agents in Herdr.
---

# Herdarchy Orchestration

Herdarchy coordinates a parent-child tree of named Herdr agents (`meta` → `lead` → `worker`) across the local coordinator and enabled remote Herdr machines over hardened SSH. Pair this skill with the `herdr` skill for low-level pane and workspace operations.

## Core Invariants

1. **Hierarchy (enforced by the store):** Only `meta` and active `lead` roles may spawn children (`--as lead` or `--as worker`). `worker` roles can never spawn children (`hierarchy_refused`, exit 2).
2. **Worktree isolation:** Implementation workers must be spawned with `--implementation --repo <path> --branch <branch>` so every code-editing worker owns a dedicated Git worktree workspace. Non-implementation roles (research, review, sub-lead) run in a background tab.
3. **Mail over hooks (no polling loops, no manual nudging):** Agents communicate through `herdarchy mail`, not ad-hoc prompt injection.
   - Claude Code uses the `herdarchy` plugin (`asyncRewake`); never manually nudge a Claude pane.
   - Codex and Antigravity use their native hooks plus Herdarchy's empty-input-guarded wake nudge.
   - End a turn with a leading `DONE`, `BLOCKED`, or `QUESTION` line so the Stop hook files the verdict automatically.
4. **Evidence over reports:** Verify deliverables, diffs, and test results before accepting work or closing roles. Never run `herdr server stop` or close workspaces/tabs not created by your role.

## Spawn, Inspect, Collect, and Clean Up

```bash
# Spawn an implementation worker in its own Git worktree with an initial ask
herdarchy worker spawn w-feat \
  --kind codex --implementation --repo /path/to/repo --branch feat/example \
  --ask "Implement feature X and run tests" --due +30m

# Spawn a non-implementation sub-lead or reviewer tab
herdarchy worker spawn lead-sub --kind claude --as lead
herdarchy worker spawn rev-1 --kind claude --cwd /path/to/repo --ask "Review PR #42" --due +20m

# Inspect the role tree and live herdr states
herdarchy worker list --tree

# Collect a finished role (refuses open asks, active children, or dirty worktrees unless --force)
herdarchy worker collect rev-1 --close
herdarchy worker collect w-feat --remove-worktree

# Audit and clean up orphaned panes/worktrees (low/medium apply cleanly; high risk requires --force)
herdarchy cleanup --dry-run
herdarchy cleanup --apply
```

## Mail and Cross-Host SSH Relay

Caller identity comes strictly from `HERDR_PANE_ID` matched against `herdr agent list`.

```bash
# Local ask or note
herdarchy mail send --to w-feat --ask --due +30m --task T-1 "Investigate flaky test"
herdarchy mail send --to w-feat --note "Heads up: main was updated"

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

Remote hosts require zero background daemons. `herdarchy mail send --machine` delivers over hardened SSH (`BatchMode=yes`, `ControlMaster=no`) and queues locally on transient failures for automatic idempotent retry on `mail sync-remotes`.

## Patrol and Background Service

```bash
# Inspect local + all enabled remote herdr hosts for blocked agents, API/quota stops, and SSH errors
herdarchy patrol --remotes --every 2m --json

# Install/check the single macOS LaunchAgent (runs local sweep, SSH relay sync, remote feed mirroring, and cross-host patrol)
herdarchy service install --every 2m --remotes
herdarchy service status
```

`patrol --remotes` writes the Inbox feed `herdarchy-patrol.json` with generic classifications (`ssh_cert_expired`, `ssh_auth_failed`, `ssh_timeout`, `ssh_unreachable`, `herdr_unavailable`, `blocked`, `api_rate_limit`, `api_quota_limit`, `api_reconnecting`, `due_passed`, `stalled`). When an infrastructure error occurs (expired SSH cert, network/VPN outage, or API quota limit), report it once to the user and pause affected retries until connectivity or quota recovers.

## Transactional Handoffs (Meta Rotation & Lead Engine Switching)

Use the handoff state machine (`preparing` → `staged` → `committed` | `aborted`) whenever rotating `meta` or switching a Lead between `claude`, `codex`, and `agy`:

```bash
# 1. Snapshot open asks, active children, and optional notes into a 0600 bundle
herdarchy handoff prepare --role meta --target-kind codex --notes-file /path/to/notes.md --json

# 2. Start the replacement agent in a fresh herdr pane, have it read the bundle, then stage it
herdarchy handoff stage --id <handoff-id> --pane <new-pane-id>

# 3. Verify the outgoing session is idle, then atomically rebind the role and clear stale turn state
herdarchy handoff commit --id <handoff-id>

# Cancel an uncommitted handoff without touching the active role
herdarchy handoff abort --id <handoff-id>

# Inspect open or historical handoffs
herdarchy handoff status --all
```
