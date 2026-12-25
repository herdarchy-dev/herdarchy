# Patrol

`herdarchy patrol` checks the local machine — and, by default (`--remotes=true`), every enabled remote `herdr` host over SSH — in a single non-LLM pass. It writes all open findings to the optional local JSON feed `$HOME/.local/state/inbox/feeds/herdarchy-patrol.json` for an external Inbox app to display, and files one waking note to `meta` per active episode in the local SQLite store (`patrol_notices`).

Use `herdarchy service install --every 2m --remotes` (or `herdarchy mail sweep --remotes --with-patrol`) to run patrol on a schedule.

## Findings

Patrol reports actionable symptoms across local and remote hosts:

| Kind                                       | Scope                | Meaning                                                                                                                                                                                                                                                                                                                           |
| ------------------------------------------ | -------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `ssh_cert_expired`                         | Remote host          | SSH certificate expired or invalid (`certificate expired`, `cert expired`, `invalid certificate`)                                                                                                                                                                                                                                 |
| `ssh_auth_failed`                          | Remote host          | SSH permission/key failure                                                                                                                                                                                                                                                                                                        |
| `ssh_timeout`                              | Remote host          | SSH connection timed out (`Connection timed out`, `Connection to ... port N timed out`)                                                                                                                                                                                                                                           |
| `remote_command_timeout`                   | Remote host          | The local deadline (the connect timeout plus 15 seconds) expired: the host answered and the command was slow                                                                                                                                                                                                                      |
| `ssh_unreachable`                          | Remote host          | Host/VPN/network unreachable                                                                                                                                                                                                                                                                                                      |
| `ssh_error`                                | Remote host          | Other unclassified SSH transport error                                                                                                                                                                                                                                                                                            |
| `machine_list_failed` / `invalid_snapshot` | Coordinator / remote | Failed to list remote machines or parse a remote `--local-snapshot` payload                                                                                                                                                                                                                                                       |
| `herdr_unavailable`                        | Local / remote host  | `herdr` failed or is not responding                                                                                                                                                                                                                                                                                               |
| `api_auth_expired`                         | Agent pane           | Agent sign-in or authentication expired (e.g., token/login prompt)                                                                                                                                                                                                                                                                |
| `api_rate_limit`                           | Agent pane           | API rate limit (429) stop                                                                                                                                                                                                                                                                                                         |
| `api_quota_limit`                          | Agent pane           | Usage/quota/credit exhaustion stop                                                                                                                                                                                                                                                                                                |
| `api_reconnecting`                         | Agent pane           | Repeated reconnect loop on the pane                                                                                                                                                                                                                                                                                               |
| `api_error`                                | Agent pane           | Non-retrying API error stop (transient `Retrying in ...` lines are ignored)                                                                                                                                                                                                                                                       |
| `enforcer_down`                            | Local role / host    | Live role lacks recent hook liveness events, Codex plugin hook trust is missing, or the exact hook approval failure is visible; restart that session                                                                                                                                                                              |
| `name_dropped`                             | Local tracked role   | Active tracked role still occupies its pane, but its Herdr name is empty; re-adopt it with `herdarchy worker adopt <role> --pane <pane_id>`                                                                                                                                                                                       |
| `hook_trust_stale`                         | Local host           | The installed Codex plugin's contents no longer match the `trusted_content_hash` its hooks were approved against (patrol computes the fingerprint the way Codex does), so its hooks fail with "plugin contents changed". Re-approve the hooks, then restart every running Codex session: a running session keeps its old approval |
| `due_passed`                               | Configured Lead      | Lead's `due` pane metadata token is now or in the past                                                                                                                                                                                                                                                                            |
| `invalid_due`                              | Configured Lead      | Lead's `due` token is not an exact UTC timestamp (`YYYY-MM-DDTHH:MM:SSZ`)                                                                                                                                                                                                                                                         |
| `stalled`                                  | Configured Lead      | Lead is `idle`, `done`, `blocked`, or `missing` with no valid `due` token                                                                                                                                                                                                                                                         |
| `blocked`                                  | Any live agent       | Agent is in `blocked` state waiting on interactive input                                                                                                                                                                                                                                                                          |
| `leftover_tab`                             | Local tracked role   | Tracked `worker` role with 0 open asks and 0 active children whose pane is `done`, or `idle` for at least 15 minutes since its last turn change; resident `lead` roles are excluded                                                                                                                                               |
| `no_waiter`                                | Local role           | Mail that wakes the role has stayed unread for at least `patrol.no_waiter_after` (default `"10m"`) and no live `mail hook wait` holds the waiter lock of the role's recorded session; see [No waiter](#no-waiter)                                                                                                                 |
| `untracked_tabs`                           | Local host           | Aggregated count of untracked `herdr` tabs in `done` state (surfaces leftover tabs not registered in the store; inspect with `herdarchy cleanup --dry-run`)                                                                                                                                                                       |
| `stale_process_config`                     | Local agent process  | Running `claude`, `codex`, or `agy` process started before an update to its relevant `SKILL.md`, `hooks.json`/settings, or the `herdarchy` binary (read-only; never auto-restarts)                                                                                                                                                |
| `binary_drift`                             | Local host           | Embedded `vcs.revision` of the running `herdarchy` binary disagrees with the plugin clone `HEAD` or a local `herdarchy-rev` stamp file                                                                                                                                                                                            |
| `orphan_worktree`                          | Linked worktree WS   | Linked worktree workspace with no active role or running agent whose checkout is clean (or whose path/status could not be verified)                                                                                                                                                                                               |
| `dirty_orphan_worktree`                    | Linked worktree WS   | Linked worktree workspace with no active role or running agent whose checkout has uncommitted changes (`git status --porcelain=v1 --branch`); reported with dirty-file count, branch, workspace/pane ID, and path, and never auto-deleted or force-removed                                                                        |
| `empty_shell_workspace`                    | Non-worktree WS      | Non-worktree workspace with no running agent or tracked role whose panes are all idle bare shells (excludes home `~`, non-shell foreground processes, and parent repo workspaces owning linked worktrees; read-only)                                                                                                              |
| `empty_shell_tab`                          | Tracked / home WS    | Idle bare-shell tab beside a tracked role, except the retained repo-root anchor, or each idle bare-shell tab after the smallest tab ID in a home `~` workspace (excludes non-shell foreground processes and active role/agent tabs; read-only)                                                                                    |

