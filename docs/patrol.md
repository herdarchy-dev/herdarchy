# Patrol

`herdarchy patrol` inspects the local machine—and, by default (`--remotes=true`), every enabled remote `herdr` host over SSH—in a single non-LLM pass. Each pass writes all active findings, with their exact finding codes, to the optional local JSON feed `$HOME/.local/state/inbox/feeds/herdarchy-patrol.json` for external Inbox apps. It records episodes in the local SQLite store (`patrol_notices`) and sends waking notes to `meta` when they warrant escalation: newly opened SSH connection episodes across hosts share one note per pass, while other episodes each receive one note. For local `blocked` and `leftover_tab` findings about an active Worker under an active Lead, the Lead gets a quiet note first; an open episode escalates to Meta after 60 minutes or sooner if the Worker/Lead relationship stops qualifying. Schedule recurring passes with `herdarchy service install --every 2m --remotes` on macOS or `herdarchy mail sweep --remotes --with-patrol` on Linux.

The local `mail sweep` pass also clears expired policy overrides, records their expiry events, and releases eligible FIFO slot asks under the resulting caps; this maintenance runs whether or not patrol is enabled. Patrol lists active overrides, including profile-scoped concurrency keys, as `policy_overrides` in its JSON report and as `policy_override` lines in its text output; they are not findings.

Review profile cooldowns are maintained separately in the local state root. Patrol does not report them as findings or change agent launch policy. When a quota limit stops an active tracked role with a spawn profile, a non-dry-run pass records a cooldown for automatic review selection using the detected reset time or a 30-minute fallback; it preserves any longer active cooldown.

## Findings

Patrol reports actionable symptoms across SSH transport, host health, agent panes, and workspace hygiene:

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
| `api_content_safety`                       | Agent pane           | HTTP 400 / `FAILED_PRECONDITION` rejection that names content safety filters; classified separately from retryable rate limits                                                                                                                                                                                                    |
| `api_reconnecting`                         | Agent pane           | Repeated reconnect loop on the pane                                                                                                                                                                                                                                                                                               |
| `api_error`                                | Agent pane           | Non-retrying API error stop (transient `Retrying in ...` lines are ignored)                                                                                                                                                                                                                                                       |
| `enforcer_down`                            | Local role / host    | Live role lacks recent hook liveness events, Codex plugin hook trust is missing, or a Codex hook review screen or hook approval failure is visible; approve the hooks and restart that session                                                                                                                                    |
| `agent_session_collision`                  | Active roles         | A non-empty live `agent_session` or recorded `role_turns.session` is shared by different active roles; resolve the duplicate session association before using either role                                                                                                                                                         |
| `disallowed_engine`                        | Active Meta / Lead   | The live engine is outside that tier's `[spawn]` allowlist; switch it through a handoff or update the private allowlist                                                                                                                                                                                                           |
| `lead_stale`                               | Active Lead          | Live Lead session has lasted 72 hours since role creation, re-spawn, or latest committed handoff, including one under an earlier role name; a handoff or re-spawn resets the age                                                                                                                                                  |
| `name_dropped`                             | Local tracked role   | Active tracked role still occupies its pane, but its Herdr name is empty and safe automatic restoration was unavailable; re-adopt it with `herdarchy worker adopt <role> --pane <pane_id>`                                                                                                                                        |
| `hook_trust_stale`                         | Local host           | The installed Codex plugin's contents no longer match the `trusted_content_hash` its hooks were approved against (patrol computes the fingerprint the way Codex does), so its hooks fail with "plugin contents changed". Re-approve the hooks, then restart every running Codex session: a running session keeps its old approval |
| `due_passed`                               | Configured Lead      | Lead's `due` pane metadata token is now or in the past                                                                                                                                                                                                                                                                            |
| `invalid_due`                              | Configured Lead      | Lead's `due` token is not an exact UTC timestamp (`YYYY-MM-DDTHH:MM:SSZ`)                                                                                                                                                                                                                                                         |
| `stalled`                                  | Configured Lead      | Lead is `idle`, `done`, `blocked`, or `missing` with no valid `due` token                                                                                                                                                                                                                                                         |
| `blocked`                                  | Any live agent       | Agent is in `blocked` state waiting on interactive input; the detail includes a sanitized excerpt from the pane tail when available                                                                                                                                                                                               |
| `leftover_tab`                             | Local tracked role   | Tracked `worker` role with 0 open asks and 0 active children whose pane is `done`, or `idle` for at least 15 minutes since its last turn change; resident `lead` roles are excluded                                                                                                                                               |
| `no_waiter`                                | Local role           | Mail that wakes the role has stayed unread for at least `patrol.no_waiter_after` (default `"10m"`) and no live `mail hook wait` holds the waiter lock of the role's recorded session; see [No waiter](#no-waiter)                                                                                                                 |
| `untracked_tabs`                           | Local host           | Aggregated count of untracked `herdr` tabs in `done` state (surfaces leftover tabs not registered in the store; inspect with `herdarchy cleanup --dry-run`)                                                                                                                                                                       |
| `stale_process_config`                     | Local agent process  | Running `claude`, `codex`, or `agy` process started before an update to its relevant `SKILL.md`, `hooks.json`/settings, or the `herdarchy` binary (read-only; never auto-restarts)                                                                                                                                                |
| `binary_drift`                             | Local host           | Embedded `vcs.revision` of the running `herdarchy` binary disagrees with the plugin clone `HEAD` or a local `herdarchy-rev` stamp file                                                                                                                                                                                            |
| `orphan_worktree`                          | Linked worktree WS   | Linked worktree workspace with no active role or running agent whose checkout is clean (or whose path/status could not be verified)                                                                                                                                                                                               |
| `dirty_orphan_worktree`                    | Linked worktree WS   | Linked worktree workspace with no active role or running agent whose checkout has uncommitted changes (`git status --porcelain=v1 --branch`); reported with dirty-file count, branch, workspace/pane ID, and path, and never auto-deleted or force-removed                                                                        |
| `empty_shell_workspace`                    | Non-worktree WS      | Non-worktree workspace with no running agent or tracked role whose panes are all idle bare shells (excludes home `~`, non-shell foreground processes, and parent repo workspaces owning linked worktrees; read-only)                                                                                                              |
| `empty_shell_tab`                          | Tracked / home WS    | Idle bare-shell tab beside a tracked role, except the retained repo-root anchor, or each idle bare-shell tab after the smallest tab ID in a home `~` workspace (excludes non-shell foreground processes and active role/agent tabs; read-only)                                                                                    |

