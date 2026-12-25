---
title: Store
description: Set up the local SQLite store, protect its files, upgrade its schema, and recover from common errors.
weight: 70
prev: docs/guides/patrol
next: docs/architecture
---

Each machine has a local SQLite store for its identity and mail. Create it once after configuring `private.toml`.

## Standalone setup

Create the configuration directory at `~/.config/herdarchy`, or at `$XDG_CONFIG_HOME/herdarchy` when `XDG_CONFIG_HOME` is set to an absolute path:

```sh
mkdir -p ~/.config/herdarchy
```

### Deployment config

Create `private.toml` with the local target and engine names:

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

`[naming.engines]` maps model names to the engine part of Worker names. Protect the file, create the store, then check it:

```sh
chmod 600 ~/.config/herdarchy/private.toml
herdarchy store init --target local
herdarchy status
```

`store init` creates the state root if needed. It does not overwrite an enrolled store; running it again for the same config returns the same store ID.

## Upgrade the schema

The current schema is version 16 (`SchemaVersion = 16`). Upgrade an older enrolled store with:

```sh
herdarchy store migrate
```

Migration backs up the store with mode `0600` before upgrading it. A build that reports `schema_too_new` is older than the store; use a build that supports that schema and do not migrate with the older build.

## File permissions

- The state root must be owned by you and have mode `0700`.
- Store files must be regular files owned by you with mode `0600`.
- Keep `private.toml` readable only by you; use mode `0600`. Its directory must be owned by you and not writable by group or others.
- Symbolic links in the config or state-root paths are refused.

## Exit status and error codes

`store init` and `status` return `0` on success, `1` for other errors, and `75` when the store is busy. Check the error code before taking action:

| Code                 | Recovery                                                                                                                                                                                                           |
| -------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `store_missing`      | Stop and confirm the state path and configuration. Run `store init` only after confirming that this machine has no existing store; a different `HOME`, `XDG_STATE_HOME` or `state_root` can hide the store in use. |
| `schema_unsupported` | The store is older than this build or has no schema record. Back up and upgrade an enrolled store with `herdarchy store migrate`.                                                                                  |
| `schema_too_new`     | Use a build that supports the store's schema. Do not migrate it with an older build.                                                                                                                               |
| `store_busy`         | Wait for the other operation to finish, then retry.                                                                                                                                                                |
| `store_unsafe_path`  | Check ownership, permissions and symbolic links. If the cause is an out-of-WAL store, follow the recovery below.                                                                                                   |

For an out-of-WAL store, the documented recovery for the default state root is one `sqlite3` call:

```sh
sqlite3 ~/.local/state/herdarchy/state.sqlite3 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL'
```

It should print `ok` and `wal`; then rerun the Herdarchy command. Do not move or delete a hot journal.

## JSON results

Commands such as `store init` and `status` accept `--json` and write one JSON document to standard output.

| Field            | Meaning                                                                                                                                    |
| ---------------- | ------------------------------------------------------------------------------------------------------------------------------------------ |
| `schema_version` | Result-document version (`1`).                                                                                                             |
| `command`        | Command name.                                                                                                                              |
| `outcome`        | `ok`, `partial` or `error`.                                                                                                                |
| `data`           | Command result; `{}` on error.                                                                                                             |
| `operation_id`   | `null`.                                                                                                                                    |
| `error`          | `null` on success; otherwise includes `code`, `message`, `scope` and `next_action`. The message and next action also go to standard error. |

See [Store Internals](/docs/architecture/store-internals/) for SQLite header and WAL checks, state-root files, and schema tables.
