# The local store

Each machine maintains a single SQLite database—the local store—inside a directory called the state root. The store records the machine's identity, tracked roles and optional workflow settings, verification gates, and [mail](mail.md) between agents. `herdarchy tree show` combines hierarchy, open asks, derived workflow state, and dependency edges; its Mermaid and DOT formats show prerequisite-to-waiting direction, edge states (including staleness), and transitive bottleneck counts without changing the underlying store.

- `herdarchy store init` is the only command that creates a store.
- `herdarchy status` reads the local store exclusively: it never calls `herdr`, touches the network, or modifies the database. Passing `--enforcers` also reports local enforcer liveness (`enforcer_events`), Codex plugin hook trust status, and Meta/Lead engine policy drift, which it checks against the live agents from `herdr agent list` when `herdr` is available.
- The `herdarchy mail` commands and hooks read and write messages in the store.

## Set up a standalone machine

Follow these four steps to configure `private.toml` and initialize a store on a standalone machine.

1. Create the configuration directory. The commands below use the default `~/.config/herdarchy`; if `XDG_CONFIG_HOME` is set to an absolute path, use `$XDG_CONFIG_HOME/herdarchy` instead.

   ```sh
   mkdir -p ~/.config/herdarchy
   ```

   The directory must be owned by you and not writable by group or others.

2. Create `private.toml` inside that directory with a local deployment target and engine naming rules:

   ```toml
   [deployment]
   local_target = "local"

   [targets.local]
   machine_id = "local"

   [naming.engines]
   "claude-*" = "claude"
   "gpt-*" = "codex"
   "gemini-*" = "agy"
   ```

   `[naming.engines]` maps model patterns to the engine segment of a Worker name. Without a matching entry, `worker spawn` cannot name a Worker and refuses to launch it. Meta and Lead allowlists default to `agy` and `claude`; `codex` must be added explicitly. Config loading rejects empty lists, unknown engine names, and a Lead default outside its allowlist.

3. Restrict `private.toml` so only you can read or write it:

   ```sh
   chmod 600 ~/.config/herdarchy/private.toml
   ```

4. Initialize the store and verify it with `herdarchy status`:

   ```console
   $ herdarchy store init --target local
   store_id   e3815630-2c73-48e4-b530-cce887568ed5
   machine_id local
   $ herdarchy status
   store     e3815630-2c73-48e4-b530-cce887568ed5
   machine   local
   coverage  local available
   ```

   Each newly initialized store receives a unique `store_id`.

## Deployment config

Store deployment settings belong exclusively in `private.toml`; `herdarchy.toml` may not define `[deployment]` or `[targets]`.

```toml
[deployment]
local_target = "lab"                  # the entry of [targets] this machine runs

[targets.lab]
machine_id = "local"                  # this machine's name, or "local" on a standalone machine
# state_root = "/var/lib/herdarchy/lab"   # optional absolute path
```

Each deployment key controls how Herdarchy locates and validates the local store:

| Key                       | Value                                                           |
| ------------------------- | --------------------------------------------------------------- |
| `deployment.local_target` | Required; names an entry of `[targets]`                         |
| `targets.NAME.machine_id` | Required                                                        |
| `targets.NAME.state_root` | Optional absolute path; defaults to `$XDG_STATE_HOME/herdarchy` |

Cross-machine coordination relies on SSH relays (`mail send --machine`, `mail sync-remotes`, `patrol --remotes`). `herdarchy status` always reports local store availability (`outcome: "ok"`, exit `0`).

## Protection

Herdarchy enforces strict ownership, mode, and symlink checks before reading configuration or opening the store. Commands read `private.toml` only when all three conditions hold:

- No symbolic link appears anywhere along its path.
- Its parent directory is owned by you and is not writable by group or others.
- `private.toml` is a regular file owned by you with no group or other access (such as mode `0600`).

If any configuration check fails, the command exits with `config_unprotected`.

The state root resolves to `state_root` when configured, or `$XDG_STATE_HOME/herdarchy` (default `~/.local/state/herdarchy`). Commands open the store only when all three conditions hold:

- The state root is a directory owned by you with exact mode `0700`.
- Each store file is a regular file owned by you with exact mode `0600`.
- No symbolic link appears anywhere along their paths.

Any path that grants access to group or others fails with `store_unsafe_path`. A path closed to group and others but set to an unexpected mode—such as `0500` or `0400`—fails with `store_access_denied`.

## Files in the state root

The state root holds the SQLite database, its WAL sidecar files, and runtime subdirectories for mail and waiters:

- `state.sqlite3`: The SQLite store database.
- `state.sqlite3-wal` and `state.sqlite3-shm`: Sidecar files used by SQLite to coordinate concurrent access in WAL mode.
- `mail/`: Full text of messages that a hook truncated when showing them to an agent.
- `waiters/`: Per-session lock files held by `herdarchy mail hook wait`.
- `remote-sweep.lock`: Lock file held by `mail sweep --remotes` or `--with-patrol` during its remote phases. It stays in place after release; do not delete it while a sweep runs.

SQLite manages the `-wal` and `-shm` sidecars automatically based on active connections:

- **Read-only commands**: Even read-only commands such as `herdarchy status` create missing `-wal` (empty, mode `0600`) and `-shm` (32 KiB, mode `0600`) files and leave them in place.
- **Writes and checkpoints**: A write such as `mail send` appends changes to `state.sqlite3-wal`. When the last open connection closes, SQLite checkpoints those changes into `state.sqlite3` and removes both sidecars; while another command holds the store open, changes stay in `-wal` and both sidecar files remain on disk.

## `herdarchy store init --target TARGET`

`herdarchy store init` creates and enrolls the local SQLite database for the configured target.

```sh
herdarchy store init --target lab
herdarchy store init --target lab --json
```

Initialization enforces six invariants:

- `TARGET` must match `deployment.local_target`; any other value fails with `config_target_mismatch`.
- The command creates the state root and any missing parent directories with mode `0700`.
- It initializes the store with a fresh `store_id` and the target's `machine_id`, making `state.sqlite3` visible only once initialization completes.
- Re-running `store init` with the same configuration is idempotent and prints the existing `store_id`.
- If an existing store is enrolled for a different machine or target, initialization fails with `store_enrollment_mismatch`. Stop and report the conflict to the user without modifying `private.toml` or the state root.
- If orphaned `state.sqlite3-wal`, `state.sqlite3-shm`, or `state.sqlite3-journal` files from a removed store remain in the state root, initialization fails with `store_unsafe_path` so SQLite cannot replay an old journal onto a new database. Move those files out of the state root or restore the store they belong to.

## `herdarchy status`

`herdarchy status` reads a single consistent snapshot of the store and prints its store ID, machine ID, and local coverage, followed by any active policy overrides:

```console
$ herdarchy status
store     cfba3989-17a3-450c-a2f5-669504c76b5c
machine   local
coverage  local available
```

Pass `--enforcers` to include recent hook and gate liveness events (`enforcer_events`) and Codex plugin hook trust status.

## JSON output

`store init`, `status`, `mail send`, `mail close`, `mail sweep`, and other resource commands accept `--json` and emit one structured JSON document on standard output:

```json
{
  "schema_version": 1,
  "command": "status",
  "outcome": "ok",
  "data": {
    "store_id": "cfba3989-17a3-450c-a2f5-669504c76b5c",
    "machine_id": "local",
    "coverage": {
      "local": {
        "status": "available",
        "kinds": ["inventory", "reports", "observations"]
      }
    }
  },
  "operation_id": null,
  "error": null
}
```

Every JSON envelope contains six top-level fields:

- `schema_version`: Always `1`.
- `command`: The invoked command name, such as `store init`.
- `outcome`: One of `ok`, `partial`, or `error`.
- `data`: The command result object, or `{}` when `outcome` is `error`.
- `operation_id`: Always `null`.
- `error`: `null` on `ok`; otherwise an object with `code`, `message`, `scope`, and `next_action` (with `message` and `next_action` also printed to standard error).

