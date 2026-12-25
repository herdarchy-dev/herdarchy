# The local store

Each machine keeps one SQLite database, the local store, in a directory called the state root. It holds the machine's identity and the [mail](mail.md) between agents.

- `herdarchy store init` creates it, and no other command does.
- `herdarchy status` reads the local store and nothing else: it makes no herdr call, no network access and no change to the store. With `--enforcers`, it also inspects local enforcer liveness (`enforcer_events`) and Codex plugin hook trust state.
- The `herdarchy mail` commands and hooks write mail into it.

## Set up a standalone machine

1. Create the config directory. The commands here use the default, `~/.config/herdarchy`. With `XDG_CONFIG_HOME` set to an absolute path, it is `$XDG_CONFIG_HOME/herdarchy`.

   ```sh
   mkdir -p ~/.config/herdarchy
   ```

   It must be owned by you and not writable by group or others.

2. In it, create `private.toml` with a target for this machine:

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

   `[naming.engines]` maps model names to the engine part of a Worker name. Without a matching entry, `worker spawn` cannot name a Worker and refuses to start one.

3. Make the file readable by you only:

   ```sh
   chmod 600 ~/.config/herdarchy/private.toml
   ```

4. Create the store and read it:

   ```console
   $ herdarchy store init --target local
   store_id   e3815630-2c73-48e4-b530-cce887568ed5
   machine_id local
   $ herdarchy status
   store     e3815630-2c73-48e4-b530-cce887568ed5
   machine   local
   coverage  local available
   ```

   The store ID is new for each store.

## Deployment config

The store's settings live in `private.toml`, and only there: `herdarchy.toml` may not hold the `deployment`, `targets` or `peer_routes` tables. A full example:

```toml
[deployment]
local_target = "lab"                  # the entry of [targets] this machine runs

[targets.lab]
machine_id = "local"                  # this machine's name, or "local" on a standalone machine
# state_root = "/var/lib/herdarchy/lab"   # optional absolute path
expected_peer_routes = []             # optional legacy field accepted for config compatibility; default []
```

| Key                                 | Value                                                 |
| ----------------------------------- | ----------------------------------------------------- |
| `deployment.local_target`           | required; names an entry of `[targets]`               |
| `targets.NAME.machine_id`           | required                                              |
| `targets.NAME.state_root`           | an absolute path; default `$XDG_STATE_HOME/herdarchy` |
| `targets.NAME.expected_peer_routes` | optional legacy field; default `[]`                   |
| `peer_routes.ID.machine_id`         | optional legacy table entry                           |
| `peer_routes.ID.store_id`           | a UUID in canonical form                              |
| `peer_routes.ID.coverage`           | one or more evidence kinds                            |

Cross-machine coordination uses SSH relays (`mail send --machine`, `mail sync-remotes`, `patrol --remotes`) rather than peer-route imports. `herdarchy status` always reports local store availability (`outcome: "ok"`, exit 0).

## Protection

Every command that uses the store reads `private.toml` only when:

- no symbolic link is on its path;
- its directory is owned by you, and group and others cannot write to it;
- it is a regular file owned by you that gives group and others no access, such as with mode `0600`.

Otherwise the command fails with `config_unprotected`.

The state root is `state_root` when set, otherwise `$XDG_STATE_HOME/herdarchy` (default `~/.local/state/herdarchy`). A command uses the store only when:

- the state root is a directory owned by you with mode `0700`;
- each store file is a regular file owned by you with mode `0600`;
- no symbolic link is on their paths.

A path that gives group or others any access fails with `store_unsafe_path`. A path that is closed to them but has another mode, such as `0500` or `0400`, fails with `store_access_denied`.

## Files in the state root

The state root contains the database and the files used by mail and SQLite:

- `state.sqlite3` is the store.
- `state.sqlite3-wal` and `state.sqlite3-shm` let SQLite share the database in WAL mode.
- `mail/` holds the full text of mail that a hook cut short when showing it to an agent.
- `waiters/` holds the lock files for `herdarchy mail hook wait`.

Even a read-only command such as `status` creates missing `-wal` and `-shm` files and leaves them in place. The empty `-wal` is mode `0600`; the `-shm` is 32 KiB and mode `0600`.

A write such as `mail send` first records changes in the `-wal`. When the command closes the store and no other command has it open, SQLite copies those changes into `state.sqlite3` and removes both sidecar files. If another command still has the store open, SQLite keeps the changes in the `-wal` and reads them together with `state.sqlite3`; both sidecar files remain.

## `herdarchy store init --target TARGET`

```sh
herdarchy store init --target lab
herdarchy store init --target lab --json
```