Agent-pane API findings inspect the bottom 50 non-blank pane lines after ANSI escapes are removed, across active roles including Leads and Workers. Recognized quota banners include `RESOURCE_EXHAUSTED`, `Individual quota reached`, and quota-limit messages. Patrol also recognizes the exact interactive headings `Quota limit reached` and `Antigravity CLI quota limit reached`, including box-framed headings. A Claude Code rate-limit menu is reported as `api_quota_limit` only when both numbered options—`Stop and wait for limit to reset` and `Wait here, then continue automatically shortly`—are visible together in the bounded tail. An HTTP 400 or `FAILED_PRECONDITION` banner mentioning `content safety filters` is reported as `api_content_safety`, before generic API error classification. Prose, bullets, tips, hints, code, and example output do not count as banners or menu options. The `api_error` finding continues to ignore transient `Retrying in ...` lines. A `blocked` finding includes up to four non-blank tail lines, sanitized and limited to 200 runes, when the pane was read during the normal bounded inspection. When a Codex pane shows no such banner, Patrol also checks the end of that session's rollout log under `CODEX_HOME` (default `~/.codex`) and reports `api_rate_limit` or `api_quota_limit` for an HTTP 429 or quota failure that has had no model response and no new log entry for at least two minutes.

When a quota finding includes a `Resets ...` line in the inspected tail, Patrol adds the printable hint to the finding detail. It parses relative durations and month/day or time-only hints in the local time zone when possible. A non-dry-run pass automatically cools down the matched active role's non-empty spawn profile until the parsed future reset time, or for 30 minutes when no future time could be parsed. A longer active cooldown is preserved, and `--dry-run` does not write the cooldown file.

Home workspaces (`~`) and tracked repository workspaces follow dedicated anchor rules for idle bare shells. Patrol never emits `empty_shell_workspace` for `~`; instead, it audits idle bare-shell tabs in `~` even when no tracked roles exist, retains the smallest tab ID as a single anchor, and reports any later idle bare-shell tabs as `empty_shell_tab`. In a tracked role's repository workspace, Patrol retains the smallest repo-root tab as an anchor only when every repo-root tab is an idle bare shell and reports all remaining idle shell tabs.

