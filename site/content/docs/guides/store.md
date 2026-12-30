---
title: Store
description: Set up the local SQLite store, protect its files, upgrade its schema, and recover from common errors.
weight: 70
prev: docs/guides/patrol
next: docs/architecture
---

Each machine maintains its own local SQLite store for host identity, role hierarchy, mail, and proof records. Create the store once on each machine after writing `private.toml`.

## Standalone setup

Create the Herdarchy configuration directory at `~/.config/herdarchy`, or at `$XDG_CONFIG_HOME/herdarchy` when `XDG_CONFIG_HOME` is set to an absolute path:

```sh
mkdir -p ~/.config/herdarchy
```

### Deployment config

Create `private.toml` in that directory to declare the local deployment target and map model patterns to Worker engine names:

```toml
[deployment]
local_target = "local"

[targets.local]
machine_id = "local"

[naming.engines]
"claude-*" = "claude"
"gpt-*" = "codex"
"gemini-*" = "agy"

[spawn]
meta_allowed_kinds = ["agy", "claude"]
lead_allowed_kinds = ["agy", "claude"]
worker_profile_order = ["fast-profile", "paid-profile"]

[spawn.profiles.fast-profile]
kind = "codex"
max_concurrent = 2

[spawn.profiles.paid-profile]
kind = "agy"
require_explicit = true
```

The `[naming.engines]` table maps model names to the engine segment of Worker names. The `[spawn]` allowlists default to `agy` and `claude`; add `codex` to a tier's list only when that tier may use it. With neither `--kind` nor `--profile`, `worker_profile_order` chooses the first unpaused profile not marked `require_explicit`; `lead_profile_order` does the same for Leads and may list only profiles with an allowed Lead kind. Pass `--profile` to use an explicit-only or paused profile; a paused explicit selection prints a notice and proceeds. An order must contain unique configured profile names, and a spawn is refused when no listed profile is eligible. A profile's optional `max_concurrent` caps active local roles using that profile. A timed `max_concurrent:profile:<name>` policy override takes precedence; the engine cap and profile cap both apply. Empty allowlists, negative profile caps, unknown engine names, and a Lead default outside its allowlist make configuration loading fail. Restrict permissions on `private.toml`, initialize the local store, and verify its status:

```sh
chmod 600 ~/.config/herdarchy/private.toml
herdarchy store init --target local
herdarchy status
```

To pre-trust workspaces only under directories you choose, add `trusted_roots = ["~/projects"]` to private `[spawn]`. Consultation, worker, and handoff launches apply it to their working directory; paths outside those roots receive no trust override. This affects project trust only, not hook or MCP trust.

Running `herdarchy store init` creates the state root automatically if it does not yet exist. The command never overwrites an enrolled store; rerunning it with the same configuration returns the existing store ID.

## Upgrade the schema

The current store schema is version 22 (`SchemaVersion = 22`). Upgrade an older enrolled store with:

```sh
herdarchy store migrate
```

Before modifying the database, `herdarchy store migrate` writes a backup of the store with mode `0600`. If a build reports `schema_too_new`, the binary is older than the store; upgrade to a build that supports the store's schema rather than migrating with the older build.

Timed policy overrides are available through `herdarchy policy override`; add `--machine LABEL` for one remote host or `--remotes` for the local host and every enabled remote. The store keeps active values in `policy_overrides` and appends set, clear, and expiry actions to `policy_override_events`; local `mail sweep` lazily records expired overrides with actor `sweep`.

## File permissions

Herdarchy checks file ownership and permissions before opening configuration or store files:

- The state root must be owned by you and have mode `0700`.
- Store files must be regular files owned by you with mode `0600`.
- `private.toml` must be readable only by you with mode `0600`, inside a directory owned by you and not writable by group or others.
- Symbolic links anywhere in the config or state-root paths are refused.

## Exit status and error codes

Commands such as `store init` and `status` exit `0` on success, `1` on general errors, and `75` when the store is busy. Match the reported error code before taking recovery steps:

| Code                 | Recovery                                                                                                                                                                                                            |
| -------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `store_missing`      | Stop and confirm the state path and configuration. Run `store init` only after confirming that this machine has no existing store; a different `HOME`, `XDG_STATE_HOME`, or `state_root` can hide the store in use. |
| `schema_unsupported` | The store is older than this build or has no schema record. Back up and upgrade an enrolled store with `herdarchy store migrate`.                                                                                   |
| `schema_too_new`     | Use a build that supports the store's schema. Do not migrate it with an older build.                                                                                                                                |
| `store_busy`         | Wait for the other operation to finish, then retry.                                                                                                                                                                 |
| `store_unsafe_path`  | Check ownership, permissions, and symbolic links. If the cause is an out-of-WAL store, follow the recovery below.                                                                                                   |

When `store_unsafe_path` indicates an out-of-WAL store at the default state root, recover the database with a single `sqlite3` call:

```sh
sqlite3 ~/.local/state/herdarchy/state.sqlite3 'PRAGMA quick_check' 'PRAGMA journal_mode=WAL'
```

Confirm that `sqlite3` prints `ok` and `wal`, then rerun the Herdarchy command. Never move or delete a hot journal file.

## JSON results

Commands such as `store init` and `status` accept `--json` and print one JSON document to standard output:

| Field            | Meaning                                                                                                                                     |
| ---------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| `schema_version` | Result-document version (`1`).                                                                                                              |
| `command`        | Command name.                                                                                                                               |
| `outcome`        | `ok`, `partial`, or `error`.                                                                                                                |
| `data`           | Command result; `{}` on error.                                                                                                              |
| `operation_id`   | `null`.                                                                                                                                     |
| `error`          | `null` on success; otherwise includes `code`, `message`, `scope`, and `next_action`. The message and next action also go to standard error. |

Use these fields when scripting setup validation or store health checks. For SQLite header and WAL checks, state-root files, and schema tables, see [Store Internals](/docs/architecture/store-internals/).