- TARGET must be the target that `deployment.local_target` names. Another is refused with `config_target_mismatch`.
- The command creates the state root, and any missing parent, with mode `0700`.
- It builds the store with a new store ID, the target's machine ID and its expected peer routes. The store becomes visible only once it is complete.
- Running it again for the same config prints the same store ID.
- A store enrolled for another machine, target or set of routes is refused with `store_enrollment_mismatch`. Stop and report it to the user: do not change `private.toml` or the state root.
- It refuses to create a store while `state.sqlite3-wal`, `state.sqlite3-shm` or `state.sqlite3-journal` of a removed store remains in the state root, because SQLite would apply that journal to the new database. The error is `store_unsafe_path`. Move those files out of the state root, or put back the store they belong to.

## `herdarchy status`

`status` shows what the store records about itself: its store ID, its machine ID, and local availability. It reads one consistent snapshot of the store:

```console
$ herdarchy status
store     cfba3989-17a3-450c-a2f5-669504c76b5c
machine   local
coverage  local available
```

Pass `--enforcers` to also display recent hook/gate liveness events (`enforcer_events`) and Codex plugin hook trust status.

## JSON output

`store init`, `status`, `mail send`, `mail close`, `mail sweep`, and other resource commands take `--json`. They write one JSON document on standard output:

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

- `schema_version` is 1.
- `command` names the command, such as `store init`.
- `outcome` is `ok`, `partial` or `error`.
- `data` is the result, and `{}` on `error`.
- `operation_id` is `null`.
- `error` is `null` on `ok`. Otherwise it holds a `code`, a `message`, a `scope` and a `next_action`, and the same message and next action go to standard error.

With `--json`, a command line that cannot be parsed gives the error code `invalid_invocation`. Flags are read from left to right. When `--json` itself cannot be parsed (as in `--json=maybe`) or a flag before it cannot (as in `status --bogus --json`), `--json` is never read and the error goes to standard error only.

## Exit status and error codes

`store init` and `status` exit with:

| Code | Meaning                          |
| ---- | -------------------------------- |
| 0    | `ok`                             |
| 1    | an error other than `store_busy` |
| 75   | `store_busy`; run again later    |

The `mail` commands give the store and config errors below with the same exit status. They also have codes and exit statuses of their own, such as `herdr_unavailable` with 75 and `mail_*` with 2: see [mail.md](mail.md).

| Error code                  | Cause                                                                               |
| --------------------------- | ----------------------------------------------------------------------------------- |
| `invalid_invocation`        | the command line cannot be parsed                                                   |
| `config_missing`            | no `private.toml`, no `[deployment]` table, or no config directory                  |
| `config_invalid`            | malformed TOML, an unknown key or an invalid value                                  |
| `config_unprotected`        | `private.toml` is unprotected or unreadable, or reading `herdarchy.toml` is refused |
| `config_target_mismatch`    | `store init --target` names a target other than `deployment.local_target`           |
| `store_missing`             | no state root, or no store in it                                                    |
| `store_unenrolled`          | the store has no local enrollment                                                   |
| `store_enrollment_mismatch` | the store is enrolled for another machine, target or set of routes                  |
| `schema_unsupported`        | the store has no schema version record or has an older schema                       |
| `schema_too_new`            | the store schema is newer than this build supports                                  |
| `store_corrupt`             | the store cannot be read as a valid store                                           |
| `store_busy`                | the store stayed locked longer than the command waits, or it was interrupted        |
| `store_unsafe_path`         | an unsafe path, files of a removed store, or a store out of WAL mode                |
| `store_access_denied`       | a mode other than `0700` or `0600`, or the system refused access                    |

### `invalid_invocation`

- an unknown command, flag or argument;
- a flag value of the wrong type;
- an empty or missing `--target` for `store init`.

### `config_missing`

- no `private.toml` in the config directory;
- no `[deployment]` table in it;
- no config directory: neither `XDG_CONFIG_HOME` nor `HOME` is an absolute path.

### `config_unprotected`