To keep passes bounded, Patrol reads at most 64 panes per host (`maxPaneReadsPerHost = 64`), non-working panes before `working` ones, each in `herdr agent list` order. For Codex hook approval, it recognizes the review screen when the title and `Trust all and continue` option appear together, plus the existing two-line approval failure; unrelated prose does not match.

## No waiter

A Claude Code session can wake for incoming mail only while `mail hook wait` is running; see [Mail Internals](mail.md#wait). Sessions started before the plugin loaded, renamed roles, or sessions whose sign-in expired may lose their waiter and leave waking mail unread. Patrol reports `no_waiter` when both of the following conditions hold:

- An active Claude Code role has unread local waking mail (excluding mail relayed to another machine) that has remained unread for at least `no_waiter_after`. An ask returned to unread measures its age from the time it was put back.
- The role's recorded session holds no live waiter lock, or the role has no recorded session.

To check whether a waiter is live without interfering with it, Patrol opens `waiters/<session>.lock` under the state root read-only without creating the file, tries a non-blocking shared lock, and releases the lock immediately. If a waiter starts during that probe window, the waiter retries before acquiring its own lock:

| Probe result                                     | Meaning                                              |
| ------------------------------------------------ | ---------------------------------------------------- |
| The lock is held                                 | A waiter is live.                                    |
| The file is missing or no process holds the lock | No waiter is live.                                   |
| Any other error                                  | The result is unknown, so Patrol reports no finding. |

Patrol scopes `no_waiter` findings tightly to active Claude Code sessions:

- Each finding names the affected role, the oldest unread message ID, and its age, and suggests restarting or resuming the session.
- Codex and Antigravity (`agy`) roles are excluded because `mail send` and `mail sweep` nudge their panes instead of using a waiter. Collected, closed, and kindless roles are excluded as well.
- The `meta` role can appear in the JSON feed for its own unread notes, but Patrol never sends a wake note from `meta` to `meta`.

Every `mail sweep`, with or without patrol, also tries to wake such a role: it sends the same nudge that Codex and Antigravity panes get, which shows the mail and starts a new waiter. It does so only when the role is not paused, its recorded session matches the one `herdr` reports (if any), no turn is running, no transient retry is pending, `herdr` shows the pane idle or done, and the input box is confirmed empty. A role gets at most one such nudge per `no_waiter_after`, and never more than one in 10 minutes; each is recorded as a `claude_no_waiter_nudge` event in `enforcer_events`. A role with no recorded session is only reported.
Verified marked Claude consultation panes with aged waking mail and a recorded session use this no-waiter fallback under the same session, turn, retry, idle, and empty-input checks.

The episode resolves as soon as the mail is read or a live waiter appears. Remote hosts report `no_waiter` through `--local-snapshot` in the same way as every other finding. Dependency-gated asks in `waiting` do not count as unread mail; failed prerequisites appear as `dep_failed` in `mail sweep` and keep the ask open. Use `herdarchy tree show` to inspect waiting asks and failed or stale edges, and `herdarchy dep check REF` or `dep list --stale` to verify prerequisites.

## Episodes and `meta` wake notes

Patrol tracks findings as episodes so `meta` is notified once per incident rather than on every pass:

- Every active finding remains in `herdarchy-patrol.json` until a subsequent pass observes that it has cleared.
- Patrol resolves an open row only after fully inspecting that machine and finding the problem gone. SSH failures, slow remote commands, invalid config or snapshots, unavailable `herdr`, and `--local-only` leave findings on uninspected machines open; a successful listing resolves rows for removed remote machines. A host-level alert resolves when a later pass reports it over, including when another host-level failure replaces it.
- Unless `--dry-run` or `--notify-meta=false` is passed, Patrol records one row per machine episode in `patrol_notices`. New `ssh_timeout`, `ssh_unreachable`, `ssh_auth_failed`, and `ssh_error` episodes share one waking note per pass; each machine still has its own row, and the feed and command output retain the exact code. Other episodes send one note each, skipping self-wakeup when `meta` itself is the subject. Eligible local Worker `blocked` and `leftover_tab` episodes go to their Lead quietly before escalation to Meta. When a finding clears, Patrol marks its row resolved (`resolved_at`); a recurrence reopens it and starts a new notification sequence.
- `orphan_worktree` and `dirty_orphan_worktree` for the same machine and workspace are one episode, even if the reported pane changes. Existing SSH and workspace episode rows under the earlier key formats continue those episodes and resolve on a later full inspection, without a schema migration. `sweep:` episodes from `mail sweep` retain their existing reconciliation behavior.
- `herdarchy-patrol.json` is written atomically and declares a liveness TTL of `2 * --every` when `--every` is supplied.

## Publish a Lead due time

A Lead configured in `patrol.leads` publishes its next due time on its own pane in UTC and clears the token when nothing is due:

```sh
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --token due=2030-01-31T09:00:00Z
herdr pane report-metadata "$HERDR_PANE_ID" --source lead-due --clear-token due
```

Patrol reads this token from the Lead's entry in `herdr agent list`, treating an empty value the same as no due token.

## Exclude consultation panes

Panes marked with `herdarchy-consult=1` are excluded from Patrol findings and automated cleanup actions. Mark a manually opened pane with `herdarchy tab consult --mark <pane_id>`, and remove the mark with `herdarchy tab consult --mark <pane_id> --clear`.

Use `herdarchy tab consult handoff` from a marked pane to send a waking ask or note. It uses a deterministic sender derived from the pane ID and does not register the consultation pane as a tracked role.

## Configure

Patrol reads `herdarchy.toml` in `$XDG_CONFIG_HOME/herdarchy` (default `~/.config/herdarchy`), overridden by `private.toml` in the same directory:

```toml
[patrol]
leads = []                # optional agent names to check for due_passed / stalled / invalid_due
due_token = "due"         # pane metadata token that holds the due time
no_waiter_after = "10m"   # unread waking mail with no live waiter reports no_waiter after this long

[remote]
connect_timeout_seconds = 15   # ssh ConnectTimeout for patrol, mail sweep and mail sync over SSH
```

Patrol, mail sweep, and mail sync each contact at most two remote hosts at a time, and every SSH call sets `ClearAllForwardings=yes` so that port forwardings in your SSH configuration are not opened. Each SSH call enforces a total deadline of `connect_timeout_seconds` plus 15 seconds for the remote command. Raise `connect_timeout_seconds` when the local machine is heavily loaded or the remote host is reached through a slow `ProxyCommand`.

## Run a pass

Run `herdarchy patrol` directly to inspect hosts on demand, produce JSON output, or enforce a clean-state gate in scripts:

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

In a normal patrol pass, an unnamed live agent is renamed to its tracked role only when one active local role uniquely matches its pane, the stored and live agent kinds match, no other live agent holds the role name, and no open handoff references that role or pane. When those checks fail, `name_dropped` remains actionable through `herdarchy worker adopt <role> --pane <pane_id>`. Both `--dry-run` and `--check-clean` report `name_dropped` without renaming agents, writing `herdarchy-patrol.json`, or notifying `meta`. While `--dry-run` simply prints findings, `--check-clean` also prints per-host finding counts and exits `1` whenever any finding exists or any host check fails. Active Leads running in non-git workspaces labeled `lead-*` or `~` are reported as `misplaced` (`lead_workspace_label_drift`).

Active Meta and Lead engine drift is checked against `[spawn].meta_allowed_kinds` and `[spawn].lead_allowed_kinds` using the live engine reported by `herdr`. `herdarchy status --enforcers` reports the same policy issue for the same live roles. When `herdr` is unavailable, it checks the recorded engine of each active role that has a recorded pane.
Patrol does not rearrange tabs. An arrangement command or session-start hook places the tabs of active local Meta and Lead roles at the front of each affected workspace, preserving the order of the remaining tabs.

`launch_drift` compares the live model and effort with the current launch policy. It also accepts any configured `[spawn.profiles.<name>]` profile of the same kind when both values match. An unset profile model or effort matches only a process with no corresponding argument. Patrol does not read model or effort from `tier_args`; configure those values in launch `extra_args`. If the per-kind launch config sets neither model nor effort, Patrol keeps the existing behavior and reports no `launch_drift` finding.

`handoff commit` closes the outgoing pane after updating the role binding, unless `--keep-old` is set. If the close cannot be verified, the command reports the remaining outgoing pane and tab for follow-up.

## Exit status

The `herdarchy patrol` command uses exit codes to distinguish clean passes, configuration or check failures, and unavailable local `herdr` instances:

| Code | Meaning                                                                                               |
| ---- | ----------------------------------------------------------------------------------------------------- |
| `0`  | Pass completed (with `--check-clean`, all hosts healthy and zero findings).                           |
| `1`  | Invocation, configuration, or output error; or any finding/host error when `--check-clean` is passed. |
| `75` | Local `herdr` unavailable (when invoked with `--local-snapshot`).                                     |