When `--json` is parsed successfully, command-line parse errors return the `invalid_invocation` error code inside the JSON envelope. Because flags are parsed left to right, if `--json` itself is malformed (such as `--json=maybe`) or an earlier flag fails first (such as `status --bogus --json`), `--json` never takes effect and the error prints only to standard error.

## Exit status and error codes

`store init` and `status` map their outcomes to three exit codes:

| Code | Meaning                           |
| ---- | --------------------------------- |
| 0    | `ok`                              |
| 1    | Any error other than `store_busy` |
| 75   | `store_busy`; retry later         |

The `mail` commands return the same store and configuration errors with identical exit codes, alongside mail-specific codes such as `herdr_unavailable` (exit `75`) and `mail_*` refusals (exit `2`); see [mail.md](mail.md).

| Error code                  | Cause                                                                                                                                                                 |
| --------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `invalid_invocation`        | The command line cannot be parsed                                                                                                                                     |
| `config_missing`            | No `private.toml`, no `[deployment]` table, or no config directory                                                                                                    |
| `config_invalid`            | Malformed TOML, an unknown key, or an invalid value                                                                                                                   |
| `config_unprotected`        | `private.toml` is unprotected or unreadable, or reading `herdarchy.toml` is refused                                                                                   |
| `config_target_mismatch`    | `store init --target` names a target other than `deployment.local_target`                                                                                             |
| `store_missing`             | No state root, or no store in it                                                                                                                                      |
| `store_unenrolled`          | The store has no local enrollment                                                                                                                                     |
| `store_enrollment_mismatch` | The store is enrolled for another machine or target                                                                                                                   |
| `schema_unsupported`        | The store has no schema version record or uses an older schema                                                                                                        |
| `schema_too_new`            | The store schema is newer than this build supports                                                                                                                    |
| `store_corrupt`             | The store cannot be read as a valid store                                                                                                                             |
| `store_busy`                | The store stayed locked longer than the wait limit, or the operation was interrupted                                                                                  |
| `store_unsafe_path`         | An unsafe path, leftover sidecars of a removed store, or a store out of WAL mode                                                                                      |
| `store_access_denied`       | A mode other than `0700` or `0600`, or the OS refused access                                                                                                          |
| `workflow_order_refused`    | A workflow role requested review before recording current-HEAD verification                                                                                           |
| `workflow_bound_exceeded`   | A workflow role reached its configured REJECT review limit                                                                                                            |
| `review_reject_limit`       | Three consecutive REJECTs pause review until the parent sends an ask or reply; workflow roles also retain their configured limit, and the first reached limit applies |
| `workflow_incomplete`       | A workflow role requested merge approval or `DONE` before its required stage                                                                                          |

### `invalid_invocation`

Returned when CLI arguments or flags cannot be accepted:

- An unknown command, flag, or positional argument.
- A flag value of the wrong type.
- A missing or empty `--target` for `store init`.

### `config_missing`

Returned when Herdarchy cannot find a usable deployment configuration:

- `private.toml` does not exist in the configuration directory.
- `private.toml` has no `[deployment]` table.
- Neither `XDG_CONFIG_HOME` nor `HOME` is set to an absolute path, so no configuration directory can be resolved.

### `config_unprotected`

Returned when configuration files fail permission or readability checks:

- `private.toml` fails the [protection](#protection) checks.
- `private.toml` cannot be read.
- The operating system refuses to read `herdarchy.toml`.

Other failures while reading `herdarchy.toml`, such as pointing to a directory, return `config_invalid`.

### Stop and report to the user

For the following errors, `next_action` instructs an agent to stop and report the failure rather than attempting automatic repair:

- **`store_missing`**: Run `store init` only after the user confirms the machine has no existing store; running `store init` under a different `HOME`, `XDG_STATE_HOME`, or `state_root` would shadow the active store.
- **`store_unenrolled`, `store_enrollment_mismatch`, and `store_corrupt`**: Leave `private.toml` and the state root untouched and report the error.
- **`schema_unsupported` and `schema_too_new`**: Ordinary commands refuse an older store; run `herdarchy store migrate` to back up and upgrade an enrolled store. For `schema_too_new`, upgrade to a build that supports the schema and never migrate with an older binary.

### `store_corrupt`

Before opening SQLite read-write, Herdarchy inspects the raw `state.sqlite3` header so SQLite cannot modify or delete sidecar journals while attempting to recover a malformed file.

Header validation rejects `state.sqlite3` if any of these conditions hold:

- The file is empty or shorter than SQLite's 100-byte header.
- The file does not begin with SQLite's magic header string.
- Header bytes 18 and 19 contain anything other than `1, 1` (rollback journal) or `2, 2` (WAL), the only mode pairs SQLite writes.
- The header specifies a page size SQLite does not produce, or the file length is not an exact multiple of that page size.

This validation runs before the [WAL check](#a-store-out-of-wal-mode) even when a journal exists. Because the WAL check requires a read-write open, skipping the header check would allow SQLite to delete `-wal` and `-journal` files beside an empty file or a `-journal` beside a non-database file.

Herdarchy also returns `store_corrupt` if a file passes the header check yet cannot be read as a valid store, or if a [store out of WAL mode](#a-store-out-of-wal-mode) is shorter than the page count recorded in its header.

### `store_busy`

`store_busy` indicates that a command could not acquire the store lock within its wait budget or was interrupted before its write committed.

- Ordinary commands wait up to 1 second for the store lock.
- Mail hooks retry a locked write up to 3 times, waiting up to 1 second per attempt.
- `store init` waits up to 1 second for a concurrent `store init` targeting the same state root.
- If a signal interrupts a command while it waits for the lock or before commit completes, the command returns `store_busy` and discards the interrupted write.

### `store_unsafe_path`

`store_unsafe_path` flags an insecure filesystem path, leftover journal artifacts, or a database taken out of WAL mode.

- The state root or a store file is not owned by you, allows group or other access, has an unexpected file type, or traverses a symbolic link.
- `state_root` is unset and neither `XDG_STATE_HOME` nor `HOME` is an absolute path.
- `store init` detects leftover `-wal`, `-shm`, or `-journal` sidecars from a previously removed store.
- The database is out of WAL mode, as detailed in [A store out of WAL mode](#a-store-out-of-wal-mode).

### A store out of WAL mode

Herdarchy operates exclusively in SQLite WAL mode and returns `store_unsafe_path` if an external program takes the database out of WAL mode in either of two ways:

- **Rollback-journal header**: Header bytes 18 and 19 are `1, 1` instead of `2, 2`.
- **Hot rollback journal**: A hot `state.sqlite3-journal` exists beside the database, representing an interrupted write that a read-only open cannot roll back.

If `state.sqlite3` is shorter than the page count recorded in its header, Herdarchy reports `store_corrupt` instead—except when the store is in rollback-journal mode with a hot journal, which stays `store_unsafe_path` because rolling back the journal restores the file size.

SQLite considers a journal _hot_ whenever its first byte is non-zero and ignores empty or zeroed journals. Never move or delete a hot journal; SQLite needs it to roll back the interrupted write safely.

Recover with a single `sqlite3` command (adjusting the path if you configured a custom `state_root`):

```console
$ sqlite3 ~/.local/state/herdarchy/state.sqlite3 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL'
ok
wal
```

Opening the database read-write rolls back any interrupted transaction and restores WAL mode. Re-run the Herdarchy command afterward.

### `store_access_denied`

Returned when permissions are too restrictive or the OS blocks file access:

- The state root or a store file is owned by you and closed to group and others, but its mode is not exactly `0700` (state root) or `0600` (store file).
- The operating system refused access to the store.

## What the store holds

The local store tracks deployment identity, messaging, dependency edges, hierarchy, handoffs, patrol notices, and deterministic gate records across the following tables:

| Tables                                                                                        | Written by                                                                                                                                 |
| --------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `store`, `targets`, `enrollment`                                                              | `store init`: the store's identity                                                                                                         |
| `messages`, `message_events`, `role_turns` (`retry_count`, `retry_after`), `verdict_requests` | The `mail` commands and hooks, `plan apply`, plus `tab consult handoff`                                                                    |
| `dep_edges`, `dep_observations`                                                               | Dependency-gated asks, `plan apply`, and the `herdarchy dep` commands                                                                      |
| `mail_watch`                                                                                  | `mail sweep`                                                                                                                               |
| `roles`                                                                                       | `worker spawn`, `worker collect`, `cleanup`, and `handoff commit`                                                                          |
| `policy_overrides`, `policy_override_events`                                                  | `policy override` commands; local `mail sweep` clears expired overrides                                                                    |
| `role_renames`                                                                                | Automatic Worker model/engine renames and `herdarchy role rename`                                                                          |
| `remote_relays`                                                                               | `mail send --machine`, mail sent back on mail pulled from another machine, `mail receive-relay`, `mail ack-relay`, and `mail sync-remotes` |
| `handoffs`                                                                                    | `handoff prepare`, `stage`, `commit`, and `abort`                                                                                          |
| `patrol_notices`                                                                              | `patrol` and `mail sweep --notify-meta` / `--with-patrol` (once-per-episode `meta` wake tracking, including `lead_stale`)                  |
| `enforcer_events`                                                                             | Hooks, `gate`, `evidence`, and `worker spawn` policy checks (read by `status --enforcers`)                                                 |
| `evidence`                                                                                    | `evidence run`, `pr`, `deploy`, `render`, and `waiver`                                                                                     |
| `decisions`                                                                                   | `decision ask` and `decision record` (read by `decision check` and `decision list`)                                                        |
| `reviews`                                                                                     | `review` (checked by `review check`, `gate pre-push`, `decision ask --operation merge`, and `gate bash`)                                   |

Consultation handoff messages use a stable sender derived from the pane ID. That sender is not inserted into `roles`, so handoffs need no schema migration.

`handoff commit` records the replacement pane and tab in `roles`, then closes the outgoing Herdr pane unless `--keep-old` is set. A close-verification error is reported after the store transaction has committed.
Role-tab arrangement records each selected role's live tab and workspace from Herdr. It matches active local Meta and Lead pane IDs against the live pane list, then reorders whole tabs to put Meta and Leads first while preserving tab IDs and relative order within the Lead and non-role groups. A handoff counts the incoming pane for its role and excludes the outgoing pane.

The current SQLite schema is version 22 (`SchemaVersion = 22`). Run `herdarchy store migrate` to create a mode-`0600` backup and upgrade an older enrolled store. Schema 20 adds `deps_fingerprint` to `evidence`, `reviews`, and `decisions` for a snapshot of upstream prerequisites, plus `workflow` and `max_rework` to `roles`. Schema 21 adds `roles.spawn_profile` and permits profile-scoped concurrency override keys while preserving existing override and audit rows. Schema 22 allows `slot` dependency providers while keeping consumers restricted to work references; the migration preserves existing edges and their provider index. Existing roles default to an empty spawn profile. An edge in `dep_edges` records its provider's fingerprint when it becomes satisfied, so a later upstream change is found by comparison and never by rewriting recorded rows. An edge satisfied before schema 20 has no fingerprint and counts as unchanged; `dep list --stale` excludes these legacy edges.

Workflow stages are derived without writes from role-owned, non-stale evidence and accepted reviews for the current HEAD; a new HEAD rewinds to `implement`. The `merge_approval` stage requires an answered approval decision with a non-stale upstream snapshot and an affirmative answer (`yes`, `approve`, `approved`, `accept`, or `accepted`).

`herdarchy policy override set` validates and writes all supplied values in one transaction. Overrides expire within 24 hours; local `mail sweep` best-effort clears expired rows and appends `expired` events with actor `sweep`. `status --include-expired` shows the 50 newest audit events.

Use `--max-concurrent profile:NAME=N` to set a timed profile cap. It overrides the matching static `[spawn.profiles.NAME].max_concurrent`; the engine cap and profile cap are both enforced on spawn and on FIFO `slot:` ask release. A zero cap pauses slot promotion while keeping its queue. `herdarchy status` and `policy override status` show profile override keys with their full names.