- `private.toml` fails the [protection](#protection) checks;
- `private.toml` cannot be read;
- the system refuses to read `herdarchy.toml`.

Another error in reading `herdarchy.toml`, such as when it is a directory, is `config_invalid`.

### Stop and report to the user

For these codes the `next_action` tells an agent to stop and report the error to the user:

- `store_missing`. Run `store init` only when the user confirms that the machine has no store yet. With another `HOME`, `XDG_STATE_HOME` or `state_root`, a new store would hide the one in use.
- `store_unenrolled`, `store_enrollment_mismatch` and `store_corrupt`. Do not change `private.toml` or the state root.
- `schema_unsupported`: ordinary commands cannot use an older store directly. Run `herdarchy store migrate` to back up and upgrade an enrolled store. For `schema_too_new`, use a build that supports the store schema; do not migrate it with an older build.

### `store_corrupt`

Herdarchy checks the SQLite file header before opening the database, so SQLite cannot change unsafe sidecar files while trying to recover a malformed file. The check rejects a `state.sqlite3` that:

- is empty or shorter than SQLite's 100-byte header;
- does not start with the SQLite header;
- has header bytes 18 and 19 other than `1, 1` or `2, 2`, the only values SQLite writes;
- has a page size SQLite does not write, or a file size that is not a whole number of pages.

This check runs before the [WAL check](#a-store-out-of-wal-mode), even when a journal is present. The WAL check opens the store read-write. Without the header check, SQLite could delete the `-wal` and `-journal` beside an empty file, or the `-journal` beside a file that is not a database.

A file that passes the header check but still cannot be read as a valid store also returns `store_corrupt`.

A [store out of WAL mode](#a-store-out-of-wal-mode) can also return `store_corrupt` when the file is shorter than the number of pages its header counts.

### `store_busy`

This error means an operation could not acquire the store lock in time or was interrupted before its write committed.

- Commands wait at most 1 second for the store lock.
- Mail hooks retry a write up to 3 times, waiting up to 1 second each time.
- `store init` waits up to 1 second for another `store init` using the same state root.
- If an operation is interrupted while waiting for the lock or before its write commits, it returns `store_busy` and does not keep the interrupted write.

### `store_unsafe_path`

This error identifies an unsafe location or an SQLite journal state. It is returned when:

- the state root or a store file is not owned by you, grants any access to group or others, has the wrong file type, or has a symbolic link on its path;
- Herdarchy cannot resolve a state root because `state_root` is unset and neither `XDG_STATE_HOME` nor `HOME` is an absolute path;
- `store init` finds sidecar files left by a removed store; or
- the store is out of WAL mode, as described below.

### A store out of WAL mode

Herdarchy only uses SQLite's WAL mode. It returns `store_unsafe_path` if another program took the store out of WAL mode in either of these ways:

- The header says rollback-journal mode: bytes 18 and 19 are `1, 1`.
- A hot `state.sqlite3-journal` is beside the store. This is an interrupted-write journal that a read-only open cannot roll back.

If the store is shorter than the page count in its header, Herdarchy returns `store_corrupt` instead. The exception is a rollback-journal-mode store with a hot journal: it remains `store_unsafe_path` because rolling back the journal restores the store's size.

SQLite treats a journal as hot when its first byte is not zero; it ignores an empty or zeroed journal. Do not move or delete a hot journal: SQLite needs it to undo the interrupted write.

For this WAL-mode error, the next action is one `sqlite3` call. This example uses the default state root:

```console
$ sqlite3 ~/.local/state/herdarchy/state.sqlite3 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL'
ok
wal
```

The read-write open rolls back any interrupted write, then switches the store back to WAL mode. Run the Herdarchy command again.

### `store_access_denied`

- The state root or a store file is owned by you and closed to group and others, but its mode is not exactly `0700` (state root) or `0600` (store file).
- The operating system refused access to the store.

## What the store holds

| Tables                                                                                        | Written by                                                                                                                                 |
| --------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `store`, `targets`, `enrollment`, `peer_routes`, `peer_route_kinds`                           | `store init`: the store's identity                                                                                                         |
| `messages`, `message_events`, `role_turns` (`retry_count`, `retry_after`), `verdict_requests` | the `mail` commands and hooks                                                                                                              |
| `mail_watch`                                                                                  | `mail sweep`                                                                                                                               |
| `roles`                                                                                       | `worker spawn`, `worker collect`, `cleanup`, and `handoff commit`                                                                          |
| `role_renames`                                                                                | automatic Worker model/engine renames and `herdarchy role rename`                                                                          |
| `remote_relays`                                                                               | `mail send --machine`, mail sent back on mail pulled from another machine, `mail receive-relay`, `mail ack-relay`, and `mail sync-remotes` |
| `handoffs`                                                                                    | `handoff prepare`, `stage`, `commit`, and `abort`                                                                                          |
| `patrol_notices`                                                                              | `patrol` and `mail sweep --notify-meta` / `--with-patrol` (once-per-episode `meta` wake tracking)                                          |
| `enforcer_events`                                                                             | hooks, `gate`, `evidence`, and `worker spawn` policy checks (read by `status --enforcers`)                                                 |
| `evidence`                                                                                    | `evidence run`, `pr`, `deploy`, `render`, and `waiver`                                                                                     |
| `decisions`                                                                                   | `decision ask` and `decision record` (read by `decision check` and `decision list`)                                                        |
| `reviews`                                                                                     | `review` (checked by `review check`, `gate pre-push`, `decision ask --operation merge`, and `gate bash`)                                   |

The SQLite schema is at version 16 (`SchemaVersion = 16`). Use `herdarchy store migrate` to back up (`0600`) and upgrade an older enrolled store.