The home workspace (`~`) never gets an `empty_shell_workspace` finding. Patrol audits its idle bare-shell tabs even when it has no tracked roles and keeps the smallest tab ID as its single anchor; later idle bare-shell tabs are reported as `empty_shell_tab`. In a tracked role's repository workspace, it keeps the smallest repo-root tab as an anchor only when all repo-root tabs are idle bare shells; it reports the other idle shell tabs.

Pane reads skip `working` panes and inspect up to 64 non-working panes per host (`maxPaneReadsPerHost = 64`) in `herdr agent list` order. The restart finding matches only the documented two-line Codex hook approval failure; it does not infer other hook errors.

## No waiter

A Claude Code session can wake for mail only while `mail hook wait` is running; see [Mail Internals](mail.md#wait). A session started before the plugin was loaded, a renamed role, or a session whose sign-in expired may have no waiter, leaving waking mail unread. Patrol reports `no_waiter` when all of these conditions hold:

- The active Claude Code role has unread mail that wakes it, other than mail relayed to another machine, and the mail has been unread for at least `no_waiter_after`. An ask put back as unread starts its age from then.
- The role's recorded session has no live waiter lock. If the role has no recorded session, it has no waiter.

To check for a waiter, Patrol opens `waiters/<session>.lock` under the state root read-only, without creating the file. It tries a shared lock without blocking, then releases it immediately:

| Probe result                                     | Meaning                                              |
| ------------------------------------------------ | ---------------------------------------------------- |
| The lock is held                                 | A waiter is live.                                    |
| The file is missing or no process holds the lock | No waiter is live.                                   |
| Any other error                                  | The result is unknown, so Patrol reports no finding. |

If a waiter starts while Patrol holds the probe lock, that waiter retries before trying to take its own lock.

- The finding names the role, the oldest unread message ID and its age, and suggests restarting or resuming the session.
- Codex and Antigravity (`agy`) roles are excluded because `mail send` and `mail sweep` nudge their panes instead. Collected or closed roles, and roles with no recorded kind, are excluded too.
- `meta` can appear in the feed for its own unread notes, but Patrol never sends a note from `meta` to `meta`.

The episode resolves when the mail is read or a waiter appears. Remote hosts report `no_waiter` through `--local-snapshot`, like any other finding.

## Episodes and `meta` wake notes

- Every active finding appears in `herdarchy-patrol.json` until a subsequent pass sees it cleared.
- Unless `--dry-run` or `--notify-meta=false` is passed, patrol records each active finding key in the local store's `patrol_notices` table and sends **one** waking note to `meta` per episode (skipping self-wakeup when `meta` itself is the subject).
- When a finding clears, its row in `patrol_notices` is marked resolved (`resolved_at`); if the same problem recurs later, the row reopens and wakes `meta` once again.
- `herdarchy-patrol.json` is written atomically and declares a liveness TTL of `2 * --every` when `--every` is supplied.

## Publish a Lead due time

A Lead configured in `patrol.leads` publishes its next due time on its own pane, in UTC, and clears it when nothing is due:

```sh
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --token due=2030-01-31T09:00:00Z
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --clear-token due
```

Patrol reads the token from the Lead's entry in `herdr agent list`. An empty value counts as no due token.

Panes marked with `herdarchy-consult=1` are excluded from patrol findings and cleanup actions. Use `herdarchy tab consult --mark <pane_id>` to mark a manually opened pane and `--mark <pane_id> --clear` to remove the mark.

## Configure

Patrol reads `herdarchy.toml` in `$XDG_CONFIG_HOME/herdarchy` (default `~/.config/herdarchy`), overridden by `private.toml` in the same directory.

```toml
[patrol]
leads = []                # optional agent names to check for due_passed / stalled / invalid_due
due_token = "due"         # pane metadata token that holds the due time
confirm_passes = 2        # retained for config compatibility
no_waiter_after = "10m"   # unread waking mail with no live waiter reports no_waiter after this long

[remote]
connect_timeout_seconds = 15   # ssh ConnectTimeout for patrol, mail sweep and mail sync over SSH
```

Each SSH call has a deadline of `connect_timeout_seconds` plus 15 seconds for the remote command. Raise `connect_timeout_seconds` when the local machine is heavily loaded or the host is reached through a slow `ProxyCommand`.

## Run a pass

```sh
# Local + enabled remote hosts, update herdarchy-patrol.json and wake meta once per episode
herdarchy patrol --remotes --every 2m

# Inspect local host only without SSH
herdarchy patrol --local-only --dry-run

# Structured JSON output
herdarchy patrol --remotes --json

# Internal helper executed over SSH on remote hosts
herdarchy patrol --local-snapshot

# Read-only gate across all hosts (exits 1 if any finding or host error)
herdarchy patrol --check-clean
```

With `--dry-run`, patrol inspects hosts and prints findings without writing `herdarchy-patrol.json` or notifying `meta`. `--check-clean` also skips feed writes and `meta` notifications, prints per-host finding counts, and exits `1` when any finding exists or any host check fails. Active Leads in non-git workspaces labeled `lead-*` or `~` are reported as `misplaced` (`lead_workspace_label_drift`).

## Exit status

| Code | Meaning                                                                                               |
| ---- | ----------------------------------------------------------------------------------------------------- |
| `0`  | Pass completed (with `--check-clean`, all hosts healthy and zero findings).                           |
| `1`  | Invocation, configuration, or output error; or any finding/host error when `--check-clean` is passed. |
| `75` | Local `herdr` unavailable (when invoked with `--local-snapshot`).                                     |
